package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"tinadec.dev/denv/go-sdk/protocol"
)

func newConversationMembersTestClient(t *testing.T, channelID string, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	client := NewClient(srv.URL)
	client.SetAuth("tok_access", "tok_refresh", channelID)
	return client
}

func TestConversationListDistinguishesMissingAndEmpty(t *testing.T) {
	for _, body := range []string{`{}`, `{"items":null}`, `{"items":[]}`} {
		c := newConversationMembersTestClient(t, "chn_one", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(body))
		})
		items, err := c.ListConversations(t.Context())
		if body == `{"items":[]}` {
			if err != nil || len(items) != 0 {
				t.Fatalf("valid empty list rejected: %v", err)
			}
		} else if err == nil {
			t.Fatalf("incomplete response %s treated as an authoritative list", body)
		}
	}
}

func TestConversationDeletionsMatchOnlyRequestedScope(t *testing.T) {
	var calls atomic.Int32
	client := newConversationMembersTestClient(t, "chn_1", func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		ids := r.URL.Query()["conversation_id"]
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/conversation-deletions" || r.Header.Get("X-Channel-Id") != "chn_1" ||
			(n == 1 && len(ids) != 64) || (n == 2 && len(ids) != 1) || len(ids) == 0 {
			t.Errorf("unexpected deletion query: %s %s", r.Method, r.URL)
			http.Error(w, "invalid query", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.ConversationDeletionsResponse{
			ChannelID: "chn_1", UserID: "me", ConversationIds: ids[:1],
		})
	})
	ids := make([]string, 65)
	for i := range ids {
		ids[i] = "cnv_" + strconv.Itoa(i)
	}
	ids[0] = "cnv_a&b+c"
	deleted, err := client.ConfirmedConversationDeletions(t.Context(), "me", ids)
	if err != nil || calls.Load() != 2 || len(deleted) != 2 || deleted[0] != ids[0] || deleted[1] != ids[64] {
		t.Fatalf("wrong confirmed groups %v: %v", deleted, err)
	}
	for _, body := range []string{
		`{"channel_id":"other","user_id":"me","conversation_ids":["cnv_1"]}`,
		`{"channel_id":"chn_1","user_id":"other","conversation_ids":["cnv_1"]}`,
		`{"channel_id":"chn_1","user_id":"me","conversation_ids":["cnv_1","unrequested"]}`,
		`{"channel_id":"chn_1","user_id":"me","conversation_ids":["cnv_1","cnv_1"]}`,
		`{"channel_id":"chn_1","user_id":"me"}`,
	} {
		bad := newConversationMembersTestClient(t, "chn_1", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(body))
		})
		if got, err := bad.ConfirmedConversationDeletions(t.Context(), "me", []string{"cnv_1"}); err == nil || len(got) != 0 {
			t.Fatalf("accepted %v for %s", got, body)
		}
	}
}

