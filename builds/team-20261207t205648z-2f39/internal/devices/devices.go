// Package devices is heatctl's MQTT device adapter (SPEC sections 5–7). It
// connects to the broker, subscribes to the topics of the configured Shelly
// and Zigbee2MQTT devices, turns their traffic into Events for the app, and
// sends relay commands.
package devices

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"heatctl/internal/config"
	"heatctl/internal/eventlog"
)

// Kind says what an Event carries.
type Kind int

// The kinds of device events.
const (
	Reading      Kind = iota // a valid sensor reading, in the configured unit
	RelayState               // a relay reported its output
	RelayOnline              // a relay device reported availability
	Connected                // the broker connection is up and set up
	Disconnected             // the broker connection was lost
)

// Event is one thing the app needs to know about the devices.
type Event struct {
	Kind   Kind
	Sensor string  // Reading: config.Sensor.ID()
	Zone   string  // RelayState, RelayOnline
	Value  float64 // Reading: in the configured unit
	On     bool    // RelayState: output; RelayOnline: online
	At     time.Time
}

// Connection timings. Reconnects back off from initialBackoff, doubling,
// capped at maxBackoff (R2).
const (
	connectTimeout = 10 * time.Second // one Connect attempt
	setupTimeout   = 5 * time.Second  // subscribe + status requests per connect
	initialBackoff = 1 * time.Second  // first delay, before the first connect retry
	maxBackoff     = 60 * time.Second // the cap of R2
	subscribeQoS   = 1                // MQTT 3.1.1, QoS 0 or 1 (I1)
	publishQoS     = 1
	eventBuffer    = 64 // events queued for the app before delivery blocks
)

// errConnectTimeout is the error of a connect attempt that made no progress
// within connectTimeout.
var errConnectTimeout = errors.New("connect timed out")

// sensorRef is what a sensor topic carries.
type sensorRef struct {
	id     string // config.Sensor.ID()
	zigbee bool   // true: a Zigbee2MQTT sensor, false: a Shelly channel
}

// Client is the MQTT device adapter.
type Client struct {
	cfg *config.Config
	log *eventlog.Logger

	events chan Event

	sensorTopics      map[string]sensorRef // sensor reading topic -> sensor
	relayStatus       map[string]string    // relay status topic -> zone id
	relayOnlineTopics map[string][]string  // device online topic -> zone ids
	relayCommand      map[string]string    // zone id -> relay command topic
	subscriptions     []string             // every topic heatctl subscribes to

	leaseSeconds int // relay lease in seconds, for the "on,<seconds>" command (B9)

	client    atomic.Pointer[mqtt.Client] // the current connection, nil before the first
	wg        sync.WaitGroup              // publishes that are not acknowledged yet
	done      chan struct{}               // closed by Close
	closeOnce sync.Once
}

// New returns a Client for the configuration. It does not connect; Start does.
func New(cfg *config.Config, log *eventlog.Logger) *Client {
	c := &Client{
		cfg:               cfg,
		log:               log,
		events:            make(chan Event, eventBuffer),
		sensorTopics:      map[string]sensorRef{},
		relayStatus:       map[string]string{},
		relayOnlineTopics: map[string][]string{},
		relayCommand:      map[string]string{},
		done:              make(chan struct{}),
	}
	for _, zone := range cfg.Zones {
		c.relayStatus[relayStatusTopic(zone.Relay.Device, zone.Relay.Switch)] = zone.ID
		c.relayCommand[zone.ID] = relayCommandTopic(zone.Relay.Device, zone.Relay.Switch)
		topic := relayOnlineTopic(zone.Relay.Device)
		c.relayOnlineTopics[topic] = append(c.relayOnlineTopics[topic], zone.ID)
		c.subscriptions = append(c.subscriptions,
			relayStatusTopic(zone.Relay.Device, zone.Relay.Switch), topic)
	}
	for _, zone := range cfg.Zones {
		for _, room := range zone.Rooms {
			for _, s := range room.Sensors {
				topic, zigbee := shellyTempTopic(s.Device, s.Component), false
				if s.Zigbee != "" {
					topic, zigbee = zigbeeTopic(cfg.MQTT.Zigbee2MQTTTopic, s.Zigbee), true
				}
				c.sensorTopics[topic] = sensorRef{id: s.ID(), zigbee: zigbee}
				c.subscriptions = append(c.subscriptions, topic)
			}
		}
	}
	// Two zones may share a device and its online topic: subscribe once.
	seen := map[string]bool{}
	subs := c.subscriptions[:0]
	for _, topic := range c.subscriptions {
		if !seen[topic] {
			seen[topic] = true
			subs = append(subs, topic)
		}
	}
	c.subscriptions = subs
	// Whole seconds, rounded down so the relay is off within relay_lease,
	// and at least one: "on,0" would not be a lease.
	c.leaseSeconds = max(1, int(cfg.Control.RelayLease/time.Second))
	return c
}

