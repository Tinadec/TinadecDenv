package notify

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SherClockHolmes/webpush-go"

	"tinadec.dev/denv/server/internal/store"
)

const (
	kvKeyNotifyMasterKey = "notify_master_key_v1"
	kvKeyVAPIDKeys       = "notify_vapid_keys_v1"
	kvPrefixReplyToken   = "notify_rtok:"
)

type persistedVAPIDKeys struct {
	PublicKey  string `json:"public_key"`
	PrivateKey string `json:"private_key"`
}

type replyTokenPayload struct {
	UserID         string `json:"uid,omitempty"`
	Version        int    `json:"v"`
	ChannelID      string `json:"ch"`
	ConversationID string `json:"cv"`
	ThreadRootID   string `json:"tr,omitempty"`
	ReplyToID      string `json:"rp,omitempty"`
	ApprovalID     string `json:"ap,omitempty"`
	WorkItemID     string `json:"wi,omitempty"`
	Kind           string `json:"rk"`
	ExpiresAt      int64  `json:"exp"`
}

func resolveMasterAndSubkeys(ctx context.Context, cfg Config) (aesKey, hmacKey []byte, err error) {
	var master []byte
	if len(cfg.EncryptionKey) > 0 {
		if len(cfg.EncryptionKey) != 32 {
			return nil, nil, errors.New("notify: EncryptionKey must be exactly 32 bytes")
		}
		master = append([]byte(nil), cfg.EncryptionKey...)
	} else if envKey := strings.TrimSpace(os.Getenv("DENV_NOTIFY_MASTER_KEY")); envKey != "" {
		master, err = decodeKeyMaterial(envKey)
		if err != nil {
			return nil, nil, fmt.Errorf("notify: invalid DENV_NOTIFY_MASTER_KEY: %w", err)
		}
	} else if cfg.Store != nil {
		raw, kvErr := cfg.Store.GetInstanceKV(ctx, kvKeyNotifyMasterKey)
		if kvErr == nil && strings.TrimSpace(raw) != "" {
			master, err = decodeKeyMaterial(raw)
			if err != nil {
				return nil, nil, fmt.Errorf("notify: corrupt persisted master key: %w", err)
			}
		} else if kvErr != nil && !errors.Is(kvErr, store.ErrNotFound) {
			return nil, nil, kvErr
		} else {
			master = make([]byte, 32)
			if _, rErr := io.ReadFull(rand.Reader, master); rErr != nil {
				return nil, nil, rErr
			}
			nowMs := time.Now().UnixMilli()
			if cfg.Clock != nil {
				nowMs = cfg.Clock()
			}
			if sErr := cfg.Store.SetInstanceKV(ctx, kvKeyNotifyMasterKey, hex.EncodeToString(master), nowMs); sErr != nil {
				return nil, nil, sErr
			}
		}
	} else if strings.TrimSpace(cfg.DataDir) != "" {
		keyPath := filepath.Join(cfg.DataDir, "notify_master.key")
		b, rErr := os.ReadFile(keyPath)
		if rErr == nil {
			master, err = decodeKeyMaterial(string(b))
			if err != nil {
				return nil, nil, err
			}
		} else if os.IsNotExist(rErr) {
			master = make([]byte, 32)
			if _, randErr := io.ReadFull(rand.Reader, master); randErr != nil {
				return nil, nil, randErr
			}
			if mkErr := os.MkdirAll(cfg.DataDir, 0o700); mkErr != nil {
				return nil, nil, mkErr
			}
			if wErr := os.WriteFile(keyPath, []byte(hex.EncodeToString(master)), 0o600); wErr != nil {
				return nil, nil, wErr
			}
		} else {
			return nil, nil, rErr
		}
	} else {
		master = make([]byte, 32)
		if _, rErr := io.ReadFull(rand.Reader, master); rErr != nil {
			return nil, nil, rErr
		}
	}

	aesSum := sha256.Sum256(append(append([]byte(nil), master...), []byte(":notify:aes256gcm:v1")...))
	aesKey = aesSum[:]

	if len(cfg.HMACSecret) > 0 {
		hmacSum := sha256.Sum256(cfg.HMACSecret)
		hmacKey = hmacSum[:]
	} else {
		hmacSum := sha256.Sum256(append(append([]byte(nil), master...), []byte(":notify:reply-hmac:v1")...))
		hmacKey = hmacSum[:]
	}
	return aesKey, hmacKey, nil
}

