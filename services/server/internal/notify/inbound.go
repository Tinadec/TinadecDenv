package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	netmail "net/mail"
	"regexp"
	"slices"
	"strings"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/protocol"
)

var (
	replyTokenRegex = regexp.MustCompile(`(?i)reply\+(tok_[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+)@`)
	denvMsgIDRegex  = regexp.MustCompile(`<denv\.([^.>]+)\.([^@>]+)@[^>]+>`)
	onWroteRegex    = regexp.MustCompile(`(?i)^on .+ wrote:\s*$`)
	zhWroteRegex    = regexp.MustCompile(`^在 .+ 写道[：:]\s*$`)
)

type inboundEmailWebhookJSON struct {
	ChannelID  string `json:"channel_id,omitempty"`
	From       string `json:"from"`
	To         string `json:"to"`
	ReplyTo    string `json:"reply_to,omitempty"`
	Subject    string `json:"subject,omitempty"`
	Text       string `json:"text,omitempty"`
	Body       string `json:"body,omitempty"`
	InReplyTo  string `json:"in_reply_to,omitempty"`
	References string `json:"references,omitempty"`
	MessageID  string `json:"message_id,omitempty"`
	RawMIME    string `json:"raw_mime,omitempty"`
}

type parsedInboundEmail struct {
	From       string
	Recipients []string
	Subject    string
	BodyText   string
	InReplyTo  string
	References string
	MessageID  string
}

// InboundProcessResult describes the outcome of processing an inbound email.
type InboundProcessResult struct {
	Posted         bool   `json:"posted"`
	ChannelID      string `json:"channel_id"`
	ConversationID string `json:"conversation_id"`
	MessageID      string `json:"message_id"`
	ThreadRootID   string `json:"thread_root_id,omitempty"`
}

