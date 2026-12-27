package app

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

type reviewDialog struct {
	item           sdk.InboxItem
	detail         *ui.Signal[*sdk.InboxReview]
	busy           *ui.Signal[bool]
	problem, reply *ui.Signal[string]
	cancel         context.CancelFunc
}

func (m *AppModel) mayReview(item sdk.InboxItem) bool {
	if !m.Authenticated || item.ChannelID == "" || item.ChannelID != m.activeClient.ChannelID() ||
		item.SourceID == "" || item.ApprovalID != item.SourceID || item.ItemID == "" {
		return false
	}
	switch item.SourceType {
	case "admission":
		return m.IsChannelAdmin()
	case "diff_approval", "interaction_gate":
		return (m.IsChannelAdmin() || m.BaseRole == "member") && item.SpaceID != "" &&
			(item.ConversationID == "" || m.conversation(item.ConversationID) != nil)
	}
	return false
}

func (m *AppModel) openReview(item sdk.InboxItem) {
	if m.review.Peek() != nil || !m.mayReview(item) || m.ShellState.ActiveSection != "inbox" {
		return
	}
	d := &reviewDialog{
		item: item, detail: ui.NewSignal[*sdk.InboxReview](nil),
		busy: ui.NewSignal(false), problem: ui.NewSignal(""), reply: ui.NewSignal(""),
	}
	m.review.Set(d)
	m.requestReview(d, "", "")
}

func (m *AppModel) closeReview() {
	if d := m.review.Peek(); d != nil {
		if d.cancel != nil {
			d.cancel()
		}
		d.busy.Set(false)
		m.review.Set(nil)
	}
}

func reviewUnavailable(err error) bool {
	if errors.Is(err, sdk.ErrReviewUnavailable) {
		return true
	}
	var p *sdk.APIError
	if !errors.As(err, &p) {
		return false
	}
	switch p.Code {
	case "admission_already_decided", "diff_approval_expired", "diff_approval_not_found",
		"interaction_gate_expired", "interaction_gate_already_decided", "interaction_gate_not_found":
		return true
	}
	return p.StatusCode == http.StatusGone
}

// Empty decision loads the current detail. The dialog, not just the item ID,
// owns the request: reopening the same row must not accept the first response.
func (m *AppModel) requestReview(d *reviewDialog, decision protocol.InteractionGateDecision, text string) {
	if m.review.Peek() != d || d.busy.Peek() || !m.mayReview(d.item) {
		return
	}
	detail := d.detail.Peek()
	if decision != "" {
		if m.channelReadOnly || detail == nil || (decision == protocol.InteractionGateDecisionAnswered && strings.TrimSpace(text) == "") {
			return
		}
	} else if detail != nil {
		return
	}
	client, rev := m.activeClient, m.policyRev
	ctx, cancel := context.WithTimeout(m.workspaceCtx, 25*time.Second)
	d.cancel = cancel
	d.busy.Set(true)
	d.problem.Set("")
	go func() {
		defer cancel()
		var err error
		if decision == "" {
			detail, err = client.LoadInboxReview(ctx, d.item)
		} else {
			err = client.DecideInboxReview(ctx, detail, decision, text)
		}
		m.onClient(client, func() {
			if m.review.Peek() != d {
				return
			}
			d.cancel = nil
			d.busy.Set(false)
			if !m.mayReview(d.item) {
				m.closeReview()
				return
			}
			switch {
			case reviewUnavailable(err):
				m.retireReview(d, "申请已处理、已过期或不再可见")
			case isReadonlyExpired(err):
				m.noteWriteFailure(rev, err)
				if detail == nil || !m.channelReadOnly {
					d.detail.Set(nil)
					d.problem.Set("无法处理，请刷新频道许可")
				}
				m.bumpLocked()
			case err != nil:
				var p *sdk.APIError
				switch {
				case errors.Is(err, sdk.ErrReviewReceipt), errors.As(err, &p) &&
					(p.StatusCode == http.StatusConflict || p.StatusCode == http.StatusForbidden || p.StatusCode == http.StatusNotFound):
					d.detail.Set(nil)
					d.problem.Set("申请状态或权限已变化，请重新加载核对")
				case decision == "":
					d.problem.Set("加载申请失败，请重试")
				default:
					d.problem.Set("未能确认提交结果，请重新加载核对")
					d.detail.Set(nil)
				}
			case decision == "":
				d.detail.Set(detail)
			default:
				label := "已拒绝"
				if decision == protocol.InteractionGateDecisionApproved {
					label = "已批准"
				} else if decision == protocol.InteractionGateDecisionAnswered {
					label = "已回复"
				}
				m.retireReview(d, label)
			}
		})
	}()
}

func (m *AppModel) retireReview(d *reviewDialog, message string) {
	m.closeReview()
	if i := slices.IndexFunc(m.InboxItems, func(item sdk.InboxItem) bool { return item.ItemID == d.item.ItemID }); i >= 0 {
		item := m.InboxItems[i]
		if !item.Read {
			m.InboxUnreadCount = max(0, m.InboxUnreadCount-1)
			if m.inboxCounts[item.Category] > 0 {
				m.inboxCounts[item.Category]--
			}
		}
		m.InboxItems = slices.Delete(m.InboxItems, i, i+1)
	}
	m.ShowToast(message)
	m.invalidateInbox()
	m.bumpLocked()
}
