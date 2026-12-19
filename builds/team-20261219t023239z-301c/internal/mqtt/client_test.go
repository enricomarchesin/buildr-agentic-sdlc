package mqtt

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"heatctl/internal/config"
	"heatctl/internal/device"
)

// fastTiming keeps the suite quick: the same finite-timeout shape as the
// production defaults, with short reconnect backoff and acknowledgement
// waits.
func fastTiming() timing {
	return timing{
		connect:     2 * time.Second,
		keepAlive:   time.Second,
		pingTimeout: time.Second,
		write:       2 * time.Second,
		backoffInit: 10 * time.Millisecond,
		backoffMax:  50 * time.Millisecond,
		sendWait:    300 * time.Millisecond,
	}
}

func testConfig(brokerAddr string) config.Config {
	return config.Config{
		Unit: config.C,
		MQTT: config.MQTTConfig{
			Broker:           "tcp://" + brokerAddr,
			ClientID:         "heatctl-test",
			Zigbee2MQTTTopic: "zigbee2mqtt",
		},
		Control: config.ControlConfig{RelayLease: 15 * time.Minute},
		Zones: []config.Zone{{
			ID:    "ground",
			Relay: config.Relay{Device: "shelly1", Switch: 0},
			Rooms: []config.Room{{
				ID: "living",
				Sensors: []config.Sensor{
					{Device: "shellyht", Component: 0},
					{Zigbee: "living-display"},
				},
			}},
		}},
	}
}

const (
	shellyReadingTopic = "shellyht/status/temperature:0"
	zigbeeTopic        = "zigbee2mqtt/living-display"
	relayStatusTopic   = "shelly1/status/switch:0"
	relayOnlineTopic   = "shelly1/online"
	commandTopic       = "shelly1/command/switch:0"
)

var testRelay = config.Relay{Device: "shelly1", Switch: 0}

// recordSink is a synchronous logging.Sink for tests.
type recordSink struct {
	mu     sync.Mutex
	events []recorded
}

type recorded struct {
	at   time.Time
	name string
	fm   map[string]any
}

func (s *recordSink) Event(name string, fields map[string]any) {
	fm := make(map[string]any, len(fields)+1)
	for k, v := range fields {
		fm[k] = v
	}
	fm["event"] = name
	s.mu.Lock()
	s.events = append(s.events, recorded{at: time.Now(), name: name, fm: fm})
	s.mu.Unlock()
}

func (s *recordSink) find(name string) (recorded, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.events {
		if e.name == name {
			return e, true
		}
	}
	return recorded{}, false
}

func (s *recordSink) all(name string) []recorded {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []recorded
	for _, e := range s.events {
		if e.name == name {
			out = append(out, e)
		}
	}
	return out
}

func (s *recordSink) count(name string) int { return len(s.all(name)) }

// waitFor polls cond until it holds or the timeout expires.
func waitFor(t *testing.T, timeout time.Duration, msg string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", timeout, msg)
}

// startClient runs a client in the background and returns a function that
// stops it and waits for Run to return.
func startClient(t *testing.T, cfg config.Config, h Handlers, s *recordSink, tk timing) (*Client, func()) {
	t.Helper()
	client := newClient(cfg, h, s, tk)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		client.Run(ctx)
	}()
	stop := func() {
		cancel()
		client.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not return after cancel and Close")
		}
	}
	return client, stop
}

