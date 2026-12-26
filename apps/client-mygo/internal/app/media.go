package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tinadecui "github.com/Tinadec/TinadecUI/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/core"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

// ShowToast displays a brief non-intrusive status pill at the bottom center.
func (m *AppModel) ShowToast(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	m.post(func() {
		m.ToastText.Set(text)
	})
	go func(shown string) {
		time.Sleep(3200 * time.Millisecond)
		m.post(func() {
			if m.ToastText.Peek() == shown {
				m.ToastText.Set("")
			}
		})
	}(text)
}

// OpenLightbox opens an image URL in the immersive native Lightbox modal.
func (m *AppModel) OpenLightbox(rawURL, title string) {
	if strings.TrimSpace(rawURL) == "" {
		return
	}
	m.LightboxTitle.Set(title)
	m.LightboxURL.Set(rawURL)
}

// CloseLightbox dismisses the Lightbox modal.
func (m *AppModel) CloseLightbox() {
	m.LightboxURL.Set("")
	m.LightboxTitle.Set("")
}

// GetOrFetchBitmap returns a decoded *ui.Bitmap for rawURL if cached, or kicks off
// a background singleflight download via core.MediaCache and bumps MediaRev on completion.
func (m *AppModel) GetOrFetchBitmap(rawURL string) *ui.Bitmap {
	fullURL := core.ResolveMediaURL(rawURL, m.activeClient.BaseURL())
	if fullURL == "" {
		return nil
	}
	if bmp, ok := m.bitmaps[fullURL]; ok {
		return bmp
	}
	if m.mediaCache == nil {
		return nil
	}
	client := m.activeClient
	m.mediaCache.FetchAsync(m.workspaceCtx, rawURL, client.BaseURL(), client.AccessToken(), func(resolved string, data []byte) {
		bmp, err := ui.DecodeBitmap(data)
		if err != nil || bmp == nil {
			return
		}
		m.onClient(client, func() {
			if m.bitmaps[resolved] != nil {
				return
			}
			m.bitmaps[resolved] = bmp
			m.MediaRev.Set(m.MediaRev.Peek() + 1)
		})
	})
	return m.bitmaps[fullURL]
}

// AuthorAvatarURL resolves a sender's avatar URL from self profile or member directory.
func (m *AppModel) AuthorAvatarURL(senderID string) string {
	if m.SelfUser != nil && m.SelfUser.ID == senderID && strings.TrimSpace(m.SelfUser.AvatarURL) != "" {
		return strings.TrimSpace(m.SelfUser.AvatarURL)
	}
	for _, mem := range m.Members {
		if mem.UserID == senderID && strings.TrimSpace(mem.AvatarURL) != "" {
			return strings.TrimSpace(mem.AvatarURL)
		}
	}
	return ""
}

// ConversationAvatarURL resolves a conversation's avatar URL (group avatar or DM peer avatar).
func (m *AppModel) ConversationAvatarURL(conv protocol.ConversationDto) string {
	if conv.AvatarURL != nil && strings.TrimSpace(*conv.AvatarURL) != "" {
		return strings.TrimSpace(*conv.AvatarURL)
	}
	return ""
}

// renderRealAvatar renders a crisp real ui.Image bitmap when available (reacting to MediaRev),
// gracefully falling back to TinadecUI's monochrome monogram avatar.
func (m *AppModel) renderRealAvatar(c *ui.Context, t tinadecui.Tokens, rawURL, fallbackName string, size float32, circle bool) {
	radius := tinadecui.RadiusControl
	if circle {
		radius = size / 2
	}
	if strings.TrimSpace(rawURL) == "" {
		tinadecui.Avatar(c, fallbackName, size)
		return
	}
	ui.DynamicOn(m.MediaRev.Get, func(int) {
		if bmp := m.GetOrFetchBitmap(rawURL); bmp != nil {
			ui.Image(bmp).
				Fit(ui.Cover).
				Style(
					style.Width(size),
					style.Height(size),
					style.Radius(radius),
					style.Shrink(0),
				)
			return
		}
		tinadecui.Avatar(c, fallbackName, size)
	})
}

