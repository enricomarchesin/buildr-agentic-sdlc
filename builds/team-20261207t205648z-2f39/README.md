# heatctl

`heatctl` controls the heating of a residential home. It reads room
temperatures from Shelly and Zigbee2MQTT sensors over MQTT and switches Shelly
relays that heat the zones of the house. It is a single Go binary for a
Raspberry Pi: no database, no state on disk, no web interface — its only
outputs are its event log on standard output and a local status socket.

All sensors and relays are reached through an MQTT broker on the local
network. `heatctl` only ever sends the relay commands `on`, `on,<seconds>`
and `off`, and a `status_update` request; it never changes a device's
configuration.

## Install

Build it anywhere with Go 1.26 or later. For a Raspberry Pi
(`linux/arm64`):

```sh
GOOS=linux GOARCH=arm64 go build -ldflags "-X main.version=1.0.0" -o heatctl ./cmd/heatctl
```

Copy the binary and write a configuration:

```sh
sudo install -m 755 heatctl /usr/local/bin/heatctl
sudo mkdir -p /etc/heatctl
$EDITOR /etc/heatctl/config.yaml      # see "Configuration" below
sudo mkdir -p /run/heatctl
heatctl validate -config /etc/heatctl/config.yaml
```

The devices need MQTT enabled (Shelly: *Settings → MQTT*), and the Zigbee
sensors published by Zigbee2MQTT on the same broker.

## Configuration

The configuration is one YAML file, given with `-config`. The shape below is
complete; every key except `unit`, `mqtt.broker` and `zones` is optional.

```yaml
unit: C                             # required: C or F. Every temperature in the file is in it.

mqtt:
  broker: tcp://192.168.1.10:1883   # required
  client_id: heatctl                # optional, default heatctl
  username: ""                      # optional
  password: ""                      # optional
  zigbee2mqtt_topic: zigbee2mqtt    # optional, default zigbee2mqtt: Zigbee2MQTT's base topic

control:                            # every key optional, defaults shown
  cycle_interval: 60s               # how often a control cycle runs
  hysteresis: 0.5                   # either side of the target; default 0.5 for C, 1.0 for F
  stale_after: 45m                  # a reading older than this does not count
  min_switch_interval: 5m           # a relay is never switched twice within it
  relay_lease: 15m                  # dead-man: relays turn off on their own after this
  startup_grace: 2m                 # no relay commands before the first cycle
  confirm_timeout: 30s              # re-send a command a relay did not confirm

zones:                              # at least one
  - id: ground                      # required, unique in the house
    relay:                          # required: one Shelly switch channel
      device: shellyplus1-a8032ab1c2d3   # the device's MQTT topic prefix
      switch: 0                     # required channel id, 0 or more
    rooms:                          # required, at least one
      - id: living                  # required, unique in the house
        schedule:                   # a room with sensors has target or schedule, not both
          - { from: "06:30", target: 21.0, days: [mon, tue, wed, thu, fri] }
          - { from: "08:00", target: 21.0, days: [sat, sun] }
          - { from: "22:30", target: 18.0 }   # no days: every day
        sensors:                    # optional; may be empty
          - { device: shellyhtg3-84fce63a1b2c, component: 0 }   # a Shelly channel
          - { zigbee: living-display }                          # a Zigbee2MQTT sensor
      - id: hallway                 # no sensors and no target: never votes
  - id: upstairs
    relay:
      device: shellypro4pm-f008d1d8b8b8
      switch: 2
    rooms:
      - id: bedroom
        target: 19.0                # a fixed target, kept all day
        sensors:
          - { zigbee: bedroom-display }
```

Validation rules, all checked by `heatctl validate`:

- Durations use Go syntax (`90s`, `5m`, `1h30m`). Every duration is positive.
- Targets are between 7.0 and 25.0 with unit `C`, or 45.0 and 77.0 with unit
  `F`. A room has `target` or `schedule`, not both; a room with sensors needs
  one of them. A schedule has at least one `from`/`target` entry, `from` is
  `HH:MM`, and no two entries may apply at the same time on the same day.
- `days` is a non-empty list of `mon`…`sun`, without repeats; omitted, the
  entry applies every day.
- Two zones never share a relay channel; a sensor is listed under at most one
  room. Unknown keys are errors.
- `relay_lease` must be longer than `cycle_interval`.

## Commands

```
heatctl run      -config <path> [-socket <path>]   run the controller in the foreground
heatctl validate -config <path>                    check a configuration file
heatctl status   [-socket <path>]                  show the state of the running controller
heatctl version                                     print the version
```

Exit codes: `0` success; `1` a runtime failure, or `status` with no
controller running; `2` wrong usage or an invalid configuration.

### run

Starts the controller. It requests the status of every relay, waits for the
startup grace (or for every room to report a temperature), then decides every
relay from the configuration, the clock and the readings, and keeps deciding
on every reading and every `cycle_interval`. Every control cycle writes one
`control_cycle` JSON line to standard output:

```json
{"event":"control_cycle","schema":1,"ts":"2026-11-01T06:30:00Z","unit":"C",
 "rooms":[{"id":"living","readings":[20.4,20.1],"temperature":20.25,"target":21.0,"demand":true}],
 "zones":[{"id":"ground","desired":"on","reported":"on","degraded":false}]}
```

Other events (relay commands, mismatches, disconnects, …) are JSON lines with
an `event` field too. If standard output cannot be written, control is
unaffected. On SIGINT or SIGTERM `heatctl` turns every relay it controls off
and exits 0 within 5 seconds.

An invalid configuration prints every error, one `key: message` per line, and
exits 2 without connecting to the broker.

### validate

Checks a configuration file. Prints every error found and exits non-zero if
there is any, exits 0 otherwise. Run it after every edit.

### status

Shows what the running controller decided. The socket path defaults to
`/run/heatctl/heatctl.sock`:

```
$ heatctl status
zone ground: desired=on reported=on degraded=false
zone upstairs: desired=off reported=off degraded=false
room living: temperature=20.25 C target=21 C demand=true
room hallway: temperature=none target=none demand=false
```

With no controller running it says so and exits 1.

## Run as a systemd service

`/etc/systemd/system/heatctl.service`:

```ini
[Unit]
Description=heatctl heating controller
Wants=network-online.target
After=network-online.target

[Service]
ExecStart=/usr/local/bin/heatctl run -config /etc/heatctl/config.yaml
RuntimeDirectory=heatctl
Restart=always
RestartSec=5s
ProtectSystem=strict
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
```

`RuntimeDirectory=heatctl` gives the service a fresh `/run/heatctl` for its
status socket, so `ProtectSystem=strict` holds: apart from that socket
heatctl writes nothing to disk, and it keeps no state across restarts —
every start decides every relay from scratch.

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now heatctl
systemctl status heatctl
journalctl -u heatctl -f        # the JSON event log
heatctl status
```

If `heatctl` or the broker dies, the relays turn themselves off within
`relay_lease` and come back on when `heatctl` decides so again.