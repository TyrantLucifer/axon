package core

import (
	"testing"
	"time"
)

func TestEventBusPubSubAndWildcard(t *testing.T) {
	bus := NewEventBus()

	sessCh, cancelSess := bus.Subscribe("sess_1", 8)
	defer cancelSess()
	allCh, cancelAll := bus.Subscribe(WildcardSession, 8)
	defer cancelAll()

	ev1 := CanonicalEvent{Seq: 1, SessionID: "sess_1", Type: EventUserMessage, Timestamp: time.Now()}
	ev2 := CanonicalEvent{Seq: 1, SessionID: "sess_2", Type: EventWorkerDelta, Timestamp: time.Now()}

	bus.Publish(ev1)
	bus.Publish(ev2)

	got := <-sessCh
	if got.SessionID != "sess_1" || got.Seq != 1 {
		t.Fatalf("unexpected sess_1 event: %+v", got)
	}

	gotAll1 := <-allCh
	gotAll2 := <-allCh
	if gotAll1.SessionID != "sess_1" || gotAll2.SessionID != "sess_2" {
		t.Fatalf("unexpected wildcard order: %+v, %+v", gotAll1, gotAll2)
	}

	cancelSess()
	if _, open := <-sessCh; open {
		t.Fatalf("expected sessCh to be closed after cancel")
	}
}
