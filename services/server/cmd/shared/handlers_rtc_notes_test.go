package shared

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func TestMatchesOfficeBridgeDispatchReply(t *testing.T) {
	makeMeta := func(m map[string]any) map[string]json.RawMessage {
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return map[string]json.RawMessage{"office_companion": raw}
	}

	good := protocol.MessageDto{
		SenderKind: protocol.MessageSenderKindAgent,
		SenderID:   "cmp_notes",
		PayloadJSON: makeMeta(map[string]any{
			"source":       "office_bridge",
			"node_id":      "node_1",
			"companion_id": "cmp_notes",
			"dispatch_id":  "disp_exact_42",
		}),
	}
	if !matchesOfficeBridgeDispatchReply(good, "disp_exact_42", "node_1", "cmp_notes") {
		t.Fatalf("expected exact matching dispatch reply to pass")
	}

	cases := []struct {
		name string
		msg  protocol.MessageDto
	}{
		{
			name: "unrelated_dispatch_id",
			msg: protocol.MessageDto{
				SenderKind: protocol.MessageSenderKindAgent,
				SenderID:   "cmp_notes",
				PayloadJSON: makeMeta(map[string]any{
					"source":       "office_bridge",
					"node_id":      "node_1",
					"companion_id": "cmp_notes",
					"dispatch_id":  "disp_other_99",
				}),
			},
		},
		{
			name: "substring_sender_spoof",
			msg: protocol.MessageDto{
				SenderKind: protocol.MessageSenderKindAgent,
				SenderID:   "cmp_notes_evil",
				PayloadJSON: makeMeta(map[string]any{
					"source":       "office_bridge",
					"node_id":      "node_1",
					"companion_id": "cmp_notes",
					"dispatch_id":  "disp_exact_42",
				}),
			},
		},
		{
			name: "missing_office_companion_metadata",
			msg: protocol.MessageDto{
				SenderKind: protocol.MessageSenderKindAgent,
				SenderID:   "cmp_notes",
			},
		},
		{
			name: "wrong_node_id",
			msg: protocol.MessageDto{
				SenderKind: protocol.MessageSenderKindAgent,
				SenderID:   "cmp_notes",
				PayloadJSON: makeMeta(map[string]any{
					"source":       "office_bridge",
					"node_id":      "node_other",
					"companion_id": "cmp_notes",
					"dispatch_id":  "disp_exact_42",
				}),
			},
		},
		{
			name: "non_agent_sender_kind",
			msg: protocol.MessageDto{
				SenderKind: protocol.MessageSenderKindUser,
				SenderID:   "cmp_notes",
				PayloadJSON: makeMeta(map[string]any{
					"source":       "office_bridge",
					"node_id":      "node_1",
					"companion_id": "cmp_notes",
					"dispatch_id":  "disp_exact_42",
				}),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if matchesOfficeBridgeDispatchReply(tc.msg, "disp_exact_42", "node_1", "cmp_notes") {
				t.Fatalf("case %s unexpectedly matched", tc.name)
			}
		})
	}
}