func TestConversationCreateExplicitVisibilityAndTarget(t *testing.T) {
	for _, visibility := range []protocol.ConversationVisibility{
		protocol.ConversationVisibilityMembers,
		protocol.ConversationVisibilityPrivate,
	} {
		t.Run(string(visibility), func(t *testing.T) {
			var gotMethod, gotPath, gotAuth, gotChannel string
			var gotBody struct {
				Kind       protocol.ConversationKind        `json:"kind"`
				Title      string                           `json:"title"`
				Visibility *protocol.ConversationVisibility `json:"visibility"`
				MemberRefs []protocol.PrincipalRef          `json:"member_refs"`
			}
			client := newConversationMembersTestClient(t, "chn_1", func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				gotAuth = r.Header.Get("Authorization")
				gotChannel = r.Header.Get("X-Channel-Id")
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":         "cnv_created",
					"channel_id": "chn_1",
					"kind":       "group",
					"title":      "Design Review",
					"visibility": string(visibility),
					"members": []map[string]any{
						{"member_kind": "user", "member_id": "usr_1"},
						{"member_kind": "agent", "member_id": "agt_1"},
					},
				})
			})
			vis := visibility
			refs := []protocol.PrincipalRef{
				{Kind: protocol.PrincipalKindUser, ID: "usr_1"},
				{Kind: protocol.PrincipalKindAgent, ID: "agt_1"},
			}
			dto, err := client.CreateConversation(t.Context(), protocol.CreateConversationRequest{
				Kind:       protocol.ConversationKindGroup,
				Title:      "  Design Review  ",
				Visibility: &vis,
				MemberRefs: refs,
			})
			if err != nil || dto == nil {
				t.Fatalf("CreateConversation: dto=%+v err=%v", dto, err)
			}
			if dto.ID != "cnv_created" || dto.ChannelID != "chn_1" || dto.Title != "Design Review" || dto.Kind != protocol.ConversationKindGroup || dto.Visibility != visibility {
				t.Fatalf("unexpected created conversation: %+v", dto)
			}
			if gotMethod != http.MethodPost || gotPath != "/api/v1/conversations" || gotAuth != "Bearer tok_access" || gotChannel != "chn_1" {
				t.Fatalf("unexpected request target: method=%q path=%q auth=%q channel=%q", gotMethod, gotPath, gotAuth, gotChannel)
			}
			if gotBody.Title != "Design Review" || gotBody.Kind != protocol.ConversationKindGroup || gotBody.Visibility == nil || *gotBody.Visibility != visibility {
				t.Fatalf("unexpected request body: %+v visibility=%v", gotBody, gotBody.Visibility)
			}
			if len(gotBody.MemberRefs) != len(refs) || gotBody.MemberRefs[0] != refs[0] || gotBody.MemberRefs[1] != refs[1] {
				t.Fatalf("unexpected member refs: %+v", gotBody.MemberRefs)
			}
		})
	}
}

func TestConversationCreateRejectsInvalidReceipts(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response string
	}{
		{
			name:     "wrong channel",
			response: `{"id":"cnv_1","channel_id":"chn_other","kind":"group","title":"Design","visibility":"private","members":[{"member_kind":"user","member_id":"usr_1"},{"member_kind":"agent","member_id":"agt_1"}]}`,
		},
		{
			name:     "wrong member identity kind",
			response: `{"id":"cnv_1","channel_id":"chn_1","kind":"group","title":"Design","visibility":"private","members":[{"member_kind":"agent","member_id":"usr_1"},{"member_kind":"agent","member_id":"agt_1"}]}`,
		},
		{
			name:     "missing member",
			response: `{"id":"cnv_1","channel_id":"chn_1","kind":"group","title":"Design","visibility":"private","members":[{"member_kind":"user","member_id":"usr_1"}]}`,
		},
		{
			name:     "wrong visibility",
			response: `{"id":"cnv_1","channel_id":"chn_1","kind":"group","title":"Design","visibility":"members","members":[{"member_kind":"user","member_id":"usr_1"},{"member_kind":"agent","member_id":"agt_1"}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newConversationMembersTestClient(t, "chn_1", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.response))
			})
			vis := protocol.ConversationVisibilityPrivate
			dto, err := client.CreateConversation(t.Context(), protocol.CreateConversationRequest{
				Kind:       protocol.ConversationKindGroup,
				Title:      "Design",
				Visibility: &vis,
				MemberRefs: []protocol.PrincipalRef{
					{Kind: protocol.PrincipalKindUser, ID: "usr_1"},
					{Kind: protocol.PrincipalKindAgent, ID: "agt_1"},
				},
			})
			if err == nil || dto != nil {
				t.Fatalf("accepted invalid creation receipt: dto=%+v err=%v", dto, err)
			}
		})
	}
}

func TestConversationCreateRejectsMissingVisibilityWithoutRequest(t *testing.T) {
	var hits atomic.Int32
	client := newConversationMembersTestClient(t, "chn_1", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	})
	dto, err := client.CreateConversation(t.Context(), protocol.CreateConversationRequest{
		Kind:  protocol.ConversationKindGroup,
		Title: "No visibility",
		MemberRefs: []protocol.PrincipalRef{
			{Kind: protocol.PrincipalKindUser, ID: "usr_1"},
		},
	})
	if err == nil || dto != nil {
		t.Fatalf("CreateConversation without visibility succeeded: dto=%+v err=%v", dto, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("missing visibility sent %d requests", hits.Load())
	}
}

func TestConversationPinnedDistinguishesMissingFromFalse(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response string
		wantErr  bool
	}{
		{"explicit false", `{"conversation_id":"cnv_1","pinned":false}`, false},
		{"missing pinned", `{"conversation_id":"cnv_1"}`, true},
		{"mismatched pinned", `{"conversation_id":"cnv_1","pinned":true}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotAuth, gotChannel string
			var gotBody map[string]bool
			client := newConversationMembersTestClient(t, "chn_1", func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				gotAuth = r.Header.Get("Authorization")
				gotChannel = r.Header.Get("X-Channel-Id")
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.response))
			})
			err := client.SetConversationPinned(t.Context(), "cnv_1", false)
			if gotMethod != http.MethodPut || gotPath != "/api/v1/conversations/cnv_1/pin" || gotAuth != "Bearer tok_access" || gotChannel != "chn_1" {
				t.Fatalf("unexpected pin request target: method=%q path=%q auth=%q channel=%q", gotMethod, gotPath, gotAuth, gotChannel)
			}
			if pinned, ok := gotBody["pinned"]; !ok || pinned {
				t.Fatalf("expected explicit pinned=false request, got %v", gotBody)
			}
			if tc.wantErr {
				if err == nil {
					t.Fatal("accepted invalid conversation pin receipt")
				}
				return
			}
			if err != nil {
				t.Fatalf("SetConversationPinned: %v", err)
			}
		})
	}
}

