// Package mqtt implements heatctl's broker transport: the connect/reconnect
// loop, the subscriptions and the command publications of SPEC.md I1, I2,
// R2 and R3.
//
// Run owns the connection. Paho's own reconnection is disabled so there is
// exactly one reconnect loop: on every failure Run waits with exponential
// backoff (1 s doubling, capped at 5 s — below R2's 60 s cap, leaving margin
// for F6.AC1) and dials again. Every successful connection resubscribes to
// exactly the configured topics before the Connected callback; every
// disconnection is logged and reported before the next Connected.
//
// Callbacks are enqueued in order and run on one goroutine, so the app can
// serialise them against its event loop. Commands are never queued for
// offline delivery: Send fails immediately when there is no connection and
// only the relay manager's reconnect logic re-sends commands (R2).
package mqtt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"heatctl/internal/config"
	"heatctl/internal/device"
	"heatctl/internal/logging"
)

// Handlers receives the transport callbacks. All of them run on a single
// goroutine, in the order the events happened; Disconnected always precedes
// the next Connected. Any of them may be nil.
type Handlers struct {
	Device       func(device.Event)
	Connected    func()
	Disconnected func(error)
}

// Client is heatctl's connection to the MQTT broker.
type Client struct {
	cfg config.Config
	h   Handlers
	log logging.Sink
	t   timing

	topics []string

	events   chan func()
	shutdown chan struct{}
	once     sync.Once

	mu     sync.Mutex
	client mqtt.Client
}

// timing holds the finite network timeouts of the client. They are never
// unbounded, so a stalled or half-open connection is always detected.
type timing struct {
	connect     time.Duration // dial plus CONNACK
	keepAlive   time.Duration // interval between PINGREQs
	pingTimeout time.Duration // grace for a PINGRESP before giving up
	write       time.Duration // bound on a single connection write
	backoffInit time.Duration // first reconnect delay
	backoffMax  time.Duration // longest reconnect delay
	sendWait    time.Duration // bound on waiting for a QoS 1 acknowledgement
}

// defaultTiming bounds every network wait. The reconnect backoff starts at
// 1 s and is capped at 5 s (below R2's 60 s cap); the acknowledgement wait
// never exceeds 5 s or one-third of the relay lease, so a stalled broker
// cannot stall the app longer than the device-side lease backstop (B9).
func defaultTiming(cfg config.Config) timing {
	wait := 5 * time.Second
	if w := cfg.Control.RelayLease / 3; w > 0 && w < wait {
		wait = w
	}
	return timing{
		connect:     5 * time.Second,
		keepAlive:   15 * time.Second,
		pingTimeout: 10 * time.Second,
		write:       10 * time.Second,
		backoffInit: time.Second,
		backoffMax:  5 * time.Second,
		sendWait:    wait,
	}
}

// NewClient returns a transport for the broker in cfg. Run starts the
// connect/reconnect loop and blocks; Close shuts the client down and may be
// called at any time, including before Run.
func NewClient(cfg config.Config, h Handlers, log logging.Sink) *Client {
	return newClient(cfg, h, log, defaultTiming(cfg))
}

// newClient builds a Client with explicit timings; tests use it to keep the
// suite fast without changing the production defaults.
func newClient(cfg config.Config, h Handlers, log logging.Sink, t timing) *Client {
	return &Client{
		cfg:      cfg,
		h:        h,
		log:      log,
		t:        t,
		topics:   subscribeTopics(cfg),
		events:   make(chan func(), 256),
		shutdown: make(chan struct{}),
	}
}

