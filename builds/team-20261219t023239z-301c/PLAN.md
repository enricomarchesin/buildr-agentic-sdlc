# heatctl — implementation plan

## Stack and layout

Go 1.26, module `heatctl`; standard library plus `gopkg.in/yaml.v3` (strict YAML) and `github.com/eclipse/paho.mqtt.golang` (MQTT 3.1.1). The binary is `cmd/heatctl`. Production packages are under `internal/`; tests may use local fakes, but production opens no listener except the status Unix socket.

- `internal/config`: YAML model, defaults, strict parsing and all section-4 validation.
- `internal/logging`: concurrency-safe JSON-lines sink; write errors are deliberately ignored.
- `internal/control`: readings, freshness, units, schedules, demand and zone decisions; no I/O.
- `internal/device`, `internal/mqtt`: fixed topic/payload codecs and broker transport.
- `internal/relay`: switching delays, confirmation, reconnect commands and dead-man lease.
- `internal/app`, `cmd/heatctl`: event loop, startup/stop, CLI, status socket and README.

The config area creates `go.mod`; the devices area adds the MQTT dependency. Other areas must not change shared interfaces unilaterally.

## Shared contracts

### `internal/config`

```go
type Unit string
const ( C Unit = "C"; F Unit = "F" )

type Config struct {
    Unit Unit
    MQTT MQTTConfig
    Control ControlConfig
    Zones []Zone
}
type MQTTConfig struct {
    Broker, ClientID, Username, Password, Zigbee2MQTTTopic string
}
type ControlConfig struct {
    CycleInterval time.Duration
    Hysteresis float64
    StaleAfter time.Duration
    MinSwitchInterval time.Duration
    RelayLease time.Duration
    StartupGrace time.Duration
    ConfirmTimeout time.Duration
}
type Zone struct { ID string; Relay Relay; Rooms []Room }
type Relay struct { Device string; Switch int }       // comparable; map key
type Room struct {
    ID string
    Target *float64                 // nil means absent
    Schedule *Schedule              // nil means absent; non-nil empty is invalid
    Sensors []Sensor
}
type Schedule []ScheduleEntry
type ScheduleEntry struct { From Clock; Target float64; Days []Day } // nil Days = every day
type Clock struct { Hour, Minute int }
type Sensor struct { Device string; Component int; Zigbee string }  // comparable; map key
type Day uint8
const ( Monday Day = iota; Tuesday; Wednesday; Thursday; Friday; Saturday; Sunday )

func (u Unit) FromC(celsius float64) float64
func Parse(data []byte) (Config, []error)
func Load(path string) (Config, []error)
func Validate(c Config) []error
```

`Parse` uses strict unknown-key handling, applies defaults (including unit-dependent hysteresis), then returns all possible validation errors. Every validation error names its full YAML key path (for example `zones[0].rooms[1].target`) and states the violated rule or expected value; unknown-key errors name the unknown key and its parent. YAML syntax errors include line/column. Reject NaN and infinite numeric values as invalid. `Load` reports open/read failures as errors naming the path; it only reads the named file, with no retry, reload or write. Diagnostics must not disclose the MQTT password. Targets and hysteresis remain in the configured unit; `FromC` is used only for incoming readings. Pointer fields preserve omitted versus zero/empty values.

### `internal/logging`

```go
type Sink interface { Event(event string, fields map[string]any) }
func New(w io.Writer) *Logger       // *Logger implements Sink
func (l *Logger) Close(ctx context.Context)
```

`Event` supplies an RFC3339 UTC `ts` when absent, marshals one JSON object plus newline, then enqueues the immutable line without waiting for the writer. A single writer goroutine and bounded queue preserve order; if stdout stalls or the queue fills, events are dropped rather than blocking control, and write errors are discarded. Thus a closed or blocked stdout cannot stop or change control (L3). With a functioning writer, every accepted event produces exactly one line. `Close` flushes only until its context expires and never closes the underlying writer. MQTT/library diagnostics must use this sink or be disabled, not write independently to stderr or as non-JSON runtime output. Zones, rooms and readings are emitted in configuration order.

