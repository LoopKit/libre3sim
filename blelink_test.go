package main

import (
	"sync"
	"testing"
	"time"

	"github.com/loopkit/libre3sim/libre3"
)

type fakeNotifier struct {
	mu   sync.Mutex
	sent [][]byte
	done bool
}

func (n *fakeNotifier) Write(b []byte) (int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sent = append(n.sent, append([]byte(nil), b...))
	return len(b), nil
}

func (n *fakeNotifier) Done() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.done
}

func (n *fakeNotifier) stop() {
	n.mu.Lock()
	n.done = true
	n.mu.Unlock()
}

// fakeHandler records what the link tells the sensor's side.
type fakeHandler struct {
	link   *bleLink
	answer []byte // nil: never answer a read

	mu     sync.Mutex
	events []string
}

func (h *fakeHandler) note(s string) {
	h.mu.Lock()
	h.events = append(h.events, s)
	h.mu.Unlock()
}

func (h *fakeHandler) seen() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.events...)
}

func (h *fakeHandler) Write(c libre3.Char, data []byte) { h.note("write " + c.String()) }
func (h *fakeHandler) Subscribed(c libre3.Char, on bool) {
	if on {
		h.note("on " + c.String())
	} else {
		h.note("off " + c.String())
	}
}
func (h *fakeHandler) Read(c libre3.Char) {
	h.note("read " + c.String())
	if h.answer != nil {
		go h.link.Respond(c, h.answer)
	}
}
func (h *fakeHandler) Closed() { h.note("closed") }

func newTestLink(answer []byte) (*bleLink, *fakeHandler) {
	l := newBLELink("C0:00:00:00:00:01", func() error { return nil })
	h := &fakeHandler{link: l, answer: answer}
	l.handler = h
	return l, h
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestNotifyWaitsForASubscriptionThatIsLanding(t *testing.T) {
	l, _ := newTestLink(nil)
	n := &fakeNotifier{}
	go func() {
		time.Sleep(60 * time.Millisecond)
		l.subscription(libre3.CharCommand, n)
	}()
	if err := l.Notify(libre3.CharCommand, []byte{1, 2}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	if len(n.sent) != 1 {
		t.Fatalf("sent %d notifications, want 1", len(n.sent))
	}
	n.stop()
}

func TestNotifyFailsWhenNotSubscribedOrClosed(t *testing.T) {
	l, h := newTestLink(nil)
	start := time.Now()
	if err := l.Notify(libre3.CharGlucose, []byte{1}); err == nil || err.Error() != "not subscribed" {
		t.Fatalf("Notify = %v, want not subscribed", err)
	}
	if waited := time.Since(start); waited < subscribeGrace {
		t.Fatalf("gave up after %v, before the grace of %v", waited, subscribeGrace)
	}
	l.ended()
	if err := l.Notify(libre3.CharGlucose, []byte{1}); err == nil || err.Error() != "link closed" {
		t.Fatalf("Notify after the link ended = %v, want link closed", err)
	}
	l.ended()
	if got := h.seen(); len(got) != 1 || got[0] != "closed" {
		t.Fatalf("handler saw %v, want one closed", got)
	}
}

func TestSubscriptionReportsOnThenOff(t *testing.T) {
	l, h := newTestLink(nil)
	n := &fakeNotifier{}
	finished := make(chan struct{})
	go func() { l.subscription(libre3.CharPatchStatus, n); close(finished) }()
	waitFor(t, "the subscription", func() bool { return len(h.seen()) == 1 })
	n.stop() // the central turned notifications off
	<-finished
	got := h.seen()
	if len(got) != 2 || got[0] != "on patchStatus" || got[1] != "off patchStatus" {
		t.Fatalf("handler saw %v", got)
	}
	if err := l.Notify(libre3.CharPatchStatus, []byte{1}); err == nil {
		t.Fatalf("Notify after unsubscribing succeeded")
	}
}

func TestSubscriptionSaysNothingAfterTheLinkEnds(t *testing.T) {
	l, h := newTestLink(nil)
	n := &fakeNotifier{}
	finished := make(chan struct{})
	go func() { l.subscription(libre3.CharGlucose, n); close(finished) }()
	waitFor(t, "the subscription", func() bool { return len(h.seen()) == 1 })
	l.ended()
	n.stop() // the adapter library stops every notifier at a disconnect
	<-finished
	got := h.seen()
	if len(got) != 2 || got[1] != "closed" {
		t.Fatalf("handler saw %v, want on then closed", got)
	}
}

func TestResubscribingReplacesTheNotifier(t *testing.T) {
	l, h := newTestLink(nil)
	first, second := &fakeNotifier{}, &fakeNotifier{}
	done1 := make(chan struct{})
	go func() { l.subscription(libre3.CharClinical, first); close(done1) }()
	waitFor(t, "the first subscription", func() bool { return len(h.seen()) == 1 })
	first.stop()
	<-done1
	go l.subscription(libre3.CharClinical, second)
	waitFor(t, "the second subscription", func() bool { return len(h.seen()) == 3 })
	if err := l.Notify(libre3.CharClinical, []byte{9}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	if len(first.sent) != 0 || len(second.sent) != 1 {
		t.Fatalf("first got %d, second got %d", len(first.sent), len(second.sent))
	}
	second.stop()
}

func TestReadWaitsForTheHandlersAnswer(t *testing.T) {
	l, _ := newTestLink([]byte{0xAA, 0xBB})
	b, ok := l.read(libre3.CharPatchStatus, time.Second)
	if !ok || len(b) != 2 || b[0] != 0xAA {
		t.Fatalf("read = %x, %v", b, ok)
	}
}

func TestReadTimesOutWithoutAnAnswer(t *testing.T) {
	l, _ := newTestLink(nil)
	if _, ok := l.read(libre3.CharPatchStatus, 30*time.Millisecond); ok {
		t.Fatalf("read succeeded with no answer")
	}
	l.Respond(libre3.CharPatchStatus, []byte{1}) // a late answer goes nowhere and must not block
}

func TestAdapterAddress(t *testing.T) {
	a, err := adapterAddress("E464476E2CFE")
	if err != nil {
		t.Fatal(err)
	}
	if want := [6]byte{0xFE, 0x2C, 0x6E, 0x47, 0x64, 0xE4}; a != want {
		t.Fatalf("address %x, want %x", a, want)
	}
	if b, err := adapterAddress("E4:64:47:6E:2C:FE"); err != nil || b != a {
		t.Fatalf("with colons: %x, %v", b, err)
	}
	if _, err := adapterAddress("2464476E2CFE"); err == nil {
		t.Fatalf("accepted an address that is not random static")
	}
	if _, err := adapterAddress("E464"); err == nil {
		t.Fatalf("accepted a short address")
	}
}
