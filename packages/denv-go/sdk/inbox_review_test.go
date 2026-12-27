package sdk

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tinadec.dev/denv/go-sdk/protocol"
)

func TestInboxReviewDiffDecision(t *testing.T) {
	const path = "/api/v1/spaces/sp_1/diff-approvals/dap_1"
	item := InboxItem{SourceType: "diff_approval", SourceID: "dap_1", ApprovalID: "dap_1", ChannelID: "chn_1", SpaceID: "sp_1", ConversationID: "cnv_1"}
	original := DiffReview{ApprovalID: item.SourceID, ChannelID: item.ChannelID, SpaceID: item.SpaceID, ConversationID: item.ConversationID, Decision: "pending", FilePath: "src/app.go", UnifiedDiff: "+change", Nonce: "revision-one", BaseSHA256: strings.Repeat("1", 64), DiffSHA256: strings.Repeat("2", 64), ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}
	for _, tc := range []struct {
		name string
		want error
		post bool
	}{
		{"approved", nil, true}, {"rejected", nil, true}, {"wrong space", ErrReviewUnavailable, false}, {"wrong conversation", ErrReviewUnavailable, false}, {"missing pin", ErrReviewUnavailable, false}, {"expired", ErrReviewUnavailable, false}, {"decided before load", ErrReviewUnavailable, false},
		{"already decided", ErrReviewUnavailable, true}, {"not applied", ErrReviewReceipt, true}, {"different snapshot", ErrReviewReceipt, true}, {"different outcome", ErrReviewReceipt, true}, {"different source", ErrReviewReceipt, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posted atomic.Int32
			decision, action := protocol.InteractionGateDecisionApproved, "approve"
			if tc.name == "rejected" {
				decision, action = protocol.InteractionGateDecisionRejected, "reject"
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Channel-Id") != item.ChannelID {
					t.Error("lost channel scope")
				}
				d := original
				switch {
				case r.Method == http.MethodGet && r.URL.Path == path:
					switch tc.name {
					case "wrong space":
						d.SpaceID = "other"
					case "wrong conversation":
						d.ConversationID = "other"
					case "missing pin":
						d.BaseSHA256 = ""
					case "expired":
						d.ExpiresAt = 1
					case "decided before load":
						d.Decision = "approved"
					}
					json.NewEncoder(w).Encode(map[string]any{"approval": d})
				case r.Method == http.MethodPost && r.URL.Path == path+"/decision":
					posted.Add(1)
					var req map[string]string
					if json.NewDecoder(r.Body).Decode(&req) != nil || req["action"] != action || req["nonce"] != d.Nonce || req["expected_base_sha256"] != d.BaseSHA256 || req["expected_diff_sha256"] != d.DiffSHA256 {
						t.Error("decision does not pin the reviewed version")
					}
					d.Decision = string(decision)
					switch tc.name {
					case "different snapshot":
						d.DiffSHA256 = strings.Repeat("3", 64)
					case "different outcome":
						d.Decision = "rejected"
					case "different source":
						d.ApprovalID = "other"
					}
					json.NewEncoder(w).Encode(map[string]any{"ok": true, "already_decided": tc.name == "already decided", "applied": tc.name != "already decided" && tc.name != "not applied", "approval": d})
				default:
					t.Error("unexpected review request")
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			c := NewClient(srv.URL).ForChannel(item.ChannelID)
			review, err := c.LoadInboxReview(t.Context(), item)
			if tc.post {
				if err != nil || review.Diff.UnifiedDiff != original.UnifiedDiff {
					t.Fatalf("wrong detail: %v", err)
				}
				err = c.DecideInboxReview(t.Context(), review, decision, "")
			}
			if !errors.Is(err, tc.want) || (posted.Load() == 1) != tc.post || posted.Load() > 1 {
				t.Fatalf("err=%v; requests=%d", err, posted.Load())
			}
		})
	}
}

func TestInboxReviewAdmissionScope(t *testing.T) {
	item := InboxItem{SourceType: "admission", SourceID: "adm_1", ApprovalID: "adm_1", ChannelID: "chn_1", SpaceID: "sp_1"}
	row := AdmissionReview{ID: item.SourceID, ChannelID: item.ChannelID, SpaceID: item.SpaceID, UserID: "usr_1", Handle: "ada", Status: "pending"}
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Channel-Id") != item.ChannelID {
			t.Error("unexpected channel")
		}
		a := row
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/admissions" && r.URL.Query().Get("status") == "pending":
			other := a
			other.SpaceID = "sp_other"
			other.UserID = "usr_other"
			json.NewEncoder(w).Encode(map[string]any{"items": []AdmissionReview{other, a}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/admin/admissions/adm_1/reject":
			posts.Add(1)
			a.Status = "rejected"
			json.NewEncoder(w).Encode(a)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/admin/admissions/adm_1/approve":
			posts.Add(1)
			a.UserID = "usr_other"
			a.Status = "approved"
			json.NewEncoder(w).Encode(a)
		default:
			t.Error("unexpected admission request")
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL).ForChannel(item.ChannelID)
	load := func() *InboxReview {
		t.Helper()
		detail, err := c.LoadInboxReview(t.Context(), item)
		if err != nil || detail.Admission.UserID != row.UserID {
			t.Fatalf("wrong applicant: %v", err)
		}
		return detail
	}
	reject := func(c *Client, r *InboxReview) error {
		return c.DecideInboxReview(t.Context(), r, protocol.InteractionGateDecisionRejected, "")
	}
	r := load()
	if !errors.Is(reject(c.ForChannel(item.ChannelID), r), ErrReviewUnavailable) {
		t.Fatal("a different workspace reused a review")
	}
	c.SetChannelID("other")
	c.SetChannelID(item.ChannelID)
	if !errors.Is(reject(c, r), ErrReviewUnavailable) {
		t.Fatal("a revisited channel reused a review")
	}
	r = load()
	c.SetAuth("", "", item.ChannelID)
	if !errors.Is(reject(c, r), ErrReviewUnavailable) || posts.Load() != 0 {
		t.Fatal("a replacement login submitted an old decision")
	}
	if err := reject(c, load()); err != nil {
		t.Fatal(err)
	}
	if err := c.DecideInboxReview(t.Context(), load(), protocol.InteractionGateDecisionApproved, ""); !errors.Is(err, ErrReviewReceipt) || posts.Load() != 2 {
		t.Fatalf("accepted mismatched admission receipt: %v", err)
	}
}