### `internal/control`

```go
type RoomSnapshot struct {
    ID string
    Readings []float64       // fresh values, converted to configured unit
    Temperature *float64     // nil = no fresh sensor
    Target *float64          // nil = neither fixed target nor schedule
    Demand bool
}
type ZoneSnapshot struct {
    ID string
    Desired bool
    HasTemperature bool
}
type Snapshot struct {
    Unit config.Unit
    Rooms []RoomSnapshot
    Zones []ZoneSnapshot
}
func New(cfg config.Config) *Engine
func (e *Engine) Observe(sensor config.Sensor, celsius float64, at time.Time) error
func (e *Engine) Evaluate(now time.Time) Snapshot
func (e *Engine) View(now time.Time) Snapshot
func (e *Engine) StartupComplete(now time.Time) bool
```

`Observe` rejects unknown sensors, non-finite values and values outside −40…85 °C before conversion, and otherwise replaces that sensor's last valid reading and arrival time. Its error identifies the sensor and, for range errors, the rejected °C value and permitted range so the app can log an actionable `payload_ignored` event. `Evaluate` implements B1–B6: fresh mean, weekly target lookup across day/week boundaries, hysteresis with initial demand false, and any-demanding-room zone decisions. Rooms without a current temperature do not vote. `View` computes current readings/targets/freshness without changing stored demand or the last desired state. `StartupComplete` reports whether every room having configured sensors currently has a temperature; sensorless rooms are ignored (so an all-sensorless house is ready immediately).

Reading age and all elapsed deadlines use the monotonic component of the supplied `time.Time` when present. Schedule lookup alone uses local wall time. A stale sensor or a schedule boundary does not invent an extra control cycle: the next reading/interval `Evaluate`, or a status `View`, observes it. Demand and desired state therefore change only on `Evaluate`, never merely because a relay timer fires.

### `internal/device`

```go
type Kind string
const ( KindReading Kind = "reading"; KindRelayStatus Kind = "relay_status"; KindRelayOnline Kind = "relay_online" )
type Event struct {
    Kind Kind
    Topic string
    Sensor config.Sensor       // reading only
    Relay config.Relay         // relay events only
    Celsius float64            // reading only; not yet converted
    On bool                    // relay status/availability only
    Retained bool              // MQTT delivery flag
}
var ErrUnknownTopic, ErrInvalidPayload, ErrRetainedReading error
func Parse(cfg config.Config, topic string, payload []byte, retained bool) (Event, error)
```

`Parse` implements exactly section 5's topic and JSON/payload rules. It requires a present, numeric, non-null `tC`/`temperature` (decode with `json.RawMessage` or pointers so JSON `null` cannot silently become zero), rejects any Shelly reading with `errors` present, ignores unrelated JSON fields, and parses relay `output` and `true`/`false` availability. Missing/wrong-type fields and malformed JSON are invalid. Errors distinguish malformed JSON, missing/wrong-type fields, Shelly `errors`, unknown topics and retained readings, so logs can state the actual reason rather than a generic “bad payload”. A retained sensor reading returns `ErrRetainedReading`; relay events return `Retained` so the app can handle stale broker-held reports. Range checking and unit conversion belong to `Observe`.

### `internal/mqtt`

```go
type Handlers struct {
    Device func(device.Event)
    Connected func()
    Disconnected func(error)
}
func NewClient(cfg config.Config, h Handlers, log logging.Sink) *Client
func (c *Client) Run(ctx context.Context) // blocking connect/reconnect loop
func (c *Client) Send(ctx context.Context, r config.Relay, payload string) error
func (c *Client) RequestStatus(ctx context.Context, r config.Relay) error
func (c *Client) Close()
```

