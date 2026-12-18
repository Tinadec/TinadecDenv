package shared

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"tinadec.dev/denv/server/internal/store"
)

func (s *Server) backupDirPath() string {
	if custom := strings.TrimSpace(os.Getenv("DENV_BACKUP_DIR")); custom != "" {
		return custom
	}
	base := strings.TrimSpace(s.dataDir)
	if base == "" {
		base = "./data"
	}
	return filepath.Join(base, "backups")
}

func (s *Server) backupBlobRootDir() string {
	base := strings.TrimSpace(s.dataDir)
	if base == "" {
		base = "./data"
	}
	return filepath.Join(base, "blobs")
}

func (s *Server) backupRetentionCount() int {
	if raw := strings.TrimSpace(os.Getenv("DENV_BACKUP_RETENTION")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 1 {
			return n
		}
	}
	return store.DefaultBackupRetention
}

func registerAdminBackupRoutes(mux *http.ServeMux, s *Server) {
	gov := s.ensureSecurityGovernance(context.Background())
	gov.backupRoutesOnce.Do(func() {
		mux.HandleFunc("GET /api/v1/admin/backups", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			if cctx.Principal.SessionID != "" {
				if err := s.ValidateSession(r.Context(), cctx.Principal.SessionID, cctx.Principal.SessionVersion); err != nil {
					WriteProblemDetails(w, r, err)
					return
				}
			}
			backups, err := store.ListBackups(s.backupDirPath())
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			WriteJSON(w, http.StatusOK, map[string]any{
				"retention": s.backupRetentionCount(),
				"backups":   backups,
			})
		}))

		mux.HandleFunc("POST /api/v1/admin/backups/run", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			if cctx.Principal.SessionID != "" {
				if err := s.ValidateSession(r.Context(), cctx.Principal.SessionID, cctx.Principal.SessionVersion); err != nil {
					WriteProblemDetails(w, r, err)
					return
				}
			}
			db := s.sqlDB()
			if db == nil {
				WriteProblem(w, http.StatusConflict, "backup_unsupported", "SQLite hot backup is only available for SQLite-backed deployments", GetRequestID(r.Context()), nil)
				return
			}

			summary, manifest, err := store.CreateHotBackup(r.Context(), store.BackupOptions{
				DB:          db,
				BlobRootDir: s.backupBlobRootDir(),
				BackupDir:   s.backupDirPath(),
				AppVersion:  ResolvedServerVersion(),
				Retention:   s.backupRetentionCount(),
				Clock:       s.clock,
			})
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}

			actorHandle := cctx.Principal.Handle
			if cctx.Member != nil && cctx.Member.Handle != "" {
				actorHandle = cctx.Member.Handle
			}
			s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
				ChannelID:    cctx.ChannelID,
				ActorUserID:  cctx.Principal.UserID,
				ActorHandle:  actorHandle,
				ActorIP:      s.ClientIPString(r),
				Action:       "admin.backup.created",
				ResourceType: "backup",
				ResourceID:   summary.BackupID,
				Status:       "ok",
				RequestID:    GetRequestID(r.Context()),
				Metadata: map[string]any{
					"backup_id":         summary.BackupID,
					"backup_name":       summary.Name,
					"backup_size_bytes": summary.SizeBytes,
					"blob_count":        summary.BlobCount,
					"missing_blobs":     summary.MissingBlobsCount,
					"schema_version":    summary.SchemaVersion,
					"app_version":       summary.AppVersion,
					"max_message_seq":   summary.MaxMessageSeq,
				},
			})

			WriteJSON(w, http.StatusCreated, map[string]any{
				"backup":   summary,
				"manifest": manifest,
			})
		}))

		mux.HandleFunc("GET /api/v1/admin/backups/{name}/download", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			if cctx.Principal.SessionID != "" {
				if err := s.ValidateSession(r.Context(), cctx.Principal.SessionID, cctx.Principal.SessionVersion); err != nil {
					WriteProblemDetails(w, r, err)
					return
				}
			}
			name := strings.TrimSpace(r.PathValue("name"))
			if !store.ValidateBackupFilename(name) {
				WriteProblem(w, http.StatusBadRequest, "validation_error", "invalid backup filename", GetRequestID(r.Context()), nil)
				return
			}
			fullPath, err := store.ResolveSafeBackupPath(s.backupDirPath(), name)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					WriteProblem(w, http.StatusNotFound, "not_found", "backup archive not found", GetRequestID(r.Context()), nil)
					return
				}
				WriteProblem(w, http.StatusBadRequest, "validation_error", "invalid backup archive path", GetRequestID(r.Context()), nil)
				return
			}
			f, err := os.Open(fullPath)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					WriteProblem(w, http.StatusNotFound, "not_found", "backup archive not found", GetRequestID(r.Context()), nil)
					return
				}
				WriteProblemDetails(w, r, err)
				return
			}
			defer f.Close()

			fi, err := f.Stat()
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}

			actorHandle := cctx.Principal.Handle
			if cctx.Member != nil && cctx.Member.Handle != "" {
				actorHandle = cctx.Member.Handle
			}
			s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
				ChannelID:    cctx.ChannelID,
				ActorUserID:  cctx.Principal.UserID,
				ActorHandle:  actorHandle,
				ActorIP:      s.ClientIPString(r),
				Action:       "admin.backup.downloaded",
				ResourceType: "backup",
				ResourceID:   name,
				Status:       "ok",
				RequestID:    GetRequestID(r.Context()),
				Metadata: map[string]any{
					"backup_name":       name,
					"backup_size_bytes": fi.Size(),
				},
			})

			w.Header().Set("Content-Type", "application/gzip")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
			w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, f)
		}))
	})
}