// ServeInboundEmailWebhook handles POST /api/v1/webhooks/email/inbound.
func (s *Service) ServeInboundEmailWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeNotifyError(w, r, newError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil))
		return
	}
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeNotifyError(w, r, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "failed to read webhook body", err))
		return
	}

	var parsed parsedInboundEmail
	var jsonPayload inboundEmailWebhookJSON
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	hintChannelID := strings.TrimSpace(r.Header.Get("X-Channel-Id"))
	if hintChannelID == "" {
		hintChannelID = strings.TrimSpace(r.URL.Query().Get("channel_id"))
	}

	if strings.Contains(ct, "application/json") || (len(bytes.TrimSpace(rawBody)) > 0 && bytes.TrimSpace(rawBody)[0] == '{') {
		if err := json.Unmarshal(rawBody, &jsonPayload); err != nil {
			writeNotifyError(w, r, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid JSON webhook payload", err))
			return
		}
		if hintChannelID == "" && strings.TrimSpace(jsonPayload.ChannelID) != "" {
			hintChannelID = strings.TrimSpace(jsonPayload.ChannelID)
		}
		if strings.TrimSpace(jsonPayload.RawMIME) != "" {
			parsed, err = parseRFC5322Email([]byte(jsonPayload.RawMIME))
			if err != nil {
				writeNotifyError(w, r, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid raw_mime email", err))
				return
			}
		} else {
			bodyText := jsonPayload.Text
			if strings.TrimSpace(bodyText) == "" {
				bodyText = jsonPayload.Body
			}
			var recips []string
			if jsonPayload.To != "" {
				recips = append(recips, jsonPayload.To)
			}
			if jsonPayload.ReplyTo != "" {
				recips = append(recips, jsonPayload.ReplyTo)
			}
			parsed = parsedInboundEmail{
				From:       jsonPayload.From,
				Recipients: recips,
				Subject:    jsonPayload.Subject,
				BodyText:   bodyText,
				InReplyTo:  jsonPayload.InReplyTo,
				References: jsonPayload.References,
				MessageID:  jsonPayload.MessageID,
			}
		}
	} else {
		parsed, err = parseRFC5322Email(rawBody)
		if err != nil {
			writeNotifyError(w, r, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid RFC 5322 email payload", err))
			return
		}
	}

	// Resolve channelID from hint, verified Reply-To token, or SelfHost singleton channel.
	channelID := hintChannelID
	if channelID == "" {
		if tok, ok := extractReplyTokenFromAddresses(parsed.Recipients); ok {
			if tp, tErr := s.verifyReplyToken(r.Context(), tok); tErr == nil {
				channelID = tp.ChannelID
			}
		}
	}
	if channelID == "" {
		if ch, chErr := s.store.GetSingletonChannel(r.Context()); chErr == nil {
			channelID = ch.ID
		}
	}
	if channelID == "" {
		writeNotifyError(w, r, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "unable to resolve target channel_id", nil))
		return
	}

	settings, err := s.getEmailSettings(r.Context(), channelID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeNotifyError(w, r, ErrInboundDisabled)
			return
		}
		writeNotifyError(w, r, err)
		return
	}
	if settings.InboundMode != protocol.EmailInboundModeWebhook {
		writeNotifyError(w, r, ErrInboundDisabled)
		return
	}
	if err := verifyWebhookAuth(r, rawBody, settings.InboundWebhookSecret); err != nil {
		writeNotifyError(w, r, err)
		return
	}

	res, err := s.processParsedInboundEmail(r.Context(), parsed, channelID)
	if err != nil {
		writeNotifyError(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, res)
}

func verifyWebhookAuth(r *http.Request, rawBody []byte, secretPtr *string) error {
	if secretPtr == nil || strings.TrimSpace(*secretPtr) == "" {
		return ErrInvalidWebhookSignature
	}
	secret := strings.TrimSpace(*secretPtr)

	// 1. Direct shared secret headers
	for _, hdr := range []string{"X-Webhook-Secret", "X-Denv-Webhook-Secret"} {
		if v := strings.TrimSpace(r.Header.Get(hdr)); v != "" {
			if subtle.ConstantTimeCompare([]byte(v), []byte(secret)) == 1 {
				return nil
			}
			return ErrInvalidWebhookSignature
		}
	}
	if authHdr := strings.TrimSpace(r.Header.Get("Authorization")); authHdr != "" {
		if strings.HasPrefix(strings.ToLower(authHdr), "bearer ") {
			tok := strings.TrimSpace(authHdr[7:])
			if subtle.ConstantTimeCompare([]byte(tok), []byte(secret)) == 1 {
				return nil
			}
			return ErrInvalidWebhookSignature
		}
	}

	// 2. HMAC-SHA256 signature headers
	for _, hdr := range []string{"X-Webhook-Signature", "X-Signature-256", "X-Hub-Signature-256"} {
		if sig := strings.TrimSpace(r.Header.Get(hdr)); sig != "" {
			sigHex := strings.TrimPrefix(strings.ToLower(sig), "sha256=")
			mac := hmac.New(sha256.New, []byte(secret))
			_, _ = mac.Write(rawBody)
			expected := mac.Sum(nil)
			got, err := hex.DecodeString(sigHex)
			if err != nil || !hmac.Equal(got, expected) {
				return ErrInvalidWebhookSignature
			}
			return nil
		}
	}

	return ErrInvalidWebhookSignature
}

func (s *Service) processRawInboundEmail(ctx context.Context, rawRFC5322 []byte, hintChannelID string) (InboundProcessResult, error) {
	parsed, err := parseRFC5322Email(rawRFC5322)
	if err != nil {
		return InboundProcessResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "failed to parse RFC 5322 email", err)
	}
	return s.processParsedInboundEmail(ctx, parsed, hintChannelID)
}