`Run` owns initial connection and reconnection; disable paho's automatic reconnect/retry to avoid competing loops. Use a clean MQTT 3.1.1 session, finite dial/connect/keepalive/ping timeouts (so a half-open TCP connection is detected), and exponential backoff from 1 s capped at 5 s—below R2's 60 s cap and leaving margin for F6.AC1. Log every disconnect and successful initial connection/reconnection. On every connect, resubscribe to exactly the configured sensor, relay-status and availability topics, then issue `Connected`; callbacks for a connection are enqueued in order, with `Disconnected` before the next `Connected`. Commands are never queued for automatic offline delivery; only the relay manager's reconnect logic sends them.

Received payloads go through `device.Parse`; bad/unknown/retained-sensor input is logged and dropped without stopping the client. Each callback records its receipt time for the app event loop. `Send` publishes to `<device>/command/switch:<id>` at QoS 1, never retained, with a finite context/token wait—never an unbounded `Token.Wait`. It returns an error immediately when disconnected or when failure is definite before transmission. Once a connected publish has been accepted for transmission, an acknowledgement timeout or lost acknowledgement is logged and returned as nil (“sent or possibly sent”), not as proof of relay receipt; this lets B7 conservatively avoid a rapid second switch. `RequestStatus` sends `status_update` with the same bounded behavior but never affects switch timing. `Close` is idempotent, interrupts dial/token waits and uses no unbounded disconnect quiesce. No publication or will is retained; safety does not depend on a will.

### `internal/relay`

```go
type Sender interface {
    Send(ctx context.Context, r config.Relay, payload string) error
    RequestStatus(ctx context.Context, r config.Relay) error
}
type Availability uint8
const ( AvailabilityUnknown Availability = iota; AvailabilityOnline; AvailabilityOffline )
type State struct { Desired, Reported string; Availability Availability } // states: on/off/unknown
func NewManager(ctx context.Context, cfg config.Config, s Sender, log logging.Sink) *Manager
func (m *Manager) Connected(now time.Time)
func (m *Manager) Disconnected(now time.Time)
func (m *Manager) Activate(now time.Time)
func (m *Manager) SetDesired(r config.Relay, on bool, now time.Time)
func (m *Manager) SetReported(r config.Relay, on bool, now time.Time)
func (m *Manager) SetOnline(r config.Relay, online bool, now time.Time)
func (m *Manager) Tick(now time.Time)
func (m *Manager) NextDeadline(now time.Time) time.Time // zero means none
func (m *Manager) State(r config.Relay) State
func (m *Manager) Stop(ctx context.Context, now time.Time)
```

`*mqtt.Client` structurally implements `Sender`. The constructor's context bounds ordinary network waits; each wait has a finite timeout no greater than 5 s and one-third of `relay_lease`, so a stalled broker cannot indefinitely stall the event loop. The manager keeps in memory, per relay, the latest desired state, last commanded state and send time, last desired-state switch time, reported/availability state, and any pending change.

**Temporal precedence is normative.** R5 stop overrides everything; R4 startup gating overrides ordinary commands; broker connectivity gates actual transmission; B7 gates a command that would change the commanded state; B8 and lease maintenance may repeat the *same* commanded state but may not send a pending new state early. Desired evaluation continues while disconnected.

