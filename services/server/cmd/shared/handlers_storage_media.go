package shared

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	_ "golang.org/x/image/webp"

	"tinadec.dev/denv/server/internal/blobstore"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const (
	maxAvatarUploadBytes  = 200 << 10 // 200 KiB
	maxAvatarDecodeDim    = 8192
	maxAvatarDecodePixels = 32_000_000
	maxAvatarOutputDim    = 512
	defaultMediaTokenTTL  = 15 * time.Minute
	kvKeyMediaTokenSecret = "media_token_secret_v1"
)

var mediaAvatarIDPattern = regexp.MustCompile(`^[a-fA-F0-9]{16,96}$`)
var mediaAvatarURLPathPattern = regexp.MustCompile(`^/api/v1/media/avatars/[a-fA-F0-9]{16,96}$`)

type mediaTokenClaims struct {
	ChannelID    string `json:"cid"`
	AttachmentID string `json:"aid"`
	ExpiresAtMs  int64  `json:"exp"`
}

func resolveMediaTokenSecret(ctx context.Context, st store.InstanceStateStore, clock func() int64) ([]byte, error) {
	if envSec := strings.TrimSpace(os.Getenv("DENV_MEDIA_TOKEN_SECRET")); envSec != "" {
		sum := sha256.Sum256([]byte(envSec))
		return sum[:], nil
	}
	if st != nil {
		raw, err := st.GetInstanceKV(ctx, kvKeyMediaTokenSecret)
		if err == nil && len(strings.TrimSpace(raw)) == 64 {
			if b, dErr := hex.DecodeString(strings.TrimSpace(raw)); dErr == nil && len(b) == 32 {
				return b, nil
			}
		} else if err == nil || errors.Is(err, store.ErrNotFound) {
			b := make([]byte, 32)
			if _, rErr := io.ReadFull(rand.Reader, b); rErr != nil {
				return nil, rErr
			}
			nowMs := time.Now().UnixMilli()
			if clock != nil {
				nowMs = clock()
			}
			_ = st.SetInstanceKV(ctx, kvKeyMediaTokenSecret, hex.EncodeToString(b), nowMs)
			return b, nil
		}
	}
	b := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return nil, err
	}
	return b, nil
}

func (s *Server) mintAttachmentMediaToken(channelID, attID string, ttl time.Duration) (string, int64) {
	if ttl <= 0 {
		ttl = defaultMediaTokenTTL
	}
	expMs := s.clock() + ttl.Milliseconds()
	claims := mediaTokenClaims{
		ChannelID:    channelID,
		AttachmentID: attID,
		ExpiresAtMs:  expMs,
	}
	payload, _ := json.Marshal(claims)
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, s.mediaTokenSecret)
	mac.Write([]byte("mt.v1."))
	mac.Write([]byte(encoded))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return "v1." + encoded + "." + sig, expMs
}

func (s *Server) verifyAttachmentMediaToken(token, expectedAttID string) (string, bool) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 || parts[0] != "v1" || parts[1] == "" || parts[2] == "" {
		return "", false
	}
	mac := hmac.New(sha256.New, s.mediaTokenSecret)
	mac.Write([]byte("mt.v1."))
	mac.Write([]byte(parts[1]))
	expectedSig := mac.Sum(nil)
	gotSig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(gotSig, expectedSig) {
		return "", false
	}
	rawPayload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false
	}
	var claims mediaTokenClaims
	if err := json.Unmarshal(rawPayload, &claims); err != nil {
		return "", false
	}
	if claims.AttachmentID == "" || claims.AttachmentID != expectedAttID {
		return "", false
	}
	if s.clock() > claims.ExpiresAtMs {
		return "", false
	}
	return claims.ChannelID, true
}

func (s *Server) enrichAttachmentDTO(att protocol.AttachmentDto) protocol.AttachmentDto {
	if att.ID == "" {
		return att
	}
	tok, expMs := s.mintAttachmentMediaToken(att.ChannelID, att.ID, defaultMediaTokenTTL)
	mediaURL := "/api/v1/media/attachments/" + att.ID + "?mt=" + tok
	downloadURL := mediaURL + "&download=1"
	att.MediaToken = &tok
	att.MediaTokenExpiresAt = &expMs
	att.MediaURL = &mediaURL
	att.DownloadURL = &downloadURL
	return att
}

func (s *Server) effectiveDefaultAttachmentMaxBytes(_ context.Context) int64 {
	if s.mode == protocol.HostModeOfficialCloud {
		return 10 << 20 // 10 MiB Free relay tier default
	}
	return 64 << 20 // 64 MiB selfhost default
}

func (s *Server) effectiveDefaultAttachmentRetentionDays(_ context.Context) int {
	if s.mode == protocol.HostModeOfficialCloud {
		return 7 // 7-day temporary relay retention for Free tier
	}
	return 0 // permanent retention on selfhost
}