func TestConversationPinAndNotificationPrefRejectGlobalDMWithoutRequest(t *testing.T) {
	var hits atomic.Int32
	client := newConversationMembersTestClient(t, "chn_1", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	})
	for _, id := range []string{"dmc_global", "dm_legacy"} {
		t.Run("notification_"+id, func(t *testing.T) {
			if err := client.SetConversationNotificationPref(t.Context(), id, "all"); err == nil {
				t.Fatalf("SetConversationNotificationPref(%q) succeeded", id)
			}
		})
		t.Run("pin_"+id, func(t *testing.T) {
			if err := client.SetConversationPinned(t.Context(), id, true); err == nil {
				t.Fatalf("SetConversationPinned(%q) succeeded", id)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("global DM operations sent %d channel requests", hits.Load())
	}
}

func TestConversationNotificationPrefMutedReceiptConsistency(t *testing.T) {
	for _, tc := range []struct {
		name     string
		pref     string
		response string
		wantErr  bool
	}{
		{"all false", "all", `{"conversation_id":"cnv_1","preference":"all","muted":false}`, false},
		{"mentions false", "mentions", `{"conversation_id":"cnv_1","preference":"mentions","muted":false}`, false},
		{"muted true", "muted", `{"conversation_id":"cnv_1","preference":"muted","muted":true}`, false},
		{"muted false mismatch", "muted", `{"conversation_id":"cnv_1","preference":"muted","muted":false}`, true},
		{"all true mismatch", "all", `{"conversation_id":"cnv_1","preference":"all","muted":true}`, true},
		{"muted missing", "muted", `{"conversation_id":"cnv_1","preference":"muted"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotAuth, gotChannel string
			var gotBody map[string]string
			client := newConversationMembersTestClient(t, "chn_1", func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				gotAuth = r.Header.Get("Authorization")
				gotChannel = r.Header.Get("X-Channel-Id")
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.response))
			})
			err := client.SetConversationNotificationPref(t.Context(), "cnv_1", tc.pref)
			if gotMethod != http.MethodPut || gotPath != "/api/v1/conversations/cnv_1/notification-pref" || gotAuth != "Bearer tok_access" || gotChannel != "chn_1" {
				t.Fatalf("unexpected notification request target: method=%q path=%q auth=%q channel=%q", gotMethod, gotPath, gotAuth, gotChannel)
			}
			if len(gotBody) != 1 || gotBody["preference"] != tc.pref {
				t.Fatalf("unexpected notification request body: %v", gotBody)
			}
			if tc.wantErr {
				if err == nil {
					t.Fatalf("accepted inconsistent notification receipt: %s", tc.response)
				}
				return
			}
			if err != nil {
				t.Fatalf("SetConversationNotificationPref: %v", err)
			}
		})
	}
}

func TestConversationNotificationPrefRejectsStaleReceiptAfterChannelRoundTrip(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var requestChannel string
	client := newConversationMembersTestClient(t, "chn_A", func(w http.ResponseWriter, r *http.Request) {
		requestChannel = r.Header.Get("X-Channel-Id")
		close(started)
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"conversation_id":"cnv_1","preference":"all","muted":false}`))
	})
	errCh := make(chan error, 1)
	go func() {
		errCh <- client.SetConversationNotificationPref(t.Context(), "cnv_1", "all")
	}()
	select {
	case <-started:
	case err := <-errCh:
		t.Fatalf("request returned before reaching server: %v", err)
	}
	client.SetChannelID("chn_B")
	client.SetChannelID("chn_A")
	close(release)
	err := <-errCh
	if err == nil {
		t.Fatal("accepted stale receipt after leaving and returning to the same channel")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled for stale receipt, got %v", err)
	}
	if requestChannel != "chn_A" || client.ChannelID() != "chn_A" {
		t.Fatalf("expected same channel after round trip, request=%q current=%q", requestChannel, client.ChannelID())
	}
}

