# heatctl — plan

Read SPEC.md first. This plan fixes the language, the layout, the interfaces between areas and the shared conventions. It describes the program as built; inside each package the design is that package's own.

## Language and libraries

- Go 1.26. Module path `heatctl`. One binary: `cmd/heatctl`.
- `gopkg.in/yaml.v3` for the configuration (area `base`).
- `github.com/eclipse/paho.mqtt.golang` for MQTT 3.1.1 (area `devices`, the only package that imports it).
- Otherwise use only the standard library. Tests use only `testing`. No assertion libraries.

## Layout

```
cmd/heatctl/        main: subcommands run, validate, status, version        (cli)
internal/config/    YAML loading, defaults, validation                       (base)
internal/eventlog/  JSON-lines logger on stdout that never blocks            (base)
internal/control/   pure control logic: readings, targets, demand, relays    (control)
internal/devices/   MQTT: topics, payloads, connection, commands             (devices)
internal/app/       run loop, status socket server and client               (cli)
internal/e2e/       end-to-end tests of the built binary (tests only)        (lead)
README.md                                                                     (cli)
```

## Shared conventions

- Time is always passed in. `control` never calls `time.Now` and starts no goroutines or timers, so tests can drive it with any clock. `devices` stamps events with `time.Now()`.
- Schedules use the location of the `now` they are given. The app passes `time.Now()`, which is local time. Every `ts` in logs is RFC 3339 in UTC.
- Temperatures inside the program are always in the configured unit. The only conversion from °C happens in `devices`, once, when a reading arrives. The −40 to 85 °C range check happens before the conversion.
- Comparisons with the hysteresis limits use an epsilon of 1e-9, so that 20.5 ≥ 20.0 + 0.5 holds, and so do the °F cases in F4.AC6.
- Sensor ids: `config.Sensor.ID()` returns `shelly:<device>:<component>` or `zigbee:<name>`. Relays are named by their zone id.
- Logging: every log line is a JSON object written through `eventlog`, with `event` and `ts` fields. L4 event names: `relay_command`, `relay_mismatch`, `relay_offline`, `relay_online`, `sensor_stale`, `payload_ignored`, `mqtt_connected`, `mqtt_disconnected`, `startup`, `shutdown`, `error`. Use the same name for the same thing everywhere.
- Nothing is written to disk. The only file `heatctl` creates is the status socket.
- Errors are returned, not panicked. Exported identifiers have doc comments.

## Interfaces

### internal/config (area base)

```go
type Unit string               // "C" or "F"
type Config struct {
    Unit    Unit
    MQTT    MQTT
    Control Control
    Zones   []Zone
}
type MQTT struct{ Broker, ClientID, Username, Password, Zigbee2MQTTTopic string } // defaults filled in
type Control struct {
    CycleInterval, StaleAfter, MinSwitchInterval, RelayLease, StartupGrace, ConfirmTimeout time.Duration
    Hysteresis float64         // default 0.5 (C) or 1.0 (F) filled in
}
type Zone   struct{ ID string; Relay Relay; Rooms []Room }
type Relay  struct{ Device string; Switch int }
type Room   struct{ ID string; Target *float64; Schedule []Entry; Sensors []Sensor } // Target nil and Schedule empty: no target
type Entry  struct{ From int; Target float64; Days []time.Weekday } // From: minutes after midnight; Days empty = every day
type Sensor struct{ Device string; Component int; Zigbee string }  // Zigbee != "" means a Zigbee sensor
func (s Sensor) ID() string

// Parse decodes, applies defaults and validates. If the data is invalid it returns
// (nil, Errors) holding every error it found.
func Parse(data []byte) (*Config, error)
func Load(path string) (*Config, error)   // reads the file, then Parse

type FieldError struct{ Key, Msg string } // Key is a path such as "zones[0].rooms[1].target" or "control.hysteresis"
type Errors []FieldError                  // implements error; Error() puts one "key: msg" on each line
```
Validation carries every rule of SPEC section 4 (I3, F1). Unknown keys are errors too. `relay_lease > cycle_interval` is checked on the values in force, defaults included.