func TestConnectSubscribesAndSendsCommands(t *testing.T) {
	broker := newFakeBroker(t)
	s := &recordSink{}
	connected := make(chan struct{}, 8)
	h := Handlers{Connected: func() { connected <- struct{}{} }}

	client, stop := startClient(t, testConfig(broker.addr), h, s, fastTiming())
	defer stop()

	<-connected

	// Exactly the configured topics are subscribed, once each.
	for _, topic := range []string{shellyReadingTopic, zigbeeTopic, relayStatusTopic, relayOnlineTopic} {
		if !broker.subbed(topic) {
			t.Errorf("broker did not receive a subscription for %q", topic)
		}
	}
	if got := broker.subCount(); got != 4 {
		t.Errorf("broker recorded %d subscriptions, want 4", got)
	}

	// The CONNECT itself: MQTT 3.1.1, clean session, no will (I1).
	if broker.connectCount() != 1 {
		t.Fatalf("broker saw %d connections, want 1", broker.connectCount())
	}
	broker.mu.Lock()
	info := broker.connected[0]
	broker.mu.Unlock()
	if info.protocolLvl != 4 {
		t.Errorf("protocol level = %d, want 4 (MQTT 3.1.1)", info.protocolLvl)
	}
	if !info.cleanSession {
		t.Error("clean session is off")
	}
	if info.willFlag {
		t.Error("a last will was set; safety must not depend on a will (I1)")
	}
	if info.clientID != "heatctl-test" {
		t.Errorf("client id = %q, want %q", info.clientID, "heatctl-test")
	}

	// Commands go to the exact command topic at QoS 1, never retained.
	ctx := context.Background()
	if err := client.Send(ctx, testRelay, "on"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if err := client.RequestStatus(ctx, testRelay); err != nil {
		t.Fatalf("RequestStatus: %v", err)
	}

	waitFor(t, 2*time.Second, "the broker to record both commands", func() bool {
		pubs := broker.publishes()
		return len(pubs) == 2
	})
	pubs := broker.publishes()
	if pubs[0].topic != commandTopic || string(pubs[0].payload) != "on" || pubs[0].qos != 1 || pubs[0].retain {
		t.Errorf("first publish = %+v, want topic %q payload %q qos 1 retain false", pubs[0], commandTopic, "on")
	}
	if pubs[1].topic != commandTopic || string(pubs[1].payload) != "status_update" || pubs[1].qos != 1 || pubs[1].retain {
		t.Errorf("second publish = %+v, want topic %q payload %q qos 1 retain false", pubs[1], commandTopic, "status_update")
	}
}

func TestRetainedSensorReadingIsIgnored(t *testing.T) {
	broker := newFakeBroker(t)
	broker.retainedOnSub = []published{{
		topic:   shellyReadingTopic,
		payload: []byte(`{"tC":19.0}`),
		retain:  true,
	}}
	s := &recordSink{}
	events := make(chan device.Event, 8)
	connected := make(chan struct{}, 8)
	h := Handlers{
		Device:    func(ev device.Event) { events <- ev },
		Connected: func() { connected <- struct{}{} },
	}

	_, stop := startClient(t, testConfig(broker.addr), h, s, fastTiming())
	defer stop()
	<-connected

	// The retained message delivered on subscribe is not a reading (B1,
	// C7, F6.AC7): it is logged with the retained_reading reason and never
	// reaches the device handler.
	waitFor(t, 2*time.Second, "a retained_reading payload_ignored event", func() bool {
		for _, e := range s.all("payload_ignored") {
			if e.fm["topic"] == shellyReadingTopic && e.fm["reason"] == device.ReasonRetainedReading {
				return true
			}
		}
		return false
	})
	ignored, _ := s.find("payload_ignored")
	if ignored.fm["topic"] != shellyReadingTopic {
		t.Errorf("payload_ignored topic = %v, want %q", ignored.fm["topic"], shellyReadingTopic)
	}
	if errText, _ := ignored.fm["error"].(string); !strings.Contains(errText, "retained") {
		t.Errorf("payload_ignored error = %v, want it to mention the retained delivery", ignored.fm["error"])
	}

	// A message published after the start is a reading (F6.AC7).
	broker.publish(shellyReadingTopic, `{"tC":20.5}`, false)
	select {
	case ev := <-events:
		if ev.Kind != device.KindReading || ev.Celsius != 20.5 || ev.Retained ||
			ev.Sensor != (config.Sensor{Device: "shellyht", Component: 0}) {
			t.Errorf("device event = %+v, want a non-retained reading of 20.5", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the non-retained reading never reached the device handler")
	}
}

func TestMalformedPayloadIsLoggedAndClientKeepsRunning(t *testing.T) {
	broker := newFakeBroker(t)
	s := &recordSink{}
	events := make(chan device.Event, 8)
	connected := make(chan struct{}, 8)
	h := Handlers{
		Device:    func(ev device.Event) { events <- ev },
		Connected: func() { connected <- struct{}{} },
	}

	_, stop := startClient(t, testConfig(broker.addr), h, s, fastTiming())
	defer stop()
	<-connected

	// A malformed payload on a sensor topic is logged and dropped (R3,
	// F6.AC2); the client keeps running.
	broker.publish(shellyReadingTopic, `{"tC":`, false)
	waitFor(t, 2*time.Second, "a malformed_payload payload_ignored event", func() bool {
		for _, e := range s.all("payload_ignored") {
			if e.fm["topic"] == shellyReadingTopic && e.fm["reason"] == device.ReasonMalformedPayload {
				return true
			}
		}
		return false
	})

	// A valid reading afterwards still arrives.
	broker.publish(zigbeeTopic, `{"temperature":21.25}`, false)
	select {
	case ev := <-events:
		if ev.Kind != device.KindReading || ev.Celsius != 21.25 {
			t.Errorf("device event = %+v, want a reading of 21.25", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the valid reading never reached the device handler")
	}
}

func TestDisconnectReconnectOrder(t *testing.T) {
	broker := newFakeBroker(t)
	broker.closeAfterFirstSuback = true
	s := &recordSink{}

	var mu sync.Mutex
	var order []string
	h := Handlers{
		Connected:    func() { mu.Lock(); order = append(order, "connected"); mu.Unlock() },
		Disconnected: func(error) { mu.Lock(); order = append(order, "disconnected"); mu.Unlock() },
	}

	_, stop := startClient(t, testConfig(broker.addr), h, s, fastTiming())
	defer stop()

	// The broker closes the first connection after subscribing; the client
	// reconnects on its own. Wait for the second connection to be fully
	// established (the mqtt_connected event is logged after the resubscribe).
	waitFor(t, 5*time.Second, "a reconnect", func() bool {
		return s.count("mqtt_connected") >= 2 && broker.connectCount() >= 2
	})

	// Both connections are logged, the second identified as a reconnect,
	// and the disconnect carries its reason (R2).
	connected := s.all("mqtt_connected")
	if len(connected) < 2 {
		t.Fatalf("got %d mqtt_connected events, want at least 2", len(connected))
	}
	if reconnect, _ := connected[0].fm["reconnect"].(bool); reconnect {
		t.Error("the first mqtt_connected is marked as a reconnect")
	}
	if reconnect, _ := connected[1].fm["reconnect"].(bool); !reconnect {
		t.Error("the second mqtt_connected is not marked as a reconnect")
	}
	disconnected := s.all("mqtt_disconnected")
	if len(disconnected) != 1 {
		t.Fatalf("got %d mqtt_disconnected events, want 1", len(disconnected))
	}
	if errText, _ := disconnected[0].fm["error"].(string); errText == "" {
		t.Error("mqtt_disconnected carries no error")
	}

	// Callback order: Disconnected always precedes the next Connected.
	waitFor(t, 2*time.Second, "all three callbacks", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(order) == 3
	})
	mu.Lock()
	got := strings.Join(order, ",")
	mu.Unlock()
	if got != "connected,disconnected,connected" {
		t.Errorf("callback order = %q, want %q", got, "connected,disconnected,connected")
	}
}

func TestHalfOpenConnectionIsDetected(t *testing.T) {
	broker := newFakeBroker(t)
	broker.silentPing = true // accepts, subscribes, then never answers PINGREQ
	s := &recordSink{}
	disconnected := make(chan error, 4)
	h := Handlers{Disconnected: func(err error) { disconnected <- err }}

	_, stop := startClient(t, testConfig(broker.addr), h, s, fastTiming())
	defer stop()

	// A connection that stops answering keep-alives is detected and logged
	// (finite ping timeout), not held forever.
	waitFor(t, 10*time.Second, "the silent connection to be detected", func() bool {
		e, ok := s.find("mqtt_disconnected")
		return ok && strings.Contains(e.fm["error"].(string), "pingresp")
	})
	select {
	case err := <-disconnected:
		if err == nil {
			t.Fatal("Disconnected got a nil error")
		}
	case <-time.After(time.Second):
		t.Error("the Disconnected callback never fired")
	}
}

func TestUnackedPublishIsSentOrPossiblySent(t *testing.T) {
	broker := newFakeBroker(t)
	broker.dropPubacks = true
	s := &recordSink{}
	connected := make(chan struct{}, 8)

	client, stop := startClient(t, testConfig(broker.addr),
		Handlers{Connected: func() { connected <- struct{}{} }}, s, fastTiming())
	defer stop()

	<-connected

	// The broker accepts the publish but never acknowledges it: Send reports
	// "sent or possibly sent" (nil) and logs it, instead of pretending the
	// command failed and inviting a too-early second switch (B7).
	if err := client.Send(context.Background(), testRelay, "on"); err != nil {
		t.Fatalf("Send with a lost acknowledgement = %v, want nil", err)
	}
	waitFor(t, 2*time.Second, "a publish_unconfirmed event", func() bool {
		return s.count("publish_unconfirmed") == 1
	})
	e, _ := s.find("publish_unconfirmed")
	if e.fm["topic"] != commandTopic || e.fm["payload"] != "on" {
		t.Errorf("publish_unconfirmed = %+v, want topic %q payload %q", e.fm, commandTopic, "on")
	}
	pubs := broker.publishes()
	if len(pubs) != 1 || pubs[0].topic != commandTopic || string(pubs[0].payload) != "on" {
		t.Errorf("broker saw %+v, want one publish to %q", pubs, commandTopic)
	}
}

func TestStalledSubscriptionIsAbandonedAndRetried(t *testing.T) {
	broker := newFakeBroker(t)
	broker.silentSuback = true // answers the handshake, never the SUBSCRIBE
	s := &recordSink{}

	_, stop := startClient(t, testConfig(broker.addr), Handlers{}, s, fastTiming())
	defer stop()

	// A broker that never answers the subscription must not hold the client:
	// the attempt is abandoned and the client dials again (R2).
	waitFor(t, 10*time.Second, "retried connection attempts", func() bool {
		return s.count("mqtt_connect_failed") >= 2
	})
	e, _ := s.find("mqtt_connect_failed")
	if errText, _ := e.fm["error"].(string); errText == "" {
		t.Error("mqtt_connect_failed carries no error")
	}
}

func TestSendWhileDisconnectedFails(t *testing.T) {
	// A client that never connected (and one that has been closed) fail
	// immediately: commands are never queued for offline delivery (R2).
	client := newClient(testConfig("127.0.0.1:1"), Handlers{}, &recordSink{}, fastTiming())
	err := client.Send(context.Background(), testRelay, "on")
	if err == nil {
		t.Fatal("Send without a connection returned nil")
	}
	if !strings.Contains(err.Error(), "not sent") {
		t.Errorf("Send error = %v, want it to say the command was not sent", err)
	}
	err = client.RequestStatus(context.Background(), testRelay)
	if err == nil {
		t.Fatal("RequestStatus without a connection returned nil")
	}

	connected := make(chan struct{}, 8)
	client, stop := startClient(t, testConfig(newFakeBroker(t).addr),
		Handlers{Connected: func() { connected <- struct{}{} }}, &recordSink{}, fastTiming())
	<-connected
	stop()
	if err := client.Send(context.Background(), testRelay, "on"); err == nil {
		t.Error("Send after Close returned nil")
	}
}

func TestBrokerDownRetriesWithBackoff(t *testing.T) {
	broker := newFakeBroker(t)
	addr := broker.addr
	broker.close() // nothing is listening any more

	s := &recordSink{}
	_, stop := startClient(t, testConfig(addr), Handlers{}, s, fastTiming())
	defer stop()

	// With the broker away the client keeps retrying with backoff and logs
	// every failed attempt (R2); it does not give up.
	waitFor(t, 3*time.Second, "repeated mqtt_connect_failed events", func() bool {
		return s.count("mqtt_connect_failed") >= 3
	})
	failed := s.all("mqtt_connect_failed")
	for _, e := range failed {
		if errText, _ := e.fm["error"].(string); errText == "" {
			t.Error("mqtt_connect_failed carries no error")
		}
	}
}

func TestCloseInterruptsWaits(t *testing.T) {
	// A broker that accepts the TCP connection but never completes the MQTT
	// handshake must not hold Run: Close interrupts the connect wait.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan struct{}, 1)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			select {
			case accepted <- struct{}{}:
			default:
			}
			_ = conn // accept and stay silent: a half-open dial
		}
	}()

	silentTiming := fastTiming()
	silentTiming.connect = 30 * time.Second // the handshake would otherwise hang
	client := newClient(testConfig(ln.Addr().String()), Handlers{}, &recordSink{}, silentTiming)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		client.Run(ctx)
	}()

	// Wait until the client is inside the connect wait, then Close.
	<-accepted
	client.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after Close interrupted the connect wait")
	}
	cancel()
	client.Close() // Close is idempotent
}