func TestConversationAddMembersRejectsWrongTargetAndReceipt(t *testing.T) {
	refs := []protocol.PrincipalRef{
		{Kind: protocol.PrincipalKindUser, ID: "usr_1"},
		{Kind: protocol.PrincipalKindAgent, ID: "agt_1"},
	}
	t.Run("invalid targets do not request", func(t *testing.T) {
		var hits atomic.Int32
		client := newConversationMembersTestClient(t, "chn_1", func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		})
		for _, tc := range []struct {
			name string
			id   string
			refs []protocol.PrincipalRef
		}{
			{"empty conversation", "", refs},
			{"global dm", "dmc_global", refs},
			{"no refs", "cnv_1", nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				members, err := client.AddConversationMembers(t.Context(), tc.id, tc.refs)
				if err == nil || members != nil {
					t.Fatalf("AddConversationMembers(%q, %v) = %+v, %v; want error", tc.id, tc.refs, members, err)
				}
			})
		}
		if hits.Load() != 0 {
			t.Fatalf("invalid targets sent %d requests", hits.Load())
		}
	})

	for _, tc := range []struct {
		name    string
		ackID   string
		members []ConversationMember
		wantErr bool
	}{
		{
			name:  "confirmed members",
			ackID: "cnv_1",
			members: []ConversationMember{
				{Kind: protocol.PrincipalKindUser, ID: "usr_1"},
				{Kind: protocol.PrincipalKindAgent, ID: "agt_1"},
			},
			wantErr: false,
		},
		{
			name:  "wrong conversation receipt",
			ackID: "cnv_other",
			members: []ConversationMember{
				{Kind: protocol.PrincipalKindUser, ID: "usr_1"},
				{Kind: protocol.PrincipalKindAgent, ID: "agt_1"},
			},
			wantErr: true,
		},
		{
			name:  "wrong member identity",
			ackID: "cnv_1",
			members: []ConversationMember{
				{Kind: protocol.PrincipalKindAgent, ID: "usr_1"},
				{Kind: protocol.PrincipalKindAgent, ID: "agt_1"},
			},
			wantErr: true,
		},
		{
			name:  "missing member receipt",
			ackID: "cnv_1",
			members: []ConversationMember{
				{Kind: protocol.PrincipalKindUser, ID: "usr_1"},
			},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotAuth, gotChannel string
			var gotBody struct {
				Refs   []protocol.PrincipalRef `json:"member_refs"`
				Notice bool                    `json:"emit_notice"`
			}
			client := newConversationMembersTestClient(t, "chn_1", func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				gotAuth = r.Header.Get("Authorization")
				gotChannel = r.Header.Get("X-Channel-Id")
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(struct {
					ConversationID string               `json:"conversation_id"`
					Members        []ConversationMember `json:"members"`
				}{ConversationID: tc.ackID, Members: tc.members})
			})
			members, err := client.AddConversationMembers(t.Context(), "cnv_1", refs)
			if gotMethod != http.MethodPost || gotPath != "/api/v1/conversations/cnv_1/members" || gotAuth != "Bearer tok_access" || gotChannel != "chn_1" {
				t.Fatalf("unexpected add members request target: method=%q path=%q auth=%q channel=%q", gotMethod, gotPath, gotAuth, gotChannel)
			}
			if len(gotBody.Refs) != len(refs) || gotBody.Refs[0] != refs[0] || gotBody.Refs[1] != refs[1] || !gotBody.Notice {
				t.Fatalf("unexpected add members request body: %+v", gotBody)
			}
			if tc.wantErr {
				if err == nil || members != nil {
					t.Fatalf("accepted invalid add members receipt: members=%+v err=%v", members, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("AddConversationMembers: %v", err)
			}
			if len(members) != 2 || members[0].Kind != protocol.PrincipalKindUser || members[0].ID != "usr_1" || members[1].Kind != protocol.PrincipalKindAgent || members[1].ID != "agt_1" {
				t.Fatalf("unexpected confirmed members: %+v", members)
			}
		})
	}
}

