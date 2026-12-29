package officebridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"tinadec.dev/denv/server/internal/protocol"
)

func sseTestService() *Service {
	return &Service{
		cfg:         Config{Clock: func() int64 { return 123 }, SSESubscriberBuffer: 2, SSEReplayBufferSize: 8},
		subscribers: make(map[int64]*sseSubscriber),
		spaceSeq:    make(map[string]int64), spaceReplay: make(map[string][]SSEEvent),
	}
}

type countedPayload struct{ calls atomic.Int32 }

func (p *countedPayload) MarshalJSON() ([]byte, error) {
	p.calls.Add(1)
	return []byte(`{"sequence":-1,"space_id":"wrong","conversation_id":"wrong","dispatch_id":"wrong","event_id":"wrong","ts":0,"part":{"offset":9007199254740993}}`), nil
}

func TestPublishedSSEEncodesOnceForConcurrentReaders(t *testing.T) {
	svc := sseTestService()
	const n = 24
	channels := make([]<-chan SSEEvent, n)
	var outputs [n]bytes.Buffer
	for i := range channels {
		ch, cancel := svc.SubscribeEventsForSpacesWithOptions(SSESubscribeOptions{SpaceIDs: []string{"s"}})
		t.Cleanup(cancel)
		channels[i] = ch
	}
	payload := new(countedPayload)
	svc.publishSSETagged("s", "c", "d", "office.chat_delta", payload)
	if payload.calls.Load() != 0 {
		t.Fatal("must not marshal on the publisher's lock")
	}
	var wg sync.WaitGroup
	for i, ch := range channels {
		ev := <-ch
		if ev.Data != payload {
			t.Fatal("lost original typed payload")
		}
		wg.Go(func() {
			if err := WriteSSEEvent(&outputs[i], ev); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := payload.calls.Load(); n != 1 {
		t.Errorf("payload encoded %d times, want one encoding shared between readers", n)
	}
	first := outputs[0].String()
	for i := 1; i < n; i++ {
		if outputs[i].String() != first {
			t.Fatalf("mismatched frame %d", i)
		}
	}
	const prefix = "id: evt_s_1\nevent: office.chat_delta\ndata: "
	if !strings.HasPrefix(first, prefix) || !strings.HasSuffix(first, "\n\n") {
		t.Fatal(first)
	}
	var event map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimPrefix(first, prefix)), &event); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"sequence": "1", "space_id": `"s"`, "event_id": `"evt_s_1"`, "ts": "123", "conversation_id": `"c"`, "dispatch_id": `"d"`, "part": `{"offset":9007199254740993}`} {
		if string(event[k]) != want {
			t.Errorf("%s=%s, want %s", k, event[k], want)
		}
	}
}

func TestPublishedSSEPayloadTagsAndFallbacks(t *testing.T) {
	original := map[string]any{"space_id": "wrong", "dispatch_id": "wrong", "value": int64(9007199254740993)}
	for _, tc := range []struct {
		input     any
		key, want string
	}{
		{ChatDeltaPayload{DispatchID: "wrong", ConversationID: "wrong", Delta: "x\ny", Seq: 12}, "delta", `"x\ny"`},
		{protocol.SessionDeltaPayload{DispatchID: "wrong", Seq: 9007199254740993}, "seq", "9007199254740993"},
		{original, "value", "9007199254740993"},
		{map[string]any(nil), "payload", "null"},
		{[]int{42}, "payload", "[42]"},
	} {
		ev := SSEEvent{SpaceID: "s", ConversationID: "c", DispatchID: "d", Data: tc.input}
		raw, err := MarshalSSEEventData(ev)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if string(got[tc.key]) != tc.want || string(got["space_id"]) != `"s"` || string(got["conversation_id"]) != `"c"` || string(got["dispatch_id"]) != `"d"` {
			t.Errorf("unexpected encoding for %T: %s", tc.input, raw)
		}
	}
	if original["space_id"] != "wrong" || original["dispatch_id"] != "wrong" {
		t.Fatal("mutated source map")
	}
}

type shortSSEWriter struct{}

func (shortSSEWriter) Write([]byte) (int, error) { return 0, nil }

func TestPublishedSSEWriteFailureDoesNotPoisonOtherStreams(t *testing.T) {
	svc := sseTestService()
	ch, stop := svc.SubscribeEventsForSpaces([]string{"s"})
	defer stop()
	svc.publishSSETagged("s", "c", "d", "test", map[string]any{"x": 42})
	ev := <-ch
	if err := WriteSSEEvent(shortSSEWriter{}, ev); err != io.ErrShortWrite {
		t.Fatalf("short write returned %v", err)
	}
	var buf bytes.Buffer
	if err := WriteSSEEvent(&buf, ev); err != nil || !strings.Contains(buf.String(), `"x":42`) {
		t.Fatalf("second writer: %v %s", err, buf.String())
	}
	if svc.spaceReplay["s"][0].frame != nil {
		t.Fatal("retained encoded bytes in replay")
	}
	bad := SSEEvent{Data: make(chan int), frame: new(liveSSEFrame)}
	if WriteSSEEvent(io.Discard, bad) == nil || WriteSSEEvent(io.Discard, bad) == nil {
		t.Fatal("encoding error must reach all readers")
	}
}

func BenchmarkPublishedSSEFrame(b *testing.B) {
	for _, n := range []int{1, 32, 512} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			svc := sseTestService()
			channels := make([]<-chan SSEEvent, n)
			for i := range channels {
				ch, cancel := svc.SubscribeEventsForSpacesWithOptions(SSESubscribeOptions{SpaceIDs: []string{"s"}})
				b.Cleanup(cancel)
				channels[i] = ch
			}
			data := ChatDeltaPayload{ConversationID: "c", DispatchID: "d", Delta: strings.Repeat("x", 512), CompanionID: "p", Seq: 123}
			b.ReportAllocs()
			for b.Loop() {
				svc.publishSSETagged("s", "c", "d", "office.chat_delta", data)
				for _, ch := range channels {
					if err := WriteSSEEvent(io.Discard, <-ch); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
