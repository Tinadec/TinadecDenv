package notify

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	netmail "net/mail"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
	"tinadec.dev/denv/server/internal/work"
)

type capturedSMTPMessage struct {
	From    string
	To      []string
	RawMIME string
}

type testSMTPServer struct {
	addr     string
	host     string
	port     int32
	ln       net.Listener
	messages chan capturedSMTPMessage
	wg       sync.WaitGroup
}

func startTestSMTPServer(t *testing.T) *testSMTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen smtp: %v", err)
	}
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	p, _ := strconv.Atoi(portStr)
	srv := &testSMTPServer{
		addr:     ln.Addr().String(),
		host:     host,
		port:     int32(p),
		ln:       ln,
		messages: make(chan capturedSMTPMessage, 32),
	}
	srv.wg.Add(1)
	go func() {
		defer srv.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			srv.wg.Add(1)
			go func(c net.Conn) {
				defer srv.wg.Done()
				defer c.Close()
				srv.handleConn(c)
			}(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		srv.wg.Wait()
	})
	return srv
}

func (s *testSMTPServer) handleConn(c net.Conn) {
	rw := bufio.NewReadWriter(bufio.NewReader(c), bufio.NewWriter(c))
	writeLine := func(line string) {
		_, _ = rw.WriteString(line + "\r\n")
		_ = rw.Flush()
	}
	writeLine("220 localhost ESMTP test")

	var mailFrom string
	var rcptTo []string
	for {
		line, err := rw.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
			writeLine("250-localhost")
			writeLine("250-AUTH PLAIN LOGIN")
			writeLine("250 OK")
		case strings.HasPrefix(upper, "AUTH PLAIN"):
			if len(strings.Fields(line)) < 3 {
				writeLine("334 ")
				_, _ = rw.ReadString('\n')
			}
			writeLine("235 2.7.0 Authentication successful")
		case strings.HasPrefix(upper, "AUTH LOGIN"):
			writeLine("334 VXNlcm5hbWU6")
			_, _ = rw.ReadString('\n')
			writeLine("334 UGFzc3dvcmQ6")
			_, _ = rw.ReadString('\n')
			writeLine("235 2.7.0 Authentication successful")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			mailFrom = strings.TrimSpace(line[len("MAIL FROM:"):])
			writeLine("250 OK")
		case strings.HasPrefix(upper, "RCPT TO:"):
			rcptTo = append(rcptTo, strings.TrimSpace(line[len("RCPT TO:"):]))
			writeLine("250 OK")
		case upper == "DATA":
			writeLine("354 End data with <CR><LF>.<CR><LF>")
			var body strings.Builder
			for {
				dLine, dErr := rw.ReadString('\n')
				if dErr != nil {
					return
				}
				trimmed := strings.TrimRight(dLine, "\r\n")
				if trimmed == "." {
					break
				}
				if strings.HasPrefix(trimmed, "..") {
					trimmed = trimmed[1:]
				}
				body.WriteString(trimmed)
				body.WriteString("\r\n")
			}
			s.messages <- capturedSMTPMessage{
				From:    mailFrom,
				To:      append([]string(nil), rcptTo...),
				RawMIME: body.String(),
			}
			mailFrom = ""
			rcptTo = nil
			writeLine("250 OK queued")
		case upper == "RSET":
			mailFrom = ""
			rcptTo = nil
			writeLine("250 OK")
		case upper == "NOOP":
			writeLine("250 OK")
		case upper == "QUIT":
			writeLine("221 Bye")
			return
		default:
			writeLine("502 Command not implemented")
		}
	}
}

type testIMAPServer struct {
	host    string
	port    int32
	mem     *imapmemserver.Server
	user    *imapmemserver.User
	srv     *imapserver.Server
	ln      net.Listener
}

