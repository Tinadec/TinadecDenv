package sdk

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"tinadec.dev/denv/go-sdk/protocol"
)

var (
	ErrReviewUnavailable = errors.New("申请已处理、已过期或不再可见")
	ErrReviewReceipt     = errors.New("无法核对处理结果，请重新查看申请")
)

type AdmissionReview struct {
	ID            string `json:"id"`
	ChannelID     string `json:"channel_id"`
	SpaceID       string `json:"space_id"`
	UserID        string `json:"user_id"`
	DisplayName   string `json:"display_name"`
	Handle        string `json:"handle"`
	RequestedRole string `json:"requested_role"`
	Note          string `json:"note"`
	Status        string `json:"status"`
}

type DiffReview struct {
	ApprovalID     string `json:"approval_id"`
	SpaceID        string `json:"space_id"`
	ChannelID      string `json:"channel_id"`
	ConversationID string `json:"conversation_id"`
	FilePath       string `json:"file_path"`
	Summary        string `json:"summary"`
	RiskLevel      string `json:"risk_level"`
	UnifiedDiff    string `json:"unified_diff"`
	BaseSHA256     string `json:"base_sha256"`
	DiffSHA256     string `json:"diff_sha256"`
	Nonce          string `json:"nonce"`
	ExpiresAt      int64  `json:"expires_at"`
	Decision       string `json:"decision"`
}

// InboxReview binds a decision to the detail actually reviewed, not the inbox preview.
type InboxReview struct {
	Admission *AdmissionReview
	Diff      *DiffReview
	Gate      *protocol.InteractionGateDto

	item       InboxItem
	client     *Client
	session    *clientSession
	channelRev uint64
	deviceID   string
}

func (i InboxItem) diffPath() string {
	return "/api/v1/spaces/" + url.PathEscape(i.SpaceID) + "/diff-approvals/" + url.PathEscape(i.SourceID)
}

func (i InboxItem) matchesDiff(d *DiffReview) bool {
	return d.ApprovalID == i.SourceID && d.SpaceID == i.SpaceID && d.ConversationID == i.ConversationID &&
		(d.ChannelID == "" || d.ChannelID == i.ChannelID)
}

func (i InboxItem) matchesGate(g *protocol.InteractionGateDto) bool {
	return g.GateID == i.SourceID && g.SpaceID == i.SpaceID && g.ConversationID == i.ConversationID &&
		((g.ThreadID == nil && i.ThreadID == "") || (g.ThreadID != nil && *g.ThreadID == i.ThreadID)) &&
		g.GateKind.Valid() && string(g.GateKind) == i.GateKind
}

func (i InboxItem) matchesAdmission(a *AdmissionReview) bool {
	return a.ID == i.SourceID && a.ChannelID == i.ChannelID && a.SpaceID == i.SpaceID
}

func (d *DiffReview) pending() bool {
	return d.Decision == "pending" && d.ExpiresAt > time.Now().UnixMilli() && strings.TrimSpace(d.Nonce) != "" &&
		strings.TrimSpace(d.BaseSHA256) != "" && strings.TrimSpace(d.DiffSHA256) != "" && d.FilePath != "" && d.UnifiedDiff != ""
}

func pendingGate(g *protocol.InteractionGateDto) bool {
	return g.Decision == protocol.InteractionGateDecisionPending && strings.TrimSpace(g.Nonce) != "" && g.ExpiresAt > time.Now().UnixMilli()
}

// LoadInboxReview resolves an inbox notification against its pending source.
func (c *Client) LoadInboxReview(ctx context.Context, item InboxItem) (*InboxReview, error) {
	scope := c.authSnapshot()
	if scope.channelID == "" || item.ChannelID != scope.channelID || strings.TrimSpace(item.SourceID) == "" || item.SourceID != item.ApprovalID {
		return nil, ErrReviewUnavailable
	}
	review := &InboxReview{item: item, client: c, session: scope.session, channelRev: scope.channelRev, deviceID: scope.deviceID}
	switch item.SourceType {
	case "admission":
		var page struct{ Items []AdmissionReview }
		if err := c.doJSONWith(ctx, http.MethodGet, "/api/v1/admin/admissions?status=pending", &scope, nil, &page); err != nil {
			return nil, err
		}
		for n := range page.Items {
			a := &page.Items[n]
			if item.matchesAdmission(a) && a.Status == "pending" && a.UserID != "" {
				found := *a
				review.Admission = &found
				return review, nil
			}
		}
	case "diff_approval":
		if item.SpaceID == "" {
			return nil, ErrReviewUnavailable
		}
		var res struct{ Approval DiffReview }
		if err := c.doJSONWith(ctx, http.MethodGet, item.diffPath(), &scope, nil, &res); err != nil {
			return nil, err
		}
		d := &res.Approval
		if item.matchesDiff(d) && d.pending() {
			review.Diff = d
			return review, nil
		}
	case "interaction_gate":
		if item.SpaceID == "" {
			return nil, ErrReviewUnavailable
		}
		q := url.Values{"space_id": {item.SpaceID}, "conversation_id": {item.ConversationID}, "decision": {"pending"}, "limit": {"200"}}
		var page struct{ Items []protocol.InteractionGateDto }
		if err := c.doJSONWith(ctx, http.MethodGet, "/api/v1/office-bridge/gates?"+q.Encode(), &scope, nil, &page); err != nil {
			return nil, err
		}
		for n := range page.Items {
			g := &page.Items[n]
			if item.matchesGate(g) && pendingGate(g) {
				found := *g
				review.Gate = &found
				return review, nil
			}
		}
	}
	return nil, ErrReviewUnavailable
}

