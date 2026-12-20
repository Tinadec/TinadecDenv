package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	netmail "net/mail"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// FocusChecker reports whether a user currently has a conversation open/focused.
// Implemented directly by *gateway.Hub.
type FocusChecker interface {
	IsUserFocused(channelID, userID, convID string) bool
}

// WriteGate enforces SelfHost 7-day offline grace write protection.
// Implemented directly by license.LicenseGate (nil on Official).
type WriteGate interface {
	AllowWrite(ctx context.Context) error
}

// IMBridge posts threaded email replies into IM conversations.
// Implemented directly by *im.Service.
type IMBridge interface {
	SendMessage(ctx context.Context, channelID, convID, actorID string, senderKind protocol.MessageSenderKind, input im.SendMessageInput) (protocol.MessageDto, bool, error)
}

// UserEmailResolver optionally resolves email <-> userID mappings when local_users lacks an entry.
type UserEmailResolver interface {
	ResolveEmail(ctx context.Context, channelID, userID string) (string, error)
	ResolveUserByEmail(ctx context.Context, channelID, email string) (string, error)
}

// Config configures the 3-tier notification & bidirectional email service.
type Config struct {
	Store                store.Store
	Gate                 WriteGate         // nil on Official, non-nil on SelfHost
	IM                   IMBridge          // wired via Config or SetIMBridge
	Focus                FocusChecker      // *gateway.Hub
	Evaluator            *perm.Evaluator   // optional; constructed from Store if nil
	UserEmails           UserEmailResolver // optional fallback resolver
	DataDir              string            // optional key dir fallback
	PublicURL            string            // base URL for deep links
	ReplyDomain          string            // domain for Reply-To & Message-ID; falls back to FromAddress domain
	EncryptionKey        []byte            // optional 32-byte key
	HMACSecret           []byte            // optional secret for Reply-To HMAC
	VAPIDPublicKey       string            // optional; auto-generated & persisted if empty
	VAPIDPrivateKey      string            // optional
	VAPIDSubscriber      string            // defaults to "mailto:notify@tinadec.dev"
	PushHTTPClient       *http.Client      // injectable HTTP client for VAPID delivery (e.g. httptest)
	MentionEmailDelay    time.Duration     // defaults to 180s
	ApprovalEmailDelay   time.Duration     // defaults to 30s
	WorkDueSoonThreshold time.Duration     // defaults to 4h
	DueSoonSweepInterval time.Duration     // defaults to 5m
	IMAPPollInterval     time.Duration     // defaults to 15s
	SMTPInsecureSkipTLS  bool              // skips TLS cert verification when UseTLS=true in tests
	IMAPDialInsecure     bool              // allows plaintext IMAP when UseTLS=false in tests
	ReplyTokenTTL        time.Duration     // defaults to 30 days
	Clock                func() int64      // UTC epoch ms; defaults to time.Now().UnixMilli
}

type pendingEmailTimer struct {
	channelID string
	userID    string
	convID    string
	timer     *time.Timer
	cancel    context.CancelFunc
}

// Service implements 3-tier notifications (focus -> VAPID Web Push -> delayed SMTP)
// and bidirectional inbound email (IMAP polling + signed webhook).
type Service struct {
	cfg             Config
	store           store.Store
	gate            WriteGate
	eval            *perm.Evaluator
	clock           func() int64
	aesKey          []byte
	hmacKey         []byte
	vapidPublicKey  string
	vapidPrivateKey string

	imMu    sync.RWMutex
	im      IMBridge
	focusMu sync.RWMutex
	focus   FocusChecker

	replyTokCache sync.Map // id -> canonical payload JSON

	timersMu sync.Mutex
	timers   map[string]*pendingEmailTimer

	dedupMu     sync.Mutex
	notifiedSet map[string]struct{}

	bgMu     sync.Mutex
	bgCancel context.CancelFunc
	bgWg     sync.WaitGroup
	wakeIMAP chan struct{}
}