func startTestIMAPServer(t *testing.T, username, password string) *testIMAPServer {
	t.Helper()
	mem := imapmemserver.New()
	user := imapmemserver.NewUser(username, password)
	if err := user.Create("INBOX", nil); err != nil {
		t.Fatalf("imapmemserver create INBOX: %v", err)
	}
	mem.AddUser(user)

	srv := imapserver.New(&imapserver.Options{
		NewSession: func(conn *imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		InsecureAuth: true,
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen imap: %v", err)
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	p, _ := strconv.Atoi(portStr)
	return &testIMAPServer{
		host: host,
		port: int32(p),
		mem:  mem,
		user: user,
		srv:  srv,
		ln:   ln,
	}
}

func (s *testIMAPServer) appendMessage(t *testing.T, rawRFC5322 string) {
	t.Helper()
	lit := strings.NewReader(rawRFC5322)
	_, err := s.user.Append("INBOX", lit, &imap.AppendOptions{})
	if err != nil {
		t.Fatalf("imapmemserver append: %v", err)
	}
}

type mockFocusChecker struct {
	mu      sync.RWMutex
	focused map[string]bool
}

func newMockFocusChecker() *mockFocusChecker {
	return &mockFocusChecker{focused: make(map[string]bool)}
}

func (m *mockFocusChecker) Set(channelID, userID, convID string, val bool) {
	m.mu.Lock()
	m.focused[channelID+":"+userID+":"+convID] = val
	m.mu.Unlock()
}

func (m *mockFocusChecker) IsUserFocused(channelID, userID, convID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.focused[channelID+":"+userID+":"+convID]
}

type notifyTestEnv struct {
	st      *sqlitestore.SQLiteStore
	gate    *license.Gate
	imSvc   *im.Service
	workSvc *work.Service
	notify  *Service
	focus   *mockFocusChecker
	chID    string
	nowMs   atomic.Int64
}

func setupNotifyTestEnv(t *testing.T, mentionDelay, approvalDelay time.Duration, pushClient *http.Client) *notifyTestEnv {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "notify_test.db")
	st, err := sqlitestore.Open(dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	env := &notifyTestEnv{
		st:    st,
		focus: newMockFocusChecker(),
	}
	env.nowMs.Store(1_760_000_000_000)

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519 key: %v", err)
	}
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: pub,
		Clock:                 func() int64 { return env.nowMs.Load() },
	})
	if err != nil {
		t.Fatalf("new gate: %v", err)
	}
	env.gate = gate

	for _, u := range []store.UserRecord{
		{ID: "usr_alice", Handle: "alice", Email: "alice@example.com", PasswordHash: "x", DisplayName: "Alice", State: protocol.UserStateActive, CreatedAt: env.nowMs.Load(), UpdatedAt: env.nowMs.Load()},
		{ID: "usr_bob", Handle: "bob", Email: "bob@example.com", PasswordHash: "x", DisplayName: "Bob", State: protocol.UserStateActive, CreatedAt: env.nowMs.Load(), UpdatedAt: env.nowMs.Load()},
		{ID: "usr_guest", Handle: "guest1", Email: "guest1@example.com", PasswordHash: "x", DisplayName: "Guest", State: protocol.UserStateActive, CreatedAt: env.nowMs.Load(), UpdatedAt: env.nowMs.Load()},
	} {
		if _, err := st.CreateUser(ctx, u); err != nil {
			t.Fatalf("create user %s: %v", u.ID, err)
		}
	}

	chName := "Notify Test Channel"
	actResp, err := gate.SetupActivate(ctx, "usr_alice", protocol.SetupActivateRequest{
		Mode: protocol.SetupActivateModeOfficialBind,
		Name: &chName,
	})
	if err != nil {
		t.Fatalf("activate: %v", err)
	}
	env.chID = actResp.Channel.ID

	invBob, err := st.CreateInvite(ctx, store.ChannelInviteRecord{
		ID:        protocol.NewID(protocol.IdPrefixInvite),
		ChannelID: env.chID,
		Code:      "BOBINV",
		BaseRole:  protocol.InviteRoleMember,
		CreatedBy: "usr_alice",
		MaxUses:   ptr(int32(10)),
		CreatedAt: env.nowMs.Load(),
	})
	if err != nil {
		t.Fatalf("invite bob: %v", err)
	}
	if _, _, err := st.JoinChannelWithQuotaCheck(ctx, env.chID, invBob.Code, store.ChannelMemberRecord{
		ChannelID: env.chID, UserID: "usr_bob", Handle: "bob", DisplayName: "Bob", BaseRole: protocol.BaseRoleMember, JoinedAt: env.nowMs.Load(), UpdatedAt: env.nowMs.Load(),
	}, 10, env.nowMs.Load()); err != nil {
		t.Fatalf("join bob: %v", err)
	}

	invGuest, err := st.CreateInvite(ctx, store.ChannelInviteRecord{
		ID:        protocol.NewID(protocol.IdPrefixInvite),
		ChannelID: env.chID,
		Code:      "GUESTINV",
		BaseRole:  protocol.InviteRoleGuest,
		CreatedBy: "usr_alice",
		MaxUses:   ptr(int32(10)),
		CreatedAt: env.nowMs.Load(),
	})
	if err != nil {
		t.Fatalf("invite guest: %v", err)
	}
	if _, _, err := st.JoinChannelWithQuotaCheck(ctx, env.chID, invGuest.Code, store.ChannelMemberRecord{
		ChannelID: env.chID, UserID: "usr_guest", Handle: "guest1", DisplayName: "Guest", BaseRole: protocol.BaseRoleGuest, JoinedAt: env.nowMs.Load(), UpdatedAt: env.nowMs.Load(),
	}, 10, env.nowMs.Load()); err != nil {
		t.Fatalf("join guest: %v", err)
	}
	if _, err := st.ReplaceGuestVisibility(ctx, env.chID, "usr_guest", []string{}, nil, nil, "usr_alice", env.nowMs.Load()); err != nil {
		t.Fatalf("guest visibility: %v", err)
	}

	ntf, err := NewService(ctx, Config{
		Store:                st,
		Gate:                 gate,
		Focus:                env.focus,
		PublicURL:            "https://denv.example.com",
		ReplyDomain:          "mail.denv.example.com",
		PushHTTPClient:       pushClient,
		MentionEmailDelay:    mentionDelay,
		ApprovalEmailDelay:   approvalDelay,
		WorkDueSoonThreshold: 4 * time.Hour,
		DueSoonSweepInterval: time.Hour,
		IMAPPollInterval:     time.Hour,
		IMAPDialInsecure:     true,
		Clock:                func() int64 { return env.nowMs.Load() },
	})
	if err != nil {
		t.Fatalf("NewService notify: %v", err)
	}
	t.Cleanup(ntf.Stop)
	env.notify = ntf

	imSvc, err := im.NewService(im.ServiceConfig{
		Store:   st,
		Gate:    gate,
		DataDir: t.TempDir(),
		Hooks:   ntf,
		Clock:   func() int64 { return env.nowMs.Load() },
	})
	if err != nil {
		t.Fatalf("NewService im: %v", err)
	}
	env.imSvc = imSvc
	ntf.SetIMBridge(imSvc)

	workSvc, err := work.NewService(work.ServiceConfig{
		Store: st,
		Gate:  gate,
		IM:    imSvc,
		Hooks: ntf,
		Clock: func() int64 { return env.nowMs.Load() },
	})
	if err != nil {
		t.Fatalf("NewService work: %v", err)
	}
	env.workSvc = workSvc

	return env
}