- Before `Activate`, `Connected` may request status but sends no on/off/lease command, except that `Stop` always sends off. At activation, the first evaluation initializes every relay and its first on/off command is immediately due when connected, including an initial `off`; no timestamp or demand from a previous process is inherited. Thus the first command after a restart is never delayed by an old switch. If the broker is away, the desired state is recorded and the first command waits for `Connected`.
- `SetDesired` always records the latest desired state, including while disconnected. Only a desired-state command for which `Send` returns nil starts `min_switch_interval`; definite send errors do not. Confirmation retries, lease refreshes and reconnect re-sends do not start or reset that interval. A failed desired command remains pending for a later bounded `Tick`/`Connected`, without a tight retry loop. An uncertain/possibly-sent nil result is conservatively treated as commanded for B7 and reconnect/lease purposes.
- A too-early change remains pending until the original deadline. If desired changes again, the latest value wins; if it returns to the last commanded state, the pending change is dropped. The deadline is not restarted by desired fluctuations, status reports, disconnects or reconnects. A change that becomes due while away is sent only after reconnecting.
- `Disconnected` makes reported state and availability unknown but preserves desired, last command, pending changes and every B7 deadline. It suspends lease refreshes, confirmation retries and pending transmissions; the device-side lease from the last on command remains the B9 backstop. Offline availability marks the zone degraded but does not cancel desired/pending work or reset B7.
- On `Connected`, request current status and, after activation, re-send each last commanded state, with a fresh lease when it is on. Then service the latest desired state: if it differs and its original B7 deadline has passed, send it now; otherwise leave it pending. The re-send itself does not reset the deadline. A newly sent desired change starts a new interval at its actual send. This gives F5.AC7 (re-send the old state, do not accelerate a waiting change) and F5.AC8 (send a change decided while away after reconnect, then time further changes from that send). If there is no last command, send the current desired state after activation instead. Reconnect itself does not run a control cycle.
- On commands use `on,<seconds>` with the lease rounded down to whole seconds (minimum 1), refreshed about every one-third of the advertised lease so an on relay never expires while commands succeed. Refresh the last commanded on state until a successful off, even if a different desired state is waiting under B7. Off commands use `off`. Failed refreshes/re-sends are retried on later bounded ticks or reconnects and never count as new switches.
- B8 measures a continuous reported/desired mismatch while connected after a command. A matching report clears the mismatch window; further mismatching reports do not restart it. Disconnect suspends the window, and reconnect/re-send starts a fresh one, preventing an old mismatch from causing an immediate extra switch. A retry is due only after `confirm_timeout`, at most once per `confirm_timeout`, and is logged. If desired equals the last commanded state, the retry repeats that same state and need not wait for B7; if desired differs, the B7 pending change wins and B8 cannot send it early. Lease, confirmation and reconnect work due together may be coalesced into one same-state command, with the earliest deadline winning and no B7 reset.
- `Tick` services pending changes, dead-man refreshes and B8 retries using the latest recorded desired state. `NextDeadline` lets the app service these timers independently of control cycles; relay timer ticks never emit L1 or re-evaluate demand. A late completion from an older command must not overwrite a newer desired decision or trigger another command after a newer state has been recorded.
- `Stop` cancels ordinary work, disables all future timer/reconnect sends, and concurrently attempts `off` for every configured relay under one caller deadline, including during startup grace and regardless of B7/B8/lease. No late completion may issue another on/refresh. It returns when that deadline expires even if the broker is unavailable; failed off attempts do not delay exit and the device lease remains the backstop. Its context is independent of the canceled ordinary-work context.

## Application and shared conventions

CLI (documented in README):

```
heatctl run --config FILE [--runtime-dir DIR]
heatctl validate --config FILE
heatctl status [--runtime-dir DIR]
heatctl version
```

`run` and `validate` print every configuration/read error and exit non-zero; `run` validates before constructing/connecting MQTT. The app serializes Engine/Manager calls through one event loop; MQTT callbacks only enqueue timestamped events. Startup grace begins at process start. Status requests are allowed immediately, but no control cycle, L1 event or ordinary on/off command occurs until grace expires or `StartupComplete` becomes true.

Startup and event ordering are exact: readings received during grace are stored but produce no cycle or command. When readiness or grace opens the gate, run one first `Evaluate` using all readings received so far, call `Activate`, apply every zone's desired state, and service due relay work. If grace and readiness coincide, this transition happens once, not twice; the reading that completed readiness does not also cause a second cycle. After activation, each valid non-retained reading causes one `Observe`, one `Evaluate`, application of all zone desired states, then due relay work; each cycle-interval tick does the same without `Observe`. Invalid/retained readings, status/availability reports, reconnects and relay-deadline ticks cause no control cycle. A reconnect during grace only requests status; after activation it follows the manager's reconnect rules. Schedule targets are recomputed at each `Evaluate`/`View`, with no independent schedule timer.