### internal/eventlog (area base)

```go
type Logger struct{ ... }
func New(w io.Writer) *Logger
// Event writes one JSON line: {"event":name,"ts":now UTC RFC3339, ...fields}.
// It never blocks the caller (a buffered queue that drops lines when full),
// ignores write errors and never panics. A nil *Logger does nothing.
func (l *Logger) Event(name string, fields map[string]any)
func (l *Logger) Flush(timeout time.Duration) // waits for queued lines, at most timeout
```
This is how L3 holds: control never waits for stdout.

### internal/control (area control)

```go
type Command struct{ Zone string; On bool }

type Snapshot struct {
    Time    time.Time   `json:"ts"`
    Unit    string      `json:"unit"`
    Started bool        `json:"started"` // false until the first control cycle
    Rooms   []RoomState `json:"rooms"`
    Zones   []ZoneState `json:"zones"`
}
type RoomState struct {
    ID          string    `json:"id"`
    Readings    []float64 `json:"readings"`    // fresh sensors' last valid readings
    Temperature *float64  `json:"temperature"` // nil: no fresh sensor
    Target      *float64  `json:"target"`      // nil: no target
    Demand      bool      `json:"demand"`
}
type ZoneState struct {
    ID       string `json:"id"`
    Desired  string `json:"desired"`  // "on" or "off"
    Reported string `json:"reported"` // "on", "off" or "unknown"
    Degraded bool   `json:"degraded"`
}

func New(cfg *config.Config, log *eventlog.Logger, start time.Time) *Controller
func (c *Controller) Reading(sensorID string, value float64, at time.Time) // valid reading, already in unit
func (c *Controller) RelayState(zone string, on bool, at time.Time)       // reported output
func (c *Controller) RelayOnline(zone string, online bool, at time.Time)
func (c *Controller) Ready(now time.Time) bool              // R4: startup_grace over, or every room with sensors has a temperature; true for good once the first cycle ran
func (c *Controller) Cycle(now time.Time) (Snapshot, []Command) // one control cycle (B2–B8)
func (c *Controller) Due(now time.Time) []Command            // timed work, called about once a second
func (c *Controller) Resend(now time.Time) []Command         // desired state of every relay (after an MQTT reconnect); empty before the first cycle
func (c *Controller) Stop() []Command                        // off for every relay, ignoring min_switch_interval
func (c *Controller) Snapshot() Snapshot                     // state of the last cycle with each zone's reported state as it is now; Started=false before the first one
```
The controller is not safe for concurrent use: the app calls it from one goroutine. Every returned Command counts as sent at `now`. Rules control must follow:
- The first cycle commands every relay, whatever the relay reports (F6.AC6, B7).
- Only a change of the desired state is a switch for `min_switch_interval`. `Due` sends a deferred switch once the interval has passed, or drops it if the desired state has changed back.
- Dead-man (B9): an "on" command means `on,<relay_lease seconds>` on the wire. `Due` re-sends "on" for a relay that should be on once at least `relay_lease/3` has passed since its last "on". This renewal is not a switch, and it does not reset the confirmation clock.
- Confirmation (B8): `Due` re-sends the desired state when the reported state (unknown counts as different) has differed from it for longer than `confirm_timeout`, at most once per `confirm_timeout`, and logs `relay_mismatch`.
- A relay reported offline makes its zone degraded, so its desired state is off. When it comes back online, its desired state is sent again.
- Control logs `relay_mismatch`, `relay_offline`, `relay_online` and `sensor_stale` (once each time a sensor goes stale). The app logs `relay_command`.

### internal/devices (area devices)