// NewService initializes the notification service, sealing keys, and VAPID keypair.
func NewService(ctx context.Context, cfg Config) (*Service, error) {
	if cfg.PushHTTPClient == nil {
		cfg.PushHTTPClient = &http.Client{Timeout: 15 * time.Second}
	}
	if cfg.Store == nil {
		return nil, errors.New("notify: Store is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.Clock == nil {
		cfg.Clock = func() int64 { return time.Now().UnixMilli() }
	}
	if cfg.Evaluator == nil {
		cfg.Evaluator = perm.NewEvaluator(cfg.Store, cfg.Store, cfg.Store)
	}
	if cfg.MentionEmailDelay <= 0 {
		cfg.MentionEmailDelay = 180 * time.Second
	}
	if cfg.ApprovalEmailDelay <= 0 {
		cfg.ApprovalEmailDelay = 30 * time.Second
	}
	if cfg.WorkDueSoonThreshold <= 0 {
		cfg.WorkDueSoonThreshold = 4 * time.Hour
	}
	if cfg.DueSoonSweepInterval <= 0 {
		cfg.DueSoonSweepInterval = 5 * time.Minute
	}
	if cfg.IMAPPollInterval <= 0 {
		cfg.IMAPPollInterval = 15 * time.Second
	}
	if cfg.ReplyTokenTTL <= 0 {
		cfg.ReplyTokenTTL = 30 * 24 * time.Hour
	}

	aesKey, hmacKey, err := resolveMasterAndSubkeys(ctx, cfg)
	if err != nil {
		return nil, err
	}
	vapidPub, vapidPriv, err := resolveVAPIDKeys(ctx, cfg)
	if err != nil {
		return nil, err
	}

	return &Service{
		cfg:             cfg,
		store:           cfg.Store,
		gate:            cfg.Gate,
		eval:            cfg.Evaluator,
		clock:           cfg.Clock,
		aesKey:          aesKey,
		hmacKey:         hmacKey,
		vapidPublicKey:  vapidPub,
		vapidPrivateKey: vapidPriv,
		im:              cfg.IM,
		focus:           cfg.Focus,
		timers:          make(map[string]*pendingEmailTimer),
		notifiedSet:     make(map[string]struct{}),
		wakeIMAP:        make(chan struct{}, 1),
	}, nil
}

// SetIMBridge wires or replaces the IMBridge after construction.
func (s *Service) SetIMBridge(imBridge IMBridge) {
	s.imMu.Lock()
	s.im = imBridge
	s.imMu.Unlock()
}

// SetFocusChecker wires or replaces the FocusChecker (*gateway.Hub).
func (s *Service) SetFocusChecker(fc FocusChecker) {
	s.focusMu.Lock()
	s.focus = fc
	s.focusMu.Unlock()
}

func (s *Service) getIM() IMBridge {
	s.imMu.RLock()
	defer s.imMu.RUnlock()
	return s.im
}

func (s *Service) isFocused(channelID, userID, convID string) bool {
	s.focusMu.RLock()
	fc := s.focus
	s.focusMu.RUnlock()
	if fc == nil {
		return false
	}
	return fc.IsUserFocused(channelID, userID, convID)
}

func (s *Service) allowWrite(ctx context.Context) error {
	if s.gate == nil {
		return nil
	}
	err := s.gate.AllowWrite(ctx)
	if err == nil {
		return nil
	}
	if errors.Is(err, license.ErrReadonlyExpired) {
		return ErrReadonlyExpired
	}
	if le, ok := license.AsLicenseError(err); ok {
		return newError(le.HTTPStatus, le.Code, le.Message, err)
	}
	return err
}

// Start launches the background due-soon work-item sweeper and IMAP poller.
func (s *Service) Start(ctx context.Context) {
	s.bgMu.Lock()
	if s.bgCancel != nil {
		s.bgMu.Unlock()
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	bgCtx, cancel := context.WithCancel(ctx)
	s.bgCancel = cancel
	s.bgMu.Unlock()

	s.bgWg.Add(2)
	go func() {
		defer s.bgWg.Done()
		s.runDueSoonLoop(bgCtx)
	}()
	go func() {
		defer s.bgWg.Done()
		s.runIMAPLoop(bgCtx)
	}()
}

// Stop stops background loops and cancels any pending delayed-email timers.
func (s *Service) Stop() {
	s.bgMu.Lock()
	cancel := s.bgCancel
	s.bgCancel = nil
	s.bgMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.bgWg.Wait()

	s.timersMu.Lock()
	for k, pt := range s.timers {
		if pt.timer != nil {
			pt.timer.Stop()
		}
		if pt.cancel != nil {
			pt.cancel()
		}
		delete(s.timers, k)
	}
	s.timersMu.Unlock()
}

// UpsertEmailSettings validates, encrypts SMTP/IMAP credentials, persists channel_email_settings,
// refreshes the IMAP poller, and optionally sends a verification test email.
func (s *Service) UpsertEmailSettings(ctx context.Context, channelID, actorID string, req protocol.EmailSettingsRequest) (protocol.EmailSettingsResponse, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(actorID)
	if cid == "" {
		return protocol.EmailSettingsResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "channel_id is required", nil)
	}
	if uid == "" {
		return protocol.EmailSettingsResponse{}, ErrUnauthorized
	}
	if err := s.allowWrite(ctx); err != nil {
		return protocol.EmailSettingsResponse{}, err
	}
	canManage, err := s.eval.CanManageChannel(ctx, cid, uid)
	if err != nil {
		return protocol.EmailSettingsResponse{}, err
	}
	if !canManage {
		return protocol.EmailSettingsResponse{}, ErrForbidden
	}

	smtpHost := strings.TrimSpace(req.SMTPHost)
	fromAddr := strings.TrimSpace(req.FromAddress)
	if smtpHost == "" || req.SMTPPort < 1 || req.SMTPPort > 65535 {
		return protocol.EmailSettingsResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "valid smtp_host and smtp_port (1..65535) are required", nil)
	}
	if _, err := netmail.ParseAddress(fromAddr); err != nil {
		return protocol.EmailSettingsResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "valid from_address is required", err)
	}
	if !req.InboundMode.Valid() {
		return protocol.EmailSettingsResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid inbound_mode", nil)
	}

	existing, exErr := s.getEmailSettings(ctx, cid)
	hasExisting := exErr == nil
	if exErr != nil && !errors.Is(exErr, ErrNotFound) {
		return protocol.EmailSettingsResponse{}, exErr
	}

	smtpPassEnc := ""
	if hasExisting {
		smtpPassEnc = existing.SMTPPasswordEnc
	}
	if req.SMTPPassword != nil && *req.SMTPPassword != "" {
		sealed, err := s.encryptSecret(cid, *req.SMTPPassword)
		if err != nil {
			return protocol.EmailSettingsResponse{}, err
		}
		smtpPassEnc = sealed
	}

	var imapHost *string
	var imapPort *int32
	var imapUser *string
	var imapPassEnc *string
	var webhookSecret *string
	if hasExisting {
		imapHost = existing.IMAPHost
		imapPort = existing.IMAPPort
		imapUser = existing.IMAPUser
		imapPassEnc = existing.IMAPPasswordEnc
		webhookSecret = existing.InboundWebhookSecret
	}

	if req.IMAPHost != nil {
		h := strings.TrimSpace(*req.IMAPHost)
		if h == "" {
			imapHost = nil
		} else {
			imapHost = &h
		}
	}
	if req.IMAPPort != nil {
		p := *req.IMAPPort
		imapPort = &p
	}
	if req.IMAPUser != nil {
		u := strings.TrimSpace(*req.IMAPUser)
		if u == "" {
			imapUser = nil
		} else {
			imapUser = &u
		}
	}
	if req.IMAPPassword != nil && *req.IMAPPassword != "" {
		sealed, err := s.encryptSecret(cid, *req.IMAPPassword)
		if err != nil {
			return protocol.EmailSettingsResponse{}, err
		}
		imapPassEnc = &sealed
	}
	if req.InboundWebhookSecret != nil && strings.TrimSpace(*req.InboundWebhookSecret) != "" {
		sec := strings.TrimSpace(*req.InboundWebhookSecret)
		webhookSecret = &sec
	}

	switch req.InboundMode {
	case protocol.EmailInboundModeIMAP:
		if imapHost == nil || *imapHost == "" || imapPort == nil || *imapPort < 1 || *imapPort > 65535 || imapUser == nil || *imapUser == "" {
			return protocol.EmailSettingsResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "imap_host, imap_port (1..65535), and imap_user are required when inbound_mode is imap", nil)
		}
	case protocol.EmailInboundModeWebhook:
		if webhookSecret == nil || strings.TrimSpace(*webhookSecret) == "" {
			return protocol.EmailSettingsResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "inbound_webhook_secret is required when inbound_mode is webhook", nil)
		}
	}

	rec := emailSettingsRecord{
		ChannelID:            cid,
		SMTPHost:             smtpHost,
		SMTPPort:             req.SMTPPort,
		SMTPUser:             strings.TrimSpace(req.SMTPUser),
		SMTPPasswordEnc:      smtpPassEnc,
		FromAddress:          fromAddr,
		UseTLS:               req.UseTLS,
		InboundMode:          req.InboundMode,
		IMAPHost:             imapHost,
		IMAPPort:             imapPort,
		IMAPUser:             imapUser,
		IMAPPasswordEnc:      imapPassEnc,
		InboundWebhookSecret: webhookSecret,
		UpdatedAt:            s.clock(),
	}
	if err := s.upsertEmailSettings(ctx, rec); err != nil {
		return protocol.EmailSettingsResponse{}, err
	}

	select {
	case s.wakeIMAP <- struct{}{}:
	default:
	}

	if req.TestRecipient != nil && strings.TrimSpace(*req.TestRecipient) != "" {
		recip := strings.TrimSpace(*req.TestRecipient)
		if _, err := netmail.ParseAddress(recip); err != nil {
			return protocol.EmailSettingsResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid test_recipient email address", err)
		}
		if err := s.sendTestEmail(ctx, rec, recip); err != nil {
			return protocol.EmailSettingsResponse{}, err
		}
		sent := true
		return protocol.EmailSettingsResponse{
			Configured: true,
			TestSent:   &sent,
		}, nil
	}

	return protocol.EmailSettingsResponse{
		Configured: true,
	}, nil
}