func TestInboxReviewGateDecisions(t *testing.T) {
	for _, tc := range []struct {
		kind     protocol.InteractionGateKind
		decision protocol.InteractionGateDecision
		text     string
		key      string
	}{
		{"agent_question", "answered", "  blue  ", "answer"}, {"agent_question", "rejected", "", ""}, {"plan_confirm", "answered", "  blue  ", "guidance"}, {"spec_confirm", "answered", "blue", "guidance"}, {"supervision_review", "answered", "blue", "guidance"},
		{"browser_handoff", "approved", "", ""}, {"tool_approval", "rejected", "", ""}, {"diff_approval", "approved", "", ""},
	} {
		t.Run(string(tc.kind)+"/"+string(tc.decision), func(t *testing.T) {
			const path = "/api/v1/office-bridge/gates"
			thread := "thr_1"
			item := InboxItem{SourceType: "interaction_gate", SourceID: "gate_1", ApprovalID: "gate_1", GateKind: string(tc.kind), ChannelID: "chn_1", SpaceID: "sp_1", ConversationID: "cnv_1", ThreadID: thread}
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				g := protocol.InteractionGateDto{GateID: item.SourceID, SpaceID: item.SpaceID, ConversationID: item.ConversationID, ThreadID: &thread, GateKind: tc.kind, Decision: "pending", Nonce: "gate-version", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == path:
					q := r.URL.Query()
					if q.Get("decision") != "pending" || q.Get("conversation_id") != item.ConversationID || q.Get("space_id") != item.SpaceID {
						t.Error("wrong pending gate scope")
					}
					other := g
					other.ThreadID = nil
					other.Title = "another thread"
					json.NewEncoder(w).Encode(map[string]any{"items": []protocol.InteractionGateDto{other, g}})
				case r.Method == http.MethodPost && r.URL.Path == path+"/gate_1/decide":
					n := posts.Add(1)
					var req protocol.DecideInteractionGateRequest
					if json.NewDecoder(r.Body).Decode(&req) != nil || req.Decision != tc.decision || req.Nonce != g.Nonce || req.IdempotencyKey == "" {
						t.Error("unbound gate decision")
					}
					p := req.DecisionPayload
					if tc.key == "" && len(p) != 0 || tc.key != "" && string(p[tc.key]) != `"blue"` || (tc.key == "guidance") != (string(p["steer"]) == "true") {
						t.Error("wrong answer or guidance")
					}
					g.Decision = req.Decision
					g.DecisionPayloadJSON = p
					g.DecisionIdempotencyKey = &req.IdempotencyKey
					if n == 2 {
						key := "another-request"
						g.DecisionIdempotencyKey = &key
					}
					json.NewEncoder(w).Encode(protocol.DecideInteractionGateResponse{Ok: true, AlreadyDecided: true, Gate: g})
				default:
					t.Error("incorrect gate endpoint")
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			c := NewClient(srv.URL).ForChannel(item.ChannelID)
			load := func() *InboxReview {
				t.Helper()
				rev, err := c.LoadInboxReview(t.Context(), item)
				if err != nil || rev.Gate.ThreadID == nil || *rev.Gate.ThreadID != thread {
					t.Fatalf("wrong gate: %v", err)
				}
				return rev
			}
			detail := load()
			invalid, text := protocol.InteractionGateDecisionAnswered, "blue"
			if tc.kind == "agent_question" {
				invalid = protocol.InteractionGateDecisionApproved
			} else if tc.key == "guidance" {
				text = "  "
			}
			if err := c.DecideInboxReview(t.Context(), detail, invalid, text); err == nil || posts.Load() != 0 {
				t.Fatal("invalid action was sent")
			}
			if err := c.DecideInboxReview(t.Context(), detail, tc.decision, tc.text); err != nil {
				t.Fatal(err)
			}
			if err := c.DecideInboxReview(t.Context(), load(), tc.decision, tc.text); !errors.Is(err, ErrReviewReceipt) {
				t.Fatalf("accepted another request's replay: %v", err)
			}
			detail = load()
			detail.Gate.ExpiresAt = 1
			if err := c.DecideInboxReview(t.Context(), detail, tc.decision, tc.text); !errors.Is(err, ErrReviewUnavailable) || posts.Load() != 2 {
				t.Fatal("submitted after expiration")
			}
		})
	}
}