// Start connects to the broker in the background and keeps retrying with
// backoff (R2) until ctx is done or Close is called. It returns at once.
func (c *Client) Start(ctx context.Context) {
	go c.connectLoop(ctx)
}

// Events returns the channel of device events, read by the app loop.
func (c *Client) Events() <-chan Event { return c.events }

// SetRelay commands one relay on or off, QoS 1, not retained. "On" carries
// the relay lease as a dead-man (B9): the relay turns itself off after that
// many seconds unless heatctl renews the command.
func (c *Client) SetRelay(zone string, on bool) {
	topic, ok := c.relayCommand[zone]
	if !ok {
		return
	}
	client := c.client.Load()
	if client == nil {
		c.log.Event("error", map[string]any{
			"op": "publish", "topic": topic, "error": "not connected",
		})
		return
	}
	token := (*client).Publish(topic, publishQoS, false, relayPayload(on, c.leaseSeconds))
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		token.Wait()
		if err := token.Error(); err != nil {
			c.log.Event("error", map[string]any{
				"op": "publish", "topic": topic, "error": err.Error(),
			})
		}
	}()
}

// Close waits at most timeout for publishes that are not acknowledged yet,
// then disconnects and stops reconnecting. It is safe to call more than once.
func (c *Client) Close(timeout time.Duration) {
	c.closeOnce.Do(func() { close(c.done) })
	deadline := time.Now().Add(timeout)
	pending := make(chan struct{})
	go func() {
		c.wg.Wait()
		close(pending)
	}()
	select {
	case <-pending:
	case <-time.After(time.Until(deadline)):
	}
	if client := c.client.Load(); client != nil {
		quiesce := time.Until(deadline)
		if quiesce < 0 {
			quiesce = 0
		}
		(*client).Disconnect(uint(quiesce.Milliseconds()))
	}
}

