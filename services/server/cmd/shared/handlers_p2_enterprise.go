package shared

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

var (
	p2SchemaOnce        sync.Map // map[*sql.DB]*sync.Once
	metricAlertOK       atomic.Uint64
	metricAlertErr      atomic.Uint64
	metricTTLPurgedMsgs atomic.Uint64
)

var p2EnterpriseDDL = []string{
	`CREATE TABLE IF NOT EXISTS conversation_p2_policies (
		channel_id TEXT NOT NULL,
		conversation_id TEXT NOT NULL,
		history_visibility TEXT NOT NULL DEFAULT 'all',
		message_ttl_seconds BIGINT NOT NULL DEFAULT 0,
		updated_at BIGINT NOT NULL,
		PRIMARY KEY (channel_id, conversation_id)
	);`,

	`CREATE TABLE IF NOT EXISTS channel_welcome_configs (
		channel_id TEXT PRIMARY KEY,
		welcome_message TEXT NOT NULL DEFAULT '',
		default_conversation_ids_json TEXT NOT NULL DEFAULT '[]',
		updated_at BIGINT NOT NULL
	);`,

	`CREATE TABLE IF NOT EXISTS alert_webhooks (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		target_url TEXT NOT NULL,
		format TEXT NOT NULL DEFAULT 'generic',
		events_json TEXT NOT NULL DEFAULT '["backup_failed","security_alert"]',
		enabled INTEGER NOT NULL DEFAULT 1,
		created_by TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL
	);`,

	`CREATE TABLE IF NOT EXISTS user_totp_secrets (
		user_id TEXT PRIMARY KEY,
		secret_enc TEXT NOT NULL,
		enabled INTEGER NOT NULL DEFAULT 0,
		recovery_hashes_json TEXT NOT NULL DEFAULT '[]',
		created_at BIGINT NOT NULL,
		verified_at BIGINT NOT NULL DEFAULT 0
	);`,
}

func (s *Server) ensureP2Schema(ctx context.Context) error {
	db := s.socialDB()
	if db == nil {
		return nil
	}
	var err error
	onceAny, _ := p2SchemaOnce.LoadOrStore(db.db, &sync.Once{})
	onceAny.(*sync.Once).Do(func() {
		for _, stmt := range p2EnterpriseDDL {
			if _, e := db.ExecContext(ctx, stmt); e != nil {
				err = e
				return
			}
		}
	})
	if err != nil {
		p2SchemaOnce.Delete(db.db)
	}
	return err
}

// ---------- Conversation P2 Policy (history_visibility + message TTL) ----------

type conversationP2Policy struct {
	ChannelID         string `json:"channel_id"`
	ConversationID    string `json:"conversation_id"`
	HistoryVisibility string `json:"history_visibility"` // all | recent_100 | since_join
	MessageTTLSeconds int64  `json:"message_ttl_seconds"`
	UpdatedAt         int64  `json:"updated_at"`
}

func (s *Server) loadConversationP2Policy(ctx context.Context, channelID, convID string) conversationP2Policy {
	out := conversationP2Policy{
		ChannelID:         channelID,
		ConversationID:    convID,
		HistoryVisibility: "all",
		MessageTTLSeconds: 0,
	}
	db := s.socialDB()
	if db == nil || s.ensureP2Schema(ctx) != nil {
		return out
	}
	var vis string
	var ttl, upd int64
	err := db.QueryRowContext(ctx, `
		SELECT history_visibility, message_ttl_seconds, updated_at
		FROM conversation_p2_policies
		WHERE channel_id = ? AND conversation_id = ?`,
		channelID, convID,
	).Scan(&vis, &ttl, &upd)
	if err == nil {
		if vis == "recent_100" || vis == "since_join" || vis == "all" {
			out.HistoryVisibility = vis
		}
		if ttl > 0 {
			out.MessageTTLSeconds = ttl
		}
		out.UpdatedAt = upd
	}
	return out
}

func (s *Server) lookupMemberJoinedAtMs(ctx context.Context, channelID, convID, userID string) int64 {
	db := s.socialDB()
	if db == nil {
		return 0
	}
	var joined int64
	if err := db.QueryRowContext(ctx, `
		SELECT joined_at FROM conversation_members
		WHERE conversation_id = ? AND member_kind = 'user' AND member_id = ?
		LIMIT 1`, convID, userID).Scan(&joined); err == nil && joined > 0 {
		return joined
	}
	if err := db.QueryRowContext(ctx, `
		SELECT joined_at FROM channel_members
		WHERE channel_id = ? AND user_id = ?
		LIMIT 1`, channelID, userID).Scan(&joined); err == nil && joined > 0 {
		return joined
	}
	return 0
}

// filterMessagesByP2Policy enforces conversation history_visibility and TTL cutoff on read.
func (s *Server) filterMessagesByP2Policy(
	ctx context.Context,
	channelID, userID, convID string,
	items []protocol.MessageDto,
) []protocol.MessageDto {
	if len(items) == 0 {
		return items
	}
	pol := s.loadConversationP2Policy(ctx, channelID, convID)
	if pol.HistoryVisibility == "all" && pol.MessageTTLSeconds <= 0 {
		return items
	}
	isPrivileged := false
	if mem, err := s.store.GetChannelMember(ctx, channelID, userID); err == nil {
		if mem.BaseRole == protocol.BaseRoleOwner || mem.BaseRole == protocol.BaseRoleAdmin {
			isPrivileged = true
		}
	}
	if !isPrivileged {
		if r := s.lookupConversationRole(ctx, convID, userID); r == "owner" || r == "admin" {
			isPrivileged = true
		}
	}
	nowMs := s.clock()
	ttlCutoff := int64(0)
	if pol.MessageTTLSeconds > 0 {
		ttlCutoff = nowMs - pol.MessageTTLSeconds*1000
	}
	joinCutoff := int64(0)
	if !isPrivileged && pol.HistoryVisibility == "since_join" {
		joinCutoff = s.lookupMemberJoinedAtMs(ctx, channelID, convID, userID)
	}
	out := make([]protocol.MessageDto, 0, len(items))
	for _, m := range items {
		if ttlCutoff > 0 && m.CreatedAt < ttlCutoff {
			continue
		}
		if joinCutoff > 0 && m.CreatedAt < joinCutoff {
			continue
		}
		out = append(out, m)
	}
	if !isPrivileged && pol.HistoryVisibility == "recent_100" && len(out) > 100 {
		out = out[len(out)-100:]
	}
	return out
}