L1 is built from the evaluation plus `Manager.State`: `desired` is `on`/`off`, `reported` is `on`/`off`/`unknown`, and `degraded` means no zone temperature or reported offline. Null temperatures/targets are JSON `null`; `ts` is UTC RFC3339. Other failures and commands use L4 JSON events. Logging failures never alter decisions.

### Operator-facing output and its verification

This section is normative; tests must check meaning and location, not merely that output exists.

- **CLI streams and exit status:** `validate` success is silent on stdout/stderr and exits 0. Each configuration or file-read failure is one human-readable stderr line, `<path>: <full-key-path>: <explanation>` (or `<path>: line:column: <syntax explanation>` / `<path>: <I/O error>`), and `validate` or `run` exits non-zero with no runtime JSON and no broker connection for `run`. Usage and fatal socket-setup errors likewise go to stderr and exit non-zero. `version` prints `heatctl <version>` to stdout and exits 0. Runtime operational events go only to stdout as JSON; human CLI diagnostics are not mixed into that stream.
- **L4 minimum content:** every event has `event` and `ts`. `relay_command` includes `zone`, `device`, `switch` and the exact `payload`, plus `error` on definite failure; it records an attempt, not device confirmation. `relay_mismatch` includes `zone`, `device`, `switch`, `desired`, `reported` and `confirm_timeout`. `mqtt_disconnected` includes the disconnect `error`; `mqtt_connected` identifies a successful initial connection or reconnect. `payload_ignored` includes the full `topic` and a stable `reason` (`malformed_payload`, `invalid_reading`, `unknown_topic`, `out_of_range` or `retained_reading`), with the parser/range explanation in `error`. Thus an operator can tell which file key, topic or relay is wrong and why. Credentials are never logged. A stale room is identifiable in L1/status by its `id`, `temperature:null`, and its zone's `degraded:true`; offline relays likewise show `degraded:true`.
- **Status output:** success exits 0 and writes one JSON object to stdout, with `unit`, and configuration-ordered `zones` and `rooms` arrays. Zone objects contain `id`, `desired`, `reported`, `degraded`; room objects contain `id`, `temperature`, `target`, `demand`, using JSON null where L1 requires null. If no controller can be reached or the response times out/is invalid, stdout is empty, stderr starts `heatctl status: no controller is running or responding` and includes the socket path and cause, and the exit is non-zero (F7.AC2).
- **Test ownership:** config tests table-drive every section-4 rule and assert the exact offending key path and a useful explanation, plus multiple-error and unknown-key cases. Device/MQTT tests inspect ignored-payload and disconnect/reconnect events for topic, reason and error. Relay tests inspect command/mismatch events for relay identity, states and payload. App golden tests assert CLI stdout/stderr/exit codes, complete L1 fields/nulls/units/order, exactly one L1 line per cycle, and status failure text. The lead's end-to-end tests repeat the important cases against the actual binary and captured streams, including proof that invalid `run` never dials the broker.

Boundary behavior is normative:

- **OS signals and Go defaults:** `cmd/heatctl` ignores `SIGPIPE` before any output; otherwise Go may terminate the process when a closed stdout pipe returns EPIPE, violating L3/F8.AC2. It also explicitly handles SIGINT/SIGTERM rather than accepting Go's default termination. On signal, cancel the ordinary control context to interrupt sends, keep MQTT available, call `Manager.Stop` with a fresh common deadline below 5 s, then cancel/close MQTT and the status listener. Cleanup and logger flushing share that deadline; main returns status 0 rather than calling `os.Exit` before defers. If the broker is gone, failed off attempts still do not delay exit and the relay lease provides B9 protection. SIGKILL cannot be handled: only the lease turns relays off, and the next run recovers the stale socket.
- **Time:** use `time.Now` values with their monotonic component for reading ages and elapsed deadlines; use local wall time only for schedules and UTC wall time for log timestamps. OS clock adjustments must not create negative durations or early switches.
- **Filesystem:** runtime code writes nothing except the status socket. MQTT session state is memory-only. A read-only filesystem therefore needs no special case beyond a writable runtime directory.
- **Retained device reports:** after every disconnect, relay reported/availability state is unknown. Retained relay status is not fresh state and is not passed to `SetReported`. Retained availability `true` never marks a relay online; retained `false` may conservatively mark it offline. Only non-retained availability/status clears that uncertainty. This handles the specification's stale `<device>/online` after broker restart; status requests on every connect obtain fresh reports.
- **Status socket:** use a Unix stream socket at `DIR/heatctl-<uid>.sock` (default DIR is the OS temp directory), mode 0600. The app creates no directory and writes no other file. Before binding, an active socket makes `run` fail; only a confirmed stale socket may be removed, never a regular file, symlink or uncertain/active path. Setup errors fail `run` before MQTT connection and use the CLI diagnostic contract above. Disable Go `UnixListener`'s automatic unlink-on-close and on exit remove the path only if it is still the same inode this run bound. Each server connection has finite write deadlines and a buffered snapshot handoff, so a client that connects and stops reading cannot block control. The status client has finite dial/read deadlines, creates/removes nothing, and on dial, timeout or protocol failure says no controller is running or responding and exits non-zero.