func TestConversationUpdateReceipts(t *testing.T) {
	const group = `"id":"cnv_1","channel_id":"chn_1","title":"Team","kind":"group"`
	for _, tt := range []struct {
		name, receipt string
		avatar, valid bool
	}{
		{"explicit clear", `{` + group + `,"topic":""}`, false, true},
		{"absent topic", `{` + group + `}`, false, false},
		{"unchanged topic", `{` + group + `,"topic":"old"}`, false, false},
		{"wrong channel", `{"id":"cnv_1","channel_id":"chn_other","kind":"group","topic":""}`, false, false},
		{"missing target", `{"avatar_url":"new"}`, true, false},
		{"wrong avatar", `{"avatar_url":"new","conversation":{` + group + `,"avatar_url":"old"}}`, true, false},
		{"another group", `{"avatar_url":"new","conversation":{"id":"cnv_2","channel_id":"chn_1","kind":"group","avatar_url":"new"}}`, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := newConversationMembersTestClient(t, "chn_1", func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tt.receipt))
			})
			var err error
			if tt.avatar {
				_, err = client.UploadConversationAvatar(t.Context(), "cnv_1", []byte{1}, "image/png")
			} else {
				empty := ""
				_, err = client.PatchConversation(t.Context(), "cnv_1", ConversationPatch{Topic: &empty})
			}
			if (err == nil) != tt.valid {
				t.Fatalf("receipt valid=%v, error=%v", tt.valid, err)
			}
		})
	}
}