// subscribeTopics lists exactly the topics Run subscribes to on every
// connection: every configured sensor reading, every relay status and every
// relay availability topic, in configuration order and without repeats.
func subscribeTopics(cfg config.Config) []string {
	seen := make(map[string]bool)
	var topics []string
	add := func(topic string) {
		if !seen[topic] {
			seen[topic] = true
			topics = append(topics, topic)
		}
	}
	for _, z := range cfg.Zones {
		r := z.Relay
		add(r.Device + "/status/switch:" + strconv.Itoa(r.Switch))
		add(r.Device + "/online")
		for _, room := range z.Rooms {
			for _, s := range room.Sensors {
				if s.Zigbee != "" {
					add(cfg.MQTT.Zigbee2MQTTTopic + "/" + s.Zigbee)
				} else {
					add(s.Device + "/status/temperature:" + strconv.Itoa(s.Component))
				}
			}
		}
	}
	return topics
}

// Run connects to the broker and keeps the connection up until ctx is
// cancelled or Close is called. It blocks for the whole life of the process.
func (c *Client) Run(ctx context.Context) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-runCtx.Done():
		case <-c.shutdown:
			cancel()
		}
	}()
	c.startDispatcher(runCtx)
	defer c.teardown()

	everConnected := false
	attempts := 0
	for runCtx.Err() == nil {
		_, lost, err := c.connectOnce(runCtx)
		if err != nil {
			// A connection that was established and then lost before its
			// subscriptions completed was already logged and reported as a
			// disconnection by connectOnce.
			if !errors.Is(err, errConnectionLostDuringSetup) {
				c.log.Event("mqtt_connect_failed", map[string]any{
					"broker": c.cfg.MQTT.Broker,
					"error":  err.Error(),
				})
			}
			if !sleepCtx(runCtx, c.backoffDelay(attempts)) {
				return
			}
			attempts++
			continue
		}
		c.log.Event("mqtt_connected", map[string]any{
			"broker":    c.cfg.MQTT.Broker,
			"reconnect": everConnected,
		})
		c.emit(func() {
			if c.h.Connected != nil {
				c.h.Connected()
			}
		})
		everConnected = true
		attempts = 0
		select {
		case err := <-lost:
			c.log.Event("mqtt_disconnected", map[string]any{
				"error": err.Error(),
			})
			c.emit(func() {
				if c.h.Disconnected != nil {
					c.h.Disconnected(err)
				}
			})
		case <-runCtx.Done():
			return
		case <-c.shutdown:
			return
		}
	}
}

// errConnectionLostDuringSetup marks a connection that was established
// (CONNACK received) but lost before its subscriptions completed. The
// disconnection has already been logged and reported by connectOnce.
var errConnectionLostDuringSetup = errors.New("connection lost during setup")

// connectOnce dials the broker, completes the MQTT handshake and subscribes
// to every configured topic. On success it returns the connected client and
// a channel that receives the reason of the next disconnection.
func (c *Client) connectOnce(ctx context.Context) (mqtt.Client, <-chan error, error) {
	lost := make(chan error, 1)
	client := mqtt.NewClient(c.pahoOptions(lost))
	tok := client.Connect()
	select {
	case <-tok.Done():
	case <-ctx.Done():
		client.Disconnect(0)
		return nil, nil, ctx.Err()
	case <-c.shutdown:
		client.Disconnect(0)
		return nil, nil, errors.New("mqtt: client closed while connecting")
	}
	if tok.Error() != nil {
		return nil, nil, tok.Error()
	}
	if err := c.subscribeAll(ctx, client); err != nil {
		client.Disconnect(0)
		// The connection may have been lost while subscribing; paho reports
		// that asynchronously, so give the notification a moment to arrive
		// and treat it as a disconnection rather than a failed dial.
		select {
		case lostErr := <-lost:
			c.log.Event("mqtt_disconnected", map[string]any{
				"error": lostErr.Error(),
			})
			c.emit(func() {
				if c.h.Disconnected != nil {
					c.h.Disconnected(lostErr)
				}
			})
			return nil, nil, errConnectionLostDuringSetup
		case <-time.After(250 * time.Millisecond):
			return nil, nil, err
		}
	}
	c.setClient(client)
	return client, lost, nil
}