Each status connection receives one JSON snapshot and closes. There is no TCP/HTTP listener. Schedule evaluation uses `now` in its local location; log timestamps use UTC. No package persists state or reads back prior publications. A restart constructs a fresh Engine and Manager: no demand, last command, confirmation window, lease refresh or B7 deadline survives; only the device's own lease protects the interval before the new first cycle.

The app area writes the README so an operator need not read source. It includes Pi/linux-arm64 installation; a complete valid configuration and explanations of every key/default/range; exact commands, streams and exit statuses for all four operations; example status and L1/L4 output; the event/reason catalog above; and troubleshooting for bad configuration keys, ignored payloads, stale/offline sensors, relay mismatch, broker loss/reconnect, retained readings, unavailable status socket and lease protection after SIGKILL/broker loss. It documents MQTT/device prerequisites and that a command log is not confirmation. Its systemd example uses `RuntimeDirectory=` and the same `--runtime-dir` for `run` and `status`, and shows `systemctl` and `journalctl -u heatctl` for service inspection and stdout logs. README examples must match the actual CLI and schemas.

## Lead's final work

After all areas merge, wire/fix any cross-package mismatches and add integration/end-to-end tests with an in-process fake broker and simulated relays/sensors. Cover retained-reading rejection and stale retained availability, simultaneous startup grace/readiness, readings during grace, reconnect and pending-switch behavior, desired reversal while pending, disconnect during confirmation/lease refresh, restart with old timestamps, dropped/half-open connections and delayed publish acknowledgements, lease expiry after SIGKILL/broker loss, SIGTERM during a blocked publish or startup grace, status with/without a controller, slow status clients, stale/active/non-socket socket paths, config read failures, closed and deliberately blocked stdout, read-only filesystem use, and the final linux/arm64 binary. Verify that relay timer ticks and reconnects do not create extra control-cycle lines. Capture actual stdout/stderr and assert the documented diagnostic/event content for invalid configuration, malformed and out-of-range payloads, disconnect/reconnect, relay mismatch and unavailable status—not just event presence or exit codes. Follow the README alone to install/configure/validate/run/status and inspect the systemd-style logs, correcting any mismatch. These tests require no external broker or internet access. Also run the checks below.

## Amendments

1. (asked by config) ## Amendment: YAML syntax diagnostic format

Supersede the earlier line/column wording in both the `internal/config` contract and the operator-facing output contract. YAML syntax errors include the line number when go-yaml v3 provides one. Their CLI diagnostic is `<path>: line <N>: <syntax explanation>`. If go-yaml v3 returns a syntax error with no line number, use `<path>: <syntax explanation>` rather than inventing a line or column. Do not add a YAML tokenizer or attempt to recover columns. Semantic and unknown-key diagnostics remain `<path>: <full-key-path>: <explanation>`, and file I/O diagnostics remain `<path>: <I/O error>`. Config and app tests must cover both the numbered-line form and the no-line fallback.