func TestSettingsEmailAndTestSend(t *testing.T) {
	ctx := context.Background()
	smtpSrv := startTestSMTPServer(t)
	env := setupNotifyTestEnv(t, 50*time.Millisecond, 50*time.Millisecond, nil)

	// Non-admin (Bob) rejected with 403 forbidden
	_, err := env.notify.UpsertEmailSettings(ctx, env.chID, "usr_bob", protocol.EmailSettingsRequest{
		SMTPHost:    smtpSrv.host,
		SMTPPort:    smtpSrv.port,
		SMTPUser:    "mailer",
		SMTPPassword: ptr("super-secret-smtp-pass"),
		FromAddress: "bot@mail.denv.example.com",
		UseTLS:      false,
		InboundMode: protocol.EmailInboundModeDisabled,
	})
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-admin, got %v", err)
	}

	// Admin (Alice) saves settings + sends test email
	resp, err := env.notify.UpsertEmailSettings(ctx, env.chID, "usr_alice", protocol.EmailSettingsRequest{
		SMTPHost:             smtpSrv.host,
		SMTPPort:             smtpSrv.port,
		SMTPUser:             "mailer",
		SMTPPassword:         ptr("super-secret-smtp-pass"),
		FromAddress:          "bot@mail.denv.example.com",
		UseTLS:               false,
		InboundMode:          protocol.EmailInboundModeWebhook,
		IMAPPassword:         ptr("super-secret-imap-pass"),
		InboundWebhookSecret: ptr("wh_secret_123"),
		TestRecipient:        ptr("bob@example.com"),
	})
	if err != nil {
		t.Fatalf("UpsertEmailSettings: %v", err)
	}
	if !resp.Configured || resp.TestSent == nil || !*resp.TestSent {
		t.Fatalf("unexpected EmailSettingsResponse: %+v", resp)
	}

	select {
	case msg := <-smtpSrv.messages:
		if !strings.Contains(msg.RawMIME, "SMTP Configuration Test") {
			t.Fatalf("unexpected test email body: %s", msg.RawMIME)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for test email on ephemeral SMTP")
	}

	// Verify passwords are AES-256-GCM encrypted in SQLite (no plaintext stored)
	var smtpEnc, imapEnc string
	if err := env.st.DB().QueryRowContext(ctx, `SELECT smtp_password_enc, imap_password_enc FROM channel_email_settings WHERE channel_id = ?`, env.chID).Scan(&smtpEnc, &imapEnc); err != nil {
		t.Fatalf("query channel_email_settings: %v", err)
	}
	if !strings.HasPrefix(smtpEnc, "v1:") || strings.Contains(smtpEnc, "super-secret-smtp-pass") {
		t.Fatalf("smtp_password_enc not properly sealed: %q", smtpEnc)
	}
	if !strings.HasPrefix(imapEnc, "v1:") || strings.Contains(imapEnc, "super-secret-imap-pass") {
		t.Fatalf("imap_password_enc not properly sealed: %q", imapEnc)
	}

	// Partial update omitting passwords preserves existing encrypted secrets
	_, err = env.notify.UpsertEmailSettings(ctx, env.chID, "usr_alice", protocol.EmailSettingsRequest{
		SMTPHost:    smtpSrv.host,
		SMTPPort:    smtpSrv.port,
		SMTPUser:    "mailer",
		FromAddress: "bot@mail.denv.example.com",
		UseTLS:      false,
		InboundMode: protocol.EmailInboundModeWebhook,
	})
	if err != nil {
		t.Fatalf("partial UpsertEmailSettings: %v", err)
	}
	var smtpEncAfter, imapEncAfter string
	if err := env.st.DB().QueryRowContext(ctx, `SELECT smtp_password_enc, imap_password_enc FROM channel_email_settings WHERE channel_id = ?`, env.chID).Scan(&smtpEncAfter, &imapEncAfter); err != nil {
		t.Fatalf("query after partial update: %v", err)
	}
	if smtpEncAfter != smtpEnc || imapEncAfter != imapEnc {
		t.Fatalf("expected encrypted passwords preserved on partial update")
	}

	// Failed test_recipient delivery returns 502 smtp_delivery_failed via ServeUpsertEmailSettings
	badBody, _ := json.Marshal(protocol.EmailSettingsRequest{
		SMTPHost:      "127.0.0.1",
		SMTPPort:      1, // closed port
		SMTPUser:      "mailer",
		FromAddress:   "bot@mail.denv.example.com",
		UseTLS:        false,
		InboundMode:   protocol.EmailInboundModeDisabled,
		TestRecipient: ptr("bob@example.com"),
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/settings/email", bytes.NewReader(badBody))
	env.notify.ServeUpsertEmailSettings(rec, req, env.chID, "usr_alice")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected HTTP 502 on failed test_recipient, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestThreeTierAntiHarassment(t *testing.T) {
	ctx := context.Background()
	smtpSrv := startTestSMTPServer(t)

	var pushCount atomic.Int32
	var returnGone atomic.Bool
	pushSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if returnGone.Load() {
			w.WriteHeader(http.StatusGone)
			return
		}
		pushCount.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer pushSrv.Close()

	env := setupNotifyTestEnv(t, 80*time.Millisecond, 60*time.Millisecond, pushSrv.Client())

	if _, err := env.notify.UpsertEmailSettings(ctx, env.chID, "usr_alice", protocol.EmailSettingsRequest{
		SMTPHost:    smtpSrv.host,
		SMTPPort:    smtpSrv.port,
		SMTPUser:    "mailer",
		SMTPPassword: ptr("pw"),
		FromAddress: "bot@mail.denv.example.com",
		UseTLS:      false,
		InboundMode: protocol.EmailInboundModeDisabled,
	}); err != nil {
		t.Fatalf("configure email: %v", err)
	}

	// Subscribe Bob to Web Push pointing at local httptest server.
	if _, err := env.notify.SubscribeWebPush(ctx, env.chID, "usr_bob", protocol.WebPushSubscribeRequest{
		Endpoint: pushSrv.URL + "/push/bob-1",
		Keys: protocol.WebPushKeysDto{
			P256DH: "BNcRdreALRFXTkOOUHK1EtK2wtaz5Ry4YfYCA_0QTpQtUbVlUls0VJXg7A8u-Ts1XbjhazAkj7I99e8QcYP7DkM=",
			Auth:   "tBHItJI5svbpez7KI4CCXg==",
		},
	}); err != nil {
		t.Fatalf("SubscribeWebPush: %v", err)
	}

	// 1. Tier 1: Focused user -> 0 Web Push, 0 SMTP
	env.focus.Set(env.chID, "usr_bob", "cnv_general", true)
	if _, _, err := env.imSvc.SendMessage(ctx, env.chID, "cnv_general", "usr_alice", protocol.MessageSenderKindUser, im.SendMessageInput{
		BodyText: "Hey @bob please check while focused",
	}); err != nil {
		t.Fatalf("send focused mention: %v", err)
	}
	time.Sleep(130 * time.Millisecond)
	if pushCount.Load() != 0 {
		t.Fatalf("expected 0 web push when user focused, got %d", pushCount.Load())
	}
	select {
	case m := <-smtpSrv.messages:
		t.Fatalf("expected 0 SMTP when user focused, got %+v", m)
	default:
	}

	// 2. Unfocused user, Web Push fires immediately, then user reads before delay -> SMTP suppressed!
	env.focus.Set(env.chID, "usr_bob", "cnv_general", false)
	readMsg, _, err := env.imSvc.SendMessage(ctx, env.chID, "cnv_general", "usr_alice", protocol.MessageSenderKindUser, im.SendMessageInput{
		BodyText: "Hey @bob read this quickly",
	})
	if err != nil {
		t.Fatalf("send read mention: %v", err)
	}
	if pushCount.Load() != 1 {
		t.Fatalf("expected 1 web push when unfocused, got %d", pushCount.Load())
	}
	if _, err := env.imSvc.UpdateReadAck(ctx, env.chID, "usr_bob", "cnv_general", readMsg.Seq); err != nil {
		t.Fatalf("UpdateReadAck: %v", err)
	}
	time.Sleep(130 * time.Millisecond)
	select {
	case m := <-smtpSrv.messages:
		t.Fatalf("expected SMTP suppressed after read_ack, got %+v", m)
	default:
	}

	// 3. Unfocused & unread past MentionEmailDelay -> SMTP delivered with Reply-To <= 64 local-part & Message-ID
	unreadMsg, _, err := env.imSvc.SendMessage(ctx, env.chID, "cnv_general", "usr_alice", protocol.MessageSenderKindUser, im.SendMessageInput{
		BodyText: "Hey @bob this stays unread",
	})
	if err != nil {
		t.Fatalf("send unread mention: %v", err)
	}
	var delivered capturedSMTPMessage
	select {
	case delivered = <-smtpSrv.messages:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for delayed mention SMTP")
	}
	parsed, err := netmail.ReadMessage(strings.NewReader(delivered.RawMIME))
	if err != nil {
		t.Fatalf("parse delivered SMTP MIME: %v", err)
	}
	replyToRaw := parsed.Header.Get("Reply-To")
	parsedReplyTo, err := netmail.ParseAddress(replyToRaw)
	if err != nil {
		t.Fatalf("parse Reply-To header %q: %v", replyToRaw, err)
	}
	replyTo := parsedReplyTo.Address
	if !strings.HasPrefix(replyTo, "reply+tok_") {
		t.Fatalf("unexpected Reply-To address: %q", replyTo)
	}
	localPart := strings.Split(replyTo, "@")[0]
	if len(localPart) > 64 {
		t.Fatalf("Reply-To local-part exceeds RFC 5321 64 chars: len=%d (%q)", len(localPart), localPart)
	}
	expectedMsgIDPrefix := fmt.Sprintf("<denv.cnv_general.%s@", unreadMsg.ID)
	if !strings.HasPrefix(parsed.Header.Get("Message-ID"), expectedMsgIDPrefix) {
		t.Fatalf("unexpected Message-ID %q (want prefix %q)", parsed.Header.Get("Message-ID"), expectedMsgIDPrefix)
	}

	// 4. Web Push 410 Gone prunes stale subscription automatically.
	returnGone.Store(true)
	_, _, err = env.imSvc.SendMessage(ctx, env.chID, "cnv_general", "usr_alice", protocol.MessageSenderKindUser, im.SendMessageInput{
		BodyText: "Hey @bob prune stale sub",
	})
	if err != nil {
		t.Fatalf("send prune mention: %v", err)
	}
	subs, err := env.notify.listWebPushSubscriptions(ctx, env.chID, "usr_bob")
	if err != nil {
		t.Fatalf("listWebPushSubscriptions: %v", err)
	}
	if len(subs) != 0 {
		t.Fatalf("expected 410 Gone to prune stale subscription, still have %d", len(subs))
	}
	// Wait for delayed SMTP from step 4 so it doesn't interfere with step 5
	select {
	case <-smtpSrv.messages:
	case <-time.After(2 * time.Second):
	}

	// 5. Approval request delayed SMTP (fires when still pending)
	_, err = env.st.CreateTaskExecution(ctx, store.TaskExecutionRecord{
		ID:             "exc_test_1",
		ChannelID:      env.chID,
		ConversationID: "cnv_general",
		AgentID:        "agt_1",
		WorkerDeviceID: "dev_1",
		RequesterUserID: "usr_alice",
		ApprovalTarget: protocol.ApprovalTargetOwner,
		LeaseID:        "lease_1",
		LeaseToken:     "ltok_1",
		Phase:          protocol.ExecutionPhaseAwaitingApproval,
		Status:         protocol.ExecutionStatusAwaitingApproval,
		Prompt:         "deploy",
		LeaseExpiresAt: env.nowMs.Load() + 60_000,
		CreatedAt:      env.nowMs.Load(),
		UpdatedAt:      env.nowMs.Load(),
	})
	if err != nil {
		t.Fatalf("create exec: %v", err)
	}
	apr, err := env.st.CreateApprovalRequest(ctx, store.ApprovalRequestRecord{
		ID:                  "apr_test_1",
		ChannelID:           env.chID,
		ExecutionID:         "exc_test_1",
		ConversationID:      "cnv_general",
		CardMessageID:       unreadMsg.ID,
		CorePermissionReqID: "perm_req_1",
		ToolName:            "shell.exec",
		ParamsSummary:       map[string]json.RawMessage{"cmd": json.RawMessage(`"rm -rf /tmp/x"`)},
		RiskLevel:           protocol.ApprovalRiskLevelHigh,
		EligibleApproverIDs: []string{"usr_bob"},
		Status:              protocol.ApprovalStatusValuePending,
		CreatedAt:           env.nowMs.Load(),
	})
	if err != nil {
		t.Fatalf("create approval: %v", err)
	}
	env.notify.OnApprovalRequested(ctx, apr)
	select {
	case aprMail := <-smtpSrv.messages:
		if !strings.Contains(aprMail.RawMIME, "Approval Required") {
			t.Fatalf("expected approval email subject/body, got: %s", aprMail.RawMIME)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for pending approval email")
	}

	// 6. Due-soon (< 4h) work item sweep dispatches once
	dueSoonAt := env.nowMs.Load() + 2*time.Hour.Milliseconds()
	uk := protocol.PrincipalKindUser
	bobID := "usr_bob"
	srcConv := "cnv_general"
	if _, err := env.st.CreateWorkItemSequential(ctx, store.WorkItemRecord{
		ID:                   "wrk_duesoon_1",
		ChannelID:            env.chID,
		Number:               1,
		Title:                "Ship M3.1",
		Status:               protocol.WorkItemStatusInProgress,
		Priority:             protocol.WorkItemPriorityHigh,
		AssigneeKind:         &uk,
		AssigneeID:           &bobID,
		DueAt:                &dueSoonAt,
		SourceConversationID: &srcConv,
		CreatedBy:            "usr_alice",
		CreatedAt:            env.nowMs.Load(),
		UpdatedAt:            env.nowMs.Load(),
	}); err != nil {
		t.Fatalf("create due-soon work item: %v", err)
	}
	if err := env.notify.SweepDueSoonWorkItems(ctx); err != nil {
		t.Fatalf("SweepDueSoonWorkItems: %v", err)
	}
	select {
	case wiMail := <-smtpSrv.messages:
		if !strings.Contains(wiMail.RawMIME, "Due Soon") {
			t.Fatalf("expected due soon email, got: %s", wiMail.RawMIME)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for due-soon work item email")
	}
	// Second sweep deduplicates
	if err := env.notify.SweepDueSoonWorkItems(ctx); err != nil {
		t.Fatalf("second SweepDueSoonWorkItems: %v", err)
	}
	time.Sleep(120 * time.Millisecond)
	select {
	case extra := <-smtpSrv.messages:
		t.Fatalf("expected due-soon notification deduplicated, got extra: %+v", extra)
	default:
	}
}

func TestInboundEmailWebhookAndIMAP(t *testing.T) {
	ctx := context.Background()
	smtpSrv := startTestSMTPServer(t)
	imapSrv := startTestIMAPServer(t, "inboxuser", "imappass")
	env := setupNotifyTestEnv(t, 30*time.Millisecond, 30*time.Millisecond, nil)

	webhookSecret := "super-hmac-webhook-secret"
	if _, err := env.notify.UpsertEmailSettings(ctx, env.chID, "usr_alice", protocol.EmailSettingsRequest{
		SMTPHost:             smtpSrv.host,
		SMTPPort:             smtpSrv.port,
		SMTPUser:             "mailer",
		SMTPPassword:         ptr("pw"),
		FromAddress:          "bot@mail.denv.example.com",
		UseTLS:               false,
		InboundMode:          protocol.EmailInboundModeWebhook,
		InboundWebhookSecret: &webhookSecret,
	}); err != nil {
		t.Fatalf("configure webhook mode: %v", err)
	}

	rootMsg, _, err := env.imSvc.SendMessage(ctx, env.chID, "cnv_general", "usr_alice", protocol.MessageSenderKindUser, im.SendMessageInput{
		BodyText: "Original thread question for @bob",
	})
	if err != nil {
		t.Fatalf("send rootMsg: %v", err)
	}

	// Capture outbound email Reply-To token.
	var replyToAddr string
	select {
	case out := <-smtpSrv.messages:
		pm, err := netmail.ReadMessage(strings.NewReader(out.RawMIME))
		if err != nil {
			t.Fatalf("parse out email: %v", err)
		}
		replyToAddr = pm.Header.Get("Reply-To")
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for outbound email")
	}

	// 1. Webhook rejects missing/invalid secret (401)
	whBody, _ := json.Marshal(inboundEmailWebhookJSON{
		From:      "Bob <bob@example.com>",
		To:        replyToAddr,
		MessageID: "<bob-reply-1@example.com>",
		Text:      "Looks good!\n\nOn Fri, Nov 27, 2026 Alice wrote:\n> Original thread question\n\n-- \nBob Signature",
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/email/inbound", bytes.NewReader(whBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Webhook-Secret", "wrong-secret")
	env.notify.ServeInboundEmailWebhook(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on bad webhook secret, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Webhook accepts HMAC-SHA256 signature, strips quoted history & sig, posts threaded reply!
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	_, _ = mac.Write(whBody)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/email/inbound", bytes.NewReader(whBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Webhook-Signature", sig)
	env.notify.ServeInboundEmailWebhook(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from valid HMAC webhook, got %d body=%s", rec.Code, rec.Body.String())
	}
	var whRes InboundProcessResult
	if err := json.Unmarshal(rec.Body.Bytes(), &whRes); err != nil {
		t.Fatalf("decode webhook response: %v", err)
	}
	if !whRes.Posted || whRes.ThreadRootID != rootMsg.ID {
		t.Fatalf("unexpected webhook result: %+v", whRes)
	}
	posted, err := env.st.GetMessageByID(ctx, env.chID, whRes.MessageID)
	if err != nil {
		t.Fatalf("GetMessageByID: %v", err)
	}
	if posted.BodyText != "Looks good!" || posted.SenderID != "usr_bob" {
		t.Fatalf("unexpected posted message: body=%q sender=%q", posted.BodyText, posted.SenderID)
	}

	// 3. Guest without write permission on cnv_general is blocked by CanWriteConversation (403)
	guestBody, _ := json.Marshal(inboundEmailWebhookJSON{
		From:      "guest1@example.com",
		To:        replyToAddr,
		MessageID: "<guest-reply-1@example.com>",
		Text:      "Guest sneaking in",
	})
	gMac := hmac.New(sha256.New, []byte(webhookSecret))
	_, _ = gMac.Write(guestBody)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/email/inbound", bytes.NewReader(guestBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Webhook-Signature", "sha256="+hex.EncodeToString(gMac.Sum(nil)))
	env.notify.ServeInboundEmailWebhook(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for zero-vis guest email reply, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 4. Switch to IMAP mode -> webhook returns 403 inbound_email_disabled; IMAP poll ingests reply via In-Reply-To fallback!
	if _, err := env.notify.UpsertEmailSettings(ctx, env.chID, "usr_alice", protocol.EmailSettingsRequest{
		SMTPHost:     smtpSrv.host,
		SMTPPort:     smtpSrv.port,
		SMTPUser:     "mailer",
		FromAddress:  "bot@mail.denv.example.com",
		UseTLS:       false,
		InboundMode:  protocol.EmailInboundModeIMAP,
		IMAPHost:     &imapSrv.host,
		IMAPPort:     &imapSrv.port,
		IMAPUser:     ptr("inboxuser"),
		IMAPPassword: ptr("imappass"),
	}); err != nil {
		t.Fatalf("switch to IMAP mode: %v", err)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/email/inbound", bytes.NewReader(whBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Webhook-Secret", webhookSecret)
	env.notify.ServeInboundEmailWebhook(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when inbound_mode=imap, got %d body=%s", rec.Code, rec.Body.String())
	}

	rawIMAPEmail := fmt.Sprintf(
		"From: Bob <bob@example.com>\r\n"+
			"To: bot@mail.denv.example.com\r\n"+
			"Subject: Re: Thread\r\n"+
			"Message-ID: <imap-bob-reply-2@example.com>\r\n"+
			"In-Reply-To: <denv.cnv_general.%s@mail.denv.example.com>\r\n"+
			"Content-Type: text/plain; charset=utf-8\r\n"+
			"\r\n"+
			"Reply via IMAP!\r\n> quoted line\r\n",
		rootMsg.ID,
	)
	imapSrv.appendMessage(t, rawIMAPEmail)
	if err := env.notify.PollIMAPOnce(ctx); err != nil {
		t.Fatalf("PollIMAPOnce: %v", err)
	}

	thread, err := env.imSvc.GetThread(ctx, env.chID, "usr_alice", "cnv_general", rootMsg.ID, nil, 20)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	foundIMAP := false
	for _, m := range thread.Replies {
		if m.BodyText == "Reply via IMAP!" && m.SenderID == "usr_bob" {
			foundIMAP = true
		}
	}
	if !foundIMAP {
		t.Fatalf("expected IMAP reply in thread, got replies: %+v", thread.Replies)
	}

	// 5. SelfHost READONLY_EXPIRED grace boundary blocks inbound email replies!
	env.nowMs.Add(8 * 24 * time.Hour.Milliseconds()) // advance past 7-day grace
	_, err = env.notify.processRawInboundEmail(ctx, []byte(fmt.Sprintf(
		"From: bob@example.com\r\nTo: %s\r\nMessage-ID: <expired-1@example.com>\r\n\r\nShould be blocked\r\n",
		replyToAddr,
	)), env.chID)
	if !errors.Is(err, ErrReadonlyExpired) {
		t.Fatalf("expected ErrReadonlyExpired when 7-day grace expired, got %v", err)
	}
}

func TestInboundEmailApprovalGateBlocked(t *testing.T) {
	ctx := context.Background()
	smtpSrv := startTestSMTPServer(t)
	imapSrv := startTestIMAPServer(t, "inboxuser", "imappass")
	env := setupNotifyTestEnv(t, 30*time.Millisecond, 30*time.Millisecond, nil)

	webhookSecret := "sec_apr_test"
	if _, err := env.notify.UpsertEmailSettings(ctx, env.chID, "usr_alice", protocol.EmailSettingsRequest{
		SMTPHost:             smtpSrv.host,
		SMTPPort:             smtpSrv.port,
		SMTPUser:             "mailer",
		SMTPPassword:         ptr("pw"),
		FromAddress:          "bot@mail.denv.example.com",
		UseTLS:               false,
		InboundMode:          protocol.EmailInboundModeWebhook,
		InboundWebhookSecret: &webhookSecret,
	}); err != nil {
		t.Fatalf("configure webhook: %v", err)
	}

	if _, err := env.st.CreateTaskExecution(ctx, store.TaskExecutionRecord{
		ID:              "exc_apr_1",
		ChannelID:       env.chID,
		ConversationID:  "cnv_general",
		AgentID:         "agt_1",
		WorkerDeviceID:  "dev_1",
		RequesterUserID: "usr_alice",
		ApprovalTarget:  protocol.ApprovalTargetOwner,
		LeaseID:         "lease_a1",
		LeaseToken:      "ltok_a1",
		Phase:           protocol.ExecutionPhaseAwaitingApproval,
		Status:          protocol.ExecutionStatusAwaitingApproval,
		Prompt:          "run migration",
		LeaseExpiresAt:  env.nowMs.Load() + 60_000,
		CreatedAt:       env.nowMs.Load(),
		UpdatedAt:       env.nowMs.Load(),
	}); err != nil {
		t.Fatalf("create exec: %v", err)
	}

	apr, err := env.st.CreateApprovalRequest(ctx, store.ApprovalRequestRecord{
		ID:                  "apr_block_1",
		ChannelID:           env.chID,
		ExecutionID:         "exc_apr_1",
		ConversationID:      "cnv_general",
		CardMessageID:       "msg_card_1",
		CorePermissionReqID: "perm_apr_1",
		ToolName:            "db.drop_table",
		ParamsSummary:       map[string]json.RawMessage{},
		RiskLevel:           protocol.ApprovalRiskLevelCritical,
		EligibleApproverIDs: []string{"usr_bob"},
		Status:              protocol.ApprovalStatusValuePending,
		CreatedAt:           env.nowMs.Load(),
	})
	if err != nil {
		t.Fatalf("create approval: %v", err)
	}

	env.notify.OnApprovalRequested(ctx, apr)

	var aprReplyTo string
	select {
	case out := <-smtpSrv.messages:
		pm, err := netmail.ReadMessage(strings.NewReader(out.RawMIME))
		if err != nil {
			t.Fatalf("parse approval email: %v", err)
		}
		aprReplyTo = pm.Header.Get("Reply-To")
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for approval email")
	}

	// 1. Webhook email reply attempting to approve MUST fail with 403 email_approval_blocked.
	whBody, _ := json.Marshal(inboundEmailWebhookJSON{
		From:      "bob@example.com",
		To:        aprReplyTo,
		MessageID: "<approve-attempt-1@example.com>",
		Text:      "approved",
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/email/inbound", bytes.NewReader(whBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Webhook-Secret", webhookSecret)
	env.notify.ServeInboundEmailWebhook(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 email_approval_blocked, got %d body=%s", rec.Code, rec.Body.String())
	}
	var pd protocol.ProblemDetails
	if err := json.Unmarshal(rec.Body.Bytes(), &pd); err != nil {
		t.Fatalf("decode problem details: %v", err)
	}
	if pd.Code != "email_approval_blocked" {
		t.Fatalf("expected code email_approval_blocked, got %q", pd.Code)
	}

	// 2. IMAP email reply attempting to approve is ALSO strictly blocked (and marked \Seen).
	if _, err := env.notify.UpsertEmailSettings(ctx, env.chID, "usr_alice", protocol.EmailSettingsRequest{
		SMTPHost:     smtpSrv.host,
		SMTPPort:     smtpSrv.port,
		SMTPUser:     "mailer",
		FromAddress:  "bot@mail.denv.example.com",
		UseTLS:       false,
		InboundMode:  protocol.EmailInboundModeIMAP,
		IMAPHost:     &imapSrv.host,
		IMAPPort:     &imapSrv.port,
		IMAPUser:     ptr("inboxuser"),
		IMAPPassword: ptr("imappass"),
	}); err != nil {
		t.Fatalf("configure imap: %v", err)
	}

	imapSrv.appendMessage(t, fmt.Sprintf(
		"From: bob@example.com\r\nTo: %s\r\nMessage-ID: <approve-imap-1@example.com>\r\n\r\nyes, approve this\r\n",
		aprReplyTo,
	))
	if err := env.notify.PollIMAPOnce(ctx); err != nil {
		t.Fatalf("PollIMAPOnce: %v", err)
	}

	// Verify approval_requests.status is STILL pending!
	persistedApr, err := env.st.GetApprovalRequest(ctx, env.chID, apr.ID)
	if err != nil {
		t.Fatalf("GetApprovalRequest: %v", err)
	}
	if persistedApr.Status != protocol.ApprovalStatusValuePending || persistedApr.Decision != nil {
		t.Fatalf("approval request must remain pending when email reply attempted, got status=%s decision=%v", persistedApr.Status, persistedApr.Decision)
	}
}

func TestNotificationPrefsAndWebPushPublicKey(t *testing.T) {
	ctx := context.Background()
	var pushCount atomic.Int32
	pushSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pushCount.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer pushSrv.Close()

	env := setupNotifyTestEnv(t, 80*time.Millisecond, 60*time.Millisecond, pushSrv.Client())

	// Public key endpoint returns enabled=true and non-empty public_key.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/notify/webpush/public-key", nil)
	env.notify.ServeGetWebPushPublicKey(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET webpush public-key failed: %d body=%s", rec.Code, rec.Body.String())
	}
	var pkResp struct {
		Enabled   bool   `json:"enabled"`
		PublicKey string `json:"public_key"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pkResp); err != nil {
		t.Fatalf("decode public-key response: %v", err)
	}
	if !pkResp.Enabled || pkResp.PublicKey == "" || pkResp.PublicKey != env.notify.VAPIDPublicKey() {
		t.Fatalf("unexpected public-key payload: %+v", pkResp)
	}

	// Subscribe Bob to Web Push.
	if _, err := env.notify.SubscribeWebPush(ctx, env.chID, "usr_bob", protocol.WebPushSubscribeRequest{
		Endpoint: pushSrv.URL + "/push/bob-prefs",
		Keys: protocol.WebPushKeysDto{
			P256DH: "BNcRdreALRFXTkOOUHK1EtK2wtaz5Ry4YfYCA_0QTpQtUbVlUls0VJXg7A8u-Ts1XbjhazAkj7I99e8QcYP7DkM=",
			Auth:   "tBHItJI5svbpez7KI4CCXg==",
		},
	}); err != nil {
		t.Fatalf("SubscribeWebPush: %v", err)
	}

	// 1. Default pref="all": non-mention message fires WebPush.
	if _, _, err := env.imSvc.SendMessage(ctx, env.chID, "cnv_general", "usr_alice", protocol.MessageSenderKindUser, im.SendMessageInput{
		BodyText: "plain message under all",
	}); err != nil {
		t.Fatalf("send plain under all: %v", err)
	}
	if pushCount.Load() != 1 {
		t.Fatalf("expected 1 web push under pref=all for non-mention, got %d", pushCount.Load())
	}

	// 2. pref="mentions": non-mention message does NOT fire WebPush, mention DOES.
	if _, err := env.imSvc.SetNotificationPref(ctx, env.chID, "usr_bob", "cnv_general", "mentions"); err != nil {
		t.Fatalf("set pref=mentions: %v", err)
	}
	if _, _, err := env.imSvc.SendMessage(ctx, env.chID, "cnv_general", "usr_alice", protocol.MessageSenderKindUser, im.SendMessageInput{
		BodyText: "plain message under mentions",
	}); err != nil {
		t.Fatalf("send plain under mentions: %v", err)
	}
	if pushCount.Load() != 1 {
		t.Fatalf("expected 0 extra web push under pref=mentions for non-mention, got %d", pushCount.Load())
	}
	if _, _, err := env.imSvc.SendMessage(ctx, env.chID, "cnv_general", "usr_alice", protocol.MessageSenderKindUser, im.SendMessageInput{
		BodyText: "hey @bob mention under mentions",
	}); err != nil {
		t.Fatalf("send mention under mentions: %v", err)
	}
	if pushCount.Load() != 2 {
		t.Fatalf("expected web push for mention under pref=mentions, got %d", pushCount.Load())
	}

	// 3. pref="muted": even mention does NOT fire WebPush.
	if _, err := env.imSvc.SetNotificationPref(ctx, env.chID, "usr_bob", "cnv_general", "muted"); err != nil {
		t.Fatalf("set pref=muted: %v", err)
	}
	sent, _, err := env.imSvc.SendMessage(ctx, env.chID, "cnv_general", "usr_alice", protocol.MessageSenderKindUser, im.SendMessageInput{
		BodyText: "hey @bob mention while muted",
	})
	if err != nil {
		t.Fatalf("send mention while muted: %v", err)
	}
	if pushCount.Load() != 2 {
		t.Fatalf("expected 0 extra web push under pref=muted, got %d", pushCount.Load())
	}
	// Message itself retains original @bob text (not stripped for connectors).
	if !strings.Contains(sent.BodyText, "@bob") {
		t.Fatalf("expected @bob preserved on message, got %q", sent.BodyText)
	}
}

func ptr[T any](v T) *T { return &v }
