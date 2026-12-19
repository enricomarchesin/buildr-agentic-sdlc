package mqtt

// A minimal in-process MQTT 3.1.1 broker, just enough for the client tests:
// it speaks CONNACK, SUBACK, PINGRESP and PUBACK, records what the client
// subscribes to and publishes, and can be told to misbehave (stay silent,
// drop acknowledgements, close the connection, or deliver a retained
// message) so the transport's failure behaviour is exercised without an
// external broker.

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

type published struct {
	topic   string
	payload []byte
	qos     byte
	retain  bool
}

type connectInfo struct {
	clientID     string
	protocolLvl  byte
	cleanSession bool
	willFlag     bool
}

type fakeBroker struct {
	ln   net.Listener
	addr string

	mu        sync.Mutex
	subs      map[string]byte
	pubs      []published
	connected []connectInfo
	conn      net.Conn

	// Behaviour knobs, set before the client connects.
	silentPing            bool        // never answer PINGREQ (a half-open connection)
	silentSuback          bool        // never answer SUBSCRIBE (a stalled subscription)
	dropPubacks           bool        // never answer QoS 1 PUBLISH from the client
	closeAfterFirstSuback bool        // close the connection once, after the first SUBACK
	retainedOnSub         []published // delivered as retained messages on every SUBSCRIBE
}

func newFakeBroker(t *testing.T) *fakeBroker {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	b := &fakeBroker{ln: ln, addr: ln.Addr().String(), subs: map[string]byte{}}
	go b.serve()
	t.Cleanup(func() { ln.Close() })
	return b
}

// close stops accepting new connections.
func (b *fakeBroker) close() { b.ln.Close() }

func (b *fakeBroker) serve() {
	for {
		conn, err := b.ln.Accept()
		if err != nil {
			return
		}
		b.mu.Lock()
		b.conn = conn
		b.mu.Unlock()
		go b.handleConn(conn)
	}
}

func (b *fakeBroker) handleConn(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		header, body, err := readPacket(r)
		if err != nil {
			return
		}
		typ, qos := header>>4, (header>>1)&3
		switch typ {
		case 1: // CONNECT
			b.mu.Lock()
			b.connected = append(b.connected, parseConnect(body))
			b.mu.Unlock()
			if _, err := conn.Write(mqttPacket(0x20, []byte{0x00, 0x00})); err != nil { // CONNACK
				return
			}
		case 8: // SUBSCRIBE
			pid, topics := parseSubscribe(body)
			b.mu.Lock()
			for _, topic := range topics {
				b.subs[topic] = 1
			}
			silent := b.silentSuback
			closeAfter := b.closeAfterFirstSuback
			b.closeAfterFirstSuback = false
			retained := b.retainedOnSub
			b.mu.Unlock()
			if silent {
				continue
			}
			ack := make([]byte, 0, 2+len(topics))
			ack = append(ack, byte(pid>>8), byte(pid))
			for range topics {
				ack = append(ack, 0x01) // granted QoS 1
			}
			if _, err := conn.Write(mqttPacket(0x90, ack)); err != nil { // SUBACK
				return
			}
			for _, m := range retained {
				if _, err := conn.Write(publishPacket(m.topic, m.payload, 0, true)); err != nil {
					return
				}
			}
			if closeAfter {
				time.AfterFunc(50*time.Millisecond, func() { conn.Close() })
			}
		case 3: // PUBLISH from the client
			topic, payload, pid := parsePublish(body, qos)
			b.mu.Lock()
			b.pubs = append(b.pubs, published{topic: topic, payload: payload, qos: qos})
			drop := b.dropPubacks
			b.mu.Unlock()
			if qos == 1 && !drop {
				if _, err := conn.Write(mqttPacket(0x40, []byte{byte(pid >> 8), byte(pid)})); err != nil { // PUBACK
					return
				}
			}
		case 12: // PINGREQ
			b.mu.Lock()
			silent := b.silentPing
			b.mu.Unlock()
			if !silent {
				if _, err := conn.Write(mqttPacket(0xD0, nil)); err != nil { // PINGRESP
					return
				}
			}
		case 14: // DISCONNECT
			return
		}
	}
}