// ServeGetWebPushPublicKey handles GET /api/v1/notify/webpush/public-key after AuthenticateChannel.
func (s *Service) ServeGetWebPushPublicKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeNotifyError(w, r, newError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil))
		return
	}
	pub := strings.TrimSpace(s.VAPIDPublicKey())
	writeJSONResponse(w, http.StatusOK, map[string]any{
		"enabled":    pub != "",
		"public_key": pub,
	})
}

// ServeSubscribeWebPush handles POST /api/v1/notify/webpush/subscribe after AuthenticateChannel.
func (s *Service) ServeSubscribeWebPush(w http.ResponseWriter, r *http.Request, channelID, userID string) {
	if r.Method != http.MethodPost {
		writeNotifyError(w, r, newError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil))
		return
	}
	var req protocol.WebPushSubscribeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeNotifyError(w, r, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid JSON body", err))
		return
	}
	resp, err := s.SubscribeWebPush(r.Context(), channelID, userID, req)
	if err != nil {
		writeNotifyError(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, resp)
}

// EmailSettingsSummary is a sanitized admin-readable view of channel email settings (never exposes secrets).
type EmailSettingsSummary struct {
	Configured       bool                      `json:"configured"`
	SMTPHost         string                    `json:"smtp_host,omitempty"`
	SMTPPort         int32                     `json:"smtp_port,omitempty"`
	SMTPUser         string                    `json:"smtp_user,omitempty"`
	HasSMTPPassword  bool                      `json:"has_smtp_password"`
	FromAddress      string                    `json:"from_address,omitempty"`
	UseTLS           bool                      `json:"use_tls"`
	InboundMode      protocol.EmailInboundMode `json:"inbound_mode"`
	IMAPHost         *string                   `json:"imap_host,omitempty"`
	IMAPPort         *int32                    `json:"imap_port,omitempty"`
	IMAPUser         *string                   `json:"imap_user,omitempty"`
	HasIMAPPassword  bool                      `json:"has_imap_password"`
	HasWebhookSecret bool                      `json:"has_webhook_secret"`
	UpdatedAt        int64                     `json:"updated_at,omitempty"`
}