func (s *Service) processParsedInboundEmail(ctx context.Context, email parsedInboundEmail, hintChannelID string) (InboundProcessResult, error) {
	// 1. Resolve reply context via Reply-To HMAC token or Message-ID fallback.
	var tp replyTokenPayload
	var resolved bool

	if tok, ok := extractReplyTokenFromAddresses(email.Recipients); ok {
		verified, err := s.verifyReplyToken(ctx, tok)
		if err != nil {
			return InboundProcessResult{}, err
		}
		tp = verified
		resolved = true
	} else {
		fallback, ok := s.resolveFromMessageIDHeaders(ctx, hintChannelID, email.InReplyTo, email.References)
		if ok {
			tp = fallback
			resolved = true
		}
	}

	if !resolved || strings.TrimSpace(tp.ChannelID) == "" {
		return InboundProcessResult{}, ErrInvalidReplyToken
	}
	if hintChannelID != "" && tp.ChannelID != hintChannelID {
		return InboundProcessResult{}, ErrInvalidReplyToken
	}

	// 2. STRICT SECURITY GATE: block high-risk approval decisions via email reply.
	if tp.Kind == "approval" || strings.TrimSpace(tp.ApprovalID) != "" {
		return InboundProcessResult{}, ErrEmailApprovalBlocked
	}
	if tp.ReplyToID != "" {
		if origMsg, err := s.store.GetMessageByID(ctx, tp.ChannelID, tp.ReplyToID); err == nil {
			if origMsg.Kind == protocol.MessageKindApprovalCard {
				return InboundProcessResult{}, ErrEmailApprovalBlocked
			}
		}
	}

	// 3. Verify sender matches a real user.Email AND channel membership.
	member, _, err := s.resolveChannelMemberByEmail(ctx, tp.ChannelID, email.From)
	if err != nil {
		return InboundProcessResult{}, err
	}
	if tp.UserID != "" && tp.UserID != member.UserID {
		return InboundProcessResult{}, ErrSenderNotMember
	}
	if tp.UserID == "" {
		switch {
		case tp.WorkItemID != "":
			item, err := s.store.GetWorkItem(ctx, tp.ChannelID, tp.WorkItemID)
			if err != nil {
				return InboundProcessResult{}, err
			}
			assigned := item.AssigneeKind != nil && *item.AssigneeKind == protocol.PrincipalKindUser && item.AssigneeID != nil && *item.AssigneeID == member.UserID
			if !assigned && (item.ReviewerUserID == nil || *item.ReviewerUserID != member.UserID) {
				return InboundProcessResult{}, ErrSenderNotMember
			}
		case tp.ReplyToID != "":
			msg, err := s.store.GetMessageByID(ctx, tp.ChannelID, tp.ReplyToID)
			if err != nil {
				return InboundProcessResult{}, err
			}
			if !slices.Contains(s.extractMentionedUsers(ctx, msg), member.UserID) {
				return InboundProcessResult{}, ErrSenderNotMember
			}
		default:
			return InboundProcessResult{}, ErrSenderNotMember
		}
	}

	// 4. Enforce SelfHost license write gate before posting.
	if err := s.allowWrite(ctx); err != nil {
		return InboundProcessResult{}, err
	}

	// 5. Strip quoted reply history & signature.
	cleanBody := stripQuotedHistory(email.BodyText)
	if cleanBody == "" {
		return InboundProcessResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "inbound email reply body is empty after stripping quoted text", nil)
	}

	// 6. Determine conversation & thread root.
	convID := strings.TrimSpace(tp.ConversationID)
	if convID == "" && tp.WorkItemID != "" {
		if wi, err := s.store.GetWorkItem(ctx, tp.ChannelID, tp.WorkItemID); err == nil && wi.SourceConversationID != nil {
			convID = strings.TrimSpace(*wi.SourceConversationID)
		}
	}
	if convID == "" {
		convID = "cnv_general"
	}
	conv, err := s.store.GetConversation(ctx, tp.ChannelID, convID, member.UserID)
	if err != nil {
		return InboundProcessResult{}, err
	}
	canRead, err := s.eval.CanReadConversation(ctx, tp.ChannelID, member.UserID, conv)
	if err != nil {
		return InboundProcessResult{}, err
	}
	if !canRead {
		return InboundProcessResult{}, ErrSenderNotMember
	}

	var threadRootPtr *string
	if strings.TrimSpace(tp.ThreadRootID) != "" {
		v := strings.TrimSpace(tp.ThreadRootID)
		threadRootPtr = &v
	} else if strings.TrimSpace(tp.ReplyToID) != "" {
		v := strings.TrimSpace(tp.ReplyToID)
		threadRootPtr = &v
	}

	var replyToPtr *string
	if strings.TrimSpace(tp.ReplyToID) != "" {
		v := strings.TrimSpace(tp.ReplyToID)
		replyToPtr = &v
	}

	imBridge := s.getIM()
	if imBridge == nil {
		return InboundProcessResult{}, errors.New("notify: IMBridge is not configured")
	}

	sum := sha256.Sum256([]byte(email.MessageID + "\x00" + email.From + "\x00" + cleanBody))
	clientMsgID := "eml_" + hex.EncodeToString(sum[:12])

	payloadJSON := map[string]json.RawMessage{
		"via_email": json.RawMessage("true"),
	}
	if tp.WorkItemID != "" {
		if rawWI, err := json.Marshal(tp.WorkItemID); err == nil {
			payloadJSON["work_item_id"] = rawWI
		}
	}

	msgDto, _, err := imBridge.SendMessage(ctx, tp.ChannelID, convID, member.UserID, protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID:  clientMsgID,
		ThreadRootID: threadRootPtr,
		ReplyToID:    replyToPtr,
		Kind:         protocol.MessageKindText,
		BodyText:     cleanBody,
		PayloadJSON:  payloadJSON,
	})
	if err != nil {
		return InboundProcessResult{}, mapIMOrPermError(err)
	}

	outThreadRoot := ""
	if msgDto.ThreadRootID != nil {
		outThreadRoot = *msgDto.ThreadRootID
	}
	return InboundProcessResult{
		Posted:         true,
		ChannelID:      tp.ChannelID,
		ConversationID: msgDto.ConversationID,
		MessageID:      msgDto.ID,
		ThreadRootID:   outThreadRoot,
	}, nil
}

