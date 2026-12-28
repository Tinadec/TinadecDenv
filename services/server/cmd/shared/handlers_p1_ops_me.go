package shared

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const (
	kvBackupIntervalHours = "admin.backup.interval_hours"
	kvBackupRetention     = "admin.backup.retention"
	kvBackupLastAutoAt    = "admin.backup.last_auto_at"
	kvBackupLastAutoErr   = "admin.backup.last_auto_err"
)

func (s *Server) effectiveBlobRootDir() string {
	if custom := strings.TrimSpace(os.Getenv("DENV_BLOB_ROOT_DIR")); custom != "" {
		return custom
	}
	base := strings.TrimSpace(s.dataDir)
	if base == "" {
		base = "./data"
	}
	return filepath.Join(base, "blobs")
}

func (s *Server) effectiveBackupRetention(ctx context.Context) int {
	if raw, err := s.store.GetInstanceKV(ctx, kvBackupRetention); err == nil {
		if n, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && n >= 1 && n <= 365 {
			return n
		}
	}
	return s.backupRetentionCount()
}

func (s *Server) effectiveBackupIntervalHours(ctx context.Context) int {
	if raw, err := s.store.GetInstanceKV(ctx, kvBackupIntervalHours); err == nil {
		if n, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && n >= 0 && n <= 720 {
			return n
		}
	}
	return 0
}

func (s *Server) startBackupScheduler(ctx context.Context) {
	if s.sqlDB() == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				intervalH := s.effectiveBackupIntervalHours(ctx)
				if intervalH <= 0 {
					continue
				}
				var lastAt int64
				if raw, err := s.store.GetInstanceKV(ctx, kvBackupLastAutoAt); err == nil {
					lastAt, _ = strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
				}
				nowMs := s.clock()
				if lastAt > 0 && nowMs-lastAt < int64(intervalH)*3600*1000 {
					continue
				}
				_, _, err := store.CreateHotBackup(ctx, store.BackupOptions{
					DB:          s.sqlDB(),
					BlobRootDir: s.effectiveBlobRootDir(),
					BackupDir:   s.backupDirPath(),
					AppVersion:  ResolvedServerVersion(),
					Retention:   s.effectiveBackupRetention(ctx),
					Clock:       s.clock,
				})
				_ = s.store.SetInstanceKV(ctx, kvBackupLastAutoAt, strconv.FormatInt(nowMs, 10), nowMs)
				if err != nil {
					_ = s.store.SetInstanceKV(ctx, kvBackupLastAutoErr, err.Error(), nowMs)
				} else {
					_ = s.store.SetInstanceKV(ctx, kvBackupLastAutoErr, "", nowMs)
				}
			}
		}
	}()
}