func (s *Server) purgeExpiredConversationTTLMessages(ctx context.Context, channelID, convID string, ttlSeconds int64) (int64, error) {
	if ttlSeconds <= 0 {
		return 0, nil
	}
	db := s.socialDB()
	if db == nil {
		return 0, nil
	}
	cutoff := s.clock() - ttlSeconds*1000
	res, err := db.ExecContext(ctx, `
		DELETE FROM messages
		WHERE channel_id = ? AND conversation_id = ? AND created_at < ? AND payload_json NOT LIKE '%"pinned":true%'`,
		channelID, convID, cutoff,
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		metricTTLPurgedMsgs.Add(uint64(n))
	}
	return n, nil
}

// StartP2MessageTTLSweeper periodically removes expired messages in conversations with TTL > 0.
func (s *Server) startP2MessageTTLSweeper(ctx context.Context) {
	if s.socialDB() == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(30 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				db := s.socialDB()
				if db == nil || s.ensureP2Schema(ctx) != nil {
					continue
				}
				rows, err := db.QueryContext(ctx, `SELECT channel_id, conversation_id, message_ttl_seconds FROM conversation_p2_policies WHERE message_ttl_seconds > 0`)
				if err != nil {
					continue
				}
				type pair struct {
					ch, conv string
					ttl      int64
				}
				var list []pair
				for rows.Next() {
					var p pair
					if rows.Scan(&p.ch, &p.conv, &p.ttl) == nil {
						list = append(list, p)
					}
				}
				_ = rows.Close()
				for _, p := range list {
					_, _ = s.purgeExpiredConversationTTLMessages(ctx, p.ch, p.conv, p.ttl)
				}
			}
		}
	}()
}

// ---------- DM Privacy Policy & Bidirectional Blocklist Enforcement ----------

func (s *Server) loadUserPreferencesMap(ctx context.Context, userID string) map[string]any {
	out := map[string]any{}
	db := s.socialDB()
	if db == nil || s.ensureP1MgmtSchema(ctx) != nil {
		return out
	}
	var raw string
	if err := db.QueryRowContext(ctx, `SELECT prefs_json FROM user_preferences WHERE user_id = ?`, userID).Scan(&raw); err != nil {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func (s *Server) userWantsReadReceipts(ctx context.Context, userID string) bool {
	prefs := s.loadUserPreferencesMap(ctx, userID)
	if v, ok := prefs["sendReadReceipts"].(bool); ok {
		return v
	}
	return true
}

func (s *Server) usersShareGroupConversation(ctx context.Context, channelID, userA, userB string) bool {
	db := s.socialDB()
	if db == nil {
		return false
	}
	var cnt int
	err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM conversation_members a
		JOIN conversation_members b ON a.conversation_id = b.conversation_id
		JOIN conversations c ON c.id = a.conversation_id
		WHERE c.channel_id = ? AND c.kind IN ('group', 'announcement') AND c.visibility = 'private'
		  AND a.member_kind = 'user' AND a.member_id = ?
		  AND b.member_kind = 'user' AND b.member_id = ?`,
		channelID, userA, userB,
	).Scan(&cnt)
	return err == nil && cnt > 0
}

func (s *Server) enforceDMPolicyAndBlocks(ctx context.Context, channelID, callerUserID string, refs []protocol.PrincipalRef) error {
	db := s.socialDB()
	if db == nil || s.ensureP1MgmtSchema(ctx) != nil {
		return nil
	}
	for _, ref := range refs {
		if ref.Kind != protocol.PrincipalKindUser {
			continue
		}
		targetID := strings.TrimSpace(ref.ID)
		if targetID == "" || targetID == callerUserID {
			continue
		}
		var blocked int
		_ = db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM user_blocks
			WHERE (blocker_user_id = ? AND blocked_user_id = ?)
			   OR (blocker_user_id = ? AND blocked_user_id = ?)`,
			targetID, callerUserID, callerUserID, targetID,
		).Scan(&blocked)
		if blocked > 0 {
			return NewHTTPError(http.StatusForbidden, "user_blocked", "cannot start direct message because one user has blocked the other", nil, nil)
		}
		prefs := s.loadUserPreferencesMap(ctx, targetID)
		policy, _ := prefs["dmPolicy"].(string)
		switch strings.TrimSpace(policy) {
		case "channel_members":
			if _, err := s.store.GetChannelMember(ctx, channelID, callerUserID); err != nil {
				return NewHTTPError(http.StatusForbidden, "dm_policy_restricted", "recipient only accepts direct messages from channel members", nil, nil)
			}
		case "friends_only":
			if !s.usersShareGroupConversation(ctx, channelID, callerUserID, targetID) {
				return NewHTTPError(http.StatusForbidden, "dm_policy_restricted", "recipient only accepts direct messages from contacts sharing a group", nil, nil)
			}
		}
	}
	return nil
}

// ---------- Channel Welcome Config ----------

