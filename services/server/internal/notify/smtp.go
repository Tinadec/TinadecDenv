package notify

import (
	"context"
	"crypto/tls"
	"fmt"
	netmail "net/mail"
	"strings"
	"time"

	mail "github.com/wneessen/go-mail"
)

func (s *Service) buildMailClient(settings emailSettingsRecord) (*mail.Client, error) {
	opts := []mail.Option{
		mail.WithPort(int(settings.SMTPPort)),
		mail.WithTimeout(15 * time.Second),
	}

	if settings.UseTLS {
		if settings.SMTPPort == 465 {
			opts = append(opts, mail.WithSSL())
		} else {
			opts = append(opts, mail.WithTLSPolicy(mail.TLSMandatory))
		}
		if s.cfg.SMTPInsecureSkipTLS {
			opts = append(opts, mail.WithTLSConfig(&tls.Config{InsecureSkipVerify: true}))
		}
	} else {
		opts = append(opts, mail.WithTLSPolicy(mail.NoTLS))
	}

	if strings.TrimSpace(settings.SMTPUser) != "" {
		pass, err := s.decryptSecret(settings.ChannelID, settings.SMTPPasswordEnc)
		if err != nil {
			return nil, fmt.Errorf("notify: decrypt smtp password: %w", err)
		}
		opts = append(opts,
			mail.WithSMTPAuth(mail.SMTPAuthPlain),
			mail.WithUsername(settings.SMTPUser),
			mail.WithPassword(pass),
		)
	}

	return mail.NewClient(settings.SMTPHost, opts...)
}

func (s *Service) replyDomainFor(settings emailSettingsRecord) string {
	if d := strings.TrimSpace(s.cfg.ReplyDomain); d != "" {
		return d
	}
	if parsed, err := netmail.ParseAddress(settings.FromAddress); err == nil && parsed != nil {
		if idx := strings.LastIndex(parsed.Address, "@"); idx >= 0 && idx+1 < len(parsed.Address) {
			return parsed.Address[idx+1:]
		}
	}
	if idx := strings.LastIndex(settings.FromAddress, "@"); idx >= 0 && idx+1 < len(settings.FromAddress) {
		return strings.TrimSpace(settings.FromAddress[idx+1:])
	}
	return "denv.local"
}

func (s *Service) sendEmail(
	ctx context.Context,
	settings emailSettingsRecord,
	toAddr string,
	subject string,
	bodyText string,
	replyToAddr string,
	messageIDVal string,
	inReplyTo string,
) error {
	client, err := s.buildMailClient(settings)
	if err != nil {
		return err
	}

	m := mail.NewMsg()
	if err := m.From(settings.FromAddress); err != nil {
		return fmt.Errorf("notify: invalid From address: %w", err)
	}
	if err := m.To(toAddr); err != nil {
		return fmt.Errorf("notify: invalid To address: %w", err)
	}
	if strings.TrimSpace(replyToAddr) != "" {
		if err := m.ReplyTo(replyToAddr); err != nil {
			return fmt.Errorf("notify: invalid Reply-To address: %w", err)
		}
	}
	if strings.TrimSpace(messageIDVal) != "" {
		m.SetMessageIDWithValue(messageIDVal)
	} else {
		m.SetMessageID()
	}
	if strings.TrimSpace(inReplyTo) != "" {
		m.SetGenHeader(mail.HeaderInReplyTo, "<"+strings.Trim(inReplyTo, "<>")+">")
		m.SetGenHeader(mail.HeaderReferences, "<"+strings.Trim(inReplyTo, "<>")+">")
	}

	m.Subject(subject)
	m.SetBodyString(mail.TypeTextPlain, bodyText)

	if err := client.DialAndSendWithContext(ctx, m); err != nil {
		return err
	}
	return nil
}

func (s *Service) sendTestEmail(ctx context.Context, settings emailSettingsRecord, recipient string) error {
	domain := s.replyDomainFor(settings)
	msgID := fmt.Sprintf("denv.test.%d@%s", s.clock(), domain)
	body := fmt.Sprintf("This is a TinadecDenv SMTP configuration verification email for channel %s.\n", settings.ChannelID)
	if err := s.sendEmail(ctx, settings, recipient, "[TinadecDenv] SMTP Configuration Test", body, "", msgID, ""); err != nil {
		return newError(ErrSMTPDeliveryFailed.HTTPStatus, ErrSMTPDeliveryFailed.Code, "failed to deliver SMTP test email: "+err.Error(), err)
	}
	return nil
}