func TestSubscriptionTopicsAreExactAndDeduplicated(t *testing.T) {
	cfg := testConfig("tcp://127.0.0.1:1")
	// A second zone sharing the first relay's device but a different switch,
	// and a second room using the same Shelly sensor device.
	cfg.Zones = append(cfg.Zones, config.Zone{
		ID:    "upstairs",
		Relay: config.Relay{Device: "shelly1", Switch: 1},
		Rooms: []config.Room{{ID: "bedroom", Sensors: []config.Sensor{
			{Device: "shellyht", Component: 0},
			{Zigbee: "living-display"},
		}}},
	})
	got := subscribeTopics(cfg)
	want := []string{
		relayStatusTopic,
		relayOnlineTopic,
		shellyReadingTopic,
		zigbeeTopic,
		"shelly1/status/switch:1",
	}
	if len(got) != len(want) {
		t.Fatalf("subscribeTopics = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("subscribeTopics[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestBackoffDelay(t *testing.T) {
	c := newClient(testConfig("tcp://127.0.0.1:1"), Handlers{}, &recordSink{}, timing{
		backoffInit: time.Second,
		backoffMax:  5 * time.Second,
	})
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second}
	for i, w := range want {
		if got := c.backoffDelay(i); got != w {
			t.Errorf("backoffDelay(%d) = %s, want %s", i, got, w)
		}
	}
}
