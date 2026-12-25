package shared_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/gateway"
	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/protocol"
)

func TestPhase2AroundSeqClientMsgIDConflictNotificationPrefAndInbox(t *testing.T) {
	srv, ts, ownerTok, _, ownerID := buildTestSelfhostForBlobIM(t, protocol.HostModeSelfhost)

	// Register bob
	regBody, _ := json.Marshal(map[string]any{
		"handle":       "bob_p2",
		"email":        "bob_p2@test.local",
		"display_name": "Bob P2",
		"password":     "Passw0rd!123",
	})
	rResp, err := http.Post(ts.URL+"/api/v1/auth/register", "application/json", bytes.NewReader(regBody))
	if err != nil {
		t.Fatalf("register bob: %v", err)
	}
	var bobAuth struct {
		AccessToken string `json:"access_token"`
		User        struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	_ = json.NewDecoder(rResp.Body).Decode(&bobAuth)
	_ = rResp.Body.Close()

	// Get default conversation
	cReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/conversations", nil)
	cReq.Header.Set("Authorization", "Bearer "+ownerTok)
	cResp, _ := http.DefaultClient.Do(cReq)
	var convList struct {
		Items []protocol.ConversationDto `json:"items"`
	}
	_ = json.NewDecoder(cResp.Body).Decode(&convList)
	_ = cResp.Body.Close()
	convID := convList.Items[0].ID

	// 1. Mandatory client_msg_id: empty -> 400, invalid chars -> 400
	st, _, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/messages", ownerTok, nil, map[string]any{
		"body_text": "missing client_msg_id",
	})
	if st != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty client_msg_id, got %d", st)
	}
	st, _, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/messages", ownerTok, nil, map[string]any{
		"client_msg_id": "bad id with spaces!",
		"body_text":     "bad id",
	})
	if st != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid client_msg_id, got %d", st)
	}

	// 2. Idempotency digest check: same digest -> 200 OK; different body -> 409 Conflict!
	st, body1, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/messages", ownerTok, nil, map[string]any{
		"client_msg_id": "cmsg_idemp_1",
		"body_text":     "Original message 1",
	})
	if st != http.StatusCreated {
		t.Fatalf("expected 201, got %d %s", st, string(body1))
	}
	var m1 protocol.MessageDto
	_ = json.Unmarshal(body1, &m1)

	st, bodyDup, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/messages", ownerTok, nil, map[string]any{
		"client_msg_id": "cmsg_idemp_1",
		"body_text":     "Original message 1",
	})
	if st != http.StatusOK {
		t.Fatalf("expected 200 for matching digest retry, got %d %s", st, string(bodyDup))
	}

	st, bodyConflict, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/messages", ownerTok, nil, map[string]any{
		"client_msg_id": "cmsg_idemp_1",
		"body_text":     "Tampered different content!",
	})
	if st != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for mismatching digest on same client_msg_id, got %d %s", st, string(bodyConflict))
	}

	// 3. Populate 10 messages & test around_seq mutual exclusion + window + recalled status
	var msgs []protocol.MessageDto
	msgs = append(msgs, m1)
	for i := 2; i <= 10; i++ {
		st, b, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/messages", ownerTok, nil, map[string]any{
			"client_msg_id": fmt.Sprintf("cmsg_seq_%d", i),
			"body_text":     fmt.Sprintf("Message number %d", i),
		})
		if st != http.StatusCreated {
			t.Fatalf("send %d failed: %d", i, st)
		}
		var dto protocol.MessageDto
		_ = json.Unmarshal(b, &dto)
		msgs = append(msgs, dto)
	}

	// Mutual exclusion: around_seq + after_seq -> 400
	st, _, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations/"+convID+"/messages?around_seq=5&after_seq=1", ownerTok, nil, nil)
	if st != http.StatusBadRequest {
		t.Fatalf("expected 400 for around_seq + after_seq, got %d", st)
	}
	// Invalid around_seq=0 -> 400
	st, _, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations/"+convID+"/messages?around_seq=0", ownerTok, nil, nil)
	if st != http.StatusBadRequest {
		t.Fatalf("expected 400 for around_seq=0, got %d", st)
	}

	// Valid around_seq=5&limit=4 -> strictly ordered ASC, has_more_before=true, has_more_after=true, target_status=found
	st, aroundRaw, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations/"+convID+"/messages?around_seq=5&limit=4", ownerTok, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("around_seq failed: %d %s", st, string(aroundRaw))
	}
	var aroundPage protocol.MessagesPageResponse
	_ = json.Unmarshal(aroundRaw, &aroundPage)
	if len(aroundPage.Items) != 4 || aroundPage.HasMoreBefore == nil || !*aroundPage.HasMoreBefore ||
		aroundPage.HasMoreAfter == nil || !*aroundPage.HasMoreAfter ||
		aroundPage.TargetStatus == nil || *aroundPage.TargetStatus != "found" {
		t.Fatalf("unexpected around_seq page: %+v", aroundPage)
	}
	for i := 1; i < len(aroundPage.Items); i++ {
		if aroundPage.Items[i].Seq <= aroundPage.Items[i-1].Seq {
			t.Fatalf("messages not strictly ordered ASC by seq: %+v", aroundPage.Items)
		}
	}

	// Recall msg #5 -> around_seq=5 reports target_status="recalled"
	st, _, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/messages/"+msgs[4].ID+"/recall", ownerTok, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("recall failed: %d", st)
	}
	st, recalledAroundRaw, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations/"+convID+"/messages?around_seq=5&limit=4", ownerTok, nil, nil)
	var recalledPage protocol.MessagesPageResponse
	_ = json.Unmarshal(recalledAroundRaw, &recalledPage)
	if recalledPage.TargetStatus == nil || *recalledPage.TargetStatus != "recalled" {
		t.Fatalf("expected target_status=recalled, got %+v", recalledPage.TargetStatus)
	}

	// 4. Unified Inbox: mention + reply + task + recalled/muted filtering + idempotent mark read
	// Bob mentions owner & replies to owner's msg #1
	st, mentionRaw, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/messages", bobAuth.AccessToken, nil, map[string]any{
		"client_msg_id": "cmsg_bob_mention_1",
		"body_text":     "Hey @owner please inspect this PR",
		"mentions":      []map[string]any{{"kind": "user", "id": ownerID}},
	})
	if st != http.StatusCreated {
		t.Fatalf("bob mention failed: %d %s", st, string(mentionRaw))
	}
	var mentionMsg protocol.MessageDto
	_ = json.Unmarshal(mentionRaw, &mentionMsg)

	st, replyRaw, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/messages", bobAuth.AccessToken, nil, map[string]any{
		"client_msg_id": "cmsg_bob_reply_1",
		"reply_to_id":   m1.ID,
		"body_text":     "Replying directly to your first message",
	})
	if st != http.StatusCreated {
		t.Fatalf("bob reply failed: %d %s", st, string(replyRaw))
	}
	var replyMsg protocol.MessageDto
	_ = json.Unmarshal(replyRaw, &replyMsg)

	// Query owner's inbox
	st, inboxRaw, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/inbox", ownerTok, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("GET /api/v1/inbox failed: %d %s", st, string(inboxRaw))
	}
	var inboxResp im.InboxResponse
	_ = json.Unmarshal(inboxRaw, &inboxResp)
	if inboxResp.UnreadCount < 2 || inboxResp.CountsByCategory["mentions"] != 1 || inboxResp.CountsByCategory["replies"] != 1 {
		t.Fatalf("unexpected inbox counts: %+v", inboxResp)
	}

	// A cursor must not repeat or skip a row even when both timestamps are identical.
	var first, second im.InboxResponse
	st, page, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/inbox?limit=1&unread_only=true", ownerTok, nil, nil)
	if st != http.StatusOK || json.Unmarshal(page, &first) != nil || len(first.Items) != 1 || first.NextCursor == "" {
		t.Fatalf("expected an unread page with a cursor: %d %s", st, page)
	}
	st, page, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/inbox?limit=1&unread_only=true&cursor="+first.NextCursor, ownerTok, nil, nil)
	if st != http.StatusOK || json.Unmarshal(page, &second) != nil || len(second.Items) != 1 || first.Items[0].ItemID == second.Items[0].ItemID {
		t.Fatalf("unexpected second page: %d %s", st, page)
	}
	for _, item := range []im.InboxItemDto{first.Items[0], second.Items[0]} {
		if item.ConversationID != convID || (item.MessageID != mentionMsg.ID || item.MessageSeq != mentionMsg.Seq) &&
			(item.MessageID != replyMsg.ID || item.MessageSeq != replyMsg.Seq) {
			t.Fatalf("missing message target: %+v", item)
		}
	}
	st, invalid, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/inbox/read", ownerTok, nil, map[string]any{
		"mark_all": true, "category": "tasks", "item_ids": []string{"mention:" + mentionMsg.ID},
	})
	if st != http.StatusBadRequest {
		t.Fatalf("ambiguous category and item selection should be rejected: %d %s", st, invalid)
	}
	st, bulk, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/inbox/read", ownerTok, nil, map[string]any{
		"mark_all": true, "category": "replies",
	})
	if st != http.StatusOK || !strings.Contains(string(bulk), `"marked_count":1`) {
		t.Fatalf("category read failed: %d %s", st, bulk)
	}
	var remaining im.InboxResponse
	st, page, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/inbox?filter=replies&unread_only=true", ownerTok, nil, nil)
	if st != http.StatusOK || json.Unmarshal(page, &remaining) != nil || len(remaining.Items) != 0 ||
		remaining.CountsByCategory["mentions"] != 1 || remaining.UnreadCount != inboxResp.UnreadCount-1 {
		t.Fatalf("category read changed unrelated counts: %d %s", st, page)
	}

	// Idempotent mark read
	itemID := "mention:" + mentionMsg.ID
	st, mr1, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/inbox/read", ownerTok, nil, map[string]any{
		"item_ids": []string{itemID},
	})
	if st != http.StatusOK || !strings.Contains(string(mr1), `"marked_count":1`) {
		t.Fatalf("first mark read failed: %d %s", st, string(mr1))
	}
	st, mr2, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/inbox/read", ownerTok, nil, map[string]any{
		"item_ids": []string{itemID},
	})
	if st != http.StatusOK || !strings.Contains(string(mr2), `"marked_count":0`) {
		t.Fatalf("second idempotent mark read expected marked_count=0: %d %s", st, string(mr2))
	}

	// 5. Notification Pref ("muted"): suppresses inbox items & mention_unread!
	st, prefRaw, _ := doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/conversations/"+convID+"/notification-pref", ownerTok, nil, map[string]any{
		"preference": "muted",
	})
	if st != http.StatusOK || !strings.Contains(string(prefRaw), `"muted":true`) {
		t.Fatalf("PUT notification-pref muted failed: %d %s", st, string(prefRaw))
	}

	// Bob mentions owner again while muted -> mention_unread MUST stay 0 and inbox MUST filter muted conversation!
	st, _, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/messages", bobAuth.AccessToken, nil, map[string]any{
		"client_msg_id": "cmsg_bob_mention_muted",
		"body_text":     "@owner muted ping",
		"mentions":      []map[string]any{{"kind": "user", "id": ownerID}},
	})
	if st != http.StatusCreated {
		t.Fatalf("muted mention send failed: %d", st)
	}
	st, convsAfterRaw, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations", ownerTok, nil, nil)
	var convsAfter struct {
		Items []protocol.ConversationDto `json:"items"`
	}
	_ = json.Unmarshal(convsAfterRaw, &convsAfter)
	if len(convsAfter.Items) == 0 || !convsAfter.Items[0].Muted || convsAfter.Items[0].MentionUnread != 0 {
		t.Fatalf("muted conversation should have mention_unread=0: %+v", convsAfter.Items)
	}
	st, mutedInboxRaw, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/inbox", ownerTok, nil, nil)
	var mutedInbox im.InboxResponse
	_ = json.Unmarshal(mutedInboxRaw, &mutedInbox)
	if mutedInbox.CountsByCategory["mentions"] != 0 || mutedInbox.CountsByCategory["replies"] != 0 {
		t.Fatalf("muted conversation items leaked into inbox: %+v", mutedInbox)
	}

	// 6. Link Unfurl HTTP route + Admin Toggle + Same-Origin Image Proxy
	ogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/img.png" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(makeTestPNG(120, 80))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><meta property="og:title" content="Demo Page"><meta property="og:image" content="/img.png"></head></html>`))
	}))
	defer ogSrv.Close()
	srv.IM().SetUnfurler(im.NewUnfurler(im.UnfurlConfig{AllowLoopback: true}))

	st, unfRaw, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/links/unfurl?url="+ogSrv.URL+"/page", ownerTok, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("GET /api/v1/links/unfurl failed: %d %s", st, string(unfRaw))
	}
	var prev im.LinkPreviewDto
	_ = json.Unmarshal(unfRaw, &prev)
	if prev.Title != "Demo Page" || !strings.HasPrefix(prev.ImageURL, "/api/v1/links/unfurl-image/") {
		t.Fatalf("unexpected unfurl response: %+v", prev)
	}
	imgResp, err := http.Get(ts.URL + prev.ImageURL)
	if err != nil {
		t.Fatalf("GET unfurl-image: %v", err)
	}
	imgData, _ := io.ReadAll(imgResp.Body)
	_ = imgResp.Body.Close()
	if imgResp.StatusCode != http.StatusOK || len(imgData) == 0 || imgResp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected unfurl-image response: %d len=%d", imgResp.StatusCode, len(imgData))
	}

	// Disable link unfurl via admin toggle -> GET /api/v1/links/unfurl returns 403!
	st, _, _ = doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/admin/link-unfurl", ownerTok, nil, map[string]any{"enabled": false})
	if st != http.StatusOK {
		t.Fatalf("PUT /api/v1/admin/link-unfurl failed: %d", st)
	}
	st, _, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/links/unfurl?url="+ogSrv.URL+"/page", ownerTok, nil, nil)
	if st != http.StatusForbidden {
		t.Fatalf("expected 403 when link unfurl disabled, got %d", st)
	}
}

