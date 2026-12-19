# heatctl

`heatctl` controls the heating of a residential home. It reads room
temperatures from MQTT sensors and switches Shelly relays that heat the zones
of the house. Setup comes from a YAML configuration file; the only network
peer is the MQTT broker on the local network.

It is a pure CLI: no HTTP API, no web UI, no network listener of its own. Its
only output is JSON lines on standard output, plus one local Unix socket for
the `status` operation. It keeps no state across restarts and writes nothing
to disk except that socket.

## Installation

`heatctl` is a single Go binary (Go 1.26 or later). Build it from source:

```sh
# On any machine; the result runs on the Raspberry Pi (linux/arm64):
GOOS=linux GOARCH=arm64 go build -o heatctl ./cmd/heatctl

# Or build directly on the Pi:
go build -o heatctl ./cmd/heatctl
```

Install it and a configuration directory:

```sh
sudo install -m 0755 heatctl /usr/local/bin/heatctl
sudo mkdir -p /etc/heatctl
sudoedit /etc/heatctl/heat.yaml   # write the configuration below
```

### Device and MQTT prerequisites

- An MQTT broker on the local network (MQTT 3.1.1, QoS 0 or 1).
- Relays are Shelly Gen2-or-later devices (for example Plus 1, Pro 4PM) with
  MQTT enabled and status notifications turned on.
- Shelly temperature sensors (for example H&T Gen3) report on the same
  device topics.
- Zigbee sensors are published by Zigbee2MQTT on the configured base topic
  (default `zigbee2mqtt`).
