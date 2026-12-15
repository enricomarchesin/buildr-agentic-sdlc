// Package app wires heatctl together: the run loop that connects the control
// logic to the MQTT devices, and the unix socket that serves the status
// operation (SPEC section 8).
package app

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"heatctl/internal/config"
	"heatctl/internal/control"
	"heatctl/internal/devices"
	"heatctl/internal/eventlog"
)

// Shutdown timings of R5: every relay off, the MQTT connection closed, the
// log flushed and the socket removed, all within 5 seconds.
const (
	closeTimeout = 3 * time.Second // wait for pending publishes on Close
	flushTimeout = 1 * time.Second // wait for queued log lines on exit
)

// Run runs the controller until ctx is done or SIGINT/SIGTERM arrives. It is
// the whole run loop of one heatctl instance, in a single goroutine: device
// events go to the controller, control cycles run on every valid reading and
// on every cycle_interval once the start is over (B6, R4), and the timed work
// of the dead-man and the confirmation runs every second (B8, B9).
//
// On stop it turns off every relay it controls regardless of
// min_switch_interval (R5), closes the MQTT connection, flushes the log and
// removes the status socket, then returns nil. stdout receives the event log
// (L1, L4).
func Run(ctx context.Context, cfg *config.Config, socketPath string, stdout io.Writer) error {
	// A closed stdout pipe must not kill the process: logging never affects
	// control (L3, F8.AC2).
	signal.Ignore(syscall.SIGPIPE)

	log := eventlog.New(stdout)
	ctrl := control.New(cfg, log, time.Now())

	var latest latestSnapshot
	server, err := serveStatus(socketPath, latest.get)
	if err != nil {
		return err
	}

	client := devices.New(cfg, log)
	client.Start(ctx)
	log.Event("startup", map[string]any{
		"broker": cfg.MQTT.Broker, "zones": len(cfg.Zones), "socket": socketPath,
	})

	stopSignals := make(chan os.Signal, 1)
	signal.Notify(stopSignals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(stopSignals)

	cycles := time.NewTicker(cfg.Control.CycleInterval)
	defer cycles.Stop()
	seconds := time.NewTicker(time.Second)
	defer seconds.Stop()

	// cycle runs one control cycle (B6), stores the snapshot for status,
	// writes the one control_cycle event of L1 and sends the commands.
	cycle := func(now time.Time) {
		snap, cmds := ctrl.Cycle(now)
		latest.set(snap)
		log.Event("control_cycle", map[string]any{
			"schema": 1,
			"unit":   snap.Unit,
			"rooms":  snap.Rooms,
			"zones":  snap.Zones,
		})
		send(client, log, cmds)
	}

	for {
		select {
		case ev := <-client.Events():
			now := time.Now()
			switch ev.Kind {
			case devices.Reading:
				ctrl.Reading(ev.Sensor, ev.Value, ev.At)
				// A cycle runs on every valid reading once the start is
				// over (B6).
				if ctrl.Ready(now) {
					cycle(now)
				}
			case devices.RelayState:
				ctrl.RelayState(ev.Zone, ev.On, ev.At)
				// status shows the reported state as it is now (X1).
				latest.set(ctrl.Snapshot())
			case devices.RelayOnline:
				ctrl.RelayOnline(ev.Zone, ev.On, ev.At)
			case devices.Connected:
				// After a (re)connect, re-send every relay's desired state
				// (R2). Before the first cycle this is empty (R4).
				send(client, log, ctrl.Resend(ev.At))
			case devices.Disconnected:
				// The devices client reconnects by itself (R2).
			}
		case <-cycles.C:
			now := time.Now()
			if ctrl.Ready(now) {
				cycle(now)
			}
		case <-seconds.C:
			now := time.Now()
			if !latest.get().Started && ctrl.Ready(now) {
				// The first control cycle runs as soon as the start is over
				// (R4), and the interval counts from it (B6).
				cycles.Reset(cfg.Control.CycleInterval)
				cycle(now)
			}
			send(client, log, ctrl.Due(now))
		case <-stopSignals:
			return stop(ctrl, client, server, log, socketPath)
		case <-ctx.Done():
			return stop(ctrl, client, server, log, socketPath)
		}
	}
}

// stop shuts heatctl down (R5): every relay it controls off, regardless of
// min_switch_interval, then the MQTT connection closed, the log flushed and
// the status socket removed.
func stop(ctrl *control.Controller, client *devices.Client, server *statusServer, log *eventlog.Logger, socketPath string) error {
	server.Close()
	send(client, log, ctrl.Stop())
	client.Close(closeTimeout)
	log.Event("shutdown", map[string]any{})
	log.Flush(flushTimeout)
	return removeSocket(socketPath)
}

// send publishes every command to the broker and logs it (L4).
func send(client *devices.Client, log *eventlog.Logger, cmds []control.Command) {
	for _, cmd := range cmds {
		client.SetRelay(cmd.Zone, cmd.On)
		log.Event("relay_command", map[string]any{"zone": cmd.Zone, "on": cmd.On})
	}
}

// removeSocket deletes the status socket file. A missing file is not an
// error.
func removeSocket(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