```go
type Kind int
const (Reading Kind = iota; RelayState; RelayOnline; Connected; Disconnected)
type Event struct {
    Kind   Kind
    Sensor string    // Reading: config.Sensor.ID()
    Zone   string    // RelayState, RelayOnline
    Value  float64   // Reading: in the configured unit
    On     bool      // RelayState: output; RelayOnline: online
    At     time.Time
}
func New(cfg *config.Config, log *eventlog.Logger) *Client
func (c *Client) Start(ctx context.Context) // connects in the background and keeps retrying; returns at once
func (c *Client) Events() <-chan Event      // one channel, read by the app loop
func (c *Client) SetRelay(zone string, on bool) // publishes "on,<lease s>" (whole seconds, at least 1) or "off", QoS 1, not retained
func (c *Client) Close(timeout time.Duration)   // waits for pending publishes at most timeout, then disconnects
```
- Subscribe to exactly the topics of the configured devices (SPEC section 5). Use a clean session, and subscribe again in the on-connect handler. Then publish `status_update` to every relay, and only after that emit `Connected`.
- Reconnect with backoff capped at 60 s, including the very first connect. Log `mqtt_connected` and `mqtt_disconnected`.
- Retained sensor messages are dropped (B1, F6.AC7). Retained relay status and `online` messages are accepted.
- Invalid readings (not a number, `errors` present, outside −40..85 °C) and payloads that cannot be parsed are logged as `payload_ignored` and produce no event. Other topics are ignored.
- No last will. Nothing is retained.

### internal/app and cmd/heatctl (area cli)

- `heatctl run -config <path> [-socket <path>]`, `heatctl validate -config <path>`, `heatctl status [-socket <path>]`, `heatctl version`. The default socket is `/run/heatctl/heatctl.sock`. The version comes from `var version = "dev"`, set with `-ldflags "-X main.version=..."`.
- `app.Run(ctx, cfg, socketPath, stdout io.Writer) error` is the run loop, one goroutine:
  - device events go to the controller;
  - after every valid reading, if Ready, call `Cycle`;
  - every `cycle_interval`, if Ready, call `Cycle`;
  - every second, call `Due`, and run the first `Cycle` as soon as Ready holds;
  - on `Connected`, send `Resend`;
  - on `RelayState`, refresh the snapshot that status serves, so that status shows the reported state as it is now.
  Each `Cycle` writes one `control_cycle` line: `{"event":"control_cycle","schema":1,"ts","unit","rooms","zones"}` from the Snapshot. Every command goes to `SetRelay` and is logged as `relay_command`.
- On SIGINT or SIGTERM: send `Stop()` commands, `Close(3s)`, `Flush`, remove the socket, exit 0, all within 5 s. Call `signal.Ignore(syscall.SIGPIPE)`, so that a closed stdout pipe cannot kill the process (F8.AC2).
- Status socket: a unix socket. The server writes the latest Snapshot as JSON and closes the connection. Remove a stale socket file at start. `status` prints the zones and rooms readably. If it cannot connect, it says that no controller is running and exits 1.
- `validate` and `run` print `config.Errors` one per line to stderr and exit 2. `run` does this before any connection to the broker.
- README.md: install (cross-compile `GOOS=linux GOARCH=arm64`), the configuration reference, every subcommand, and a systemd unit with `RuntimeDirectory=heatctl`, `ProtectSystem=strict` and `Restart=always` (R1, F9).

## End-to-end tests

`internal/e2e` (only `_test.go` files) builds `cmd/heatctl` once in `TestMain` and runs the real binary against:
- `broker_test.go`: a minimal in-process MQTT 3.1.1 broker (CONNECT, SUBSCRIBE on exact topics, PUBLISH QoS 0/1, retained messages, PING). It can be stopped and started again on the same port.
- `harness_test.go`: a fake Shelly relay that obeys `on`, `off`, `on,<s>` (it turns itself off when the seconds are up) and `status_update`, and publishes its status on every change. Also the process harness: it collects the JSON lines from stdout, runs `heatctl status`, and sends signals.
- `e2e_test.go`: one test per behaviour, with timings in seconds: F4.AC1/2/6, F5.AC2–AC6, F6.AC1–AC7, F7, F8, X2.

Every test runs in parallel and needs no network beyond 127.0.0.1. When you change behaviour, add the test there or in the package's unit tests.
