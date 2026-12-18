package connectors

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/store"
)

const kvKeyConnectorsMasterKey = "connectors_master_key_v1"

func resolveAESKey(ctx context.Context, cfg Config) ([]byte, error) {
	var master []byte
	var err error
	if len(cfg.EncryptionKey) > 0 {
		if len(cfg.EncryptionKey) != 32 {
			return nil, errors.New("connectors: EncryptionKey must be exactly 32 bytes")
		}
		master = append([]byte(nil), cfg.EncryptionKey...)
	} else if envKey := strings.TrimSpace(os.Getenv("DENV_CONNECTORS_MASTER_KEY")); envKey != "" {
		master, err = decodeKeyMaterial(envKey)
		if err != nil {
			return nil, fmt.Errorf("connectors: invalid DENV_CONNECTORS_MASTER_KEY: %w", err)
		}
	} else if cfg.Store != nil {
		raw, kvErr := cfg.Store.GetInstanceKV(ctx, kvKeyConnectorsMasterKey)
		if kvErr == nil && strings.TrimSpace(raw) != "" {
			master, err = decodeKeyMaterial(raw)
			if err != nil {
				return nil, fmt.Errorf("connectors: corrupt persisted master key: %w", err)
			}
		} else if kvErr != nil && !errors.Is(kvErr, store.ErrNotFound) {
			return nil, kvErr
		} else {
			master = make([]byte, 32)
			if _, rErr := io.ReadFull(rand.Reader, master); rErr != nil {
				return nil, rErr
			}
			nowMs := time.Now().UnixMilli()
			if cfg.Clock != nil {
				nowMs = cfg.Clock()
			}
			if sErr := cfg.Store.SetInstanceKV(ctx, kvKeyConnectorsMasterKey, hex.EncodeToString(master), nowMs); sErr != nil {
				return nil, sErr
			}
		}
	} else if strings.TrimSpace(cfg.DataDir) != "" {
		keyPath := filepath.Join(cfg.DataDir, "connectors_master.key")
		b, rErr := os.ReadFile(keyPath)
		if rErr == nil {
			master, err = decodeKeyMaterial(string(b))
			if err != nil {
				return nil, err
			}
		} else if os.IsNotExist(rErr) {
			master = make([]byte, 32)
			if _, randErr := io.ReadFull(rand.Reader, master); randErr != nil {
				return nil, randErr
			}
			if mkErr := os.MkdirAll(cfg.DataDir, 0o700); mkErr != nil {
				return nil, mkErr
			}
			if wErr := os.WriteFile(keyPath, []byte(hex.EncodeToString(master)), 0o600); wErr != nil {
				return nil, wErr
			}
		} else {
			return nil, rErr
		}
	} else {
		master = make([]byte, 32)
		if _, rErr := io.ReadFull(rand.Reader, master); rErr != nil {
			return nil, rErr
		}
	}

	aesSum := sha256.Sum256(append(append([]byte(nil), master...), []byte(":connectors:aes256gcm:v1")...))
	return aesSum[:], nil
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

func (s *Service) encryptCredentials(channelID, plaintext string) (string, error) {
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
	aad := []byte("connectors:" + channelID)
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), aad)
	return "v1:" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (s *Service) decryptCredentials(channelID, ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	if !strings.HasPrefix(ciphertext, "v1:") {
		return "", errors.New("connectors: unsupported secret envelope version")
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
		return "", errors.New("connectors: truncated ciphertext")
	}
	nonce, ct := raw[:ns], raw[ns:]
	aad := []byte("connectors:" + channelID)
	plain, err := gcm.Open(nil, nonce, ct, aad)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