func TestRtcNotesHandlers_ValidationBounds(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "rtc_notes_bounds.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}

	nowMs := int64(1735689600000)
	signKey, err := auth.LoadOrCreateSigningKey(ctx, st, "auth_signing_key", "", nowMs)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: pub,
		Clock:                 func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatal(err)
	}

	srv, err := BuildServer(ctx, ServerConfig{
		ServiceName: "denv-selfhost",
		Mode:        protocol.HostModeSelfhost,
		Store:       st,
		Gate:        gate,
		IssuerURL:   "http://127.0.0.1:8094",
		SigningKey:  signKey,
		DataDir:     tmpDir,
		Clock:       func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	doJSON := func(method, path, bearer string, body any) (int, []byte) {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out bytes.Buffer
		_, _ = out.ReadFrom(resp.Body)
		return resp.StatusCode, out.Bytes()
	}

	// Initialize selfhost workspace with Owner
	code, initBody := doJSON(http.MethodPost, "/api/v1/setup/init", "", map[string]any{
		"workspace_name": "RTC Bounds Channel",
		"admin_handle":   "rtcowner",
		"admin_email":    "rtcowner@example.com",
		"password":       "SuperSecurePass123!",
		"display_name":   "RTC Owner",
	})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("setup/init failed: %d %s", code, string(initBody))
	}
	var authResp struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(initBody, &authResp); err != nil || authResp.AccessToken == "" {
		t.Fatalf("decode setup/init token failed: %v %s", err, string(initBody))
	}
	ownerTok := authResp.AccessToken

	// 1. Transcript list limit > 500 MUST return 400 validation_error
	code, body := doJSON(http.MethodGet, "/api/v1/rtc/meetings/mtg_any/transcripts?limit=501", ownerTok, nil)
	if code != http.StatusBadRequest || !strings.Contains(string(body), `"validation_error"`) {
		t.Fatalf("limit=501 expected 400 validation_error, got %d %s", code, string(body))
	}

	// 2. audio-transcribe malformed/negative/inverted start_ms & end_ms MUST return 400 validation_error
	sendAudio := func(fields map[string]string) (int, string) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, err := mw.CreateFormFile("audio", "clip.webm")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write([]byte("fake-audio"))
		for k, v := range fields {
			_ = mw.WriteField(k, v)
		}
		_ = mw.Close()

		req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/rtc/meetings/mtg_any/audio-transcribe", &buf)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+ownerTok)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out bytes.Buffer
		_, _ = out.ReadFrom(resp.Body)
		return resp.StatusCode, out.String()
	}

	for _, tc := range []struct {
		name   string
		fields map[string]string
	}{
		{"malformed_start_ms", map[string]string{"start_ms": "not_a_number"}},
		{"negative_start_ms", map[string]string{"start_ms": "-10"}},
		{"malformed_end_ms", map[string]string{"end_ms": "xyz"}},
		{"negative_end_ms", map[string]string{"end_ms": "-1"}},
		{"inverted_range", map[string]string{"start_ms": "5000", "end_ms": "1000"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, b := sendAudio(tc.fields)
			if c != http.StatusBadRequest || !strings.Contains(b, `"validation_error"`) {
				t.Fatalf("%s expected 400 validation_error, got %d %s", tc.name, c, b)
			}
		})
	}
}