// GetEmailSettingsSummary returns sanitized email configuration for an admin console.
func (s *Service) GetEmailSettingsSummary(ctx context.Context, channelID string) (EmailSettingsSummary, error) {
	rec, err := s.getEmailSettings(ctx, strings.TrimSpace(channelID))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return EmailSettingsSummary{
				Configured:  false,
				UseTLS:      true,
				InboundMode: protocol.EmailInboundModeDisabled,
			}, nil
		}
		return EmailSettingsSummary{}, err
	}
	return EmailSettingsSummary{
		Configured:       true,
		SMTPHost:         rec.SMTPHost,
		SMTPPort:         rec.SMTPPort,
		SMTPUser:         rec.SMTPUser,
		HasSMTPPassword:  strings.TrimSpace(rec.SMTPPasswordEnc) != "",
		FromAddress:      rec.FromAddress,
		UseTLS:           rec.UseTLS,
		InboundMode:      rec.InboundMode,
		IMAPHost:         rec.IMAPHost,
		IMAPPort:         rec.IMAPPort,
		IMAPUser:         rec.IMAPUser,
		HasIMAPPassword:  rec.IMAPPasswordEnc != nil && strings.TrimSpace(*rec.IMAPPasswordEnc) != "",
		HasWebhookSecret: rec.InboundWebhookSecret != nil && strings.TrimSpace(*rec.InboundWebhookSecret) != "",
		UpdatedAt:        rec.UpdatedAt,
	}, nil
}