// subscribeAll subscribes to every configured topic at QoS 1. The wait is
// finite: a broker that accepts the connection but never answers must not
// hold the client — the attempt fails and Run dials again.
func (c *Client) subscribeAll(ctx context.Context, client mqtt.Client) error {
	if len(c.topics) == 0 {
		return nil
	}
	filters := make(map[string]byte, len(c.topics))
	for _, topic := range c.topics {
		filters[topic] = 1
	}
	tok := client.SubscribeMultiple(filters, nil)
	timer := time.NewTimer(c.t.connect)
	defer timer.Stop()
	select {
	case <-tok.Done():
	case <-ctx.Done():
		return ctx.Err()
	case <-c.shutdown:
		return errors.New("mqtt: client closed while subscribing")
	case <-timer.C:
		return errors.New("mqtt: broker did not answer the subscription")
	}
	return tok.Error()
}

// pahoOptions builds the paho client options. Paho's automatic reconnection
// is disabled: Run owns the reconnect loop. The session is clean (C7: no
// state across restarts) and nothing heatctl publishes — nor any will — is
// retained (I1). Paho's own diagnostics are discarded: heatctl's only
// runtime output is the JSON-lines sink.
func (c *Client) pahoOptions(lost chan<- error) *mqtt.ClientOptions {
	o := mqtt.NewClientOptions()
	o.AddBroker(c.cfg.MQTT.Broker)
	o.SetClientID(c.cfg.MQTT.ClientID)
	if c.cfg.MQTT.Username != "" {
		o.SetUsername(c.cfg.MQTT.Username)
	}
	if c.cfg.MQTT.Password != "" {
		o.SetPassword(c.cfg.MQTT.Password)
	}
	o.SetProtocolVersion(4) // MQTT 3.1.1 only, no fallback (I1)
	o.SetCleanSession(true)
	o.SetAutoReconnect(false)
	o.SetConnectRetry(false)
	o.SetResumeSubs(false)
	o.SetConnectTimeout(c.t.connect)
	keepAlive := c.t.keepAlive
	if keepAlive < time.Second {
		keepAlive = time.Second // paho counts whole seconds; 0 may be rejected
	}
	o.SetKeepAlive(keepAlive)
	o.SetPingTimeout(c.t.pingTimeout)
	o.SetWriteTimeout(c.t.write)
	o.SetDialer(&net.Dialer{Timeout: c.t.connect})
	o.SetDefaultPublishHandler(c.handleMessage)
	o.SetConnectionLostHandler(func(_ mqtt.Client, err error) {
		select {
		case lost <- err:
		default:
		}
	})
	o.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	return o
}

// handleMessage routes one received message through the device codec. Bad,
// unknown and retained-sensor input is logged and dropped without stopping
// the client (R3, F6.AC2, F6.AC7).
func (c *Client) handleMessage(_ mqtt.Client, msg mqtt.Message) {
	received := time.Now()
	ev, err := device.Parse(c.cfg, msg.Topic(), msg.Payload(), msg.Retained())
	if err != nil {
		c.log.Event("payload_ignored", map[string]any{
			"topic":  msg.Topic(),
			"reason": device.ReasonOf(err),
			"error":  err.Error(),
		})
		return
	}
	ev.Received = received
	c.emit(func() {
		if c.h.Device != nil {
			c.h.Device(ev)
		}
	})
}

// startDispatcher runs the enqueued callbacks in order on one goroutine.
func (c *Client) startDispatcher(ctx context.Context) {
	go func() {
		for {
			select {
			case fn := <-c.events:
				fn()
			case <-ctx.Done():
				return
			}
		}
	}()
}

// emit queues a callback for the dispatcher, preserving order. It never
// blocks for long: once the client is shutting down the callback is dropped.
func (c *Client) emit(fn func()) {
	select {
	case c.events <- fn:
	case <-c.shutdown:
	}
}