// connectLoop connects, waits until the connection is lost, and reconnects
// with backoff. Every connect subscribes and requests the relay statuses in
// onConnect (R2, R4).
func (c *Client) connectLoop(ctx context.Context) {
	backoff := initialBackoff
	for {
		if ctx.Err() != nil || c.closed() {
			return
		}
		lost := make(chan struct{}, 1)
		client := c.newMQTTClient(lost)
		c.client.Store(&client)
		token := client.Connect()
		if !token.WaitTimeout(connectTimeout) || token.Error() != nil {
			err := token.Error()
			if err == nil {
				err = errConnectTimeout
			}
			client.Disconnect(0) // a timed-out attempt may still complete
			c.log.Event("error", map[string]any{
				"op": "mqtt_connect", "broker": c.cfg.MQTT.Broker, "error": err.Error(),
			})
			if !c.wait(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}
		c.log.Event("mqtt_connected", map[string]any{"broker": c.cfg.MQTT.Broker})
		backoff = initialBackoff
		select {
		case <-lost:
			c.log.Event("mqtt_disconnected", map[string]any{"broker": c.cfg.MQTT.Broker})
			c.emit(Event{Kind: Disconnected, At: time.Now()})
		case <-ctx.Done():
			client.Disconnect(0)
			return
		case <-c.done:
			return // Close disconnects the client
		}
	}
}

// newMQTTClient builds the paho client for one connect attempt. The
// connection-lost handler signals the connect loop through lost. There is no
// last will (I1), and paho's own reconnect stays off: the loop above owns
// the backoff.
func (c *Client) newMQTTClient(lost chan struct{}) mqtt.Client {
	opts := mqtt.NewClientOptions().
		AddBroker(c.cfg.MQTT.Broker).
		SetClientID(c.cfg.MQTT.ClientID).
		SetCleanSession(true).
		SetAutoReconnect(false).
		SetOnConnectHandler(c.onConnect).
		SetConnectionLostHandler(func(mqtt.Client, error) {
			select {
			case lost <- struct{}{}:
			default:
			}
		})
	if c.cfg.MQTT.Username != "" {
		opts.SetUsername(c.cfg.MQTT.Username)
		opts.SetPassword(c.cfg.MQTT.Password)
	}
	return mqtt.NewClient(opts)
}

// onConnect runs on every connect, including the first and every reconnect:
// it subscribes to exactly the configured topics, then requests the status
// of every relay (R4), and only then emits Connected.
func (c *Client) onConnect(client mqtt.Client) {
	deadline := time.Now().Add(setupTimeout)
	for _, topic := range c.subscriptions {
		token := client.Subscribe(topic, subscribeQoS, c.onMessage)
		waitToken(token, deadline)
	}
	for _, topic := range c.relayCommand {
		token := client.Publish(topic, publishQoS, false, statusUpdate)
		waitToken(token, deadline)
	}
	c.emit(Event{Kind: Connected, At: time.Now()})
}

// onMessage routes one MQTT message. A topic heatctl did not subscribe to is
// ignored (SPEC section 5).
func (c *Client) onMessage(_ mqtt.Client, m mqtt.Message) {
	topic, payload := m.Topic(), m.Payload()
	if ref, ok := c.sensorTopics[topic]; ok {
		// A retained sensor reading is state from before the start: its age
		// is unknown (B1, C7, F6.AC7). Retained relay status and availability
		// messages are accepted.
		if m.Retained() {
			return
		}
		c.reading(ref, topic, payload)
		return
	}
	if zone, ok := c.relayStatus[topic]; ok {
		c.relayState(zone, topic, payload)
		return
	}
	if zones, ok := c.relayOnlineTopics[topic]; ok {
		c.availability(zones, topic, payload)
	}
}

// reading validates one sensor payload and emits it in the configured unit.
// Invalid readings are logged and dropped (B1, R3).
func (c *Client) reading(ref sensorRef, topic string, payload []byte) {
	celsius, ok := parseTemperature(ref.zigbee, payload)
	if !ok {
		c.logIgnored(topic, payload, "not a valid reading")
		return
	}
	// The range check happens before any conversion (R3).
	if celsius < minCelsiusC || celsius > maxCelsiusC {
		c.logIgnored(topic, payload, "reading out of range")
		return
	}
	value := celsius
	if c.cfg.Unit == config.Fahrenheit {
		value = celsius*9.0/5.0 + 32.0
	}
	c.emit(Event{Kind: Reading, Sensor: ref.id, Value: value, At: time.Now()})
}

// relayState emits one relay status message.
func (c *Client) relayState(zone, topic string, payload []byte) {
	on, ok := parseRelayOutput(payload)
	if !ok {
		c.logIgnored(topic, payload, "not a valid relay status")
		return
	}
	c.emit(Event{Kind: RelayState, Zone: zone, On: on, At: time.Now()})
}

// availability emits one online/offline message for every zone of the device.
func (c *Client) availability(zones []string, topic string, payload []byte) {
	on, ok := parseOnline(payload)
	if !ok {
		c.logIgnored(topic, payload, "not a valid availability")
		return
	}
	now := time.Now()
	for _, zone := range zones {
		c.emit(Event{Kind: RelayOnline, Zone: zone, On: on, At: now})
	}
}

func (c *Client) logIgnored(topic string, payload []byte, reason string) {
	c.log.Event("payload_ignored", map[string]any{
		"topic": topic, "reason": reason, "payload": string(payload),
	})
}

// emit delivers one event to the app. It gives up if Close was called.
func (c *Client) emit(e Event) {
	select {
	case c.events <- e:
	case <-c.done:
	}
}

// wait sleeps for d, or returns false when ctx is done or Close was called.
func (c *Client) wait(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	case <-c.done:
		return false
	}
}

func (c *Client) closed() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

// waitToken waits for an MQTT token at most until deadline, and reports
// whether the operation finished without error.
func waitToken(token mqtt.Token, deadline time.Time) bool {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return false
	}
	if !token.WaitTimeout(remaining) {
		return false
	}
	return token.Error() == nil
}