func (s *Server) applyChannelWelcomeOnJoin(ctx context.Context, channelID, userID string) {
	db := s.socialDB()
	if db == nil || s.ensureP2Schema(ctx) != nil {
		return
	}
	var raw string
	err := db.QueryRowContext(ctx, `SELECT default_conversation_ids_json FROM channel_welcome_configs WHERE channel_id = ?`, channelID).Scan(&raw)
	if err != nil || strings.TrimSpace(raw) == "" {
		return
	}
	var convIDs []string
	if json.Unmarshal([]byte(raw), &convIDs) != nil || len(convIDs) == 0 {
		return
	}
	nowMs := s.clock()
	for _, cid := range convIDs {
		cid = strings.TrimSpace(cid)
		if cid == "" {
			continue
		}
		_, _ = db.ExecContext(ctx, `
			INSERT INTO conversation_members (conversation_id, member_kind, member_id, role, joined_at)
			VALUES (?, 'user', ?, 'member', ?)
			ON CONFLICT (conversation_id, member_kind, member_id) DO NOTHING`,
			cid, userID, nowMs,
		)
	}
}

// ---------- Alert Webhooks (SSRF-safe) ----------

type alertWebhookDTO struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	TargetURL string   `json:"target_url"`
	Format    string   `json:"format"` // generic | feishu | slack | discord
	Events    []string `json:"events"`
	Enabled   bool     `json:"enabled"`
	CreatedBy string   `json:"created_by"`
	CreatedAt int64    `json:"created_at"`
}

func isDisallowedWebhookIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified()
}

func (s *Server) validateOutboundWebhookURL(ctx context.Context, rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return NewHTTPError(http.StatusBadRequest, "validation_error", "webhook target_url must be a valid http(s) URL", nil, err)
	}
	if s.allowLoopbackRemotes {
		return nil
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".local") {
		return NewHTTPError(http.StatusBadRequest, "ssrf_blocked", "private or loopback webhook target is not allowed", nil, nil)
	}
	if parsed := net.ParseIP(host); parsed != nil {
		if isDisallowedWebhookIP(parsed) {
			return NewHTTPError(http.StatusBadRequest, "ssrf_blocked", "private or loopback webhook target is not allowed", nil, nil)
		}
		return nil
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(ips) == 0 {
		return NewHTTPError(http.StatusBadRequest, "validation_error", "could not resolve webhook hostname", nil, err)
	}
	for _, addr := range ips {
		if isDisallowedWebhookIP(addr.IP) {
			return NewHTTPError(http.StatusBadRequest, "ssrf_blocked", "webhook hostname resolves to a private or loopback IP", nil, nil)
		}
	}
	return nil
}

func formatAlertWebhookBody(format, event, message string, details map[string]any) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "feishu":
		return json.Marshal(map[string]any{
			"msg_type": "text",
			"content":  map[string]any{"text": fmt.Sprintf("[TinadecDenv %s] %s", event, message)},
		})
	case "slack":
		return json.Marshal(map[string]any{
			"text": fmt.Sprintf("*[TinadecDenv %s]* %s", event, message),
		})
	case "discord":
		return json.Marshal(map[string]any{
			"content": fmt.Sprintf("**[TinadecDenv %s]** %s", event, message),
		})
	default:
		return json.Marshal(map[string]any{
			"source":    "tinadec-denv",
			"event":     event,
			"message":   message,
			"details":   details,
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		})
	}
}

func (s *Server) sendSingleAlertWebhook(ctx context.Context, wh alertWebhookDTO, event, message string, details map[string]any) (int, error) {
	if err := s.validateOutboundWebhookURL(ctx, wh.TargetURL); err != nil {
		metricAlertErr.Add(1)
		return 0, err
	}
	body, err := formatAlertWebhookBody(wh.Format, event, message, details)
	if err != nil {
		metricAlertErr.Add(1)
		return 0, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, wh.TargetURL, bytes.NewReader(body))
	if err != nil {
		metricAlertErr.Add(1)
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		metricAlertErr.Add(1)
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		metricAlertOK.Add(1)
		return resp.StatusCode, nil
	}
	metricAlertErr.Add(1)
	return resp.StatusCode, fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
}

func (s *Server) dispatchAlertWebhooks(ctx context.Context, event, message string, details map[string]any) {
	db := s.socialDB()
	if db == nil || s.ensureP2Schema(ctx) != nil {
		return
	}
	rows, err := db.QueryContext(ctx, `SELECT id, name, target_url, format, events_json FROM alert_webhooks WHERE enabled = 1`)
	if err != nil {
		return
	}
	var targets []alertWebhookDTO
	for rows.Next() {
		var wh alertWebhookDTO
		var evRaw string
		if rows.Scan(&wh.ID, &wh.Name, &wh.TargetURL, &wh.Format, &evRaw) == nil {
			_ = json.Unmarshal([]byte(evRaw), &wh.Events)
			match := len(wh.Events) == 0
			for _, ev := range wh.Events {
				if ev == "*" || ev == event {
					match = true
					break
				}
			}
			if match {
				targets = append(targets, wh)
			}
		}
	}
	_ = rows.Close()
	for _, wh := range targets {
		go func(w alertWebhookDTO) {
			_, _ = s.sendSingleAlertWebhook(context.Background(), w, event, message, details)
		}(wh)
	}
}

// ---------- Pure-Go RFC 6238 TOTP 2FA ----------

func (s *Server) totpAESKey() []byte {
	sum := sha256.Sum256(append([]byte("denv-totp-v1:"), s.mediaTokenSecret...))
	return sum[:]
}

func (s *Server) encryptTOTPSecret(plain string) (string, error) {
	block, err := aes.NewCipher(s.totpAESKey())
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ct := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return base64.StdEncoding.EncodeToString(ct), nil
}

func (s *Server) decryptTOTPSecret(enc string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(s.totpAESKey())
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(raw) < gcm.NonceSize() {
		return "", errors.New("invalid ciphertext")
	}
	nonce, ct := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	pt, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}