func registerStorageAndMediaRoutes(mux *http.ServeMux, s *Server) {
	// Real Avatar Upload (EXEMPT from official cloud Free attachment quota!)
	mux.HandleFunc("POST /api/v1/auth/me/avatar", func(w http.ResponseWriter, r *http.Request) {
		s.handleUploadMyAvatar(w, r)
	})

	// Channel Icon / Avatar Upload (owner/admin only, works on both Official Cloud & Self-Host)
	mux.HandleFunc("POST /api/v1/channel/avatar", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		s.handleUploadChannelAvatar(w, r, cctx)
	}))

	// Group Conversation Avatar Upload (non-guest conversation members)
	mux.HandleFunc("POST /api/v1/conversations/{id}/avatar", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		s.handleUploadConversationAvatar(w, r, cctx, r.PathValue("id"))
	}))

	// Public unguessable 24-byte hex Avatar Serve
	mux.HandleFunc("GET /api/v1/media/avatars/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.handleServeAvatar(w, r)
	})

	// Authenticated Attachment Media Serve (Bearer auth OR short-lived single-resource HMAC token ?mt=...)
	mux.HandleFunc("GET /api/v1/media/attachments/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.handleServeAttachmentMedia(w, r)
	})

	// Mint / refresh short-lived single-resource media token for an attachment
	mux.HandleFunc("POST /api/v1/attachments/{id}/media-token", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		att, err := s.imSvc.AuthorizeAttachmentRead(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		tok, expMs := s.mintAttachmentMediaToken(att.ChannelID, att.ID, defaultMediaTokenTTL)
		mediaURL := "/api/v1/media/attachments/" + att.ID + "?mt=" + tok
		WriteJSON(w, http.StatusOK, map[string]any{
			"attachment_id": att.ID,
			"media_token":   tok,
			"media_url":     mediaURL,
			"download_url":  mediaURL + "&download=1",
			"expires_at":    expMs,
		})
	}))

	// Authenticated non-sensitive file transfer policy (zero secrets)
	mux.HandleFunc("GET /api/v1/storage/transfer-policy", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		WriteJSON(w, http.StatusOK, s.blobStore.TransferPolicy())
	}))

	// Admin Storage Configuration (Owner/Admin only)
	mux.HandleFunc("GET /api/v1/admin/storage", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		WriteJSON(w, http.StatusOK, s.blobStore.RedactedConfig())
	}))

	mux.HandleFunc("PUT /api/v1/admin/storage", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		if s.gate != nil {
			if err := s.gate.AllowWrite(r.Context()); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
		}
		var req blobstore.ConfigUpdate
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		updated, err := s.blobStore.UpdateConfig(r.Context(), req)
		if err != nil {
			WriteProblemDetails(w, r, mapBlobStoreHTTPError(err))
			return
		}
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "admin.storage.updated",
			ResourceType: "storage",
			ResourceID:   cctx.ChannelID,
			Status:       "ok",
			RequestID:    GetRequestID(r.Context()),
			Metadata: map[string]any{
				"backend": updated.Backend,
			},
		})
		WriteJSON(w, http.StatusOK, updated)
	}))

	mux.HandleFunc("POST /api/v1/admin/storage/test", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		raw, err := readRawBody(r, 1<<20)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var candidate *blobstore.ConfigUpdate
		if len(bytes.TrimSpace(raw)) > 0 {
			var req blobstore.ConfigUpdate
			if err := json.Unmarshal(raw, &req); err != nil {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "invalid storage test JSON", nil, err))
				return
			}
			candidate = &req
		}
		res := s.blobStore.TestConfig(r.Context(), candidate)
		WriteJSON(w, http.StatusOK, res)
	}))

	// SSRF-Hardened OpenGraph Link Unfurl + Same-Origin Thumbnail Proxy + Admin Toggle
	mux.HandleFunc("GET /api/v1/links/unfurl", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		rawURL := strings.TrimSpace(r.URL.Query().Get("url"))
		if rawURL == "" {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "url query parameter is required", nil, nil))
			return
		}
		preview, err := s.imSvc.UnfurlLink(r.Context(), rawURL)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, preview)
	}))

	mux.HandleFunc("GET /api/v1/links/unfurl-image/{hash}", func(w http.ResponseWriter, r *http.Request) {
		hash := strings.TrimSpace(r.PathValue("hash"))
		entry, ok := s.imSvc.Unfurler().GetCachedImage(hash)
		if !ok {
			WriteProblem(w, http.StatusNotFound, "not_found", "unfurl thumbnail not found", GetRequestID(r.Context()), nil)
			return
		}
		etag := `"` + entry.Hash + `"`
		w.Header().Set("Content-Type", entry.ContentType)
		w.Header().Set("Cache-Control", "public, max-age=86400, immutable")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("ETag", etag)
		if strings.TrimSpace(r.Header.Get("If-None-Match")) == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(entry.Data)
	})

	mux.HandleFunc("GET /api/v1/admin/link-unfurl", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		enabled, updatedAt := s.imSvc.IsLinkUnfurlEnabled(r.Context())
		WriteJSON(w, http.StatusOK, map[string]any{
			"enabled":    enabled,
			"updated_at": updatedAt,
		})
	}))

	mux.HandleFunc("PUT /api/v1/admin/link-unfurl", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		if s.gate != nil {
			if err := s.gate.AllowWrite(r.Context()); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
		}
		var req struct {
			Enabled bool `json:"enabled"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		enabled, updatedAt, err := s.imSvc.SetLinkUnfurlEnabled(r.Context(), req.Enabled)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "admin.link_unfurl.updated",
			ResourceType: "link_unfurl",
			ResourceID:   cctx.ChannelID,
			Status:       "ok",
			RequestID:    GetRequestID(r.Context()),
			Metadata: map[string]any{
				"enabled": enabled,
			},
		})
		WriteJSON(w, http.StatusOK, map[string]any{
			"enabled":    enabled,
			"updated_at": updatedAt,
		})
	}))
}

func mapBlobStoreHTTPError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, blobstore.ErrSSRFBlocked):
		return NewHTTPError(http.StatusBadRequest, "ssrf_blocked", err.Error(), nil, err)
	case errors.Is(err, blobstore.ErrInvalidConfig), errors.Is(err, blobstore.ErrUnsupportedBackend), errors.Is(err, blobstore.ErrInvalidKey):
		return NewHTTPError(http.StatusBadRequest, "validation_error", err.Error(), nil, err)
	case errors.Is(err, blobstore.ErrNotFound):
		return NewHTTPError(http.StatusNotFound, "not_found", err.Error(), nil, err)
	default:
		return err
	}
}

func (s *Server) handleUploadMyAvatar(w http.ResponseWriter, r *http.Request) {
	principal, _, err := s.authenticateMePrincipal(r)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	// Selfhost readonly license check applies to writes; official Free tier is explicitly EXEMPT for avatars!
	if s.gate != nil {
		if err := s.gate.AllowWrite(r.Context()); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxAvatarUploadBytes+64*1024)
	if err := r.ParseMultipartForm(maxAvatarUploadBytes + 32*1024); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", "avatar file exceeds 200 KiB limit", nil, err))
			return
		}
		WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "multipart/form-data body is required", nil, err))
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}

	f, _, err := r.FormFile("file")
	if err != nil {
		f, _, err = r.FormFile("avatar")
		if err != nil {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "multipart field 'file' (or 'avatar') is required", nil, err))
			return
		}
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, maxAvatarUploadBytes+1))
	if err != nil {
		WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "failed to read avatar file", nil, err))
		return
	}
	if len(raw) == 0 {
		WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "avatar file is empty", nil, nil))
		return
	}
	if len(raw) > maxAvatarUploadBytes {
		WriteProblemDetails(w, r, NewHTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", "avatar file exceeds 200 KiB limit", nil, nil))
		return
	}

	// Strictly sanitize, decode, resize <=512x512, and re-encode (strips all EXIF & rejects SVG/HTML/scripts).
	encodedBytes, contentType, ext, width, height, err := sanitizeAndReencodeAvatar(raw)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}

	avatarID, err := randomHexToken(24) // 24 bytes = 48 hex chars (unguessable)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	storageKey := "avatars/" + avatarID + "." + ext

	prevAvatars, _ := s.store.ListMediaAvatarsByUser(r.Context(), principal.UserID)

	meta, err := s.blobStore.Put(r.Context(), storageKey, contentType, encodedBytes)
	if err != nil {
		WriteProblemDetails(w, r, mapBlobStoreHTTPError(err))
		return
	}

	sum := sha256.Sum256(encodedBytes)
	shaHex := hex.EncodeToString(sum[:])
	nowMs := s.clock()

	rec := store.MediaAvatarRecord{
		ID:             avatarID,
		UserID:         principal.UserID,
		StorageBackend: string(meta.Backend),
		StorageKey:     meta.Key,
		ExternalURL:    meta.ExternalURL,
		ContentType:    contentType,
		SizeBytes:      int64(len(encodedBytes)),
		Width:          int32(width),
		Height:         int32(height),
		SHA256Hex:      shaHex,
		CreatedAt:      nowMs,
	}
	if err := s.store.CreateMediaAvatar(r.Context(), rec); err != nil {
		_ = s.blobStore.DeleteByBackend(context.Background(), meta.Backend, meta.Key)
		WriteProblemDetails(w, r, err)
		return
	}

	avatarURL := "/api/v1/media/avatars/" + avatarID
	if meta.Backend == blobstore.BackendCustomHTTP && strings.HasPrefix(strings.ToLower(meta.ExternalURL), "https://") {
		avatarURL = meta.ExternalURL
	}

	updatedUser, err := s.store.UpdateUserProfile(r.Context(), principal.UserID, store.UserProfilePatch{
		AvatarURL: &avatarURL,
	}, nowMs)
	if err != nil {
		_ = s.store.DeleteMediaAvatar(context.Background(), avatarID)
		_ = s.blobStore.DeleteByBackend(context.Background(), meta.Backend, meta.Key)
		WriteProblemDetails(w, r, err)
		return
	}

	// Best-effort cleanup of previous avatar blobs & DB metadata.
	for _, old := range prevAvatars {
		if old.ID == avatarID {
			continue
		}
		_ = s.blobStore.DeleteByBackend(r.Context(), blobstore.BackendKind(old.StorageBackend), old.StorageKey)
		_ = s.store.DeleteMediaAvatar(r.Context(), old.ID)
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"avatar_id":       avatarID,
		"avatar_url":      avatarURL,
		"content_type":    contentType,
		"size_bytes":      int64(len(encodedBytes)),
		"width":           width,
		"height":          height,
		"storage_backend": string(meta.Backend),
		"external_url":    meta.ExternalURL,
		"user":            updatedUser.ToDto(),
	})
}

func (s *Server) handleUploadChannelAvatar(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
	// Authorize owner/admin BEFORE reading or storing any upload payload.
	member, err := s.store.GetChannelMember(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
	if err != nil {
		WriteProblemDetails(w, r, NewHTTPError(http.StatusForbidden, "forbidden", "channel admin permission required", nil, err))
		return
	}
	if member.BaseRole != protocol.BaseRoleOwner && member.BaseRole != protocol.BaseRoleAdmin {
		WriteProblemDetails(w, r, NewHTTPError(http.StatusForbidden, "forbidden", "only channel owners and admins can update the channel icon", nil, nil))
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxAvatarUploadBytes+64*1024)
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	var raw []byte
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(maxAvatarUploadBytes + 32*1024); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", "channel icon exceeds 200 KiB limit", nil, err))
				return
			}
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "invalid multipart/form-data body", nil, err))
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}

		f, _, err := r.FormFile("file")
		if err != nil {
			f, _, err = r.FormFile("avatar")
			if err != nil {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "multipart field 'file' (or 'avatar') is required", nil, err))
				return
			}
		}
		defer f.Close()

		raw, err = io.ReadAll(io.LimitReader(f, maxAvatarUploadBytes+1))
		if err != nil {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "failed to read channel icon file", nil, err))
			return
		}
	} else {
		var readErr error
		raw, readErr = io.ReadAll(io.LimitReader(r.Body, maxAvatarUploadBytes+1))
		if readErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(readErr, &maxErr) {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", "channel icon exceeds 200 KiB limit", nil, readErr))
				return
			}
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "failed to read channel icon body", nil, readErr))
			return
		}
	}
	if len(raw) == 0 {
		WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "channel icon file is empty", nil, nil))
		return
	}
	if len(raw) > maxAvatarUploadBytes {
		WriteProblemDetails(w, r, NewHTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", "channel icon exceeds 200 KiB limit", nil, nil))
		return
	}

	encodedBytes, contentType, ext, width, height, err := sanitizeAndReencodeAvatar(raw)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}

	avatarID, err := randomHexToken(24)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	storageKey := "avatars/" + avatarID + "." + ext
	ownerKey := "channel:" + cctx.ChannelID
	prevAvatars, _ := s.store.ListMediaAvatarsByUser(r.Context(), ownerKey)

	meta, err := s.blobStore.Put(r.Context(), storageKey, contentType, encodedBytes)
	if err != nil {
		WriteProblemDetails(w, r, mapBlobStoreHTTPError(err))
		return
	}

	sum := sha256.Sum256(encodedBytes)
	shaHex := hex.EncodeToString(sum[:])
	nowMs := s.clock()

	rec := store.MediaAvatarRecord{
		ID:             avatarID,
		UserID:         ownerKey,
		StorageBackend: string(meta.Backend),
		StorageKey:     meta.Key,
		ExternalURL:    meta.ExternalURL,
		ContentType:    contentType,
		SizeBytes:      int64(len(encodedBytes)),
		Width:          int32(width),
		Height:         int32(height),
		SHA256Hex:      shaHex,
		CreatedAt:      nowMs,
	}
	if err := s.store.CreateMediaAvatar(r.Context(), rec); err != nil {
		_ = s.blobStore.DeleteByBackend(context.Background(), meta.Backend, meta.Key)
		WriteProblemDetails(w, r, err)
		return
	}

	avatarURL := "/api/v1/media/avatars/" + avatarID
	if meta.Backend == blobstore.BackendCustomHTTP && strings.HasPrefix(strings.ToLower(meta.ExternalURL), "https://") {
		avatarURL = meta.ExternalURL
	}

	patchResp, err := s.imSvc.PatchChannel(r.Context(), cctx.ChannelID, cctx.Principal.UserID, protocol.ChannelPatchRequest{
		AvatarURL: &avatarURL,
	})
	if err != nil {
		_ = s.store.DeleteMediaAvatar(context.Background(), avatarID)
		_ = s.blobStore.DeleteByBackend(context.Background(), meta.Backend, meta.Key)
		WriteProblemDetails(w, r, err)
		return
	}

	for _, old := range prevAvatars {
		if old.ID == avatarID {
			continue
		}
		_ = s.blobStore.DeleteByBackend(r.Context(), blobstore.BackendKind(old.StorageBackend), old.StorageKey)
		_ = s.store.DeleteMediaAvatar(r.Context(), old.ID)
	}

	if s.hub != nil {
		s.hub.BroadcastConversationSignal(cctx.ChannelID, "", "channel.updated", map[string]any{
			"channel": patchResp.Channel,
		})
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"avatar_id":       avatarID,
		"avatar_url":      avatarURL,
		"content_type":    contentType,
		"size_bytes":      int64(len(encodedBytes)),
		"width":           width,
		"height":          height,
		"storage_backend": string(meta.Backend),
		"channel":         patchResp.Channel,
	})
}

func (s *Server) handleUploadConversationAvatar(w http.ResponseWriter, r *http.Request, cctx ChannelContext, convID string) {
	ctx := r.Context()
	conv, err := s.store.GetConversation(ctx, cctx.ChannelID, convID, cctx.Principal.UserID)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	if (conv.Kind != protocol.ConversationKindGroup && conv.Kind != protocol.ConversationKindAnnouncement) || !s.canManageConversation(ctx, cctx, convID) {
		WriteProblem(w, http.StatusForbidden, "forbidden", "only the group creator, group admin, or channel admin can update conversation avatar", GetRequestID(ctx), nil)
		return
	}

	raw, err := readImageUploadBody(w, r, "conversation avatar")
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}

	encodedBytes, contentType, ext, width, height, err := sanitizeAndReencodeAvatar(raw)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}

	avatarID, err := randomHexToken(24)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	storageKey := "avatars/" + avatarID + "." + ext
	ownerKey := "conv:" + convID

	meta, err := s.blobStore.Put(ctx, storageKey, contentType, encodedBytes)
	if err != nil {
		WriteProblemDetails(w, r, mapBlobStoreHTTPError(err))
		return
	}

	sum := sha256.Sum256(encodedBytes)
	nowMs := s.clock()
	rec := store.MediaAvatarRecord{
		ID:             avatarID,
		UserID:         ownerKey,
		StorageBackend: string(meta.Backend),
		StorageKey:     meta.Key,
		ExternalURL:    meta.ExternalURL,
		ContentType:    contentType,
		SizeBytes:      int64(len(encodedBytes)),
		Width:          int32(width),
		Height:         int32(height),
		SHA256Hex:      hex.EncodeToString(sum[:]),
		CreatedAt:      nowMs,
	}
	if err := s.store.CreateMediaAvatar(ctx, rec); err != nil {
		_ = s.blobStore.DeleteByBackend(context.Background(), meta.Backend, meta.Key)
		WriteProblemDetails(w, r, err)
		return
	}

	avatarURL := "/api/v1/media/avatars/" + avatarID
	if meta.Backend == blobstore.BackendCustomHTTP && strings.HasPrefix(strings.ToLower(meta.ExternalURL), "https://") {
		avatarURL = meta.ExternalURL
	}

	var previousURL string
	if err := s.withSocialTx(ctx, func(tx socialQuerier) error {
		if _, err := admissionSpace(ctx, tx, s.socialDB().IsPG(), cctx, convID, true); err != nil {
			return err
		}
		// Another upload may already have staged its blob. Only retire the icon
		// that this transaction actually replaces.
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(avatar_url, '') FROM conversations WHERE id = ? AND channel_id = ?`, convID, cctx.ChannelID).Scan(&previousURL); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE conversations SET avatar_url = ?,
			updated_at = CASE WHEN updated_at >= ? THEN updated_at + 1 ELSE ? END
			WHERE id = ? AND channel_id = ?`, avatarURL, nowMs, nowMs, convID, cctx.ChannelID)
		return err
	}); err != nil {
		_ = s.store.DeleteMediaAvatar(context.Background(), avatarID)
		_ = s.blobStore.DeleteByBackend(context.Background(), meta.Backend, meta.Key)
		WriteProblemDetails(w, r, err)
		return
	}

	if previousURL != "" && previousURL != avatarURL {
		previous, _ := s.store.ListMediaAvatarsByUser(ctx, ownerKey)
		for _, old := range previous {
			if old.ID == avatarID || (previousURL != "/api/v1/media/avatars/"+old.ID && previousURL != old.ExternalURL) {
				continue
			}
			_ = s.blobStore.DeleteByBackend(ctx, blobstore.BackendKind(old.StorageBackend), old.StorageKey)
			_ = s.store.DeleteMediaAvatar(ctx, old.ID)
			break
		}
	}

	updated, updErr := s.getConversationDetail(ctx, cctx.ChannelID, convID, cctx.Principal.UserID)
	if updErr != nil {
		WriteProblemDetails(w, r, updErr)
		return
	}
	if s.hub != nil {
		s.hub.BroadcastConversationSignal(cctx.ChannelID, convID, "conversation.updated", map[string]any{
			"conversation": updated.shared(),
		})
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"avatar_id":       avatarID,
		"avatar_url":      avatarURL,
		"content_type":    contentType,
		"size_bytes":      int64(len(encodedBytes)),
		"width":           width,
		"height":          height,
		"storage_backend": string(meta.Backend),
		"conversation":    updated,
	})
}

func readImageUploadBody(w http.ResponseWriter, r *http.Request, label string) ([]byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxAvatarUploadBytes+64*1024)
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	var raw []byte
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(maxAvatarUploadBytes + 32*1024); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				return nil, NewHTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", label+" exceeds 2 MiB limit", nil, err)
			}
			return nil, NewHTTPError(http.StatusBadRequest, "validation_error", "invalid multipart/form-data body", nil, err)
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			f, _, err = r.FormFile("avatar")
			if err != nil {
				return nil, NewHTTPError(http.StatusBadRequest, "validation_error", "multipart field 'file' (or 'avatar') is required", nil, err)
			}
		}
		defer f.Close()
		raw, err = io.ReadAll(io.LimitReader(f, maxAvatarUploadBytes+1))
		if err != nil {
			return nil, NewHTTPError(http.StatusBadRequest, "validation_error", "failed to read "+label, nil, err)
		}
	} else {
		var readErr error
		raw, readErr = io.ReadAll(io.LimitReader(r.Body, maxAvatarUploadBytes+1))
		if readErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(readErr, &maxErr) {
				return nil, NewHTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", label+" exceeds 2 MiB limit", nil, readErr)
			}
			return nil, NewHTTPError(http.StatusBadRequest, "validation_error", "failed to read "+label, nil, readErr)
		}
	}
	if len(raw) == 0 {
		return nil, NewHTTPError(http.StatusBadRequest, "validation_error", label+" is empty", nil, nil)
	}
	if len(raw) > maxAvatarUploadBytes {
		return nil, NewHTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", label+" exceeds 200 KiB limit", nil, nil)
	}
	return raw, nil
}

func sanitizeAndReencodeAvatar(raw []byte) (encoded []byte, contentType, ext string, width, height int, err error) {
	// 1. Sniff magic bytes and explicitly reject SVG/HTML/XML/script payloads.
	sniffed := strings.ToLower(strings.TrimSpace(http.DetectContentType(raw)))
	headLower := strings.ToLower(string(bytes.TrimSpace(raw[:min(len(raw), 512)])))
	if strings.Contains(headLower, "<svg") || strings.Contains(headLower, "<?xml") ||
		strings.Contains(headLower, "<html") || strings.Contains(headLower, "<!doctype") ||
		strings.Contains(headLower, "<script") {
		return nil, "", "", 0, 0, NewHTTPError(http.StatusBadRequest, "validation_error", "SVG/HTML/script files are not allowed for avatars", nil, nil)
	}
	switch sniffed {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return nil, "", "", 0, 0, NewHTTPError(http.StatusBadRequest, "validation_error", "unsupported avatar image format (allowed: PNG, JPEG, GIF, WebP)", nil, nil)
	}

	// 2. Check dimensions before full pixel decode (decompression bomb protection).
	cfg, format, cfgErr := image.DecodeConfig(bytes.NewReader(raw))
	if cfgErr != nil {
		return nil, "", "", 0, 0, NewHTTPError(http.StatusBadRequest, "validation_error", "invalid or corrupted image data", nil, cfgErr)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxAvatarDecodeDim || cfg.Height > maxAvatarDecodeDim ||
		int64(cfg.Width)*int64(cfg.Height) > maxAvatarDecodePixels {
		return nil, "", "", 0, 0, NewHTTPError(http.StatusBadRequest, "validation_error", "avatar image dimensions out of allowed bounds", nil, nil)
	}

	// 3. Real pixel decode via Go image.Decode.
	img, decFormat, decErr := image.Decode(bytes.NewReader(raw))
	if decErr != nil {
		return nil, "", "", 0, 0, NewHTTPError(http.StatusBadRequest, "validation_error", "failed to decode avatar image", nil, decErr)
	}
	if decFormat != "" {
		format = decFormat
	}

	// 4. Resize proportionally to fit <= 512x512 and ensure re-encoded output stays <= 200 KiB.
	resized := resizeImageMaxDim(img, maxAvatarOutputDim)
	b := resized.Bounds()
	width, height = b.Dx(), b.Dy()

	// 5. Re-encode cleanly (strips all EXIF/XMP/IPTC metadata!), enforcing <= 200 KiB stored size.
	var out bytes.Buffer
	if format != "jpeg" {
		if err := png.Encode(&out, resized); err != nil {
			return nil, "", "", 0, 0, fmt.Errorf("encode avatar png: %w", err)
		}
		if out.Len() <= maxAvatarUploadBytes {
			return out.Bytes(), "image/png", "png", width, height, nil
		}
	}
	for _, dim := range []int{maxAvatarOutputDim, 384, 256, 192} {
		cand := resized
		if dim < maxAvatarOutputDim {
			cand = resizeImageMaxDim(img, dim)
		}
		cb := cand.Bounds()
		for _, q := range []int{86, 74, 62, 50} {
			out.Reset()
			if err := jpeg.Encode(&out, cand, &jpeg.Options{Quality: q}); err != nil {
				return nil, "", "", 0, 0, fmt.Errorf("encode avatar jpeg: %w", err)
			}
			if out.Len() <= maxAvatarUploadBytes {
				return out.Bytes(), "image/jpeg", "jpg", cb.Dx(), cb.Dy(), nil
			}
		}
	}
	return nil, "", "", 0, 0, NewHTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", "re-encoded avatar still exceeds 200 KiB limit", nil, nil)
}

// resizeImageMaxDim resizes src proportionally using bilinear interpolation if either dimension exceeds maxDim.
func resizeImageMaxDim(src image.Image, maxDim int) image.Image {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 {
		return src
	}
	if sw <= maxDim && sh <= maxDim {
		// Copy into a clean NRGBA buffer so no original decoder internals leak.
		dst := image.NewNRGBA(image.Rect(0, 0, sw, sh))
		draw.Draw(dst, dst.Bounds(), src, sb.Min, draw.Src)
		return dst
	}

	var dw, dh int
	if sw >= sh {
		dw = maxDim
		dh = int(float64(sh) * float64(maxDim) / float64(sw))
	} else {
		dh = maxDim
		dw = int(float64(sw) * float64(maxDim) / float64(sh))
	}
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}

	// Materialize source into NRGBA for fast direct pixel sampling.
	srcRGBA := image.NewNRGBA(image.Rect(0, 0, sw, sh))
	draw.Draw(srcRGBA, srcRGBA.Bounds(), src, sb.Min, draw.Src)

	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	xRatio := float64(sw-1) / float64(max(dw-1, 1))
	yRatio := float64(sh-1) / float64(max(dh-1, 1))

	for y := 0; y < dh; y++ {
		sy := float64(y) * yRatio
		y0 := int(sy)
		y1 := min(y0+1, sh-1)
		wy := sy - float64(y0)
		for x := 0; x < dw; x++ {
			sx := float64(x) * xRatio
			x0 := int(sx)
			x1 := min(x0+1, sw-1)
			wx := sx - float64(x0)

			c00 := srcRGBA.NRGBAAt(x0, y0)
			c10 := srcRGBA.NRGBAAt(x1, y0)
			c01 := srcRGBA.NRGBAAt(x0, y1)
			c11 := srcRGBA.NRGBAAt(x1, y1)

			dst.SetNRGBA(x, y, color.NRGBA{
				R: bilerpByte(c00.R, c10.R, c01.R, c11.R, wx, wy),
				G: bilerpByte(c00.G, c10.G, c01.G, c11.G, wx, wy),
				B: bilerpByte(c00.B, c10.B, c01.B, c11.B, wx, wy),
				A: bilerpByte(c00.A, c10.A, c01.A, c11.A, wx, wy),
			})
		}
	}
	return dst
}

func bilerpByte(v00, v10, v01, v11 uint8, wx, wy float64) uint8 {
	top := float64(v00)*(1-wx) + float64(v10)*wx
	bot := float64(v01)*(1-wx) + float64(v11)*wx
	v := top*(1-wy) + bot*wy
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v + 0.5)
}

func (s *Server) handleServeAvatar(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if !mediaAvatarIDPattern.MatchString(id) {
		WriteProblem(w, http.StatusNotFound, "not_found", "avatar not found", GetRequestID(r.Context()), nil)
		return
	}
	rec, err := s.store.GetMediaAvatarByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			WriteProblem(w, http.StatusNotFound, "not_found", "avatar not found", GetRequestID(r.Context()), nil)
			return
		}
		WriteProblemDetails(w, r, err)
		return
	}

	etag := `"` + rec.SHA256Hex + `"`
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
	if rec.SHA256Hex != "" {
		w.Header().Set("ETag", etag)
		if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}

	backend := blobstore.BackendKind(rec.StorageBackend)
	if backend == "" {
		backend = blobstore.BackendLocal
	}
	res, err := s.blobStore.ResolveReadByBackend(r.Context(), backend, rec.StorageKey, blobstore.ReadOptions{
		ExternalURL: rec.ExternalURL,
	})
	if err == nil && (res.Kind == blobstore.ReadResolutionRedirectPublic || res.Kind == blobstore.ReadResolutionRedirectPresigned) && res.URL != "" {
		http.Redirect(w, r, res.URL, http.StatusFound)
		return
	}

	rc, meta, err := s.blobStore.OpenByBackend(r.Context(), backend, rec.StorageKey, rec.ExternalURL)
	if err != nil {
		WriteProblemDetails(w, r, mapBlobStoreHTTPError(err))
		return
	}
	defer rc.Close()

	ct := rec.ContentType
	if ct == "" {
		ct = meta.ContentType
	}
	if ct == "" {
		ct = "image/png"
	}
	w.Header().Set("Content-Type", ct)
	if rs, ok := rc.(io.ReadSeeker); ok {
		http.ServeContent(w, r, rec.ID, time.UnixMilli(rec.CreatedAt), rs)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc)
}

func (s *Server) handleServeAttachmentMedia(w http.ResponseWriter, r *http.Request) {
	attID := strings.TrimSpace(r.PathValue("id"))
	if attID == "" {
		WriteProblem(w, http.StatusNotFound, "not_found", "attachment not found", GetRequestID(r.Context()), nil)
		return
	}

	var att store.AttachmentRecord
	var err error
	if mt := strings.TrimSpace(r.URL.Query().Get("mt")); mt != "" {
		cid, ok := s.verifyAttachmentMediaToken(mt, attID)
		if !ok {
			WriteProblem(w, http.StatusUnauthorized, "unauthorized", "invalid or expired media token", GetRequestID(r.Context()), nil)
			return
		}
		att, err = s.store.GetAttachmentByID(r.Context(), cid, attID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				WriteProblem(w, http.StatusNotFound, "not_found", "attachment not found", GetRequestID(r.Context()), nil)
				return
			}
			WriteProblemDetails(w, r, err)
			return
		}
	} else {
		cctx, authErr := s.authMW.resolveChannelAuth(r, false)
		if authErr != nil {
			WriteProblemDetails(w, r, authErr)
			return
		}
		att, err = s.imSvc.AuthorizeAttachmentRead(r.Context(), cctx.ChannelID, cctx.Principal.UserID, attID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
	}

	forceDownload := r.URL.Query().Get("download") == "1" || strings.EqualFold(r.URL.Query().Get("download"), "true")
	s.serveAttachmentContent(w, r, att, forceDownload)
}

func isUnsafeInlineMime(mimeType string) bool {
	m := strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	switch m {
	case "text/html", "application/xhtml+xml", "image/svg+xml",
		"application/javascript", "text/javascript", "application/ecmascript",
		"text/xml", "application/xml":
		return true
	default:
		return false
	}
}

func (s *Server) serveAttachmentContent(w http.ResponseWriter, r *http.Request, att store.AttachmentRecord, forceDownload bool) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("Content-Security-Policy", "sandbox")

	if isUnsafeInlineMime(att.MimeType) {
		forceDownload = true
	}

	res, err := s.imSvc.ResolveAttachmentRead(r.Context(), att, blobstore.ReadOptions{
		ExternalURL:      att.ExternalURL,
		DownloadFilename: att.FileName,
		ForceAttachment:  forceDownload,
	})
	if err == nil && (res.Kind == blobstore.ReadResolutionRedirectPublic || res.Kind == blobstore.ReadResolutionRedirectPresigned) && res.URL != "" {
		http.Redirect(w, r, res.URL, http.StatusFound)
		return
	}

	rc, _, err := s.imSvc.OpenAttachmentBlob(r.Context(), att)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	defer rc.Close()

	ct := att.MimeType
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	safeName := strings.NewReplacer(`"`, "", "\r", "", "\n", "").Replace(att.FileName)
	disp := "inline"
	if forceDownload {
		disp = "attachment"
	}
	w.Header().Set("Content-Disposition", disp+`; filename="`+safeName+`"`)

	if rs, ok := rc.(io.ReadSeeker); ok {
		http.ServeContent(w, r, safeName, time.UnixMilli(att.CreatedAt), rs)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc)
}
