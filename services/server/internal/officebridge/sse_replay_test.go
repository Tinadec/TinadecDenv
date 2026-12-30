package officebridge

import (
	"fmt"
	"testing"
)

func TestSSEReplayReservesLiveCapacity(t *testing.T) {
	svc := sseTestService()
	for i := 1; i <= 10; i++ {
		svc.publishSSETagged("s", "c", "d", "office.chat_delta", i)
		svc.publishSSETagged("different", "other", "", "office.chat_complete", "not visible")
	}
	// An 8-frame history and 2 live slots must not truncate replay to two
	// frames or close the stream if completion races the first read.
	ch, closeSub := svc.SubscribeEventsForSpacesWithOptions(SSESubscribeOptions{SpaceIDs: []string{"s"}, LastEventID: "evt_s_1"})
	defer closeSub()
	svc.publishSSETagged("s", "c", "d", "office.chat_complete", 11)
	svc.publishSSETagged("s", "c", "d", "office.chat_complete", 12)
	if n := len(ch); n != 10 {
		t.Fatalf("queued %d frames, want 8 retained and 2 live", n)
	}
	for i := 3; i <= 12; i++ {
		ev := <-ch
		if ev.SpaceID != "s" || ev.Sequence != int64(i) || ev.Data != i {
			t.Fatalf("sequence %d: %+v", i, ev)
		}
	}
	svc.publishSSETagged("s", "c", "d", "office.chat_complete", 13)
	if ev, ok := <-ch; !ok || ev.Sequence != 13 {
		t.Fatal("subscriber was evicted during replay")
	}
}

func TestSSEReplayScopesCursorsAndBoundsLegacyMultiSpace(t *testing.T) {
	svc := sseTestService()
	allowed := []string{"one", "two", "three", "four"}
	for _, space := range append(allowed, "unrelated") {
		for i := 1; i <= 15; i++ {
			svc.publishSSETagged(space, "", "", "event", i)
		}
	}
	for _, tc := range []struct {
		id    string
		count int
	}{
		{"", 0}, {"evt_unrelated_12", 0}, {"evt_one_0", 0}, {"evt_one_15", 0}, {"evt_one_11", 4}, {"1", 8},
	} {
		t.Run(fmt.Sprintf("cursor_%s", tc.id), func(t *testing.T) {
			ch, cancel := svc.SubscribeEventsForSpacesWithOptions(SSESubscribeOptions{SpaceIDs: allowed, LastEventID: tc.id})
			defer cancel()
			if n := len(ch); n != tc.count {
				t.Fatalf("got %d events, expected %d", n, tc.count)
			}
			if cap(ch) > svc.cfg.SSEReplayBufferSize+svc.cfg.SSESubscriberBuffer {
				t.Fatalf("unbounded buffer %d", cap(ch))
			}
			for len(ch) > 0 {
				ev := <-ch
				if ev.SpaceID == "unrelated" || ev.Sequence <= 1 {
					t.Fatal(ev)
				}
				if tc.id == "evt_one_11" && (ev.SpaceID != "one" || ev.Sequence <= 11) {
					t.Fatal(ev)
				}
			}
		})
	}
}

func TestSSEReplayEvictionDiscardsQueuedFrames(t *testing.T) {
	for _, mode := range []string{"session", "user"} {
		t.Run(mode, func(t *testing.T) {
			svc := sseTestService()
			for i := 1; i <= 4; i++ {
				svc.publishSSETagged("s", "c", "d", "event", i)
			}
			sub := SSESubscribeOptions{SpaceIDs: []string{"s"}, UserID: "u", SessionID: "ss", LastEventID: "evt_s_1"}
			ch, cancel := svc.SubscribeEventsForSpacesWithOptions(sub)
			defer cancel()
			other, stop := svc.SubscribeEventsForSpacesWithOptions(SSESubscribeOptions{SpaceIDs: []string{"s"}, UserID: "two", SessionID: "ss2"})
			defer stop()
			svc.publishSSETagged("s", "c", "d", "event", 5)
			if mode == "session" {
				svc.EvictSSESession("ss")
			} else {
				svc.EvictSSEUser("u")
			}
			select {
			case _, ok := <-ch:
				if ok {
					t.Fatal("pending frames must be discarded on explicit eviction")
				}
			default:
				t.Fatal("evicted subscription did not close")
			}
			if ev := <-other; ev.Sequence != 5 {
				t.Fatal("unrelated subscription affected")
			}
		})
	}
}
