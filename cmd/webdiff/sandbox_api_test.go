package main

import "testing"

// A subscriber that does not read its events loses its stream, and does
// not lose events in silence.
func TestEventHubSlowSubscriber(t *testing.T) {
	var h eventHub[int]
	slow, cancelSlow := h.subscribe()
	defer cancelSlow()
	fast, cancelFast := h.subscribe()
	defer cancelFast()
	for i := range 100 {
		h.publish(i)
		<-fast
	}
	n := 0
	for range slow {
		n++
	}
	if n != cap(slow) {
		t.Errorf("the slow subscriber got %d events before the close, want %d", n, cap(slow))
	}
	h.publish(100)
	select {
	case v, ok := <-fast:
		if !ok || v != 100 {
			t.Errorf("fast subscriber: %d, %v", v, ok)
		}
	default:
		t.Error("the fast subscriber lost an event")
	}
}