func TestRtcCallRoomHTTP_FullLifecycle_ActiveRoom_Join_Leave_And_ACL(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "rtc_call_http.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}

	nowMs := int64(1735689600000)
	clock := func() int64 { return nowMs }
	signKey, err := auth.LoadOrCreateSigningKey(ctx, st, "auth_signing_key", "", nowMs)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: pub,
		Clock:                 clock,
	})
	if err != nil {
		t.Fatal(err)
	}

	srv, err := BuildServer(ctx, ServerConfig{
		ServiceName: "denv-selfhost",
		Mode:        protocol.HostModeSelfhost,
		Store:       st,
		Gate:        gate,
		IssuerURL:   "http://127.0.0.1:8094",
		SigningKey:  signKey,
		DataDir:     tmpDir,
		Clock:       clock,
		Extensions:  DefaultM3Extensions(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	doJSON := func(method, path, bearer string, body any) (int, []byte) {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out bytes.Buffer
		_, _ = out.ReadFrom(resp.Body)
		return resp.StatusCode, out.Bytes()
	}

	// Setup owner
	code, initBody := doJSON(http.MethodPost, "/api/v1/setup/init", "", map[string]any{
		"workspace_name": "Call Room Lab",
		"admin_handle":   "alice",
		"admin_email":    "alice@example.com",
		"password":       "AlicePass#2026",
		"display_name":   "Alice",
	})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("setup/init failed: %d %s", code, string(initBody))
	}
	var initResp struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(initBody, &initResp)
	aliceTok := initResp.AccessToken

	// Register Bob (member) + Eve (non-member of private conversation)
	registerUser := func(handle string) (string, string) {
		c, b := doJSON(http.MethodPost, "/api/v1/auth/register", "", map[string]any{
			"handle":       handle,
			"email":        handle + "@example.com",
			"password":     "PassWord#2026",
			"display_name": strings.ToUpper(handle[:1]) + handle[1:],
		})
		if c != http.StatusCreated && c != http.StatusOK {
			t.Fatalf("register %s failed: %d %s", handle, c, string(b))
		}
		var r struct {
			AccessToken string `json:"access_token"`
			User        struct {
				ID string `json:"id"`
			} `json:"user"`
		}
		_ = json.Unmarshal(b, &r)
		return r.AccessToken, r.User.ID
	}
	bobTok, bobID := registerUser("bob")
	guestTok, _ := registerUser("eve")

	// Create private group conversation with Alice & Bob only (Eve is NOT a member)
	code, convBody := doJSON(http.MethodPost, "/api/v1/conversations", aliceTok, map[string]any{
		"kind":       "group",
		"title":      "Private Standup",
		"visibility": "private",
		"member_refs": []map[string]any{
			{"kind": "user", "id": bobID},
		},
	})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create conversation failed: %d %s", code, string(convBody))
	}
	var convResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(convBody, &convResp)
	convID := convResp.ID

	// 1. active-room returns active=false initially
	code, body := doJSON(http.MethodGet, "/api/v1/rtc/conversations/"+convID+"/active-room", bobTok, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"active":false`) {
		t.Fatalf("initial active-room expected 200 active=false, got %d %s", code, string(body))
	}

	// 2. Alice initiates a screen-share call via POST /api/v1/rtc/rooms
	code, body = doJSON(http.MethodPost, "/api/v1/rtc/rooms", aliceTok, map[string]any{
		"conversation_id": convID,
		"media_kind":      "audio_screen",
		"mode":            "screen",
	})
	if code != http.StatusOK {
		t.Fatalf("POST /api/v1/rtc/rooms failed: %d %s", code, string(body))
	}
	var createOut struct {
		RoomID        string `json:"room_id"`
		Mode          string `json:"mode"`
		MeetingID     string `json:"meeting_id"`
		CallMessageID string `json:"call_message_id"`
	}
	_ = json.Unmarshal(body, &createOut)
	if createOut.RoomID == "" || createOut.Mode != "screen" || createOut.MeetingID == "" || createOut.CallMessageID == "" {
		t.Fatalf("expected room_id, mode=screen, meeting_id, call_message_id; got %s", string(body))
	}

	// 3. Guest is denied on active-room, join, and leave
	for _, probe := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/rtc/conversations/" + convID + "/active-room"},
		{http.MethodPost, "/api/v1/rtc/rooms/" + createOut.RoomID + "/join"},
		{http.MethodPost, "/api/v1/rtc/rooms/" + createOut.RoomID + "/leave"},
	} {
		c, b := doJSON(probe.method, probe.path, guestTok, map[string]any{})
		if c != http.StatusForbidden {
			t.Fatalf("guest %s %s expected 403, got %d %s", probe.method, probe.path, c, string(b))
		}
	}

	// 4. Bob sees active-room and joins via POST /api/v1/rtc/rooms/{roomId}/join
	code, body = doJSON(http.MethodGet, "/api/v1/rtc/conversations/"+convID+"/active-room", bobTok, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"active":true`) || !strings.Contains(string(body), createOut.CallMessageID) {
		t.Fatalf("bob active-room expected 200 active=true, got %d %s", code, string(body))
	}
	code, body = doJSON(http.MethodPost, "/api/v1/rtc/rooms/"+createOut.RoomID+"/join", bobTok, map[string]any{})
	if code != http.StatusOK || !strings.Contains(string(body), `"Bob"`) {
		t.Fatalf("bob join expected 200 with Bob participant, got %d %s", code, string(body))
	}

	// 5. Advance clock 42s; Alice leaves, then Bob leaves -> call ends with duration_sec=42
	nowMs += 42_000
	code, body = doJSON(http.MethodPost, "/api/v1/rtc/rooms/"+createOut.RoomID+"/leave", aliceTok, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"ended":false`) {
		t.Fatalf("alice leave expected 200 ended=false, got %d %s", code, string(body))
	}
	code, body = doJSON(http.MethodPost, "/api/v1/rtc/rooms/"+createOut.RoomID+"/leave", bobTok, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"ended":true`) || !strings.Contains(string(body), `"duration_sec":42`) {
		t.Fatalf("bob leave expected 200 ended=true duration_sec=42, got %d %s", code, string(body))
	}

	// 6. Verify call_card message in conversation messages list reflects ended + duration_sec=42
	code, body = doJSON(http.MethodGet, "/api/v1/conversations/"+convID+"/messages", aliceTok, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"call_card"`) || !strings.Contains(string(body), `"duration_sec":42`) {
		t.Fatalf("messages list missing ended call_card: %d %s", code, string(body))
	}
}