func decodeKeyMaterial(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if len(s) == 64 {
		b, err := hex.DecodeString(s)
		if err == nil && len(b) == 32 {
			return b, nil
		}
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	return nil, errors.New("expected 32-byte hex or base64 key")
}

func resolveVAPIDKeys(ctx context.Context, cfg Config) (pub, priv string, err error) {
	if strings.TrimSpace(cfg.VAPIDPublicKey) != "" && strings.TrimSpace(cfg.VAPIDPrivateKey) != "" {
		return strings.TrimSpace(cfg.VAPIDPublicKey), strings.TrimSpace(cfg.VAPIDPrivateKey), nil
	}
	if cfg.Store != nil {
		raw, kvErr := cfg.Store.GetInstanceKV(ctx, kvKeyVAPIDKeys)
		if kvErr == nil && strings.TrimSpace(raw) != "" {
			var parsed persistedVAPIDKeys
			if jErr := json.Unmarshal([]byte(raw), &parsed); jErr == nil && parsed.PublicKey != "" && parsed.PrivateKey != "" {
				return parsed.PublicKey, parsed.PrivateKey, nil
			}
		} else if kvErr != nil && !errors.Is(kvErr, store.ErrNotFound) {
			return "", "", kvErr
		}
	}

	priv, pub, err = webpush.GenerateVAPIDKeys()
	if err != nil {
		return "", "", fmt.Errorf("notify: generate VAPID keys: %w", err)
	}
	if cfg.Store != nil {
		blob, mErr := json.Marshal(persistedVAPIDKeys{PublicKey: pub, PrivateKey: priv})
		if mErr != nil {
			return "", "", mErr
		}
		nowMs := time.Now().UnixMilli()
		if cfg.Clock != nil {
			nowMs = cfg.Clock()
		}
		if sErr := cfg.Store.SetInstanceKV(ctx, kvKeyVAPIDKeys, string(blob), nowMs); sErr != nil {
			return "", "", sErr
		}
	}
	return pub, priv, nil
}

func (s *Service) encryptSecret(channelID, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	block, err := aes.NewCipher(s.aesKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	aad := []byte("notify:" + channelID)
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), aad)
	return "v1:" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (s *Service) decryptSecret(channelID, ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	if !strings.HasPrefix(ciphertext, "v1:") {
		return "", errors.New("notify: unsupported secret envelope version")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(ciphertext, "v1:"))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(s.aesKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ns := gcm.NonceSize()
	if len(raw) < ns {
		return "", errors.New("notify: truncated ciphertext")
	}
	nonce, ct := raw[:ns], raw[ns:]
	aad := []byte("notify:" + channelID)
	plain, err := gcm.Open(nil, nonce, ct, aad)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func (s *Service) signTokenPayload(canonicalJSON []byte) string {
	mac := hmac.New(sha256.New, s.hmacKey)
	_, _ = mac.Write(canonicalJSON)
	sum := mac.Sum(nil)
	// 12 bytes -> 16 base64url chars (96 bits), keeping Reply-To local-part <= 64 chars.
	return base64.RawURLEncoding.EncodeToString(sum[:12])
}

// mintReplyToken creates a compact HMAC-signed Reply-To token whose local-part
// (`reply+tok_<16>.<16>`) is 43 characters (well within RFC 5321's 64-char limit).
func (s *Service) mintReplyToken(ctx context.Context, p replyTokenPayload) (string, error) {
	p.Version = 1
	if p.ExpiresAt == 0 {
		ttl := s.cfg.ReplyTokenTTL
		if ttl <= 0 {
			ttl = 30 * 24 * time.Hour
		}
		p.ExpiresAt = s.clock() + ttl.Milliseconds()
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	idBytes := make([]byte, 12)
	if _, err := io.ReadFull(rand.Reader, idBytes); err != nil {
		return "", err
	}
	idStr := base64.RawURLEncoding.EncodeToString(idBytes)
	sig := s.signTokenPayload(raw)

	s.replyTokCache.Store(idStr, string(raw))
	if err := s.store.SetInstanceKV(ctx, kvPrefixReplyToken+idStr, string(raw), s.clock()); err != nil {
		return "", err
	}
	return "tok_" + idStr + "." + sig, nil
}

func (s *Service) verifyReplyToken(ctx context.Context, token string) (replyTokenPayload, error) {
	t := strings.TrimSpace(token)
	if !strings.HasPrefix(t, "tok_") {
		return replyTokenPayload{}, ErrInvalidReplyToken
	}
	rest := strings.TrimPrefix(t, "tok_")
	parts := strings.Split(rest, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return replyTokenPayload{}, ErrInvalidReplyToken
	}
	idStr, sigStr := parts[0], parts[1]

	var raw string
	if v, ok := s.replyTokCache.Load(idStr); ok {
		raw, _ = v.(string)
	}
	if raw == "" {
		kvVal, err := s.store.GetInstanceKV(ctx, kvPrefixReplyToken+idStr)
		if err != nil {
			return replyTokenPayload{}, ErrInvalidReplyToken
		}
		raw = kvVal
		s.replyTokCache.Store(idStr, raw)
	}

	expectedSig := s.signTokenPayload([]byte(raw))
	if !hmac.Equal([]byte(sigStr), []byte(expectedSig)) {
		return replyTokenPayload{}, ErrInvalidReplyToken
	}

	var payload replyTokenPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return replyTokenPayload{}, ErrInvalidReplyToken
	}
	if payload.ExpiresAt > 0 && s.clock() > payload.ExpiresAt {
		return replyTokenPayload{}, ErrInvalidReplyToken
	}
	return payload, nil
}