- Nothing `heatctl` publishes is retained, and safety never depends on a
  retained message or on a broker-held last will: every relay command carries
  a dead-man lease (see [Safety](#safety-dead-man-lease)).

## Configuration

The configuration is a YAML file whose path is given with `--config`. Unknown
keys are errors. Complete example:

```yaml
unit: C                             # required: C or F

mqtt:
  broker: tcp://192.168.1.10:1883   # required
  client_id: heatctl                # optional, default heatctl
  username: ""                      # optional
  password: ""                      # optional
  zigbee2mqtt_topic: zigbee2mqtt    # optional, default zigbee2mqtt

control:                            # every key optional, defaults shown
  cycle_interval: 60s
  hysteresis: 0.5                   # either side of the target; default 0.5 for C, 1.0 for F
  stale_after: 45m
  min_switch_interval: 5m
  relay_lease: 15m
  startup_grace: 2m
  confirm_timeout: 30s

zones:
  - id: ground
    relay:
      device: shellyplus1-a8032ab1c2d3
      switch: 0
    rooms:
      - id: living
        schedule:
          - { from: "06:30", target: 21.0, days: [mon, tue, wed, thu, fri] }
          - { from: "08:00", target: 21.0, days: [sat, sun] }
          - { from: "22:30", target: 18.0 }   # no days: every day
        sensors:
          - { device: shellyhtg3-84fce63a1b2c, component: 0 }
          - { zigbee: living-display }
      - id: hallway                 # no sensors: never votes
  - id: upstairs
    relay:
      device: shellypro4pm-f008d1d8b8b8
      switch: 2
    rooms:
      - id: bedroom
        target: 19.0
        sensors:
          - { zigbee: bedroom-display }
```

### Keys, defaults and ranges

| Key | Required | Default | Rules |
|---|---|---|---|
| `unit` | yes | — | `C` or `F`. Every temperature in the file is in this unit; `heatctl` converts each incoming reading (°C) as it arrives. |
| `mqtt.broker` | yes | — | Broker URL, for example `tcp://192.168.1.10:1883`. |
| `mqtt.client_id` | no | `heatctl` | MQTT client id. |
| `mqtt.username`, `mqtt.password` | no | empty | Sent only if set; never logged. |
| `mqtt.zigbee2mqtt_topic` | no | `zigbee2mqtt` | Zigbee2MQTT's base topic. |
| `control.cycle_interval` | no | `60s` | A control cycle runs at least this often and on every valid reading. Positive. |
| `control.hysteresis` | no | `0.5` for C, `1.0` for F | Either side of the target. At least 0. |
| `control.stale_after` | no | `45m` | A sensor older than this stops counting. Positive. |
| `control.min_switch_interval` | no | `5m` | A relay is never switched twice within this. Positive. |
| `control.relay_lease` | no | `15m` | Dead-man lease carried by every `on` command. Must be longer than `cycle_interval`. |
| `control.startup_grace` | no | `2m` | No relay command and no control cycle until this has passed or every room with sensors has a temperature. Positive. |
| `control.confirm_timeout` | no | `30s` | A commanded state the relay does not report is re-sent at most once per this. Positive. |

Structural rules (each broken rule makes `validate` fail and name the
offending key):

- Each zone has exactly one relay (`relay.device`, `relay.switch`, 0 or
  more) and one or more rooms. Zone ids are unique; room ids are unique
  across the whole house. Two zones never share a relay channel.
- A room belongs to the zone it is listed under. A sensor is a Shelly channel
  (`{ device, component }`) or a Zigbee sensor (`{ zigbee: <name> }`), never
  both, and is listed under at most one room. `sensors` may be omitted.
- A room with sensors has either `target` or `schedule`, not both; a room
  without sensors may have neither.
- Targets are 7.0–25.0 inclusive with unit `C`, 45.0–77.0 with unit `F`.
- A schedule has at least one entry, each with a `from` (`HH:MM` local time)
  and a `target`. `days` (optional) is a non-empty list of `mon`…`sun` with
  no repeats; without it the entry applies every day. No two entries may
  apply at the same time on the same day.
- Durations use Go syntax (`60s`, `45m`, `1h30m`).

## Operations

```
heatctl run --config FILE [--runtime-dir DIR]
heatctl validate --config FILE
heatctl status [--runtime-dir DIR]
heatctl version
```

`--runtime-dir` names the directory of the status socket (default: the OS
temp directory). The directory must exist; `heatctl` creates nothing else in
it. The socket is `DIR/heatctl-<uid>.sock`, mode 0600: the `status` operation
must run as the same user as `run`.

### `heatctl validate --config FILE`

Checks the configuration without connecting to anything.

- Valid: silent, exit 0.
- Invalid: one line per error on **stderr**, each in the form
  `<file>: <full-key-path>: <explanation>` (YAML syntax errors:
  `<file>: line N: <explanation>`; unreadable file: `<file>: <I/O error>`),
  exit 1. Nothing is written to stdout.

Example:

```console
$ heatctl validate --config /etc/heatctl/heat.yaml
/etc/heatctl/heat.yaml: zones[0].rooms[1].target: 30 must be between 7 and 25 inclusive (unit C)
/etc/heatctl/heat.yaml: control.colour: unknown key; "control" accepts only: "cycle_interval", "hysteresis", "stale_after", "min_switch_interval", "relay_lease", "startup_grace", "confirm_timeout"
$ echo $?
1
```

### `heatctl run --config FILE [--runtime-dir DIR]`

Runs the controller in the foreground. An invalid configuration prints the
errors (same format as `validate`) and exits 1 **without connecting to the
broker**. A status-socket setup failure exits 1 with a `heatctl run: …` line
on stderr, also before the broker is touched.

On start `heatctl` knows nothing from earlier runs: it requests the status of
every relay and sends no relay command until `startup_grace` has passed or
every room with sensors has a temperature, whichever comes first. Its first
control cycle then decides every relay from scratch.

On SIGINT or SIGTERM every controlled relay is turned off and `heatctl`
exits with status 0 within 5 seconds. SIGKILL cannot be handled: the relays'
dead-man lease turns them off within `relay_lease` instead, and the next run
recovers the stale socket automatically.

All runtime output is JSON lines on **stdout** (see
[Output](#output)); stderr stays empty during normal operation.

### `heatctl status [--runtime-dir DIR]`

Asks the running controller for one snapshot. On success: one JSON object on
**stdout**, exit 0. With no controller reachable, or an invalid or timed-out
response: stdout stays empty, stderr gets one line starting with
`heatctl status: no controller is running or responding`, naming the socket
path and the cause, exit 1.

Example (unit `C`, one zone with a sensorless room and one stale sensor):

```console
$ heatctl status
{"unit":"C","zones":[{"id":"ground","desired":"on","reported":"unknown","degraded":false},{"id":"upstairs","desired":"on","reported":"unknown","degraded":false}],"rooms":[{"id":"living","temperature":20.4,"target":21,"demand":true},{"id":"hallway","temperature":null,"target":null,"demand":false},{"id":"bedroom","temperature":18.5,"target":19,"demand":true}]}
```

Fields: every zone and every room, in configuration order. A zone's `desired`
is the state `heatctl` wants (`on`, `off`, or `unknown` before the first
control cycle), `reported` the last state the device reported (`on`, `off` or
`unknown`), and `degraded` true when the zone has no fresh temperature or its
relay is reported offline. A room's `temperature` is `null` when no sensor is
fresh, `target` is `null` when the room has neither target nor schedule, and
`demand` is whether the room currently asks for heat.

### `heatctl version`

Prints `heatctl <version>` on stdout, exit 0.

## Output

Every runtime event is one JSON object per line on stdout, with an `event`
field and an RFC 3339 UTC `ts` field. Logging never affects control: if
stdout cannot be written, events are dropped and decisions continue.

### Control cycle (L1)

Exactly one line per control cycle — after startup, on every valid reading
and every `cycle_interval`. Relay timer ticks and reconnects never produce
one.

```json
{"event":"control_cycle","rooms":[{"demand":true,"id":"living","readings":[20.4],"target":21,"temperature":20.4},{"demand":false,"id":"hallway","readings":[],"target":null,"temperature":null},{"demand":true,"id":"bedroom","readings":[18.5],"target":19,"temperature":18.5}],"schema":1,"ts":"2026-11-01T06:30:00Z","unit":"C","zones":[{"degraded":false,"desired":"on","id":"ground","reported":"unknown"},{"degraded":false,"desired":"on","id":"upstairs","reported":"unknown"}]}
```

- `unit` is the configured unit; every temperature in the event is in it.
- Rooms: `readings` the fresh sensor values behind the room temperature,
  `temperature` the mean (or `null`), `target` (or `null`), `demand`.
- Zones: `desired` `on`/`off`, `reported` `on`/`off`/`unknown`, `degraded`.
- `schema` is 1.

### Other events (L4)

| Event | Fields | Meaning |
|---|---|---|
| `relay_command` | `zone`, `device`, `switch`, `payload`, `error` on failure | A command was **sent** (an attempt, not a device confirmation). `payload` is `on,<seconds>`, `off` or `status_update`. |
| `relay_mismatch` | `zone`, `device`, `switch`, `desired`, `reported`, `confirm_timeout` | The relay reported a different state for longer than `confirm_timeout`; the command is re-sent. |
| `mqtt_connected` | `broker`, `reconnect` | The broker connection (re-)established and topics resubscribed. |
| `mqtt_disconnected` | `error` | The broker connection was lost; `heatctl` keeps running and reconnects with backoff. |
| `mqtt_connect_failed` | `broker`, `error` | A dial or handshake attempt failed; a retry follows. |
| `publish_unconfirmed` | `topic`, `payload`, `error` | A command was accepted for transmission but never acknowledged: sent or possibly sent, not proof the relay received it. |
| `payload_ignored` | `topic`, `reason`, `error` | A received message was ignored (see below). |

`payload_ignored` reasons:

| Reason | Meaning |
|---|---|
| `malformed_payload` | The payload is not valid JSON for its topic. |
| `invalid_reading` | A required field is missing, null or of the wrong type (for a Shelly sensor, `errors` present means a device fault). |
| `unknown_topic` | The topic matches no configured sensor or relay. |
| `out_of_range` | A reading is outside −40 to 85 °C (checked before any unit conversion). |
| `retained_reading` | A sensor reading arrived retained: its age is unknown, so it is not a reading (`heatctl` keeps no state across restarts). |

Example:

```json
{"error":"zigbee sensor \"living\": reading 90 °C is outside the allowed range -40 to 85 °C","event":"payload_ignored","reason":"out_of_range","topic":"zigbee2mqtt/living","ts":"2026-11-01T06:30:00Z"}
{"device":"shelly1","event":"relay_command","payload":"on,900","switch":0,"ts":"2026-11-01T06:30:01Z","zone":"ground"}
```

A `relay_command` line records an attempt, not device confirmation: the
device's own status report is what `reported` in the control-cycle event and
in `status` shows.

## Running as a systemd service

`/etc/systemd/system/heatctl.service`:

```ini
[Unit]
Description=heatctl heating controller
Wants=network-online.target
After=network-online.target

[Service]
ExecStart=/usr/local/bin/heatctl run --config /etc/heatctl/heat.yaml --runtime-dir=/run/heatctl
RuntimeDirectory=heatctl
Restart=on-failure
RestartSec=5
NoNewPrivileges=true
ProtectSystem=strict
ReadWritePaths=/run/heatctl

[Install]
WantedBy=multi-user.target
```

`RuntimeDirectory=heatctl` gives the service a writable `/run/heatctl` that
systemd creates before start and removes after stop; `heatctl` puts its
status socket there and writes nothing else (the rest of the filesystem can
stay read-only). Enable and inspect:

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now heatctl
systemctl status heatctl
journalctl -u heatctl          # the JSON event lines are the service's stdout
```

Read the status with the **same** runtime directory, as the same user that
runs the service:

```sh
heatctl status --runtime-dir=/run/heatctl
```

## Safety: dead-man lease

Every `on` command carries a lease (`on,<seconds>`): the relay turns itself
off after that many seconds unless `heatctl` refreshes it. While `heatctl`
runs and reaches the broker it refreshes the lease of every on relay, so a
relay that should be on stays on. If `heatctl` stops, crashes (even SIGKILL)
or loses the broker, every relay it turned on goes off within `relay_lease`
without any action from `heatctl`. The lease is the only protection during
those failures; it is why `relay_lease` must be longer than
`cycle_interval`.

`heatctl` keeps no state across restarts. After any restart it re-derives
every decision from the configuration, the current time and fresh device
reports; it never reads back anything it published before.

## Troubleshooting

- **`validate` names a key I do not understand.** Every error line starts
  with the file path and the full key path (for example
  `zones[0].rooms[1].target`). The text after it states the violated rule or
  the expected value. Unknown keys list the keys the parent accepts.
- **A room shows `temperature: null` and its zone `degraded: true`.** No
  sensor of that room reported within `stale_after`, or the sensors are
  broken. Battery sensors report rarely; check the gap against
  `stale_after`. A degraded zone's relay is off.
- **A zone stays `degraded` although the temperature looks fine.** The relay
  is reported offline (`<device>/online: false` is the broker's last will and
  may be stale after a broker restart; the status requests on every reconnect
  obtain fresh reports).
- **`relay_mismatch` events.** The relay did not report the commanded state
  within `confirm_timeout`; `heatctl` re-sends the command at most once per
  `confirm_timeout` and logs each mismatch. Check the device's power and
  wiring; a command log is not a confirmation — only the device's status
  report clears a mismatch.
- **Broker loss.** `mqtt_disconnected` then `mqtt_connected` lines bracket
  the outage; `heatctl` keeps running, reconnects with backoff (capped well
  below 60 s), resubscribes and re-sends each relay's last commanded state.
  Changes decided while the broker was away are sent after reconnecting.
  Until then the relays' leases are the backstop (a broker loss turns on
  relays off within `relay_lease`).
- **`payload_ignored` with `retained_reading`.** Expected when the broker
  holds a retained reading for a sensor: its age is unknown, so `heatctl`
  ignores it and the room's temperature comes only from messages published
  after the start. Un-retained the sensor topic on the broker if you do not
  want these at start.
- **`payload_ignored` with other reasons.** The line carries the topic and
  the parser's explanation. Malformed or out-of-range messages never stop
  `heatctl`.
- **`heatctl status: no controller is running or responding`.** Either no
  controller runs, or the socket is unreachable: check `systemctl status
  heatctl`, that you pass the same `--runtime-dir` as `run`, and that you run
  as the same user (the socket is named after the uid and is mode 0600). A
  stale socket left by a crash is removed automatically on the next `run`.
- **After SIGKILL or a broker outage the heating stops by itself.** That is
  the dead-man lease doing its job: `heatctl` turned the relays on with a
  lease, and nobody was left to refresh it. Restart `heatctl`; it re-derives
  every decision in its first control cycle.
- **stdout is closed or blocked.** Decisions and relay commands continue
  unchanged; log events are dropped rather than blocking control.

## Specification

The behaviour documented here follows `SPEC.md` (rules B1–B9, R1–R5, X1–X2,
L1–L4, C1–C7) and `PLAN.md`.