func TestPhase2ReadAckMonotonicAndSyncWS(t *testing.T) {
	_, ts, ownerTok1, chID, _ := buildTestSelfhostForBlobIM(t, protocol.HostModeSelfhost)

	// Login second session for the same owner user (device 2)
	loginBody, _ := json.Marshal(map[string]any{
		"identifier": "owner",
		"password":   "Passw0rd!123",
	})
	lResp, err := http.Post(ts.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(loginBody))
	if err != nil {
		t.Fatalf("second login: %v", err)
	}
	var login2 struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(lResp.Body).Decode(&login2)
	_ = lResp.Body.Close()
	if lResp.StatusCode != http.StatusOK || login2.AccessToken == "" {
		t.Fatalf("expected 200 on 2nd login, got %d", lResp.StatusCode)
	}

	// Get default conversation
	st, convRaw, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations", ownerTok1, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("list conversations: %d", st)
	}
	var convList struct {
		Items []protocol.ConversationDto `json:"items"`
	}
	_ = json.Unmarshal(convRaw, &convList)
	convID := convList.Items[0].ID

	status, emptyRaw, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/read-ack", ownerTok1, nil, map[string]any{"read_seq": 999})
	var emptyAck struct {
		ReadSeq *int64 `json:"read_seq"`
	}
	if status != http.StatusOK || json.Unmarshal(emptyRaw, &emptyAck) != nil || emptyAck.ReadSeq == nil || *emptyAck.ReadSeq != 0 {
		t.Fatalf("empty conversation acknowledged a future message: %d %s", status, emptyRaw)
	}

	// Post 3 messages so we have seq 1..3
	var lastSeq int64
	for i := 1; i <= 3; i++ {
		st, raw, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/messages", ownerTok1, nil, map[string]any{
			"client_msg_id": fmt.Sprintf("readsync_%d", i),
			"body_text":     fmt.Sprintf("msg %d", i),
		})
		if st != http.StatusCreated {
			t.Fatalf("post msg %d: %d %s", i, st, string(raw))
		}
		var m protocol.MessageDto
		_ = json.Unmarshal(raw, &m)
		lastSeq = m.Seq
	}

	// Connect both sessions to WS via POST /api/v1/ws/ticket (which passes SessionID to Hub)
	ws1, _ := dialWSAndHello(t, ts.URL, ownerTok1, chID, "dev_owner_1", protocol.DeviceRoleViewer)
	ws2, _ := dialWSAndHello(t, ts.URL, login2.AccessToken, chID, "dev_owner_2", protocol.DeviceRoleViewer)

	// Session 1 advances read_ack to lastSeq -> Session 2 MUST receive read_ack.sync!
	st, ackRaw, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/read-ack", ownerTok1, nil, map[string]any{
		"read_seq": lastSeq,
	})
	if st != http.StatusOK {
		t.Fatalf("read_ack advance failed: %d %s", st, string(ackRaw))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var gotSync gateway.ReadAckSyncPayload
	found := false
	for !found {
		_, raw, err := ws2.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for read_ack.sync on session 2: %v", err)
		}
		fr, err := protocol.DecodeFrame(raw)
		if err != nil {
			continue
		}
		env, err := protocol.DecodeEnvelope(fr.Payload)
		if err != nil {
			continue
		}
		if env.Op == gateway.WireOpReadAckSync {
			if err := protocol.DecodeEnvelopeData(env, &gotSync); err != nil {
				t.Fatalf("decode read_ack.sync: %v", err)
			}
			found = true
		}
	}
	if gotSync.ConversationID != convID || gotSync.LastReadSeq != lastSeq {
		t.Fatalf("unexpected read_ack.sync payload: %+v", gotSync)
	}
	_ = ws1

	// Monotonic check: regressing read_seq to 1 MUST NOT decrease stored read_seq!
	st, _, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/read-ack", ownerTok1, nil, map[string]any{
		"read_seq": 1,
	})
	if st != http.StatusOK {
		t.Fatalf("read_ack regress call failed: %d", st)
	}
	st, convAfterRaw, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations", ownerTok1, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("list conversations after regress: %d", st)
	}
	var convAfter struct {
		Items []protocol.ConversationDto `json:"items"`
	}
	_ = json.Unmarshal(convAfterRaw, &convAfter)
	if len(convAfter.Items) == 0 || convAfter.Items[0].ReadSeq != lastSeq {
		t.Fatalf("expected monotonic read_seq=%d, got %+v", lastSeq, convAfter.Items)
	}

	// Conversation Pin persistence: PUT /api/v1/conversations/{id}/pin
	st, pinRaw, _ := doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/conversations/"+convID+"/pin", ownerTok1, nil, map[string]any{
		"pinned": true,
	})
	if st != http.StatusOK || !strings.Contains(string(pinRaw), `"pinned":true`) {
		t.Fatalf("PUT pin=true failed: %d %s", st, string(pinRaw))
	}
	st, listPinnedRaw, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations", ownerTok1, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("GET conversations after pin=true: %d", st)
	}
	var listPinned struct {
		Items []protocol.ConversationDto `json:"items"`
	}
	_ = json.Unmarshal(listPinnedRaw, &listPinned)
	if len(listPinned.Items) == 0 || !listPinned.Items[0].Pinned {
		t.Fatalf("expected pinned=true persisted, got %+v", listPinned.Items)
	}

	st, unpinRaw, _ := doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/conversations/"+convID+"/pin", ownerTok1, nil, map[string]any{
		"pinned": false,
	})
	if st != http.StatusOK || !strings.Contains(string(unpinRaw), `"pinned":false`) {
		t.Fatalf("PUT pin=false failed: %d %s", st, string(unpinRaw))
	}
	st, listUnpinnedRaw, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations", ownerTok1, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("GET conversations after pin=false: %d", st)
	}
	var listUnpinned struct {
		Items []protocol.ConversationDto `json:"items"`
	}
	_ = json.Unmarshal(listUnpinnedRaw, &listUnpinned)
	if len(listUnpinned.Items) == 0 || listUnpinned.Items[0].Pinned {
		t.Fatalf("expected pinned=false persisted, got %+v", listUnpinned.Items)
	}
}
