package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tinadecui "github.com/Tinadec/TinadecUI/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/core"
	"tinadec.dev/denv/go-sdk/protocol"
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
	m.bitmapMu.RLock()
	if bmp, ok := m.bitmaps[fullURL]; ok {
		m.bitmapMu.RUnlock()
		return bmp
	}
	m.bitmapMu.RUnlock()

	if m.mediaCache == nil {
		return nil
	}
	if data, ok := m.mediaCache.Get(fullURL); ok {
		if bmp, err := ui.DecodeBitmap(data); err == nil && bmp != nil {
			m.bitmapMu.Lock()
			m.bitmaps[fullURL] = bmp
			m.bitmapMu.Unlock()
			return bmp
		}
	}

	m.mediaCache.FetchAsync(m.bgCtx, rawURL, m.activeClient.BaseURL(), m.activeClient.AccessToken(), func(resolved string, data []byte) {
		bmp, err := ui.DecodeBitmap(data)
		if err != nil || bmp == nil {
			return
		}
		m.bitmapMu.Lock()
		m.bitmaps[resolved] = bmp
		m.bitmapMu.Unlock()
		m.post(func() {
			m.MediaRev.Set(m.MediaRev.Peek() + 1)
		})
	})
	return nil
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

// CreateTaskFromMessageAsync converts a chat message into a Kanban work item (Hifox / Feishu workflow).
func (m *AppModel) CreateTaskFromMessageAsync(msg protocol.MessageDto) {
	text := strings.TrimSpace(msg.BodyText)
	if text == "" {
		return
	}
	firstLine := strings.TrimSpace(strings.Split(text, "\n")[0])
	if len([]rune(firstLine)) > 64 {
		firstLine = string([]rune(firstLine)[:64]) + "…"
	}
	convID := msg.ConversationID
	if convID == "" {
		convID = m.ActiveConvID
	}
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		item, err := m.activeClient.CreateWorkItem(ctx, firstLine, convID)
		if err != nil {
			m.ShowToast("转为看板任务失败: " + err.Error())
			return
		}
		m.post(func() {
			if item != nil {
				m.WorkItems = append([]protocol.WorkItemDto{*item}, m.WorkItems...)
			}
			m.bumpLocked()
		})
		m.ShowToast("已转为看板任务: " + firstLine)
	}()
}

// DecideInlineApprovalAsync approves or denies an inline HITL approval card directly from chat.
func (m *AppModel) DecideInlineApprovalAsync(approvalID string, approve bool) {
	if strings.TrimSpace(approvalID) == "" {
		return
	}
	decision := protocol.ApprovalDecisionValueRejected
	label := "已拒绝审批请求"
	if approve {
		decision = protocol.ApprovalDecisionValueApproved
		label = "已批准审批请求"
	}
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		if err := m.activeClient.DecideApproval(ctx, approvalID, decision, ""); err != nil {
			m.ShowToast("审批操作失败: " + err.Error())
			return
		}
		m.ShowToast(label)
		m.RefreshActiveMessagesAsync()
		m.RefreshInboxAsync()
	}()
}

// PickAndUploadAttachmentAsync opens the native OS file picker and uploads selected files to chat.
func (m *AppModel) PickAndUploadAttachmentAsync() {
	if m.pickFiles == nil {
		m.AttachOpen = !m.AttachOpen
		m.bumpLocked()
		return
	}
	go func() {
		paths, err := m.pickFiles("选择要发送的图片或文件", false)
		if err != nil || len(paths) == 0 {
			return
		}
		m.UploadFilesFromPathsAsync(paths)
	}()
}

// UploadFilesFromPathsAsync uploads one or more local files (from file picker or drag-and-drop).
func (m *AppModel) UploadFilesFromPathsAsync(paths []string) {
	if len(paths) == 0 || m.ActiveConvID == "" {
		return
	}
	go func() {
		for _, p := range paths {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			m.post(func() {
				m.AttachPathInput.Set(p)
			})
			ctx, cancel := context.WithTimeout(m.bgCtx, 25*time.Second)
			err := m.SendAttachmentFileSync(ctx)
			cancel()
			if err == nil {
				m.ShowToast("已发送文件: " + filepath.Base(p))
			}
		}
	}()
}

// PickAndUploadChannelAvatarAsync opens the native OS image picker and updates the active channel icon.
func (m *AppModel) PickAndUploadChannelAvatarAsync() {
	if m.pickFiles == nil {
		m.ShowToast("当前环境不支持系统文件选择器")
		return
	}
	go func() {
		paths, err := m.pickFiles("选择频道图标 (PNG/JPG/WebP/GIF)", true)
		if err != nil || len(paths) == 0 {
			return
		}
		path := strings.TrimSpace(paths[0])
		if path == "" {
			return
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			m.ShowToast("读取图标失败: " + err.Error())
			return
		}
		mime := mimeFromFileExt(path)
		ctx, cancel := context.WithTimeout(m.bgCtx, 15*time.Second)
		defer cancel()
		upRes, err := m.activeClient.UploadChannelAvatar(ctx, raw, mime)
		if err != nil {
			m.ShowToast("上传频道图标失败: " + err.Error())
			return
		}
		m.post(func() {
			if upRes != nil && upRes.Channel != nil {
				m.applyChannelUpdateLocked(*upRes.Channel)
				m.ChannelAvatarInput.Set(upRes.AvatarURL)
			}
			m.saveStateLocked()
			m.bumpLocked()
		})
		m.ShowToast("频道图标已同步至所有端")
	}()
}

// PickAndUploadGroupAvatarAsync opens the native OS image picker and updates the active group avatar.
func (m *AppModel) PickAndUploadGroupAvatarAsync() {
	convID := m.ActiveConvID
	if convID == "" || m.pickFiles == nil {
		return
	}
	go func() {
		paths, err := m.pickFiles("选择群聊头像 (PNG/JPG/WebP/GIF)", true)
		if err != nil || len(paths) == 0 {
			return
		}
		path := strings.TrimSpace(paths[0])
		if path == "" {
			return
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			m.ShowToast("读取群头像失败: " + err.Error())
			return
		}
		mime := mimeFromFileExt(path)
		ctx, cancel := context.WithTimeout(m.bgCtx, 15*time.Second)
		defer cancel()
		upRes, err := m.activeClient.UploadConversationAvatar(ctx, convID, raw, mime)
		if err != nil {
			m.ShowToast("上传群头像失败: " + err.Error())
			return
		}
		m.post(func() {
			if upRes != nil && upRes.Conversation != nil {
				for i := range m.Conversations {
					if m.Conversations[i].ID == convID {
						m.Conversations[i] = *upRes.Conversation
						break
					}
				}
			}
			m.bumpLocked()
		})
		m.ShowToast("群聊头像已同步")
	}()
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
	ApprovalID string
	Title      string
	ToolName   string
	RiskLevel  string
	Decision   string
}

func extractInlineApprovalCard(msg protocol.MessageDto) *InlineApprovalCardView {
	if msg.PayloadJSON == nil {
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