// Send publishes a relay command (SPEC.md section 5's command topic) at
// QoS 1, never retained. Commands are never queued while the broker is away:
// Send fails immediately when there is no connection, and only the relay
// manager's reconnect logic re-sends commands (R2).
//
// A publish that was accepted for transmission but never acknowledged (a
// timeout, or a connection lost in flight) is logged as publish_unconfirmed
// and returned as nil — "sent or possibly sent". Reporting it as an error
// would let the relay manager treat the command as never sent and switch
// again too soon (B7).
func (c *Client) Send(ctx context.Context, r config.Relay, payload string) error {
	return c.publish(ctx, r, payload)
}

// RequestStatus sends a relay's status request with the same bounded
// behaviour as Send. It never affects switch timing.
func (c *Client) RequestStatus(ctx context.Context, r config.Relay) error {
	return c.publish(ctx, r, "status_update")
}

func (c *Client) publish(ctx context.Context, r config.Relay, payload string) error {
	topic := r.Device + "/command/switch:" + strconv.Itoa(r.Switch)
	client := c.activeClient()
	if client == nil || !client.IsConnected() {
		return fmt.Errorf("mqtt: no broker connection; %q was not sent to %s", payload, topic)
	}
	tok := client.Publish(topic, 1, false, payload)
	wait := time.NewTimer(c.t.sendWait)
	defer wait.Stop()
	select {
	case <-tok.Done():
		if err := tok.Error(); err != nil {
			if errors.Is(err, mqtt.ErrNotConnected) {
				// The publish was rejected before transmission: a definite
				// failure the caller may retry.
				return fmt.Errorf("mqtt: publish to %q failed: %w", topic, err)
			}
			// Accepted for transmission, acknowledgement lost: sent or
			// possibly sent, not proof of delivery.
			c.logUnconfirmed(topic, payload, err)
		}
		return nil
	case <-wait.C:
		c.logUnconfirmed(topic, payload,
			fmt.Errorf("no acknowledgement within %s", c.t.sendWait))
		return nil
	case <-ctx.Done():
		// The publish was already accepted by paho. Cancellation while waiting
		// for its acknowledgement does not prove it was never transmitted.
		c.logUnconfirmed(topic, payload, ctx.Err())
		return nil
	case <-c.shutdown:
		c.logUnconfirmed(topic, payload, errors.New("mqtt: client closed while awaiting acknowledgement"))
		return nil
	}
}

func (c *Client) logUnconfirmed(topic, payload string, err error) {
	c.log.Event("publish_unconfirmed", map[string]any{
		"topic":   topic,
		"payload": payload,
		"error":   err.Error(),
	})
}

// Close shuts the client down. It is idempotent, interrupts dial,
// subscription and token waits, and never waits for an unbounded disconnect
// quiesce.
func (c *Client) Close() {
	c.teardown()
}

// teardown disconnects the active client and marks the client closed, so
// pending emits and waits give up instead of blocking.
func (c *Client) teardown() {
	c.once.Do(func() { close(c.shutdown) })
	c.mu.Lock()
	client := c.client
	c.client = nil
	c.mu.Unlock()
	if client != nil {
		client.Disconnect(0)
	}
}

// backoffDelay is the exponential reconnect delay for the given attempt
// number (0 for the first failure): 1 s, 2 s, 4 s, then capped at 5 s.
func (c *Client) backoffDelay(attempt int) time.Duration {
	d := c.t.backoffInit
	for i := 0; i < attempt && d < c.t.backoffMax; i++ {
		d *= 2
	}
	return min(d, c.t.backoffMax)
}

func (c *Client) setClient(client mqtt.Client) {
	c.mu.Lock()
	c.client = client
	c.mu.Unlock()
}

func (c *Client) activeClient() mqtt.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.client
}

// sleepCtx waits for d, returning false when ctx is done first.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