// ServeGetEmailSettingsSummary handles GET /api/v1/admin/email-settings after RequireAdmin.
func (s *Service) ServeGetEmailSettingsSummary(w http.ResponseWriter, r *http.Request, channelID string) {
	if r.Method != http.MethodGet {
		writeNotifyError(w, r, newError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil))
		return
	}
	summary, err := s.GetEmailSettingsSummary(r.Context(), channelID)
	if err != nil {
		writeNotifyError(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, summary)
}

// ServeUpsertEmailSettings handles PUT /api/v1/settings/email after RequireAdmin + RequireWriteGate.
func (s *Service) ServeUpsertEmailSettings(w http.ResponseWriter, r *http.Request, channelID, actorID string) {
	if r.Method != http.MethodPut {
		writeNotifyError(w, r, newError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil))
		return
	}
	var req protocol.EmailSettingsRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeNotifyError(w, r, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid JSON body", err))
		return
	}
	resp, err := s.UpsertEmailSettings(r.Context(), channelID, actorID, req)
	if err != nil {
		writeNotifyError(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, resp)
}

func writeJSONResponse(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		http.Error(w, `{"code":"internal_error","message":"failed to encode JSON"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func writeNotifyError(w http.ResponseWriter, r *http.Request, err error) {
	reqID := strings.TrimSpace(w.Header().Get("X-Request-Id"))
	if reqID == "" {
		reqID = strings.TrimSpace(r.Header.Get("X-Request-Id"))
	}
	if reqID == "" {
		reqID = protocol.NewID("req_")
	}
	w.Header().Set("X-Request-Id", reqID)

	type problemErr interface {
		ToProblemDetails(requestID string) protocol.ProblemDetails
	}
	var pe problemErr
	var pd protocol.ProblemDetails
	status := http.StatusInternalServerError
	if errors.As(err, &pe) {
		pd = pe.ToProblemDetails(reqID)
		if pd.Status != nil && *pd.Status > 0 {
			status = int(*pd.Status)
		}
	} else {
		ne := newError(http.StatusInternalServerError, "internal_error", "internal server error", err)
		pd = ne.ToProblemDetails(reqID)
		status = http.StatusInternalServerError
	}
	if pd.Details == nil {
		pd.Details = map[string]json.RawMessage{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(pd)
	w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}
