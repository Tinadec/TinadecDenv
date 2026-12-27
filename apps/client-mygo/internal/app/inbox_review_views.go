package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	tinadecui "github.com/Tinadec/TinadecUI/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

func (m *AppModel) renderReviewDialog(c *ui.Context, t tinadecui.Tokens) {
	ui.Watch(m.review.Get, func(current, prev *reviewDialog) {
		if prev == nil || current != nil {
			return
		}
		if prev.busy.Peek() && prev.detail.Peek() != nil {
			m.review.Set(prev)
		} else if prev.cancel != nil {
			prev.cancel()
		}
	})
	ui.DialogFor(m.review, func(d *reviewDialog, panel ui.Element) {
		panel.Style(style.Width(style.Fill), style.MaxWidth(660), style.MinWidth(0), style.Height(style.Fill), style.MaxHeight(640), style.Padding(14), style.Gap(10), style.Background(t.Panel), style.Radius(tinadecui.RadiusIsland))
		ui.Row().Style(style.Align(style.Center), style.Width(style.Fill), style.Shrink(0)).Children(func() {
			ui.Text("申请详情").Style(style.Grow(1), style.MinWidth(0), style.FontWeight(style.Semibold), style.TextColor(t.TextPrimary))
			tinadecui.ButtonWith(c, "关闭详情", tinadecui.ButtonOptions{Variant: tinadecui.ButtonSecondary, Size: tinadecui.SizeSM, OnClick: m.closeReview}).Disabled(func() bool { return d.busy.Get() && d.detail.Get() != nil })
		})
		ui.DynamicOn(d.detail.Get, func(detail *sdk.InboxReview) {
			if detail == nil {
				ui.DynamicOn(d.problem.Get, func(problem string) {
					if problem == "" {
						ui.Text("正在加载申请…").Style(style.TextColor(t.TextSecondary))
						return
					}
					ui.Text(problem).Style(style.Width(style.Fill), style.TextColor(t.Danger))
					tinadecui.ButtonWith(c, "重新加载", tinadecui.ButtonOptions{Variant: tinadecui.ButtonSecondary, OnClick: func() { m.requestReview(d, "", "") }}).Disabled(d.busy.Get)
				})
				return
			}
			expired := ui.NewSignal(false)
			if until := detail.ExpiresAt(); until != 0 {
				remaining := time.Until(time.UnixMilli(until))
				if remaining > 0 {
					ui.OnCleanup(c.After(remaining, func() { expired.Set(true) }))
				} else {
					expired.Set(true)
				}
			}
			lockReason := func() string {
				switch {
				case d.busy.Get():
					return "正在提交…"
				case expired.Get():
					return "申请已过期"
				case m.watchChannelReadOnly():
					return readonlyNotice
				}
				return ""
			}
			locked := func() bool { return lockReason() != "" }
			ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Shrink(0), style.Gap(10)).Children(func() {
					line := func(s string) {
						if s != "" {
							ui.Text(s).Style(style.Width(style.Fill), style.Shrink(0), style.TextColor(t.TextPrimary), style.FontSize(t.Type.Body))
						}
					}
					line(d.item.ConversationTitle)
					if d.item.SpaceID != "" {
						line("空间：" + d.item.SpaceID)
					}
					approve := "批准"
					replyLabel := ""
					switch {
					case detail.Admission != nil:
						a := detail.Admission
						line(fmt.Sprintf("%s（@%s）", a.DisplayName, a.Handle))
						role := a.RequestedRole
						if role == "" {
							role = "member"
						}
						line("申请角色：" + role)
						line(a.Note)
						approve = "同意加入"
					case detail.Diff != nil:
						diff := detail.Diff
						line(diff.FilePath)
						line("风险级别：" + diff.RiskLevel)
						line(diff.Summary)
						line(diff.UnifiedDiff)
						approve = "批准变更"
					case detail.Gate != nil:
						gate := detail.Gate
						line(gateKindLabel(gate.GateKind))
						line(gate.Title)
						if gate.Summary != nil {
							line(*gate.Summary)
						}
						renderGatePayload(c, d, gate, line, locked)
						switch {
						case gate.GateKind == protocol.InteractionGateKindAgentQuestion:
							approve, replyLabel = "", "发送回答"
						case gate.GateKind == protocol.InteractionGateKindBrowserHandoff:
							approve = "接管并继续"
						case detail.SupportsGuidance():
							replyLabel = "发送纠偏反馈"
						}
					}
					if until := detail.ExpiresAt(); until != 0 {
						line("有效期至 " + time.UnixMilli(until).Local().Format("2006-01-02 15:04:05"))
					}
					ui.DynamicOn(lockReason, func(reason string) {
						if reason != "" {
							line(reason)
							return
						}
						if replyLabel != "" {
							ui.TextArea(d.reply).Lines(1, 4).Label("申请回复").Placeholder("填写回复内容").Style(style.Width(style.Fill), style.MinWidth(0))
							tinadecui.ButtonWith(c, replyLabel, tinadecui.ButtonOptions{FullWidth: true, Variant: tinadecui.ButtonPrimary, OnClick: func() { m.requestReview(d, protocol.InteractionGateDecisionAnswered, d.reply.Peek()) }}).Disabled(func() bool { return strings.TrimSpace(d.reply.Get()) == "" })
						}
						ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Shrink(0)).Children(func() {
							if approve != "" {
								tinadecui.ButtonWith(c, approve, tinadecui.ButtonOptions{Variant: tinadecui.ButtonPrimary, OnClick: func() { m.requestReview(d, protocol.InteractionGateDecisionApproved, "") }})
							}
							tinadecui.ButtonWith(c, "拒绝", tinadecui.ButtonOptions{Variant: tinadecui.ButtonSecondary, OnClick: func() { m.requestReview(d, protocol.InteractionGateDecisionRejected, "") }})
						})
					})
				})
			})
		})
	})
}