func (m *AppModel) pickUpload(title string, avatar bool, selected func([]string)) {
	picker := m.pickFiles
	if picker == nil {
		m.ShowToast("当前环境不支持文件选择器")
		return
	}
	client := m.activeClient
	go func() {
		paths, err := picker(title, avatar)
		m.onClient(client, func() {
			if err != nil {
				m.ShowToast(err.Error())
			} else if len(paths) != 0 {
				selected(paths)
			}
		})
	}()
}

func (m *AppModel) PickAndUploadAttachmentAsync() {
	id := m.ActiveConvID
	m.pickUpload("选择图片或文件", false, func(paths []string) {
		if id == m.ActiveConvID {
			m.UploadFilesFromPathsAsync(paths)
		}
	})
}

func (m *AppModel) PickAndUploadChannelAvatarAsync() {
	m.pickUpload("选择频道图标", true, func(paths []string) {
		path := paths[0]
		_ = m.request(nil, true, "上传图标", func(ctx context.Context, client *sdk.Client) error {
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			res, err := client.UploadChannelAvatar(ctx, raw, mimeFromFileExt(path))
			if err != nil {
				return err
			}
			m.onClient(client, func() {
				if res.Channel != nil {
					m.applyChannelUpdateLocked(*res.Channel)
				}
				m.ChannelAvatarInput.Set(res.AvatarURL)
				m.saveStateLocked()
				m.bumpLocked()
			})
			return nil
		})
	})
}

func (m *AppModel) pickGroupAvatar(g *groupDraft) {
	edit := g.editTitle
	m.pickUpload("选择群聊头像", true, func(paths []string) {
		if !m.editingGroup(g) || g.editTitle != edit {
			return
		}
		path := paths[0]
		g.busy.Set(true)
		g.problem.Set("")
		_ = m.request(nil, true, "", func(ctx context.Context, client *sdk.Client) error {
			raw, err := os.ReadFile(path)
			var updated *protocol.ConversationDto
			if err == nil {
				var res *sdk.ConversationAvatarUploadResponse
				res, err = client.UploadConversationAvatar(ctx, g.id, raw, mimeFromFileExt(path))
				if err == nil {
					updated = res.Conversation
				}
			}
			m.onGroupResult(client, g, func() { m.finishGroupUpdate(g, updated, err) })
			return err
		})
	})
}

func (m *AppModel) UploadFilesFromPathsAsync(paths []string) {
	id := m.ActiveConvID
	if len(paths) == 0 || id == "" || sdk.IsGlobalDMID(id) {
		return
	}
	client, parent := m.activeClient, m.workspaceCtx
	go func() {
		for _, path := range paths {
			if parent.Err() != nil {
				return
			}
			ctx, cancel := context.WithTimeout(parent, 45*time.Second)
			msg, err := sendAttachment(ctx, client, id, path)
			cancel()
			m.onClient(client, func() {
				if err != nil {
					m.ShowToast(filepath.Base(path) + " 发送失败: " + err.Error())
					return
				}
				m.upsertMessageLocked(*msg)
				m.bumpLocked()
			})
		}
	}()
}

func sendAttachment(ctx context.Context, client *sdk.Client, id, path string) (*protocol.MessageDto, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() {
		return nil, fmt.Errorf("请选择普通文件")
	}
	att, err := client.UploadAttachment(ctx, id, stat.Name(), mimeFromFileExt(path), f, stat.Size())
	if err != nil {
		return nil, err
	}
	meta := map[string]any{"id": att.ID, "name": stat.Name(), "mimeType": att.MimeType, "size": att.SizeBytes, "url": "/api/v1/media/attachments/" + att.ID}
	return client.SendMessageWithOptions(ctx, id, sdk.SendMessageOptions{BodyText: stat.Name(), PayloadJSON: map[string]any{"attachments": []any{meta}}})
}

func (m *AppModel) downloadAttachment(c *ui.Context, att AttachmentSummary) {
	_ = m.request(nil, true, "下载附件", func(ctx context.Context, client *sdk.Client) error {
		link, err := client.AttachmentDownloadURL(ctx, att.ID)
		if err == nil {
			m.onClient(client, func() { m.openExternalURL(c, link) })
		}
		return err
	})
}

func mimeFromFileExt(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	default:
		return "application/octet-stream"
	}
}

func isImageAttachment(att AttachmentSummary) bool {
	mime := strings.ToLower(strings.TrimSpace(att.Mime))
	if strings.HasPrefix(mime, "image/") {
		return true
	}
	ext := strings.ToLower(filepath.Ext(att.Name))
	return ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".gif" || ext == ".webp"
}