// publish sends one QoS 0 message to the current connection, if any.
func (b *fakeBroker) publish(topic, payload string, retain bool) {
	b.mu.Lock()
	conn := b.conn
	b.mu.Unlock()
	if conn == nil {
		return
	}
	_, _ = conn.Write(publishPacket(topic, []byte(payload), 0, retain))
}

func (b *fakeBroker) subbed(topic string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.subs[topic]
	return ok
}

func (b *fakeBroker) subCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

func (b *fakeBroker) publishes() []published {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]published, len(b.pubs))
	copy(out, b.pubs)
	return out
}

func (b *fakeBroker) connectCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.connected)
}

// readPacket reads one MQTT control packet and returns its raw fixed header
// byte and body.
func readPacket(r *bufio.Reader) (header byte, body []byte, err error) {
	hb, err := r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	var remaining, mult uint32 = 0, 1
	for {
		b, err := r.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		remaining += uint32(b&0x7f) * mult
		mult *= 128
		if b&0x80 == 0 {
			break
		}
	}
	if remaining == 0 {
		return hb, nil, nil
	}
	body = make([]byte, remaining)
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, nil, err
	}
	return hb, body, nil
}

// mqttPacket frames a packet with its fixed header and remaining length.
func mqttPacket(header byte, body []byte) []byte {
	out := make([]byte, 0, len(body)+5)
	out = append(out, header)
	n := len(body)
	for {
		d := byte(n % 128)
		n /= 128
		if n > 0 {
			d |= 0x80
		}
		out = append(out, d)
		if n == 0 {
			break
		}
	}
	return append(out, body...)
}

// publishPacket frames a PUBLISH packet.
func publishPacket(topic string, payload []byte, qos byte, retain bool) []byte {
	header := byte(3<<4) | qos<<1
	if retain {
		header |= 1
	}
	body := make([]byte, 0, 2+len(topic)+2+len(payload))
	body = binary.BigEndian.AppendUint16(body, uint16(len(topic)))
	body = append(body, topic...)
	if qos > 0 {
		body = binary.BigEndian.AppendUint16(body, 1) // packet id
	}
	body = append(body, payload...)
	return mqttPacket(header, body)
}

// parseConnect extracts the fields the transport tests care about from a
// CONNECT body.
func parseConnect(body []byte) connectInfo {
	nameLen := int(body[0])<<8 | int(body[1])
	rest := body[2+nameLen:]
	var info connectInfo
	info.protocolLvl = rest[0]
	flags := rest[1]
	info.cleanSession = flags&0x02 != 0
	info.willFlag = flags&0x04 != 0
	rest = rest[4:] // protocol level, flags and keep-alive
	idLen := int(rest[0])<<8 | int(rest[1])
	info.clientID = string(rest[2 : 2+idLen])
	return info
}

// parseSubscribe extracts the packet id and topic filters from a SUBSCRIBE body.
func parseSubscribe(body []byte) (uint16, []string) {
	pid := binary.BigEndian.Uint16(body)
	rest := body[2:]
	var topics []string
	for len(rest) >= 2 {
		l := int(binary.BigEndian.Uint16(rest))
		topics = append(topics, string(rest[2:2+l]))
		rest = rest[2+l+1:] // topic and its QoS byte
	}
	return pid, topics
}

// parsePublish extracts topic, payload and packet id from a PUBLISH body.
func parsePublish(body []byte, qos byte) (topic string, payload []byte, pid uint16) {
	l := int(binary.BigEndian.Uint16(body))
	topic = string(body[2 : 2+l])
	rest := body[2+l:]
	if qos > 0 {
		pid = binary.BigEndian.Uint16(rest)
		rest = rest[2:]
	}
	return topic, rest, pid
}