func mapIMOrPermError(err error) error {
	if err == nil {
		return nil
	}
	var pe interface {
		ToProblemDetails(requestID string) protocol.ProblemDetails
	}
	if errors.As(err, &pe) {
		pd := pe.ToProblemDetails("")
		status := http.StatusInternalServerError
		if pd.Status != nil && *pd.Status > 0 {
			status = int(*pd.Status)
		}
		return newError(status, pd.Code, pd.Message, err)
	}
	return err
}

func extractReplyTokenFromAddresses(addrs []string) (string, bool) {
	for _, raw := range addrs {
		if m := replyTokenRegex.FindStringSubmatch(raw); len(m) >= 2 {
			return m[1], true
		}
	}
	return "", false
}

func (s *Service) resolveFromMessageIDHeaders(ctx context.Context, hintChannelID, inReplyTo, references string) (replyTokenPayload, bool) {
	combined := inReplyTo + " " + references
	matches := denvMsgIDRegex.FindAllStringSubmatch(combined, -1)
	for _, m := range matches {
		if len(m) < 3 {
			continue
		}
		convID, refID := m[1], m[2]
		if strings.HasPrefix(refID, "apr_") {
			return replyTokenPayload{
				ChannelID:      hintChannelID,
				ConversationID: convID,
				ApprovalID:     refID,
				Kind:           "approval",
			}, hintChannelID != ""
		}
		if strings.HasPrefix(refID, "msg_") && hintChannelID != "" {
			if msg, err := s.store.GetMessageByID(ctx, hintChannelID, refID); err == nil {
				root := msg.ID
				if msg.ThreadRootID != nil && *msg.ThreadRootID != "" {
					root = *msg.ThreadRootID
				}
				kind := "mention"
				if msg.Kind == protocol.MessageKindApprovalCard {
					kind = "approval"
				}
				return replyTokenPayload{
					ChannelID:      msg.ChannelID,
					ConversationID: msg.ConversationID,
					ThreadRootID:   root,
					ReplyToID:      msg.ID,
					Kind:           kind,
				}, true
			}
		}
		if strings.HasPrefix(refID, "wrk_") && hintChannelID != "" {
			item, err := s.store.GetWorkItem(ctx, hintChannelID, refID)
			if err != nil || item.SourceConversationID == nil || *item.SourceConversationID != convID {
				continue
			}
			return replyTokenPayload{
				ChannelID:      hintChannelID,
				ConversationID: convID,
				WorkItemID:     refID,
				Kind:           "work_assigned",
			}, true
		}
	}
	return replyTokenPayload{}, false
}