func gateKindLabel(kind protocol.InteractionGateKind) string {
	switch kind {
	case protocol.InteractionGateKindToolApproval:
		return "工具执行审批"
	case protocol.InteractionGateKindDiffApproval:
		return "代码变更审批"
	case protocol.InteractionGateKindPlanConfirm:
		return "计划确认"
	case protocol.InteractionGateKindSpecConfirm:
		return "规范确认"
	case protocol.InteractionGateKindSupervisionReview:
		return "监督复核"
	case protocol.InteractionGateKindBrowserHandoff:
		return "浏览器接管确认"
	case protocol.InteractionGateKindAgentQuestion:
		return "智能体提问"
	}
	return string(kind)
}

func renderGatePayload(c *ui.Context, d *reviewDialog, gate *protocol.InteractionGateDto, line func(string), locked func() bool) {
	payload := gate.PayloadJSON
	for _, key := range []string{"tool_name", "args_preview", "url", "file_path", "risk_level", "unified_diff", "question"} {
		if raw := payload[key]; len(raw) > 0 {
			var value string
			if json.Unmarshal(raw, &value) != nil {
				value = string(raw)
			}
			line(value)
		}
	}
	var steps []string
	if len(payload["steps"]) != 0 && json.Unmarshal(payload["steps"], &steps) == nil {
		for i, step := range steps {
			line(fmt.Sprintf("%d. %s", i+1, step))
		}
	}
	if gate.GateKind != protocol.InteractionGateKindAgentQuestion {
		return
	}
	var choices []string
	if len(payload["choices"]) != 0 && json.Unmarshal(payload["choices"], &choices) == nil {
		for i, choice := range choices {
			if strings.TrimSpace(choice) == "" {
				continue
			}
			line(choice)
			tinadecui.ButtonWith(c, fmt.Sprintf("选择第 %d 项", i+1), tinadecui.ButtonOptions{Size: tinadecui.SizeSM, Variant: tinadecui.ButtonSecondary, OnClick: func() { d.reply.Set(choice) }}).Disabled(locked)
		}
	}
}
