package main

import (
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/loopkit/libre3sim/libre3"
)

const (
	readTimeout    = 2 * time.Second
	subscribeGrace = 250 * time.Millisecond
	subscribePoll  = 50 * time.Millisecond
)

// bleNotifier is the part of the adapter library's notifier a link uses.
type bleNotifier interface {
	Write([]byte) (int, error)
	Done() bool
}

// bleLink is one central's connection on a Bluetooth adapter, as the handler
// sees it. It holds what does not depend on the adapter library, so it can be
// tested anywhere.
type bleLink struct {
	central interface{} // the adapter library's central, for matching requests
	addr    string
	hangUp  func() error
	handler libre3.Handler

	mu        sync.Mutex
	notifiers map[libre3.Char]bleNotifier
	reads     map[libre3.Char]chan []byte
	closed    bool
}

func newBLELink(addr string, hangUp func() error) *bleLink {
	return &bleLink{addr: addr, hangUp: hangUp,
		notifiers: map[libre3.Char]bleNotifier{}, reads: map[libre3.Char]chan []byte{}}
}

func (l *bleLink) Addr() string { return l.addr }

func (l *bleLink) notifier(c libre3.Char) (bleNotifier, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n := l.notifiers[c]; n != nil && !n.Done() {
		return n, l.closed
	}
	return nil, l.closed
}

// Notify sends a notification. The adapter library reports a subscription
// from a goroutine of its own, so a write that closely follows a subscription
// can reach the handler first; wait a moment for the subscription to land
// before calling the central unsubscribed.
func (l *bleLink) Notify(c libre3.Char, b []byte) error {
	n, closed := l.notifier(c)
	for waited := time.Duration(0); n == nil && !closed && waited < subscribeGrace; waited += 10 * time.Millisecond {
		time.Sleep(10 * time.Millisecond)
		n, closed = l.notifier(c)
	}
	if closed {
		return errors.New("link closed")
	}
	if n == nil {
		return errors.New("not subscribed")
	}
	log.Printf("%s %s -> %s", l.addr, c, hex.EncodeToString(b))
	_, err := n.Write(b)
	return err
}

// Respond answers the central's read of c, which waits in read.
func (l *bleLink) Respond(c libre3.Char, b []byte) {
	l.mu.Lock()
	ch := l.reads[c]
	delete(l.reads, c)
	l.mu.Unlock()
	if ch != nil {
		ch <- b
	}
}

// read asks the handler for c's value and waits for its Respond.
func (l *bleLink) read(c libre3.Char, timeout time.Duration) ([]byte, bool) {
	ch := make(chan []byte, 1)
	l.mu.Lock()
	l.reads[c] = ch
	l.mu.Unlock()
	log.Printf("%s read %s", l.addr, c)
	l.handler.Read(c)
	select {
	case b := <-ch:
		return b, true
	case <-time.After(timeout):
		l.mu.Lock()
		if l.reads[c] == ch {
			delete(l.reads, c)
		}
		l.mu.Unlock()
		log.Printf("%s read %s: no answer", l.addr, c)
		return nil, false
	}
}

// subscription runs for the life of one subscription: the adapter library
// starts it when the central enables notifications and has no call for the
// central turning them off, so watch the notifier for that.
func (l *bleLink) subscription(c libre3.Char, n bleNotifier) {
	l.mu.Lock()
	l.notifiers[c] = n
	l.mu.Unlock()
	log.Printf("%s %s notifications on", l.addr, c)
	l.handler.Subscribed(c, true)

	for !n.Done() {
		time.Sleep(subscribePoll)
	}
	l.mu.Lock()
	current := l.notifiers[c] == n
	if current {
		delete(l.notifiers, c)
	}
	closed := l.closed
	l.mu.Unlock()
	if current && !closed {
		log.Printf("%s %s notifications off", l.addr, c)
		l.handler.Subscribed(c, false)
	}
}

// Close is the sensor hanging up.
func (l *bleLink) Close() {
	log.Printf("%s: sensor closing the link", l.addr)
	if err := l.hangUp(); err != nil {
		log.Printf("%s: closing the link: %v", l.addr, err)
	}
}

// ended is the adapter reporting the link gone, whoever closed it.
func (l *bleLink) ended() {
	l.mu.Lock()
	already := l.closed
	l.closed = true
	l.mu.Unlock()
	if !already {
		l.handler.Closed()
	}
}

// adapterAddress is the BLE address the NFC scan gives the app (with or
// without colons), in display order: the HCI command's marshalling reverses
// it to little endian. The sensor's addresses are random static ones, so the
// adapter can take one as its own.
func adapterAddress(display string) ([6]byte, error) {
	var a [6]byte
	b, err := hex.DecodeString(strings.ReplaceAll(display, ":", ""))
	if err != nil || len(b) != 6 {
		return a, fmt.Errorf("BLE address %q: want six hex bytes", display)
	}
	if b[0]&0xC0 != 0xC0 {
		return a, fmt.Errorf("BLE address %q is not a random static address", display)
	}
	copy(a[:], b)
	return a, nil
}
