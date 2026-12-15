package e2e

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// broker is a minimal MQTT 3.1.1 broker for the end-to-end tests. It speaks
// just enough of the protocol for paho: CONNECT, SUBSCRIBE with exact topics,
// PUBLISH at QoS 0 and 1, PINGREQ, UNSUBSCRIBE and DISCONNECT. It keeps
// retained messages, also across Stop and Start, like a broker with
// persistence. Messages that clients publish are handed to onPublish, which
// is how the fake devices see heatctl's commands.
type broker struct {
	t    *testing.T
	addr string

	mu        sync.Mutex
	ln        net.Listener
	conns     map[*brokerConn]bool
	retained  map[string][]byte
	subs      map[string]int // topic: subscribe count since the last Start
	connects  int            // successful CONNECTs, over the broker's life
	onPublish func(topic string, payload []byte)
}

type brokerConn struct {
	c    net.Conn
	mu   sync.Mutex // serializes writes
	subs map[string]bool
}

func newBroker(t *testing.T) *broker {
	t.Helper()
	b := &broker{t: t, retained: map[string][]byte{}, conns: map[*brokerConn]bool{}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b.addr = ln.Addr().String()
	b.serve(ln)
	t.Cleanup(b.Stop)
	return b
}

// URL is the broker address in the form the configuration takes.
func (b *broker) URL() string { return "tcp://" + b.addr }

func (b *broker) serve(ln net.Listener) {
	b.mu.Lock()
	b.ln = ln
	b.subs = map[string]int{}
	b.mu.Unlock()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			bc := &brokerConn{c: c, subs: map[string]bool{}}
			b.mu.Lock()
			b.conns[bc] = true
			b.mu.Unlock()
			go b.handle(bc)
		}
	}()
}

// Stop closes the listener and every connection, as a broker that goes away.
func (b *broker) Stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ln != nil {
		b.ln.Close()
		b.ln = nil
	}
	for bc := range b.conns {
		bc.c.Close()
		delete(b.conns, bc)
	}
}

// Start listens again on the same address, as a broker that comes back.
func (b *broker) Start() {
	var ln net.Listener
	var err error
	for range 50 { // the port may take a moment to be free again
		if ln, err = net.Listen("tcp", b.addr); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		b.t.Fatalf("broker restart: %v", err)
	}
	b.serve(ln)
}

// Publish sends a message as a device would. A retained message is also kept
// for later subscribers.
func (b *broker) Publish(topic, payload string, retain bool) {
	b.mu.Lock()
	if retain {
		b.retained[topic] = []byte(payload)
	}
	var targets []*brokerConn
	for bc := range b.conns {
		if bc.subs[topic] {
			targets = append(targets, bc)
		}
	}
	b.mu.Unlock()
	for _, bc := range targets {
		bc.write(publishPacket(topic, []byte(payload), false))
	}
}

// Subscribed reports whether a client has subscribed to topic since the
// broker last started.
func (b *broker) Subscribed(topic string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.subs[topic] > 0
}

// Connects is the number of successful client connections so far.
func (b *broker) Connects() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.connects
}

func (b *broker) handle(bc *brokerConn) {
	defer func() {
		bc.c.Close()
		b.mu.Lock()
		delete(b.conns, bc)
		b.mu.Unlock()
	}()
	r := bufio.NewReader(bc.c)
	for {
		header, body, err := readPacket(r)
		if err != nil {
			return
		}
		switch header >> 4 {
		case 1: // CONNECT
			b.mu.Lock()
			b.connects++
			b.mu.Unlock()
			bc.write([]byte{0x20, 2, 0, 0})
		case 3: // PUBLISH
			qos := (header >> 1) & 3
			topic, rest, err := readString(body)
			if err != nil {
				return
			}
			if qos > 0 {
				if len(rest) < 2 {
					return
				}
				bc.write([]byte{0x40, 2, rest[0], rest[1]})
				rest = rest[2:]
			}
			if header&1 == 1 {
				b.mu.Lock()
				b.retained[topic] = append([]byte(nil), rest...)
				b.mu.Unlock()
			}
			b.mu.Lock()
			onPublish := b.onPublish
			b.mu.Unlock()
			if onPublish != nil {
				onPublish(topic, rest)
			}
		case 8: // SUBSCRIBE
			if len(body) < 2 {
				return
			}
			id, rest := body[:2], body[2:]
			var topics []string
			var granted []byte
			for len(rest) > 0 {
				topic, tail, err := readString(rest)
				if err != nil || len(tail) < 1 {
					return
				}
				topics = append(topics, topic)
				granted = append(granted, 0)
				rest = tail[1:]
			}
			b.mu.Lock()
			var retained [][]byte
			for _, topic := range topics {
				bc.subs[topic] = true
				b.subs[topic]++
				if p, ok := b.retained[topic]; ok {
					retained = append(retained, publishPacket(topic, p, true))
				}
			}
			b.mu.Unlock()
			bc.write(packet(0x90, append(append([]byte(nil), id...), granted...)))
			for _, p := range retained {
				bc.write(p)
			}
		case 10: // UNSUBSCRIBE
			if len(body) < 2 {
				return
			}
			bc.write([]byte{0xB0, 2, body[0], body[1]})
		case 12: // PINGREQ
			bc.write([]byte{0xD0, 0})
		case 14: // DISCONNECT
			return
		}
	}
}

func (bc *brokerConn) write(p []byte) {
	bc.mu.Lock()
	defer bc.mu.Unlock()
	_ = bc.c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, _ = bc.c.Write(p)
}

func readPacket(r *bufio.Reader) (byte, []byte, error) {
	header, err := r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	length, mult := 0, 1
	for i := 0; ; i++ {
		if i == 4 {
			return 0, nil, errors.New("bad remaining length")
		}
		d, err := r.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		length += int(d&0x7F) * mult
		mult *= 128
		if d&0x80 == 0 {
			break
		}
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, nil, err
	}
	return header, body, nil
}

func readString(b []byte) (string, []byte, error) {
	if len(b) < 2 {
		return "", nil, errors.New("short string")
	}
	n := int(binary.BigEndian.Uint16(b))
	if len(b) < 2+n {
		return "", nil, errors.New("short string")
	}
	return string(b[2 : 2+n]), b[2+n:], nil
}

// publishPacket is a QoS 0 PUBLISH.
func publishPacket(topic string, payload []byte, retain bool) []byte {
	header := byte(0x30)
	if retain {
		header |= 1
	}
	body := binary.BigEndian.AppendUint16(nil, uint16(len(topic)))
	body = append(body, topic...)
	body = append(body, payload...)
	return packet(header, body)
}

func packet(header byte, body []byte) []byte {
	out := []byte{header}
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