func registerP1OpsMeRoutes(mux *http.ServeMux, s *Server) {
	// ============================================================
	// DEPLOYMENT & OBSERVABILITY P1
	// ============================================================

	// Lightweight unauthenticated readiness probe for Docker/K8s/LB
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		dbStart := time.Now()
		var pingErr error
		backend := "sqlite"
		if pool := s.pgPool(); pool != nil {
			backend = "postgres"
			pingErr = pool.Ping(ctx)
		} else if db := s.sqlDB(); db != nil {
			pingErr = db.PingContext(ctx)
		}
		latencyMs := time.Since(dbStart).Milliseconds()
		if pingErr != nil {
			WriteJSON(w, http.StatusServiceUnavailable, map[string]any{
				"ready":         false,
				"db_backend":    backend,
				"db_latency_ms": latencyMs,
				"error":         pingErr.Error(),
			})
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"ready":         true,
			"service":       s.serviceName,
			"db_backend":    backend,
			"db_latency_ms": latencyMs,
		})
	})

	// Enriched runtime diagnostics (goroutines, heap, uptime, DB latency, disk space)
	mux.HandleFunc("GET /api/v1/admin/diagnostics/runtime", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		dbStart := time.Now()
		backend := "sqlite"
		dbOK := true
		if pool := s.pgPool(); pool != nil {
			backend = "postgres"
			dbOK = pool.Ping(ctx) == nil
		} else if db := s.sqlDB(); db != nil {
			dbOK = db.PingContext(ctx) == nil
		}
		dbLatency := time.Since(dbStart).Milliseconds()
		blobDir := s.effectiveBlobRootDir()
		_ = os.MkdirAll(blobDir, 0o755)
		freeBytes, totalBytes, _ := diskUsageBytes(blobDir)
		uptimeSec := (s.clock() - s.startedAt) / 1000
		if uptimeSec < 0 {
			uptimeSec = 0
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"service":          s.serviceName,
			"version":          ResolvedServerVersion(),
			"mode":             s.mode,
			"uptime_seconds":   uptimeSec,
			"db_backend":       backend,
			"db_ok":            dbOK,
			"db_latency_ms":    dbLatency,
			"goroutines":       runtime.NumGoroutine(),
			"heap_alloc_mb":    float64(ms.HeapAlloc) / (1024 * 1024),
			"heap_sys_mb":      float64(ms.HeapSys) / (1024 * 1024),
			"blob_root_dir":    blobDir,
			"disk_free_bytes":  freeBytes,
			"disk_total_bytes": totalBytes,
		})
	}))

	// Expose existing store.VerifyBackupArchive
	mux.HandleFunc("POST /api/v1/admin/backups/{name}/verify", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		name := strings.TrimSpace(r.PathValue("name"))
		if !store.ValidateBackupFilename(name) {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "invalid backup filename", GetRequestID(r.Context()), nil)
			return
		}
		fullPath, err := store.ResolveSafeBackupPath(s.backupDirPath(), name)
		if err != nil {
			WriteProblem(w, http.StatusNotFound, "not_found", "backup archive not found", GetRequestID(r.Context()), nil)
			return
		}
		manifest, err := store.VerifyBackupArchive(fullPath)
		if err != nil {
			WriteJSON(w, http.StatusOK, map[string]any{"valid": false, "name": name, "error": err.Error()})
			return
		}
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "admin.backup.verified", ResourceType: "backup", ResourceID: name, Status: "ok", RequestID: GetRequestID(r.Context()),
			Metadata: map[string]any{"backup_name": name, "chain_valid": true},
		})
		WriteJSON(w, http.StatusOK, map[string]any{"valid": true, "name": name, "manifest": manifest})
	}))

	// Delete old backup archive (keeps at least 1 archive)
	mux.HandleFunc("DELETE /api/v1/admin/backups/{name}", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		name := strings.TrimSpace(r.PathValue("name"))
		if !store.ValidateBackupFilename(name) {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "invalid backup filename", GetRequestID(r.Context()), nil)
			return
		}
		existing, err := store.ListBackups(s.backupDirPath())
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if len(existing) <= 1 {
			WriteProblem(w, http.StatusConflict, "keep_last_backup", "cannot delete the last remaining backup archive", GetRequestID(r.Context()), nil)
			return
		}
		fullPath, err := store.ResolveSafeBackupPath(s.backupDirPath(), name)
		if err != nil {
			WriteProblem(w, http.StatusNotFound, "not_found", "backup archive not found", GetRequestID(r.Context()), nil)
			return
		}
		if err := os.Remove(fullPath); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				WriteProblem(w, http.StatusNotFound, "not_found", "backup archive not found", GetRequestID(r.Context()), nil)
				return
			}
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "admin.backup.deleted", ResourceType: "backup", ResourceID: name, Status: "ok", RequestID: GetRequestID(r.Context()),
			Metadata: map[string]any{"backup_name": name},
		})
		WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "name": name})
	}))

	// Auto-backup schedule & retention settings
	mux.HandleFunc("GET /api/v1/admin/backups/schedule", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		ctx := r.Context()
		var lastAt int64
		if raw, err := s.store.GetInstanceKV(ctx, kvBackupLastAutoAt); err == nil {
			lastAt, _ = strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		}
		lastErr, _ := s.store.GetInstanceKV(ctx, kvBackupLastAutoErr)
		WriteJSON(w, http.StatusOK, map[string]any{
			"supported":      s.sqlDB() != nil,
			"interval_hours": s.effectiveBackupIntervalHours(ctx),
			"retention":      s.effectiveBackupRetention(ctx),
			"last_auto_at":   lastAt,
			"last_auto_err":  lastErr,
			"backup_dir":     s.backupDirPath(),
		})
	}))

	mux.HandleFunc("PUT /api/v1/admin/backups/schedule", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			IntervalHours int `json:"interval_hours"`
			Retention     int `json:"retention"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if req.IntervalHours < 0 || req.IntervalHours > 720 {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "interval_hours must be 0..720", GetRequestID(r.Context()), nil)
			return
		}
		if req.Retention < 1 || req.Retention > 365 {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "retention must be 1..365", GetRequestID(r.Context()), nil)
			return
		}
		nowMs := s.clock()
		_ = s.store.SetInstanceKV(r.Context(), kvBackupIntervalHours, strconv.Itoa(req.IntervalHours), nowMs)
		_ = s.store.SetInstanceKV(r.Context(), kvBackupRetention, strconv.Itoa(req.Retention), nowMs)
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "admin.backup.schedule_updated", ResourceType: "backup", ResourceID: cctx.ChannelID, Status: "ok", RequestID: GetRequestID(r.Context()),
			Metadata: map[string]any{"count": req.Retention},
		})
		WriteJSON(w, http.StatusOK, map[string]any{"interval_hours": req.IntervalHours, "retention": req.Retention})
	}))

	// Storage usage stats & orphan GC
	mux.HandleFunc("GET /api/v1/admin/storage/stats", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		ctx := r.Context()
		blobDir := s.effectiveBlobRootDir()
		_ = os.MkdirAll(blobDir, 0o755)
		freeBytes, totalBytes, _ := diskUsageBytes(blobDir)
		db := s.socialDB()
		stats := map[string]map[string]int64{
			"avatars":     {"count": 0, "bytes": 0},
			"relay-media": {"count": 0, "bytes": 0},
			"attachments": {"count": 0, "bytes": 0},
		}
		referenced := map[string]bool{}
		if db != nil {
			rows, err := db.QueryContext(ctx, `SELECT storage_key, size_bytes FROM attachments`)
			if err == nil {
				for rows.Next() {
					var key string
					var sz int64
					if rows.Scan(&key, &sz) == nil {
						referenced[filepath.ToSlash(key)] = true
						bucket := "attachments"
						if strings.HasPrefix(key, "relay-media/") {
							bucket = "relay-media"
						} else if strings.HasPrefix(key, "avatars/") {
							bucket = "avatars"
						}
						stats[bucket]["count"]++
						stats[bucket]["bytes"] += sz
					}
				}
				rows.Close()
			}
			avRows, err := db.QueryContext(ctx, `SELECT storage_key, size_bytes FROM media_avatars`)
			if err == nil {
				for avRows.Next() {
					var key string
					var sz int64
					if avRows.Scan(&key, &sz) == nil {
						referenced[filepath.ToSlash(key)] = true
						stats["avatars"]["count"]++
						stats["avatars"]["bytes"] += sz
					}
				}
				avRows.Close()
			}
		}
		var diskUsedBytes int64
		var orphanCount int64
		var orphanBytes int64
		_ = filepath.WalkDir(blobDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return nil
			}
			rel, rErr := filepath.Rel(blobDir, path)
			if rErr != nil {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			if fi, sErr := d.Info(); sErr == nil {
				diskUsedBytes += fi.Size()
				if !referenced[relSlash] && (strings.HasPrefix(relSlash, "avatars/") || strings.HasPrefix(relSlash, "relay-media/") || strings.HasPrefix(relSlash, "attachments/")) {
					orphanCount++
					orphanBytes += fi.Size()
				}
			}
			return nil
		})
		WriteJSON(w, http.StatusOK, map[string]any{
			"blob_root_dir":    blobDir,
			"disk_free_bytes":  freeBytes,
			"disk_total_bytes": totalBytes,
			"disk_used_bytes":  diskUsedBytes,
			"categories":       stats,
			"orphan_count":     orphanCount,
			"orphan_bytes":     orphanBytes,
		})
	}))

	mux.HandleFunc("POST /api/v1/admin/storage/gc", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		var req struct {
			DryRun bool `json:"dry_run"`
		}
		if raw, _ := readRawBody(r, 64<<10); len(strings.TrimSpace(string(raw))) > 0 {
			_ = decodeRawJSON(raw, &req)
		}
		blobDir := s.effectiveBlobRootDir()
		db := s.socialDB()
		referenced := map[string]bool{}
		if db != nil {
			rows, err := db.QueryContext(ctx, `SELECT storage_key FROM attachments`)
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			for rows.Next() {
				var key string
				if rows.Scan(&key) == nil {
					referenced[filepath.ToSlash(key)] = true
				}
			}
			rows.Close()
			avRows, err := db.QueryContext(ctx, `SELECT storage_key FROM media_avatars`)
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			for avRows.Next() {
				var key string
				if avRows.Scan(&key) == nil {
					referenced[filepath.ToSlash(key)] = true
				}
			}
			avRows.Close()
		}
		var orphanFiles int
		var reclaimedBytes int64
		_ = filepath.WalkDir(blobDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return nil
			}
			rel, rErr := filepath.Rel(blobDir, path)
			if rErr != nil {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			if !strings.HasPrefix(relSlash, "avatars/") && !strings.HasPrefix(relSlash, "relay-media/") && !strings.HasPrefix(relSlash, "attachments/") {
				return nil
			}
			if referenced[relSlash] {
				return nil
			}
			if fi, sErr := d.Info(); sErr == nil {
				if req.DryRun || os.Remove(path) == nil {
					orphanFiles++
					reclaimedBytes += fi.Size()
				}
			}
			return nil
		})
		if !req.DryRun {
			s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
				ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
				Action: "admin.storage.gc", ResourceType: "storage", ResourceID: cctx.ChannelID, Status: "ok", RequestID: GetRequestID(ctx),
				Metadata: map[string]any{"count": orphanFiles},
			})
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"dry_run":         req.DryRun,
			"orphan_files":    orphanFiles,
			"reclaimed_bytes": reclaimedBytes,
		})
	}))

	// ============================================================
	// PERSONAL SETTINGS P1
	// ============================================================

	// Cloud-synced personal preferences
	mux.HandleFunc("GET /api/v1/auth/me/preferences", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		ctx := r.Context()
		_ = s.ensureP1MgmtSchema(ctx)
		prefs := map[string]any{}
		var updatedAt int64
		if db := s.socialDB(); db != nil {
			var raw string
			if err := db.QueryRowContext(ctx, `SELECT prefs_json, updated_at FROM user_preferences WHERE user_id = ?`, p.UserID).Scan(&raw, &updatedAt); err == nil && raw != "" {
				_ = json.Unmarshal([]byte(raw), &prefs)
			}
		}
		WriteJSON(w, http.StatusOK, map[string]any{"preferences": prefs, "updated_at": updatedAt})
	})

	mux.HandleFunc("PATCH /api/v1/auth/me/preferences", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		ctx := r.Context()
		if err := s.ensureP1MgmtSchema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var patch map[string]any
		if err := decodeJSONBody(r, &patch, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "SQL store required", GetRequestID(ctx), nil)
			return
		}
		merged := map[string]any{}
		var raw string
		if err := db.QueryRowContext(ctx, `SELECT prefs_json FROM user_preferences WHERE user_id = ?`, p.UserID).Scan(&raw); err == nil && raw != "" {
			_ = json.Unmarshal([]byte(raw), &merged)
		}
		for k, v := range patch {
			if len(merged) > 64 {
				break
			}
			merged[k] = v
		}
		outBytes, _ := json.Marshal(merged)
		nowMs := s.clock()
		if _, err := db.ExecContext(ctx, `
			INSERT INTO user_preferences (user_id, prefs_json, updated_at)
			VALUES (?, ?, ?)
			ON CONFLICT (user_id) DO UPDATE SET prefs_json = EXCLUDED.prefs_json, updated_at = EXCLUDED.updated_at`,
			p.UserID, string(outBytes), nowMs,
		); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"preferences": merged, "updated_at": nowMs})
	})

	// Change local password
	mux.HandleFunc("POST /api/v1/auth/me/password", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if s.localSecurityDisabled(r.Context()) {
			WriteProblem(w, http.StatusForbidden, "local_auth_disabled", "password changes are managed by the unified identity provider", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			CurrentPassword    string `json:"current_password"`
			NewPassword        string `json:"new_password"`
			RevokeOtherDevices bool   `json:"revoke_other_devices"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if len(req.NewPassword) < 8 || len(req.NewPassword) > 128 {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "new_password must be 8..128 characters", GetRequestID(r.Context()), nil)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "SQL store required", GetRequestID(r.Context()), nil)
			return
		}
		usersTable := db.UsersTable()
		var curHash string
		if err := db.QueryRowContext(r.Context(), `SELECT COALESCE(password_hash, '') FROM `+usersTable+` WHERE id = ?`, p.UserID).Scan(&curHash); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if curHash != "" {
			ok, vErr := auth.VerifyPassword(req.CurrentPassword, curHash)
			if vErr != nil || !ok {
				WriteProblem(w, http.StatusForbidden, "invalid_current_password", "current password is incorrect", GetRequestID(r.Context()), nil)
				return
			}
		}
		newHash, err := auth.HashPassword(req.NewPassword)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		nowMs := s.clock()
		if _, err := db.ExecContext(r.Context(), `UPDATE `+usersTable+` SET password_hash = ?, updated_at = ? WHERE id = ?`, newHash, nowMs, p.UserID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		revoked := 0
		if req.RevokeOtherDevices && p.SessionID != "" {
			if res, rErr := db.ExecContext(r.Context(), `UPDATE `+db.SessionsTable()+` SET revoked_at = COALESCE(revoked_at, ?) WHERE user_id = ? AND id != ? AND revoked_at IS NULL`, nowMs, p.UserID, p.SessionID); rErr == nil {
				if n, nErr := res.RowsAffected(); nErr == nil {
					revoked = int(n)
				}
			}
		}
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID: p.ChannelID, ActorUserID: p.UserID, ActorHandle: p.Handle, ActorIP: s.ClientIPString(r),
			Action: "auth.password.changed", ResourceType: "auth", ResourceID: p.UserID, Status: "ok", RequestID: GetRequestID(r.Context()),
			Metadata: map[string]any{"revoked_count": revoked},
		})
		WriteJSON(w, http.StatusOK, map[string]any{"changed": true, "revoked_other_sessions": revoked})
	})

	// Rename active device session
	mux.HandleFunc("PATCH /api/v1/auth/me/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		sid := strings.TrimSpace(r.PathValue("id"))
		var req struct {
			DeviceName string `json:"device_name"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dn := strings.TrimSpace(req.DeviceName)
		if dn == "" || len([]rune(dn)) > 64 {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "device_name must be 1..64 characters", GetRequestID(r.Context()), nil)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "SQL store required", GetRequestID(r.Context()), nil)
			return
		}
		res, err := db.ExecContext(r.Context(), `UPDATE `+db.SessionsTable()+` SET device_name = ? WHERE id = ? AND user_id = ?`, dn, sid, p.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			WriteProblem(w, http.StatusNotFound, "not_found", "session not found", GetRequestID(r.Context()), nil)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"id": sid, "device_name": dn})
	})

	// Linked OAuth / SSO identities (view & unlink with last-login-method guard)
	identTable := func(db *socialSQL) string {
		if db.IsPG() {
			return "user_sso_identities"
		}
		return "local_user_sso_identities"
	}
	mux.HandleFunc("GET /api/v1/auth/me/identities", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteJSON(w, http.StatusOK, map[string]any{"items": []map[string]any{}})
			return
		}
		rows, err := db.QueryContext(r.Context(), `SELECT provider, issuer, subject, COALESCE(email,''), COALESCE(display_name,''), created_at FROM `+identTable(db)+` WHERE user_id = ? ORDER BY created_at DESC`, p.UserID)
		if err != nil {
			WriteJSON(w, http.StatusOK, map[string]any{"items": []map[string]any{}})
			return
		}
		defer rows.Close()
		items := make([]map[string]any, 0)
		for rows.Next() {
			var prov, iss, subj, email, dn string
			var cat int64
			if rows.Scan(&prov, &iss, &subj, &email, &dn, &cat) == nil {
				items = append(items, map[string]any{
					"provider": prov, "issuer": iss, "subject": subj, "email": email, "display_name": dn, "created_at": cat,
				})
			}
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	})

	mux.HandleFunc("DELETE /api/v1/auth/me/identities/{provider}", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		provider := strings.TrimSpace(r.PathValue("provider"))
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "SQL store required", GetRequestID(r.Context()), nil)
			return
		}
		var hasPw bool
		var pwHash string
		_ = db.QueryRowContext(r.Context(), `SELECT COALESCE(password_hash,'') FROM `+db.UsersTable()+` WHERE id = ?`, p.UserID).Scan(&pwHash)
		hasPw = pwHash != ""
		var identCount int
		_ = db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM `+identTable(db)+` WHERE user_id = ?`, p.UserID).Scan(&identCount)
		if !hasPw && identCount <= 1 {
			WriteProblem(w, http.StatusConflict, "cannot_unlink_last_login", "cannot unlink your only sign-in method without setting a password first", GetRequestID(r.Context()), nil)
			return
		}
		if _, err := db.ExecContext(r.Context(), `DELETE FROM `+identTable(db)+` WHERE user_id = ? AND provider = ?`, p.UserID, provider); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"unlinked": true, "provider": provider})
	})

	// Personal blocklist
	mux.HandleFunc("GET /api/v1/auth/me/blocks", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		ctx := r.Context()
		_ = s.ensureP1MgmtSchema(ctx)
		db := s.socialDB()
		if db == nil {
			WriteJSON(w, http.StatusOK, map[string]any{"items": []map[string]any{}})
			return
		}
		rows, err := db.QueryContext(ctx, `SELECT blocked_user_id, reason, created_at FROM user_blocks WHERE blocker_user_id = ? ORDER BY created_at DESC`, p.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		defer rows.Close()
		items := make([]map[string]any, 0)
		for rows.Next() {
			var uid, reason string
			var cat int64
			if rows.Scan(&uid, &reason, &cat) == nil {
				items = append(items, map[string]any{"blocked_user_id": uid, "reason": reason, "created_at": cat})
			}
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	})

	mux.HandleFunc("POST /api/v1/auth/me/blocks", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		ctx := r.Context()
		if err := s.ensureP1MgmtSchema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var req struct {
			BlockedUserID string `json:"blocked_user_id"`
			Reason        string `json:"reason"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		target := strings.TrimSpace(req.BlockedUserID)
		if target == "" || target == p.UserID {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "valid blocked_user_id required", GetRequestID(ctx), nil)
			return
		}
		db := s.socialDB()
		nowMs := s.clock()
		if _, err := db.ExecContext(ctx, `
			INSERT INTO user_blocks (blocker_user_id, blocked_user_id, reason, created_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (blocker_user_id, blocked_user_id) DO UPDATE SET reason = EXCLUDED.reason`,
			p.UserID, target, strings.TrimSpace(req.Reason), nowMs,
		); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, map[string]any{"blocked": true, "blocked_user_id": target, "created_at": nowMs})
	})

	mux.HandleFunc("DELETE /api/v1/auth/me/blocks/{userId}", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		ctx := r.Context()
		_ = s.ensureP1MgmtSchema(ctx)
		target := strings.TrimSpace(r.PathValue("userId"))
		if db := s.socialDB(); db != nil {
			_, _ = db.ExecContext(ctx, `DELETE FROM user_blocks WHERE blocker_user_id = ? AND blocked_user_id = ?`, p.UserID, target)
		}
		WriteJSON(w, http.StatusOK, map[string]any{"unblocked": true, "blocked_user_id": target})
	})

	// Real cross-device presence status
	mux.HandleFunc("GET /api/v1/auth/me/presence", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		ctx := r.Context()
		_ = s.ensureP1MgmtSchema(ctx)
		status := "online"
		statusText := ""
		var updatedAt int64
		if db := s.socialDB(); db != nil {
			_ = db.QueryRowContext(ctx, `SELECT status, status_text, updated_at FROM user_presence WHERE user_id = ?`, p.UserID).Scan(&status, &statusText, &updatedAt)
		}
		WriteJSON(w, http.StatusOK, map[string]any{"status": status, "status_text": statusText, "updated_at": updatedAt})
	})

	mux.HandleFunc("PUT /api/v1/auth/me/presence", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		ctx := r.Context()
		if err := s.ensureP1MgmtSchema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var req struct {
			Status     string `json:"status"`
			StatusText string `json:"status_text"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		st := strings.ToLower(strings.TrimSpace(req.Status))
		switch st {
		case "online", "busy", "away", "invisible":
		default:
			WriteProblem(w, http.StatusBadRequest, "validation_error", "status must be online, busy, away, or invisible", GetRequestID(ctx), nil)
			return
		}
		text := strings.TrimSpace(req.StatusText)
		if len([]rune(text)) > 120 {
			text = string([]rune(text)[:120])
		}
		nowMs := s.clock()
		db := s.socialDB()
		if _, err := db.ExecContext(ctx, `
			INSERT INTO user_presence (user_id, status, status_text, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (user_id) DO UPDATE SET status = EXCLUDED.status, status_text = EXCLUDED.status_text, updated_at = EXCLUDED.updated_at`,
			p.UserID, st, text, nowMs,
		); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"status": st, "status_text": text, "updated_at": nowMs})
	})

	// Suppress unused import warnings when protocol is only used indirectly.
	_ = protocol.BaseRoleMember
}
