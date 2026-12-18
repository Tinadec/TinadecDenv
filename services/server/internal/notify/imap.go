package notify

import (
	"context"
	"crypto/tls"
	"fmt"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"tinadec.dev/denv/server/internal/protocol"
)

func (s *Service) runIMAPLoop(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.IMAPPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wakeIMAP:
			_ = s.PollIMAPOnce(ctx)
		case <-ticker.C:
			_ = s.PollIMAPOnce(ctx)
		}
	}
}

// PollIMAPOnce connects to each channel configured with inbound_mode="imap",
// fetches unseen INBOX messages, processes inbound replies, and marks them \Seen.
func (s *Service) PollIMAPOnce(ctx context.Context) error {
	settingsList, err := s.listIMAPEnabledSettings(ctx)
	if err != nil {
		return err
	}
	var firstErr error
	for _, st := range settingsList {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.pollIMAPChannel(ctx, st); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (s *Service) pollIMAPChannel(ctx context.Context, st emailSettingsRecord) error {
	if st.InboundMode != protocol.EmailInboundModeIMAP {
		return nil
	}
	if st.IMAPHost == nil || strings.TrimSpace(*st.IMAPHost) == "" || st.IMAPPort == nil || *st.IMAPPort <= 0 || st.IMAPUser == nil || strings.TrimSpace(*st.IMAPUser) == "" {
		return nil
	}

	addr := fmt.Sprintf("%s:%d", strings.TrimSpace(*st.IMAPHost), *st.IMAPPort)
	var pass string
	if st.IMAPPasswordEnc != nil && *st.IMAPPasswordEnc != "" {
		dec, err := s.decryptSecret(st.ChannelID, *st.IMAPPasswordEnc)
		if err != nil {
			return fmt.Errorf("notify: decrypt imap password for %s: %w", st.ChannelID, err)
		}
		pass = dec
	}

	var opts *imapclient.Options
	if st.UseTLS && s.cfg.SMTPInsecureSkipTLS {
		opts = &imapclient.Options{
			TLSConfig: &tls.Config{InsecureSkipVerify: true},
		}
	}

	var client *imapclient.Client
	var err error
	if st.UseTLS && !s.cfg.IMAPDialInsecure {
		client, err = imapclient.DialTLS(addr, opts)
	} else {
		client, err = imapclient.DialInsecure(addr, opts)
	}
	if err != nil {
		return fmt.Errorf("notify: dial imap %s: %w", addr, err)
	}
	defer client.Close()

	if err := client.Login(strings.TrimSpace(*st.IMAPUser), pass).Wait(); err != nil {
		return fmt.Errorf("notify: imap login %s: %w", st.ChannelID, err)
	}
	defer func() { _ = client.Logout().Wait() }()

	if _, err := client.Select("INBOX", nil).Wait(); err != nil {
		return fmt.Errorf("notify: select INBOX %s: %w", st.ChannelID, err)
	}

	searchData, err := client.UIDSearch(&imap.SearchCriteria{
		NotFlag: []imap.Flag{imap.FlagSeen},
	}, nil).Wait()
	if err != nil {
		return fmt.Errorf("notify: imap UIDSearch %s: %w", st.ChannelID, err)
	}
	uids := searchData.AllUIDs()
	if len(uids) == 0 {
		return nil
	}

	for len(uids) > 0 {
		batch := min(16, len(uids))
		if err := s.fetchIMAPBatch(ctx, client, st.ChannelID, imap.UIDSetNum(uids[:batch]...)); err != nil {
			return err
		}
		uids = uids[batch:]
	}
	return nil
}

func (s *Service) fetchIMAPBatch(ctx context.Context, client *imapclient.Client, channelID string, uidSet imap.UIDSet) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	bodySection := &imap.FetchItemBodySection{Peek: true}
	fetchCmd := client.Fetch(uidSet, &imap.FetchOptions{
		UID:         true,
		BodySection: []*imap.FetchItemBodySection{bodySection},
	})
	msgs, err := fetchCmd.Collect()
	if err != nil {
		return fmt.Errorf("notify: imap fetch %s: %w", channelID, err)
	}

	var seenUIDs []imap.UID
	for _, msg := range msgs {
		if msg == nil || msg.UID == 0 {
			continue
		}
		raw := msg.FindBodySection(bodySection)
		if len(raw) == 0 {
			continue
		}
		_, procErr := s.processRawInboundEmail(ctx, raw, channelID)
		// Mark \Seen on success AND on deterministic rejections (such as email_approval_blocked)
		// so blocked or invalid replies are not endlessly re-polled.
		if procErr == nil || !errorsIsTransient(procErr) {
			seenUIDs = append(seenUIDs, msg.UID)
		}
	}

	if len(seenUIDs) > 0 {
		markSet := imap.UIDSetNum(seenUIDs...)
		if err := client.Store(markSet, &imap.StoreFlags{
			Op:     imap.StoreFlagsAdd,
			Silent: true,
			Flags:  []imap.Flag{imap.FlagSeen},
		}, nil).Close(); err != nil {
			return fmt.Errorf("notify: mark seen %s: %w", channelID, err)
		}
	}
	return nil
}

func errorsIsTransient(err error) bool {
	if _, ok := AsNotifyError(err); ok {
		return false
	}
	return true
}