// InlineApprovalCardView parses an approval_card payload for Hifox-style inline HITL interaction.
type InlineApprovalCardView struct {
	ApprovalID        string
	Title             string
	ToolName          string
	RiskLevel         string
	Decision          string
	ParamsSummary     string
	eligibleApprovers []string
}

func (card *InlineApprovalCardView) canDecide(user *protocol.UserDto) bool {
	return user != nil && (card.Decision == "" || card.Decision == "pending") && slices.Contains(card.eligibleApprovers, user.ID)
}

func extractInlineApprovalCard(msg protocol.MessageDto) *InlineApprovalCardView {
	if msg.Kind != protocol.MessageKindApprovalCard || msg.SenderKind != protocol.MessageSenderKindAgent || sdk.IsGlobalDMID(msg.ConversationID) || IsMessageRecalled(msg) {
		return nil
	}
	var approvalID string
	if raw, ok := msg.PayloadJSON["approval_id"]; ok {
		_ = json.Unmarshal(raw, &approvalID)
	}
	if strings.TrimSpace(approvalID) == "" {
		return nil
	}
	card := &InlineApprovalCardView{
		ApprovalID: approvalID,
		Title:      strings.TrimSpace(msg.BodyText),
	}
	var eligible []string
	if json.Unmarshal(msg.PayloadJSON["eligible_approver_ids"], &eligible) == nil {
		card.eligibleApprovers = eligible
	}
	if raw := msg.PayloadJSON["params_summary"]; len(raw) > 0 && string(raw) != "{}" && string(raw) != "null" {
		card.ParamsSummary = string(raw)
	}
	if raw, ok := msg.PayloadJSON["tool_name"]; ok {
		_ = json.Unmarshal(raw, &card.ToolName)
	}
	if raw, ok := msg.PayloadJSON["risk_level"]; ok {
		_ = json.Unmarshal(raw, &card.RiskLevel)
	}
	if raw, ok := msg.PayloadJSON["decision"]; ok {
		_ = json.Unmarshal(raw, &card.Decision)
	}
	if card.Title == "" {
		if card.ToolName != "" {
			card.Title = "工具执行审批: " + card.ToolName
		} else {
			card.Title = "待确认的高风险审批请求"
		}
	}
	return card
}

func calendarDayKey(tsMs int64) string {
	if tsMs <= 0 {
		return ""
	}
	t := time.UnixMilli(tsMs).Local()
	return fmt.Sprintf("%04d-%02d-%02d", t.Year(), t.Month(), t.Day())
}

func formatDateDividerLabel(tsMs int64) string {
	if tsMs <= 0 {
		return ""
	}
	target := time.UnixMilli(tsMs).Local()
	now := time.Now().Local()
	today := calendarDayKey(now.UnixMilli())
	yesterday := calendarDayKey(now.AddDate(0, 0, -1).UnixMilli())
	k := calendarDayKey(tsMs)
	if k == today {
		return "今天"
	}
	if k == yesterday {
		return "昨天"
	}
	if target.Year() == now.Year() {
		return fmt.Sprintf("%d月%d日", target.Month(), target.Day())
	}
	return fmt.Sprintf("%d年%d月%d日", target.Year(), target.Month(), target.Day())
}

func formatMessageClock(tsMs int64) string {
	if tsMs <= 0 {
		return ""
	}
	return time.UnixMilli(tsMs).Local().Format("15:04")
}

// shouldGroupWithPrev implements Feishu/Slack/Discord 5-minute same-author consecutive grouping.
func shouldGroupWithPrev(prev, cur protocol.MessageDto) bool {
	if prev.SenderID == "" || prev.SenderID != cur.SenderID {
		return false
	}
	if prev.SenderKind != cur.SenderKind {
		return false
	}
	if IsMessageRecalled(prev) || IsMessageRecalled(cur) {
		return false
	}
	if cur.ReplyToID != nil && strings.TrimSpace(*cur.ReplyToID) != "" {
		return false
	}
	if calendarDayKey(prev.CreatedAt) != calendarDayKey(cur.CreatedAt) {
		return false
	}
	diff := cur.CreatedAt - prev.CreatedAt
	return diff >= 0 && diff <= 5*60*1000
}