// ExpiresAt is a Unix timestamp in milliseconds, or zero for a join request.
func (r *InboxReview) ExpiresAt() int64 {
	if r.Diff != nil {
		return r.Diff.ExpiresAt
	}
	if r.Gate != nil {
		return r.Gate.ExpiresAt
	}
	return 0
}

// SupportsGuidance identifies confirmations that accept a steering response.
func (r *InboxReview) SupportsGuidance() bool {
	if r.Gate == nil {
		return false
	}
	switch r.Gate.GateKind {
	case protocol.InteractionGateKindPlanConfirm, protocol.InteractionGateKindSpecConfirm, protocol.InteractionGateKindSupervisionReview:
		return true
	}
	return false
}

// DecideInboxReview checks both the login and the channel view that loaded the detail.
// A successful HTTP response alone does not confirm that this decision won.
func (c *Client) DecideInboxReview(ctx context.Context, r *InboxReview, decision protocol.InteractionGateDecision, text string) error {
	s := c.authSnapshot()
	if r == nil || c != r.client || s.session != r.session || s.deviceID != r.deviceID ||
		s.channelRev != r.channelRev || s.channelID != r.item.ChannelID {
		return ErrReviewUnavailable
	}
	item := r.item
	action := ""
	var payload map[string]json.RawMessage
	switch decision {
	case protocol.InteractionGateDecisionApproved:
		if r.Gate != nil && r.Gate.GateKind == protocol.InteractionGateKindAgentQuestion {
			return errors.New("请回答问题或拒绝请求")
		}
		action = "approve"
	case protocol.InteractionGateDecisionRejected:
		action = "reject"
	case protocol.InteractionGateDecisionAnswered:
		text = strings.TrimSpace(text)
		if text == "" {
			return errors.New("请输入回复")
		}
		raw, err := json.Marshal(text)
		if err != nil {
			return err
		}
		switch {
		case r.Gate != nil && r.Gate.GateKind == protocol.InteractionGateKindAgentQuestion:
			payload = map[string]json.RawMessage{"answer": raw}
		case r.SupportsGuidance():
			payload = map[string]json.RawMessage{"steer": json.RawMessage("true"), "guidance": raw}
		default:
			return errors.New("此申请不支持回复")
		}
	default:
		return errors.New("不支持的审批决定")
	}
	switch item.SourceType {
	case "admission":
		a := r.Admission
		if a == nil || !item.matchesAdmission(a) || a.UserID == "" || a.Status != "pending" {
			return ErrReviewUnavailable
		}
		var out AdmissionReview
		path := "/api/v1/admin/admissions/" + url.PathEscape(item.SourceID) + "/" + action
		if err := c.doJSONWith(ctx, http.MethodPost, path, &s, nil, &out); err != nil {
			return err
		}
		if !item.matchesAdmission(&out) || out.UserID != a.UserID || out.Status != string(decision) {
			return ErrReviewReceipt
		}
	case "diff_approval":
		d := r.Diff
		if d == nil || !item.matchesDiff(d) || !d.pending() {
			return ErrReviewUnavailable
		}
		body := map[string]string{"action": action, "nonce": d.Nonce, "expected_base_sha256": d.BaseSHA256, "expected_diff_sha256": d.DiffSHA256}
		var out struct {
			OK             bool       `json:"ok"`
			Applied        bool       `json:"applied"`
			AlreadyDecided bool       `json:"already_decided"`
			Approval       DiffReview `json:"approval"`
		}
		if err := c.doJSONWith(ctx, http.MethodPost, item.diffPath()+"/decision", &s, body, &out); err != nil {
			return err
		}
		if out.AlreadyDecided {
			return ErrReviewUnavailable
		}
		a := &out.Approval
		if !out.OK || !out.Applied || !item.matchesDiff(a) || a.Decision != string(decision) ||
			a.FilePath != d.FilePath || a.Nonce != d.Nonce || a.DiffSHA256 != d.DiffSHA256 || a.BaseSHA256 != d.BaseSHA256 {
			return ErrReviewReceipt
		}
	case "interaction_gate":
		g := r.Gate
		if g == nil || !item.matchesGate(g) || !pendingGate(g) {
			return ErrReviewUnavailable
		}
		body := protocol.DecideInteractionGateRequest{Decision: decision, Nonce: g.Nonce, IdempotencyKey: "mygo_" + rand.Text(), DecisionPayload: payload}
		var out protocol.DecideInteractionGateResponse
		path := "/api/v1/office-bridge/gates/" + url.PathEscape(item.SourceID) + "/decide"
		if err := c.doJSONWith(ctx, http.MethodPost, path, &s, body, &out); err != nil {
			return err
		}
		a := &out.Gate
		if !out.Ok || !item.matchesGate(a) || a.Nonce != g.Nonce || a.Decision != decision ||
			a.DecisionIdempotencyKey == nil || *a.DecisionIdempotencyKey != body.IdempotencyKey {
			return ErrReviewReceipt
		}
	default:
		return ErrReviewUnavailable
	}
	return nil
}