// stripQuotedHistory removes email signatures (`-- `), reply attribution headers
// (`On ... wrote:`, `在 ... 写道：`, `-----Original Message-----`), and `>` quoted blocks.
func stripQuotedHistory(rawBody string) string {
	norm := strings.ReplaceAll(rawBody, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if line == "-- " || trimmed == "--" {
			break
		}
		if trimmed == "-----Original Message-----" || strings.HasPrefix(trimmed, "________________________________") {
			break
		}
		if onWroteRegex.MatchString(trimmed) || zhWroteRegex.MatchString(trimmed) {
			break
		}
		if strings.HasPrefix(trimmed, ">") {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func parseRFC5322Email(raw []byte) (parsedInboundEmail, error) {
	msg, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return parsedInboundEmail{}, err
	}
	var recips []string
	for _, hdr := range []string{"To", "Delivered-To", "X-Original-To", "Cc"} {
		for _, v := range msg.Header[hdr] {
			if strings.TrimSpace(v) != "" {
				recips = append(recips, v)
			}
		}
	}
	bodyText, err := extractPlainTextBody(msg.Header, msg.Body)
	if err != nil {
		return parsedInboundEmail{}, err
	}
	return parsedInboundEmail{
		From:       msg.Header.Get("From"),
		Recipients: recips,
		Subject:    msg.Header.Get("Subject"),
		BodyText:   bodyText,
		InReplyTo:  msg.Header.Get("In-Reply-To"),
		References: msg.Header.Get("References"),
		MessageID:  msg.Header.Get("Message-ID"),
	}, nil
}

func extractPlainTextBody(hdr netmail.Header, body io.Reader) (string, error) {
	ct := hdr.Get("Content-Type")
	if ct == "" {
		ct = "text/plain; charset=utf-8"
	}
	mediaType, params, err := mime.ParseMediaType(ct)
	if err != nil {
		b, rErr := io.ReadAll(io.LimitReader(body, 2<<20))
		return string(b), rErr
	}

	if strings.HasPrefix(strings.ToLower(mediaType), "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return "", errors.New("multipart email missing boundary")
		}
		mr := multipart.NewReader(body, boundary)
		var fallbackHTML string
		for {
			part, pErr := mr.NextPart()
			if errors.Is(pErr, io.EOF) {
				break
			}
			if pErr != nil {
				return "", pErr
			}
			pct := part.Header.Get("Content-Type")
			if pct == "" {
				pct = "text/plain"
			}
			pmt, pparams, _ := mime.ParseMediaType(pct)
			pmtLower := strings.ToLower(pmt)
			if strings.HasPrefix(pmtLower, "multipart/") && pparams["boundary"] != "" {
				subHdr := netmail.Header{"Content-Type": []string{pct}}
				if txt, subErr := extractPlainTextBody(subHdr, part); subErr == nil && strings.TrimSpace(txt) != "" {
					return txt, nil
				}
				continue
			}
			decoded, dErr := decodeTransferEncoding(part.Header.Get("Content-Transfer-Encoding"), part)
			if dErr != nil {
				continue
			}
			if pmtLower == "text/plain" {
				return string(decoded), nil
			}
			if pmtLower == "text/html" && fallbackHTML == "" {
				fallbackHTML = string(decoded)
			}
		}
		return fallbackHTML, nil
	}

	decoded, err := decodeTransferEncoding(hdr.Get("Content-Transfer-Encoding"), body)
	if err != nil {
		return "", err
	}
	return string(decoded), nil
}

func decodeTransferEncoding(enc string, r io.Reader) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(enc)) {
	case "quoted-printable":
		return io.ReadAll(io.LimitReader(quotedprintable.NewReader(r), 2<<20))
	case "base64":
		return io.ReadAll(io.LimitReader(base64.NewDecoder(base64.StdEncoding, r), 2<<20))
	default:
		return io.ReadAll(io.LimitReader(r, 2<<20))
	}
}