func computeTOTPCode(base32Secret string, unixSec int64) (string, error) {
	clean := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(base32Secret), " ", ""))
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.TrimRight(clean, "="))
	if err != nil {
		return "", err
	}
	counter := uint64(unixSec / 30)
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(buf[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	code := (uint32(sum[offset]&0x7f) << 24) |
		(uint32(sum[offset+1]) << 16) |
		(uint32(sum[offset+2]) << 8) |
		uint32(sum[offset+3])
	return fmt.Sprintf("%06d", code%1000000), nil
}

func verifyTOTPCode(base32Secret, code string, nowSec int64) bool {
	c := strings.TrimSpace(code)
	if len(c) != 6 {
		return false
	}
	for _, skew := range []int64{-30, 0, 30} {
		expected, err := computeTOTPCode(base32Secret, nowSec+skew)
		if err == nil && subtle.ConstantTimeCompare([]byte(expected), []byte(c)) == 1 {
			return true
		}
	}
	return false
}

func hashRecoveryCode(code string) string {
	norm := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", ""))
	sum := sha256.Sum256([]byte("denv-rec:" + norm))
	return hex.EncodeToString(sum[:])
}

func generateRecoveryCodes(n int) ([]string, []string, error) {
	plain := make([]string, 0, n)
	hashes := make([]string, 0, n)
	for i := 0; i < n; i++ {
		b := make([]byte, 5)
		if _, err := rand.Read(b); err != nil {
			return nil, nil, err
		}
		h := strings.ToUpper(hex.EncodeToString(b))
		formatted := h[:5] + "-" + h[5:]
		plain = append(plain, formatted)
		hashes = append(hashes, hashRecoveryCode(formatted))
	}
	return plain, hashes, nil
}

// verifyLoginTOTP checks if user has 2FA enabled and validates totp_code (or consumes a recovery code).
func (s *Server) verifyLoginTOTP(ctx context.Context, userID, submitted string) error {
	db := s.socialDB()
	if db == nil || s.ensureP2Schema(ctx) != nil {
		return nil
	}
	var enc, recRaw string
	var enabled int
	err := db.QueryRowContext(ctx, `SELECT secret_enc, enabled, recovery_hashes_json FROM user_totp_secrets WHERE user_id = ?`, userID).Scan(&enc, &enabled, &recRaw)
	if err != nil || enabled == 0 {
		return nil
	}
	code := strings.TrimSpace(submitted)
	if code == "" {
		return NewHTTPError(http.StatusUnauthorized, "totp_required", "two-factor authentication code is required", nil, nil)
	}
	secret, err := s.decryptTOTPSecret(enc)
	if err != nil {
		return NewHTTPError(http.StatusInternalServerError, "totp_error", "failed to verify two-factor configuration", nil, err)
	}
	if verifyTOTPCode(secret, code, s.clock()/1000) {
		return nil
	}
	// Check single-use recovery code fallback.
	var hashes []string
	_ = json.Unmarshal([]byte(recRaw), &hashes)
	want := hashRecoveryCode(code)
	for i, h := range hashes {
		if subtle.ConstantTimeCompare([]byte(h), []byte(want)) == 1 {
			next := append(hashes[:i], hashes[i+1:]...)
			nextRaw, _ := json.Marshal(next)
			_, _ = db.ExecContext(ctx, `UPDATE user_totp_secrets SET recovery_hashes_json = ? WHERE user_id = ?`, string(nextRaw), userID)
			return nil
		}
	}
	return NewHTTPError(http.StatusUnauthorized, "invalid_totp", "invalid two-factor authentication code", nil, nil)
}

func (s *Server) isMetricsAuthorized(r *http.Request) bool {
	if tok := strings.TrimSpace(os.Getenv("DENV_METRICS_TOKEN")); tok != "" {
		bearer, ok := extractBearerToken(r)
		return ok && subtle.ConstantTimeCompare([]byte(bearer), []byte(tok)) == 1
	}
	if bearer, ok := extractBearerToken(r); ok && bearer != "" {
		if p, err := s.authProv.AuthenticateAccessToken(r.Context(), bearer); err == nil {
			if ch, err := s.store.GetSingletonChannel(r.Context()); err == nil {
				if mem, mErr := s.store.GetChannelMember(r.Context(), ch.ID, p.UserID); mErr == nil {
					if mem.BaseRole == protocol.BaseRoleOwner || mem.BaseRole == protocol.BaseRoleAdmin {
						return true
					}
				}
			}
		}
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ---------- Route Registration ----------

func registerP2EnterpriseRoutes(mux *http.ServeMux, s *Server) {
	// 1. Conversation P2 Policy (history_visibility & TTL)
	mux.HandleFunc("GET /api/v1/conversations/{id}/p2-policy", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		pol := s.loadConversationP2Policy(r.Context(), cctx.ChannelID, r.PathValue("id"))
		WriteJSON(w, http.StatusOK, pol)
	}))

	mux.HandleFunc("PUT /api/v1/conversations/{id}/p2-policy", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		convID := r.PathValue("id")
		if !s.canManageConversationP1(ctx, cctx, convID) {
			WriteProblem(w, http.StatusForbidden, "forbidden", "conversation admin or channel admin required", GetRequestID(ctx), nil)
			return
		}
		var req struct {
			HistoryVisibility string `json:"history_visibility"`
			MessageTTLSeconds int64  `json:"message_ttl_seconds"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		vis := strings.TrimSpace(req.HistoryVisibility)
		if vis == "" {
			vis = "all"
		}
		if vis != "all" && vis != "recent_100" && vis != "since_join" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "history_visibility must be all, recent_100, or since_join", GetRequestID(ctx), nil)
			return
		}
		ttl := req.MessageTTLSeconds
		if ttl < 0 || ttl > 365*86400 {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "message_ttl_seconds must be between 0 and 31536000", GetRequestID(ctx), nil)
			return
		}
		if err := s.ensureP2Schema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		nowMs := s.clock()
		_, err := s.socialDB().ExecContext(ctx, `
			INSERT INTO conversation_p2_policies (channel_id, conversation_id, history_visibility, message_ttl_seconds, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (channel_id, conversation_id) DO UPDATE SET
				history_visibility = excluded.history_visibility,
				message_ttl_seconds = excluded.message_ttl_seconds,
				updated_at = excluded.updated_at`,
			cctx.ChannelID, convID, vis, ttl, nowMs,
		)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "conversation.p2_policy.updated", ResourceType: "conversation", ResourceID: convID, Status: "ok", RequestID: GetRequestID(ctx),
			Metadata: map[string]any{"history_visibility": vis, "message_ttl_seconds": ttl},
		})
		WriteJSON(w, http.StatusOK, conversationP2Policy{
			ChannelID:         cctx.ChannelID,
			ConversationID:    convID,
			HistoryVisibility: vis,
			MessageTTLSeconds: ttl,
			UpdatedAt:         nowMs,
		})
	}))

	mux.HandleFunc("POST /api/v1/conversations/{id}/ttl/purge", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		convID := r.PathValue("id")
		if !s.canManageConversationP1(ctx, cctx, convID) {
			WriteProblem(w, http.StatusForbidden, "forbidden", "conversation admin or channel admin required", GetRequestID(ctx), nil)
			return
		}
		pol := s.loadConversationP2Policy(ctx, cctx.ChannelID, convID)
		purged, err := s.purgeExpiredConversationTTLMessages(ctx, cctx.ChannelID, convID, pol.MessageTTLSeconds)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"purged": purged, "message_ttl_seconds": pol.MessageTTLSeconds})
	}))

	// 2. Channel Welcome Config
	mux.HandleFunc("GET /api/v1/admin/welcome-config", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		out := map[string]any{
			"channel_id":               cctx.ChannelID,
			"welcome_message":          "",
			"default_conversation_ids": []string{},
			"updated_at":               int64(0),
		}
		if db := s.socialDB(); db != nil && s.ensureP2Schema(ctx) == nil {
			var msg, raw string
			var upd int64
			if err := db.QueryRowContext(ctx, `SELECT welcome_message, default_conversation_ids_json, updated_at FROM channel_welcome_configs WHERE channel_id = ?`, cctx.ChannelID).Scan(&msg, &raw, &upd); err == nil {
				var ids []string
				_ = json.Unmarshal([]byte(raw), &ids)
				if ids == nil {
					ids = []string{}
				}
				out["welcome_message"] = msg
				out["default_conversation_ids"] = ids
				out["updated_at"] = upd
			}
		}
		WriteJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("PUT /api/v1/admin/welcome-config", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		var req struct {
			WelcomeMessage         string   `json:"welcome_message"`
			DefaultConversationIDs []string `json:"default_conversation_ids"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if err := s.ensureP2Schema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		cleanIDs := make([]string, 0, len(req.DefaultConversationIDs))
		seen := map[string]bool{}
		for _, id := range req.DefaultConversationIDs {
			t := strings.TrimSpace(id)
			if t != "" && !seen[t] {
				seen[t] = true
				cleanIDs = append(cleanIDs, t)
			}
		}
		raw, _ := json.Marshal(cleanIDs)
		nowMs := s.clock()
		_, err := s.socialDB().ExecContext(ctx, `
			INSERT INTO channel_welcome_configs (channel_id, welcome_message, default_conversation_ids_json, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (channel_id) DO UPDATE SET
				welcome_message = excluded.welcome_message,
				default_conversation_ids_json = excluded.default_conversation_ids_json,
				updated_at = excluded.updated_at`,
			cctx.ChannelID, strings.TrimSpace(req.WelcomeMessage), string(raw), nowMs,
		)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "channel.welcome_config.updated", ResourceType: "channel", ResourceID: cctx.ChannelID, Status: "ok", RequestID: GetRequestID(ctx),
			Metadata: map[string]any{"default_conversation_count": len(cleanIDs)},
		})
		WriteJSON(w, http.StatusOK, map[string]any{
			"channel_id":               cctx.ChannelID,
			"welcome_message":          strings.TrimSpace(req.WelcomeMessage),
			"default_conversation_ids": cleanIDs,
			"updated_at":               nowMs,
		})
	}))

	// 3. Permission Explain (delegates to the single authoritative PolicyEngine — zero duplicate logic)
	mux.HandleFunc("GET /api/v1/channel/permissions/explain", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		q := r.URL.Query()
		resKind := strings.TrimSpace(q.Get("resource_kind"))
		if resKind == "" {
			resKind = "space"
		}
		resID := strings.TrimSpace(q.Get("resource_id"))
		if resID == "" {
			resID = cctx.ChannelID
		}
		action := strings.TrimSpace(q.Get("action"))
		if action == "" {
			action = "im.send_message"
		}
		dec, err := s.permSvc.EvaluatePolicy(ctx, perm.PolicyRequest{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ResourceKind: resKind,
			ResourceID:   resID,
			Action:       action,
		})
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		mem, _ := s.store.GetChannelMember(ctx, cctx.ChannelID, cctx.Principal.UserID)
		roleTags := mem.RoleTagIDs
		if roleTags == nil {
			roleTags = []string{}
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"channel_id":    cctx.ChannelID,
			"user_id":       cctx.Principal.UserID,
			"base_role":     mem.BaseRole,
			"role_tag_ids":  roleTags,
			"allowed":       dec.Allowed,
			"effect":        dec.Effect,
			"reason_code":   dec.ReasonCode,
			"matched_layer": dec.MatchedLayer,
			"explanation":   dec.Explanation,
			"trace":         dec.Trace,
			"decision":      dec,
		})
	}))

	// 4. Prometheus /metrics
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		if !s.isMetricsAuthorized(r) {
			WriteProblem(w, http.StatusUnauthorized, "unauthorized", "metrics require DENV_METRICS_TOKEN, admin Bearer token, or loopback access", GetRequestID(r.Context()), nil)
			return
		}
		ctx := r.Context()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		dbUp := 0
		dbLatencyMs := int64(0)
		db := s.socialDB()
		if db != nil && db.db != nil {
			t0 := time.Now()
			if err := db.db.PingContext(ctx); err == nil {
				dbUp = 1
			}
			dbLatencyMs = time.Since(t0).Milliseconds()
		}
		diskFree, diskTotal, _ := diskUsageBytes(s.effectiveBlobRootDir())
		uptimeSec := (s.clock() - s.startedAt) / 1000
		if uptimeSec < 0 {
			uptimeSec = 0
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w,
			"# HELP denv_uptime_seconds Process uptime in seconds.\n# TYPE denv_uptime_seconds gauge\ndenv_uptime_seconds %d\n"+
				"# HELP denv_db_up Database connectivity (1=up, 0=down).\n# TYPE denv_db_up gauge\ndenv_db_up %d\n"+
				"# HELP denv_db_latency_ms Database ping latency in milliseconds.\n# TYPE denv_db_latency_ms gauge\ndenv_db_latency_ms %d\n"+
				"# HELP denv_goroutines Number of active goroutines.\n# TYPE denv_goroutines gauge\ndenv_goroutines %d\n"+
				"# HELP denv_heap_alloc_bytes Go heap bytes allocated.\n# TYPE denv_heap_alloc_bytes gauge\ndenv_heap_alloc_bytes %d\n"+
				"# HELP denv_disk_free_bytes Free bytes on blob storage filesystem.\n# TYPE denv_disk_free_bytes gauge\ndenv_disk_free_bytes %d\n"+
				"# HELP denv_disk_total_bytes Total bytes on blob storage filesystem.\n# TYPE denv_disk_total_bytes gauge\ndenv_disk_total_bytes %d\n"+
				"# HELP denv_alert_deliveries_total Total outbound alert webhook delivery attempts.\n# TYPE denv_alert_deliveries_total counter\ndenv_alert_deliveries_total{status=\"ok\"} %d\ndenv_alert_deliveries_total{status=\"error\"} %d\n"+
				"# HELP denv_ttl_purged_messages_total Messages purged by conversation TTL.\n# TYPE denv_ttl_purged_messages_total counter\ndenv_ttl_purged_messages_total %d\n",
			uptimeSec, dbUp, dbLatencyMs, runtime.NumGoroutine(), ms.HeapAlloc, diskFree, diskTotal,
			metricAlertOK.Load(), metricAlertErr.Load(), metricTTLPurgedMsgs.Load(),
		)
	})

	// 5. Alert Webhooks CRUD + Test
	mux.HandleFunc("GET /api/v1/admin/alerts/webhooks", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		ctx := r.Context()
		items := []alertWebhookDTO{}
		if db := s.socialDB(); db != nil && s.ensureP2Schema(ctx) == nil {
			if rows, err := db.QueryContext(ctx, `SELECT id, name, target_url, format, events_json, enabled, created_by, created_at FROM alert_webhooks ORDER BY created_at DESC`); err == nil {
				defer rows.Close()
				for rows.Next() {
					var it alertWebhookDTO
					var evRaw string
					var en int
					if rows.Scan(&it.ID, &it.Name, &it.TargetURL, &it.Format, &evRaw, &en, &it.CreatedBy, &it.CreatedAt) == nil {
						it.Enabled = en != 0
						_ = json.Unmarshal([]byte(evRaw), &it.Events)
						items = append(items, it)
					}
				}
			}
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/admin/alerts/webhooks", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		var req struct {
			Name      string   `json:"name"`
			TargetURL string   `json:"target_url"`
			Format    string   `json:"format"`
			Events    []string `json:"events"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req.Name = strings.TrimSpace(req.Name)
		req.TargetURL = strings.TrimSpace(req.TargetURL)
		if req.Name == "" || req.TargetURL == "" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "name and target_url are required", GetRequestID(ctx), nil)
			return
		}
		if err := s.validateOutboundWebhookURL(ctx, req.TargetURL); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		format := strings.ToLower(strings.TrimSpace(req.Format))
		if format == "" {
			format = "generic"
		}
		if format != "generic" && format != "feishu" && format != "slack" && format != "discord" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "format must be generic, feishu, slack, or discord", GetRequestID(ctx), nil)
			return
		}
		if len(req.Events) == 0 {
			req.Events = []string{"backup_failed", "security_alert"}
		}
		if err := s.ensureP2Schema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		id := protocol.NewID("awh_")
		nowMs := s.clock()
		evRaw, _ := json.Marshal(req.Events)
		_, err := s.socialDB().ExecContext(ctx, `
			INSERT INTO alert_webhooks (id, name, target_url, format, events_json, enabled, created_by, created_at)
			VALUES (?, ?, ?, ?, ?, 1, ?, ?)`,
			id, req.Name, req.TargetURL, format, string(evRaw), cctx.Principal.UserID, nowMs,
		)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "alert_webhook.created", ResourceType: "alert_webhook", ResourceID: id, Status: "ok", RequestID: GetRequestID(ctx),
			Metadata: map[string]any{"name": req.Name, "format": format},
		})
		WriteJSON(w, http.StatusCreated, alertWebhookDTO{
			ID: id, Name: req.Name, TargetURL: req.TargetURL, Format: format, Events: req.Events, Enabled: true, CreatedBy: cctx.Principal.UserID, CreatedAt: nowMs,
		})
	}))

	mux.HandleFunc("DELETE /api/v1/admin/alerts/webhooks/{id}", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		id := r.PathValue("id")
		if err := s.ensureP2Schema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		res, err := s.socialDB().ExecContext(ctx, `DELETE FROM alert_webhooks WHERE id = ?`, id)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			WriteProblem(w, http.StatusNotFound, "not_found", "alert webhook not found", GetRequestID(ctx), nil)
			return
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "alert_webhook.deleted", ResourceType: "alert_webhook", ResourceID: id, Status: "ok", RequestID: GetRequestID(ctx),
		})
		WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
	}))

	mux.HandleFunc("POST /api/v1/admin/alerts/webhooks/{id}/test", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		ctx := r.Context()
		id := r.PathValue("id")
		if err := s.ensureP2Schema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var wh alertWebhookDTO
		if err := s.socialDB().QueryRowContext(ctx, `SELECT id, name, target_url, format FROM alert_webhooks WHERE id = ?`, id).Scan(&wh.ID, &wh.Name, &wh.TargetURL, &wh.Format); err != nil {
			WriteProblem(w, http.StatusNotFound, "not_found", "alert webhook not found", GetRequestID(ctx), nil)
			return
		}
		code, err := s.sendSingleAlertWebhook(ctx, wh, "test_ping", "Test alert from TinadecDenv diagnostics.", map[string]any{"service": s.serviceName})
		if err != nil {
			WriteJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "status_code": code, "error": err.Error()})
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "status_code": code})
	}))

	// 6. Sanitized Diagnostics Support Bundle Export
	mux.HandleFunc("GET /api/v1/admin/diagnostics/bundle", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		dbBackend := "sqlite"
		if s.pgPool() != nil {
			dbBackend = "postgres"
		}
		dbOK := false
		var dbLatMs int64
		if db := s.socialDB(); db != nil && db.db != nil {
			t0 := time.Now()
			dbOK = db.db.PingContext(ctx) == nil
			dbLatMs = time.Since(t0).Milliseconds()
		}
		diskFree, diskTotal, _ := diskUsageBytes(s.effectiveBlobRootDir())
		bundle := map[string]any{
			"generated_at": time.Now().UTC().Format(time.RFC3339),
			"service":      s.serviceName,
			"mode":         s.mode,
			"version":      ResolvedServerVersion(),
			"uptime_sec":   (s.clock() - s.startedAt) / 1000,
			"runtime": map[string]any{
				"go_version":    runtime.Version(),
				"goos":          runtime.GOOS,
				"goarch":        runtime.GOARCH,
				"goroutines":    runtime.NumGoroutine(),
				"heap_alloc_mb": float64(ms.HeapAlloc) / 1024 / 1024,
			},
			"database": map[string]any{
				"backend":    dbBackend,
				"ok":         dbOK,
				"latency_ms": dbLatMs,
			},
			"storage": map[string]any{
				"blob_root_configured": strings.TrimSpace(os.Getenv("DENV_BLOB_ROOT_DIR")) != "",
				"disk_free_bytes":      diskFree,
				"disk_total_bytes":     diskTotal,
			},
			"features": map[string]any{
				"metrics_token_set": strings.TrimSpace(os.Getenv("DENV_METRICS_TOKEN")) != "",
				"host_mode":         s.mode,
			},
			"counters": map[string]any{
				"alert_ok":    metricAlertOK.Load(),
				"alert_error": metricAlertErr.Load(),
				"ttl_purged":  metricTTLPurgedMsgs.Load(),
			},
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "diagnostics.bundle.exported", ResourceType: "diagnostics", ResourceID: cctx.ChannelID, Status: "ok", RequestID: GetRequestID(ctx),
		})
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="denv-diagnostics-bundle.json"`)
		w.WriteHeader(http.StatusOK)
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(bundle)
	}))

	// 7. Personal Account Data Export (GDPR / Self-Service)
	mux.HandleFunc("GET /api/v1/auth/me/export", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		ctx := r.Context()
		var userDto any
		if u, uErr := s.store.GetUserByID(ctx, p.UserID); uErr == nil {
			userDto = u.ToDto()
		}
		prefs := s.loadUserPreferencesMap(ctx, p.UserID)
		sessions := []UserSessionRecord{}
		if gov := s.ensureSecurityGovernance(ctx); gov.sessions != nil {
			if list, lErr := gov.sessions.ListActiveByUser(ctx, p.UserID, p.SessionID); lErr == nil {
				sessions = list
			}
		}
		sessSummary := make([]map[string]any, 0, len(sessions))
		for _, se := range sessions {
			sessSummary = append(sessSummary, map[string]any{
				"id": se.ID, "device_name": se.DeviceName, "client_kind": se.ClientKind, "created_at": se.CreatedAt, "last_seen_at": se.LastSeenAt,
			})
		}
		blocks := []map[string]any{}
		if db := s.socialDB(); db != nil && s.ensureP1MgmtSchema(ctx) == nil {
			if rows, rErr := db.QueryContext(ctx, `SELECT blocked_user_id, reason, created_at FROM user_blocks WHERE blocker_user_id = ?`, p.UserID); rErr == nil {
				for rows.Next() {
					var bid, rsn string
					var ca int64
					if rows.Scan(&bid, &rsn, &ca) == nil {
						blocks = append(blocks, map[string]any{"blocked_user_id": bid, "reason": rsn, "created_at": ca})
					}
				}
				_ = rows.Close()
			}
		}
		twoFAEnabled := false
		if db := s.socialDB(); db != nil && s.ensureP2Schema(ctx) == nil {
			var en int
			if db.QueryRowContext(ctx, `SELECT enabled FROM user_totp_secrets WHERE user_id = ?`, p.UserID).Scan(&en) == nil && en != 0 {
				twoFAEnabled = true
			}
		}
		payload := map[string]any{
			"exported_at":    time.Now().UTC().Format(time.RFC3339),
			"user":           userDto,
			"preferences":    prefs,
			"sessions":       sessSummary,
			"blocked_users":  blocks,
			"two_fa_enabled": twoFAEnabled,
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="tinadec-account-export.json"`)
		w.WriteHeader(http.StatusOK)
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(payload)
	})

	// 8. Pure-Go RFC 6238 TOTP 2FA Endpoints
	mux.HandleFunc("GET /api/v1/auth/me/2fa/status", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		enabled := false
		recoveryLeft := 0
		if db := s.socialDB(); db != nil && s.ensureP2Schema(r.Context()) == nil {
			var en int
			var recRaw string
			if db.QueryRowContext(r.Context(), `SELECT enabled, recovery_hashes_json FROM user_totp_secrets WHERE user_id = ?`, p.UserID).Scan(&en, &recRaw) == nil && en != 0 {
				enabled = true
				var hashes []string
				_ = json.Unmarshal([]byte(recRaw), &hashes)
				recoveryLeft = len(hashes)
			}
		}
		WriteJSON(w, http.StatusOK, map[string]any{"enabled": enabled, "recovery_codes_remaining": recoveryLeft})
	})

	mux.HandleFunc("POST /api/v1/auth/me/2fa/setup", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if s.localSecurityDisabled(r.Context()) {
			WriteProblem(w, http.StatusForbidden, "local_auth_disabled", "two-factor authentication is managed by the unified identity provider", GetRequestID(r.Context()), nil)
			return
		}
		ctx := r.Context()
		if err := s.ensureP2Schema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		rawKey := make([]byte, 20)
		if _, err := rand.Read(rawKey); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(rawKey)
		enc, err := s.encryptTOTPSecret(secret)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		plainCodes, hashes, err := generateRecoveryCodes(8)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		hashRaw, _ := json.Marshal(hashes)
		nowMs := s.clock()
		_, err = s.socialDB().ExecContext(ctx, `
			INSERT INTO user_totp_secrets (user_id, secret_enc, enabled, recovery_hashes_json, created_at, verified_at)
			VALUES (?, ?, 0, ?, ?, 0)
			ON CONFLICT (user_id) DO UPDATE SET
				secret_enc = excluded.secret_enc,
				enabled = 0,
				recovery_hashes_json = excluded.recovery_hashes_json,
				created_at = excluded.created_at,
				verified_at = 0`,
			p.UserID, enc, string(hashRaw), nowMs,
		)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		label := p.UserID
		if u, uErr := s.store.GetUserByID(ctx, p.UserID); uErr == nil && u.Handle != "" {
			label = u.Handle
		}
		uri := fmt.Sprintf("otpauth://totp/TinadecDenv:%s?secret=%s&issuer=TinadecDenv", url.PathEscape(label), secret)
		WriteJSON(w, http.StatusOK, map[string]any{
			"secret":         secret,
			"otpauth_uri":    uri,
			"recovery_codes": plainCodes,
		})
	})

	mux.HandleFunc("POST /api/v1/auth/me/2fa/verify", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if s.localSecurityDisabled(r.Context()) {
			WriteProblem(w, http.StatusForbidden, "local_auth_disabled", "two-factor authentication is managed by the unified identity provider", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			Code string `json:"code"`
		}
		if err := decodeJSONBody(r, &req, 4<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		ctx := r.Context()
		if err := s.ensureP2Schema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var enc string
		if err := s.socialDB().QueryRowContext(ctx, `SELECT secret_enc FROM user_totp_secrets WHERE user_id = ?`, p.UserID).Scan(&enc); err != nil {
			WriteProblem(w, http.StatusBadRequest, "totp_not_initialized", "call /2fa/setup first", GetRequestID(ctx), nil)
			return
		}
		secret, err := s.decryptTOTPSecret(enc)
		if err != nil || !verifyTOTPCode(secret, req.Code, s.clock()/1000) {
			WriteProblem(w, http.StatusUnauthorized, "invalid_totp", "invalid 6-digit verification code", GetRequestID(ctx), nil)
			return
		}
		_, err = s.socialDB().ExecContext(ctx, `UPDATE user_totp_secrets SET enabled = 1, verified_at = ? WHERE user_id = ?`, s.clock(), p.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"enabled": true})
	})

	mux.HandleFunc("POST /api/v1/auth/me/2fa/disable", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if s.localSecurityDisabled(r.Context()) {
			WriteProblem(w, http.StatusForbidden, "local_auth_disabled", "two-factor authentication is managed by the unified identity provider", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			Code string `json:"code"`
		}
		if err := decodeJSONBody(r, &req, 4<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		ctx := r.Context()
		if err := s.verifyLoginTOTP(ctx, p.UserID, req.Code); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		_, _ = s.socialDB().ExecContext(ctx, `DELETE FROM user_totp_secrets WHERE user_id = ?`, p.UserID)
		WriteJSON(w, http.StatusOK, map[string]any{"enabled": false})
	})
}

func (s *Server) canManageConversationP1(ctx context.Context, cctx ChannelContext, convID string) bool {
	if mem, err := s.store.GetChannelMember(ctx, cctx.ChannelID, cctx.Principal.UserID); err == nil {
		if mem.BaseRole == protocol.BaseRoleOwner || mem.BaseRole == protocol.BaseRoleAdmin {
			return true
		}
	}
	role := s.lookupConversationRole(ctx, convID, cctx.Principal.UserID)
	return role == "owner" || role == "admin"
}

// Keep unused imports guard satisfied cleanly.
var _ = (*auth.Principal)(nil)
var _ = store.ErrNotFound