func TestConversationRemovalRejectsWrongTargetAndReceipt(t *testing.T) {
	t.Run("invalid targets do not request", func(t *testing.T) {
		var hits atomic.Int32
		client := newConversationMembersTestClient(t, "chn_1", func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		})
		for _, tc := range []struct {
			name, id, userID string
			kind             protocol.PrincipalKind
		}{
			{"empty conversation", "", "usr_1", protocol.PrincipalKindUser},
			{"global dm", "dmc_global", "usr_1", protocol.PrincipalKindUser},
			{"empty user", "cnv_1", "", protocol.PrincipalKindUser},
			{"empty kind", "cnv_1", "usr_1", ""},
			{"unknown kind", "cnv_1", "usr_1", "other"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := client.RemoveConversationMember(t.Context(), tc.id, protocol.PrincipalRef{Kind: tc.kind, ID: tc.userID}); err == nil {
					t.Fatalf("accepted invalid identity %s:%s in %s", tc.kind, tc.userID, tc.id)
				}
			})
		}
		if hits.Load() != 0 {
			t.Fatalf("invalid targets sent %d requests", hits.Load())
		}
	})

	for _, tc := range []struct {
		name     string
		response string
		wantErr  bool
	}{
		{"confirmed", `{"member_kind":"user","removed":true,"conversation_id":"cnv_1","member_id":"usr_1"}`, false},
		{"not removed", `{"member_kind":"user","removed":false,"conversation_id":"cnv_1","member_id":"usr_1"}`, true},
		{"wrong conversation receipt", `{"member_kind":"user","removed":true,"conversation_id":"cnv_other","member_id":"usr_1"}`, true},
		{"wrong member receipt", `{"member_kind":"user","removed":true,"conversation_id":"cnv_1","member_id":"usr_2"}`, true},
		{"wrong kind", `{"removed":true,"conversation_id":"cnv_1","member_id":"usr_1","member_kind":"agent"}`, true},
		{"missing kind", `{"removed":true,"conversation_id":"cnv_1","member_id":"usr_1"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotQuery, gotAuth, gotChannel string
			client := newConversationMembersTestClient(t, "chn_1", func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				gotQuery = r.URL.RawQuery
				gotAuth = r.Header.Get("Authorization")
				gotChannel = r.Header.Get("X-Channel-Id")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.response))
			})
			err := client.RemoveConversationMember(t.Context(), "cnv_1", protocol.PrincipalRef{Kind: protocol.PrincipalKindUser, ID: "usr_1"})
			if gotMethod != http.MethodDelete || gotPath != "/api/v1/conversations/cnv_1/members/usr_1" || gotQuery != "kind=user" || gotAuth != "Bearer tok_access" || gotChannel != "chn_1" {
				t.Fatalf("unexpected leave request target: method=%q path=%q query=%q auth=%q channel=%q", gotMethod, gotPath, gotQuery, gotAuth, gotChannel)
			}
			if tc.wantErr {
				if err == nil {
					t.Fatal("accepted invalid leave receipt")
				}
				return
			}
			if err != nil {
				t.Fatalf("RemoveConversationMember: %v", err)
			}
		})
	}
}

func TestConversationDissolveRejectsWrongTargetAndReceipt(t *testing.T) {
	t.Run("invalid targets do not request", func(t *testing.T) {
		var hits atomic.Int32
		client := newConversationMembersTestClient(t, "chn_1", func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		})
		for _, tc := range []struct {
			name, id string
		}{
			{"empty conversation", ""},
			{"global dm", "dmc_global"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := client.DissolveConversation(t.Context(), tc.id); err == nil {
					t.Fatalf("DissolveConversation(%q) succeeded", tc.id)
				}
			})
		}
		if hits.Load() != 0 {
			t.Fatalf("invalid targets sent %d requests", hits.Load())
		}
	})

	for _, tc := range []struct {
		name     string
		response string
		wantErr  bool
	}{
		{"confirmed", `{"deleted":true,"conversation_id":"cnv_1"}`, false},
		{"not deleted", `{"deleted":false,"conversation_id":"cnv_1"}`, true},
		{"wrong conversation receipt", `{"deleted":true,"conversation_id":"cnv_other"}`, true},
		{"missing deleted receipt", `{"conversation_id":"cnv_1"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotAuth, gotChannel string
			client := newConversationMembersTestClient(t, "chn_1", func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				gotAuth = r.Header.Get("Authorization")
				gotChannel = r.Header.Get("X-Channel-Id")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.response))
			})
			err := client.DissolveConversation(t.Context(), "cnv_1")
			if gotMethod != http.MethodDelete || gotPath != "/api/v1/conversations/cnv_1" || gotAuth != "Bearer tok_access" || gotChannel != "chn_1" {
				t.Fatalf("unexpected dissolve request target: method=%q path=%q auth=%q channel=%q", gotMethod, gotPath, gotAuth, gotChannel)
			}
			if tc.wantErr {
				if err == nil {
					t.Fatal("accepted invalid dissolution receipt")
				}
				return
			}
			if err != nil {
				t.Fatalf("DissolveConversation: %v", err)
			}
		})
	}
}
