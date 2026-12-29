package officebridge

import (
	"context"
	"errors"
	"testing"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

type replyWriter struct {
	store.Store
	err    error
	dedup  bool
	writes int
	text   string
}

func (w *replyWriter) InsertMessageIdempotent(ctx context.Context, msg store.MessageRecord, _ []string) (protocol.MessageDto, bool, error) {
	w.writes++
	w.text = msg.BodyText
	if err := ctx.Err(); err != nil {
		return protocol.MessageDto{}, false, err
	}
	if w.err != nil {
		return protocol.MessageDto{}, false, w.err
	}
	return protocol.MessageDto{ID: "saved", BodyText: msg.BodyText}, w.dedup, nil
}

func (w *replyWriter) InsertDmMessageIdempotent(_ context.Context, msg store.DMMessageRecord) (protocol.DmMessageDto, bool, error) {
	w.writes++
	if w.err != nil {
		return protocol.DmMessageDto{}, false, w.err
	}
	return protocol.DmMessageDto{ID: "dm_saved"}, w.dedup, nil
}

func replyFixture(t testing.TB, conversation string, writer *replyWriter) (*Service, *nodeConn, *activeDispatch) {
	t.Helper()
	nc := &nodeConn{nodeID: "node", spaceID: "space"}
	svc := &Service{
		cfg:      Config{AppStore: writer, Clock: func() int64 { return 1795762800000 }},
		spaceSeq: make(map[string]int64), spaceReplay: make(map[string][]SSEEvent),
	}
	d := &activeDispatch{nodeID: nc.nodeID, spaceID: nc.spaceID, channelID: "channel", conversationID: conversation,
		dispatchID: "dispatch", topicID: "topic", companionID: "cmp", companionName: "agent"}
	svc.dispatches = map[string]*activeDispatch{d.dispatchID: d}
	svc.trackedRecruitments = make(map[string]trackedRecruitmentEvent)
	return svc, nc, d
}

func TestChatReplyWriteFailureEndsWithError(t *testing.T) {
	for _, tt := range []struct {
		name, conversation, text string
		err                      error
	}{
		{"group", "team", "content", errors.New("database detail")},
		{"direct", "dm_123", "content", store.ErrPayloadTooLarge},
		{"card only", "team", "", errors.New("database detail")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := &replyWriter{err: tt.err}
			svc, nc, d := replyFixture(t, tt.conversation, w)
			d.recruitmentEvents = []RecruitmentCardDto{{EventID: "event"}}
			svc.SetMessagePersistedHook(func(context.Context, protocol.MessageDto) { t.Fatal("unsaved message delivered") })
			p := ChatCompletePayload{DispatchID: d.dispatchID, Text: tt.text}
			svc.handleChatComplete(t.Context(), nc, p)
			svc.handleChatComplete(t.Context(), nc, p)
			events := svc.spaceReplay[nc.spaceID]
			if w.writes != 1 || len(events) != 1 || events[0].Event != "office.chat_error" {
				t.Fatalf("expected one write and an error, got %d writes and %+v", w.writes, events)
			}
			got, ok := events[0].Data.(ChatErrorPayload)
			if !ok || got.DispatchID != d.dispatchID || got.ConversationID != d.conversationID || got.TopicID != d.topicID ||
				got.CompanionID != d.companionID || got.Code != "reply_persistence_failed" || got.Message == "" || got.Message == tt.err.Error() {
				t.Fatalf("bad error payload: %+v", got)
			}
			if len(svc.trackedRecruitments) != 0 {
				t.Fatal("unsaved recruitment was registered for later edits")
			}
		})
	}
}

func TestChatReplyDuplicateDoesNotRepeatDelivery(t *testing.T) {
	for _, dedup := range []bool{false, true} {
		w := &replyWriter{dedup: dedup}
		svc, nc, d := replyFixture(t, "team", w)
		hooks := 0
		svc.SetMessagePersistedHook(func(context.Context, protocol.MessageDto) { hooks++ })
		svc.handleChatComplete(t.Context(), nc, ChatCompletePayload{DispatchID: d.dispatchID, Text: "content"})
		events := svc.spaceReplay[nc.spaceID]
		if w.writes != 1 || len(events) != 1 || events[0].Event != "office.chat_complete" {
			t.Fatalf("missing successful receipt: %+v", events)
		}
		if (dedup && hooks != 0) || (!dedup && hooks != 1) {
			t.Fatalf("dedup=%t: %d external deliveries", dedup, hooks)
		}
	}
}

func TestChatReplySurvivesDisconnectAfterReceivingComplete(t *testing.T) {
	w := &replyWriter{}
	svc, nc, d := replyFixture(t, "team", w)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	svc.handleChatComplete(ctx, nc, ChatCompletePayload{DispatchID: d.dispatchID, Text: "delivered"})
	events := svc.spaceReplay[nc.spaceID]
	if len(events) != 1 || events[0].Event != "office.chat_complete" || events[0].Data.(map[string]any)["message_id"] != "saved" {
		t.Fatalf("lost accepted reply: %+v", events)
	}
}
