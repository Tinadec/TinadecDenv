package shared

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const (
	auditGenesisPrevHash = "0000000000000000000000000000000000000000000000000000000000000000"
	maxAuditMetaStrLen   = 256
	maxAuditMetaSliceLen = 16
	defaultAuditPageSize = 50
	maxAuditPageSize     = 200
)

// auditMetadataAllowlist enforces a strict default-deny policy on metadata_json keys.
// Raw request bodies, credentials, credentials_enc, tokens, passwords, cookies,
// Authorization headers, and full URLs with query strings are NEVER permitted.
var auditMetadataAllowlist = map[string]struct{}{
	"target_user_id":     {},
	"target_session_id":  {},
	"target_device_id":   {},
	"target_channel_id":  {},
	"target_space_id":    {},
	"target_role":        {},
	"old_role":           {},
	"new_role":           {},
	"revoked_count":      {},
	"evicted_count":      {},
	"backup_id":          {},
	"backup_name":        {},
	"backup_size_bytes":  {},
	"blob_count":         {},
	"missing_blobs":      {},
	"export_format":      {},
	"filter_action":      {},
	"filter_actor":       {},
	"filter_resource":    {},
	"limit":              {},
	"offset":             {},
	"reason":             {},
	"enabled":            {},
	"setting_key":        {},
	"provider":           {},
	"policy_mode":        {},
	"http_method":        {},
	"route_path":         {},
	"http_status":        {},
	"count":              {},
	"key_fingerprint":    {},
	"chain_valid":        {},
	"schema_version":     {},
	"app_version":        {},
	"max_message_seq":    {},
	"resource_kind":      {},
	"resource_id":        {},
	"conversation_id":    {},
	"invite_id":          {},
	"sanction_kind":      {},
	"member_kind":        {},
	"member_id":          {},
	"backend":            {},
	"sfu_provider":       {},
	"connector_kind":     {},
	"scm_provider":       {},
	"state":              {},
	"archived":           {},
	"admission_id":       {},
	"previous_owner_id":  {},
	"new_owner_id":       {},
}

var (
	auditJWTRe     = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)
	auditSecretRe  = regexp.MustCompile(`(?i)\b(bearer\s+\S+|rt_[A-Za-z0-9_-]{12,}|wst_[A-Za-z0-9_-]{12,}|sk-[A-Za-z0-9_-]{12,}|ghp_[A-Za-z0-9]{12,}|xox[baprs]-[A-Za-z0-9-]{10,}|(?:password|secret|client_secret|access_token|refresh_token|id_token|session_token|api_key|apikey|token|cookie|authorization|credentials_enc|private_key)\s*[:=]\s*(?:"[^"]*"|'[^']*'|[^,;&]+))`)
	auditPEMRe     = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]+-----`)
	auditURLScheme = regexp.MustCompile(`(?i)https?://\S+`)
)

// HashSensitiveForAudit computes a short non-reversible SHA-256 fingerprint for audit correlation.
func HashSensitiveForAudit(value string) string {
	v := strings.TrimSpace(value)
	if v == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(v))
	return "sha256:" + hex.EncodeToString(sum[:8])
}

func sanitizeAuditString(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Strip control characters except space.
	s = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' || r == 0 {
			return ' '
		}
		if r < 0x20 {
			return -1
		}
		return r
	}, s)

	// Strip query strings and fragments from any embedded URL.
	if auditURLScheme.MatchString(s) {
		s = auditURLScheme.ReplaceAllStringFunc(s, func(match string) string {
			u, err := url.Parse(match)
			if err != nil {
				if idx := strings.IndexAny(match, "?#"); idx >= 0 {
					return match[:idx]
				}
				return "[redacted_url]"
			}
			u.User = nil
			u.RawQuery = ""
			u.Fragment = ""
			return u.String()
		})
	} else if idx := strings.IndexByte(s, '?'); idx >= 0 && strings.HasPrefix(s, "/") {
		s = s[:idx]
	}

	if auditPEMRe.MatchString(s) {
		return "[redacted_pem]"
	}
	s = auditJWTRe.ReplaceAllString(s, "[redacted_jwt]")
	s = auditSecretRe.ReplaceAllString(s, "[redacted]")

	if len(s) > maxAuditMetaStrLen {
		s = s[:maxAuditMetaStrLen]
	}
	return strings.TrimSpace(s)
}

// SanitizeAuditMetadata enforces a strict default-deny field allowlist and strips secrets/query strings.
func SanitizeAuditMetadata(input map[string]any) map[string]any {
	out := make(map[string]any)
	if len(input) == 0 {
		return out
	}
	for k, v := range input {
		lk := strings.ToLower(strings.TrimSpace(k))
		if _, allowed := auditMetadataAllowlist[lk]; !allowed {
			continue
		}
		switch val := v.(type) {
		case string:
			out[lk] = sanitizeAuditString(val)
		case bool:
			out[lk] = val
		case int:
			out[lk] = val
		case int32:
			out[lk] = val
		case int64:
			out[lk] = val
		case uint:
			out[lk] = val
		case uint32:
			out[lk] = val
		case uint64:
			out[lk] = val
		case float64:
			if !math.IsNaN(val) && !math.IsInf(val, 0) {
				out[lk] = val
			}
		case []string:
			limit := len(val)
			if limit > maxAuditMetaSliceLen {
				limit = maxAuditMetaSliceLen
			}
			cleanSlice := make([]string, 0, limit)
			for i := 0; i < limit; i++ {
				cleanSlice = append(cleanSlice, sanitizeAuditString(val[i]))
			}
			out[lk] = cleanSlice
		default:
			// Reject nested objects/raw bodies/arbitrary structs by default.
		}
	}
	return out
}

// EscapeCSVFormula neutralizes spreadsheet formula injection (CSV/DDE injection)
// by prefixing any cell beginning with =, +, -, @, \t, or \r (including after leading spaces) with '.
func EscapeCSVFormula(cell string) string {
	if cell == "" {
		return ""
	}
	first := cell[0]
	if first == '=' || first == '+' || first == '-' || first == '@' || first == '\t' || first == '\r' {
		return "'" + cell
	}
	trimmed := strings.TrimLeft(cell, " \n")
	if len(trimmed) > 0 {
		c := trimmed[0]
		if c == '=' || c == '+' || c == '-' || c == '@' || c == '\t' || c == '\r' {
			return "'" + cell
		}
	}
	return cell
}

// SelfhostAuditEntry represents an immutable append-only audit log record.
type SelfhostAuditEntry struct {
	ID                string         `json:"id"`
	Seq               int64          `json:"seq"`
	ServiceInstanceID string         `json:"service_instance_id"`
	ChannelID         string         `json:"channel_id"`
	ActorUserID       string         `json:"actor_user_id"`
	ActorHandle       string         `json:"actor_handle"`
	ActorIP           string         `json:"actor_ip"`
	Action            string         `json:"action"`
	ResourceType      string         `json:"resource_type"`
	ResourceID        string         `json:"resource_id"`
	Status            string         `json:"status"`
	RequestID         string         `json:"request_id"`
	Metadata          map[string]any `json:"metadata"`
	MetadataJSON      string         `json:"-"`
	PrevHash          string         `json:"prev_hash"`
	EntryHash         string         `json:"entry_hash"`
	CreatedAt         int64          `json:"created_at"`
}

// SelfhostAuditFilter specifies query filters for GET /api/v1/admin/audit-logs.
type SelfhostAuditFilter struct {
	ChannelID    string
	Action       string
	ActorUserID  string
	ResourceType string
	FromMs       int64
	ToMs         int64
	Limit        int
	Offset       int
}

// AuditChainStatus summarizes tamper-detection verification across the hash chain.
type AuditChainStatus struct {
	Valid        bool   `json:"chain_valid"`
	CheckedCount int    `json:"chain_checked_count"`
	BrokenAtSeq  int64  `json:"chain_broken_at_seq"`
	BrokenReason string `json:"chain_broken_reason,omitempty"`
}

func canonicalMetadataJSON(meta map[string]any) string {
	clean := SanitizeAuditMetadata(meta)
	if len(clean) == 0 {
		return "{}"
	}
	// Go's encoding/json deterministically sorts map keys lexicographically.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(clean); err != nil {
		return "{}"
	}
	b := bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})
	return string(b)
}

func computeAuditEntryHash(e SelfhostAuditEntry) string {
	h := sha256.New()
	writeField := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0x1f})
	}
	writeField(strconv.FormatInt(e.Seq, 10))
	writeField(e.ServiceInstanceID)
	writeField(e.ChannelID)
	writeField(e.ActorUserID)
	writeField(e.ActorHandle)
	writeField(e.ActorIP)
	writeField(e.Action)
	writeField(e.ResourceType)
	writeField(e.ResourceID)
	writeField(e.Status)
	writeField(e.RequestID)
	writeField(e.MetadataJSON)
	writeField(e.PrevHash)
	writeField(strconv.FormatInt(e.CreatedAt, 10))
	return hex.EncodeToString(h.Sum(nil))
}

// SelfhostAuditLogger is a strictly append-only, hash-chained audit logger.
// It intentionally exposes ZERO Update or Delete methods.
type SelfhostAuditLogger struct {
	mu         sync.Mutex
	db         *sql.DB
	pg         *pgxpool.Pool
	instanceID string
	clock      func() int64
	memLog     []SelfhostAuditEntry
}

func resolveAuditInstanceID(ctx context.Context, kv store.InstanceStateStore, clock func() int64) string {
	if kv != nil {
		if existing, err := kv.GetInstanceKV(ctx, "selfhost_audit_instance_id"); err == nil && strings.TrimSpace(existing) != "" {
			return strings.TrimSpace(existing)
		}
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	id := "inst_" + hex.EncodeToString(rnd[:])
	if kv != nil {
		nowMs := time.Now().UnixMilli()
		if clock != nil {
			nowMs = clock()
		}
		_ = kv.SetInstanceKV(ctx, "selfhost_audit_instance_id", id, nowMs)
	}
	return id
}

// NewSelfhostAuditLogger creates an append-only hash-chained audit logger backed by SQLite, PG, or memory.
func NewSelfhostAuditLogger(ctx context.Context, db *sql.DB, pg *pgxpool.Pool, kv store.InstanceStateStore, clock func() int64) (*SelfhostAuditLogger, error) {
	if clock == nil {
		clock = func() int64 { return time.Now().UnixMilli() }
	}
	instID := resolveAuditInstanceID(ctx, kv, clock)
	logger := &SelfhostAuditLogger{
		db:         db,
		pg:         pg,
		instanceID: instID,
		clock:      clock,
	}
	if err := logger.ensureSchema(ctx); err != nil {
		return nil, err
	}
	return logger, nil
}

func (l *SelfhostAuditLogger) InstanceID() string {
	return l.instanceID
}

func (l *SelfhostAuditLogger) ensureSchema(ctx context.Context) error {
	if l.pg != nil {
		stmts := []string{
			`CREATE TABLE IF NOT EXISTS selfhost_audit_logs (
				id TEXT PRIMARY KEY,
				seq BIGINT NOT NULL,
				service_instance_id TEXT NOT NULL,
				channel_id TEXT NOT NULL DEFAULT '',
				actor_user_id TEXT NOT NULL DEFAULT '',
				actor_handle TEXT NOT NULL DEFAULT '',
				actor_ip TEXT NOT NULL DEFAULT '',
				action TEXT NOT NULL,
				resource_type TEXT NOT NULL DEFAULT '',
				resource_id TEXT NOT NULL DEFAULT '',
				status TEXT NOT NULL DEFAULT 'ok',
				request_id TEXT NOT NULL DEFAULT '',
				metadata_json TEXT NOT NULL DEFAULT '{}',
				prev_hash TEXT NOT NULL,
				entry_hash TEXT NOT NULL,
				created_at BIGINT NOT NULL
			)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_selfhost_audit_logs_seq ON selfhost_audit_logs (service_instance_id, seq)`,
			`CREATE INDEX IF NOT EXISTS idx_selfhost_audit_logs_created ON selfhost_audit_logs (created_at DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_selfhost_audit_logs_action ON selfhost_audit_logs (action, created_at DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_selfhost_audit_logs_actor ON selfhost_audit_logs (actor_user_id, created_at DESC)`,
		}
		for _, stmt := range stmts {
			if _, err := l.pg.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("audit: ensure pg schema: %w", err)
			}
		}
		return nil
	}
	if l.db != nil {
		stmts := []string{
			`CREATE TABLE IF NOT EXISTS selfhost_audit_logs (
				id TEXT PRIMARY KEY,
				seq INTEGER NOT NULL,
				service_instance_id TEXT NOT NULL,
				channel_id TEXT NOT NULL DEFAULT '',
				actor_user_id TEXT NOT NULL DEFAULT '',
				actor_handle TEXT NOT NULL DEFAULT '',
				actor_ip TEXT NOT NULL DEFAULT '',
				action TEXT NOT NULL,
				resource_type TEXT NOT NULL DEFAULT '',
				resource_id TEXT NOT NULL DEFAULT '',
				status TEXT NOT NULL DEFAULT 'ok',
				request_id TEXT NOT NULL DEFAULT '',
				metadata_json TEXT NOT NULL DEFAULT '{}',
				prev_hash TEXT NOT NULL,
				entry_hash TEXT NOT NULL,
				created_at INTEGER NOT NULL
			)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_selfhost_audit_logs_seq ON selfhost_audit_logs (service_instance_id, seq)`,
			`CREATE INDEX IF NOT EXISTS idx_selfhost_audit_logs_created ON selfhost_audit_logs (created_at DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_selfhost_audit_logs_action ON selfhost_audit_logs (action, created_at DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_selfhost_audit_logs_actor ON selfhost_audit_logs (actor_user_id, created_at DESC)`,
		}
		for _, stmt := range stmts {
			if _, err := l.db.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("audit: ensure sqlite schema: %w", err)
			}
		}
	}
	return nil
}

// Append writes a single immutable hash-chained audit entry.
func (l *SelfhostAuditLogger) Append(ctx context.Context, entry SelfhostAuditEntry) (SelfhostAuditEntry, error) {
	if l == nil {
		return SelfhostAuditEntry{}, errors.New("audit logger not initialized")
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	if entry.ID == "" {
		entry.ID = protocol.NewID("aud_")
	}
	entry.ServiceInstanceID = l.instanceID
	entry.ChannelID = sanitizeAuditString(entry.ChannelID)
	entry.ActorUserID = sanitizeAuditString(entry.ActorUserID)
	entry.ActorHandle = sanitizeAuditString(entry.ActorHandle)
	entry.ActorIP = sanitizeAuditString(entry.ActorIP)
	entry.Action = sanitizeAuditString(entry.Action)
	if entry.Action == "" {
		entry.Action = "unknown"
	}
	entry.ResourceType = sanitizeAuditString(entry.ResourceType)
	entry.ResourceID = sanitizeAuditString(entry.ResourceID)
	entry.Status = sanitizeAuditString(entry.Status)
	if entry.Status == "" {
		entry.Status = "ok"
	}
	entry.RequestID = sanitizeAuditString(entry.RequestID)
	if entry.CreatedAt == 0 {
		entry.CreatedAt = l.clock()
	}

	entry.Metadata = SanitizeAuditMetadata(entry.Metadata)
	entry.MetadataJSON = canonicalMetadataJSON(entry.Metadata)

	if l.pg != nil {
		tx, err := l.pg.Begin(ctx)
		if err != nil {
			return SelfhostAuditEntry{}, err
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var lastSeq int64
		var lastHash string
		err = tx.QueryRow(ctx, `
			SELECT seq, entry_hash
			FROM selfhost_audit_logs
			WHERE service_instance_id = $1
			ORDER BY seq DESC
			LIMIT 1`, l.instanceID).Scan(&lastSeq, &lastHash)
		if err != nil {
			lastSeq = 0
			lastHash = auditGenesisPrevHash
		}
		entry.Seq = lastSeq + 1
		entry.PrevHash = lastHash
		entry.EntryHash = computeAuditEntryHash(entry)

		_, err = tx.Exec(ctx, `
			INSERT INTO selfhost_audit_logs (
				id, seq, service_instance_id, channel_id, actor_user_id, actor_handle, actor_ip,
				action, resource_type, resource_id, status, request_id, metadata_json,
				prev_hash, entry_hash, created_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
			entry.ID, entry.Seq, entry.ServiceInstanceID, entry.ChannelID, entry.ActorUserID, entry.ActorHandle, entry.ActorIP,
			entry.Action, entry.ResourceType, entry.ResourceID, entry.Status, entry.RequestID, entry.MetadataJSON,
			entry.PrevHash, entry.EntryHash, entry.CreatedAt,
		)
		if err != nil {
			return SelfhostAuditEntry{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return SelfhostAuditEntry{}, err
		}
		return entry, nil
	}

	if l.db != nil {
		tx, err := l.db.BeginTx(ctx, nil)
		if err != nil {
			return SelfhostAuditEntry{}, err
		}
		defer func() { _ = tx.Rollback() }()

		var lastSeq int64
		var lastHash string
		err = tx.QueryRowContext(ctx, `
			SELECT seq, entry_hash
			FROM selfhost_audit_logs
			WHERE service_instance_id = ?
			ORDER BY seq DESC
			LIMIT 1`, l.instanceID).Scan(&lastSeq, &lastHash)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				return SelfhostAuditEntry{}, err
			}
			lastSeq = 0
			lastHash = auditGenesisPrevHash
		}
		entry.Seq = lastSeq + 1
		entry.PrevHash = lastHash
		entry.EntryHash = computeAuditEntryHash(entry)

		_, err = tx.ExecContext(ctx, `
			INSERT INTO selfhost_audit_logs (
				id, seq, service_instance_id, channel_id, actor_user_id, actor_handle, actor_ip,
				action, resource_type, resource_id, status, request_id, metadata_json,
				prev_hash, entry_hash, created_at
			) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			entry.ID, entry.Seq, entry.ServiceInstanceID, entry.ChannelID, entry.ActorUserID, entry.ActorHandle, entry.ActorIP,
			entry.Action, entry.ResourceType, entry.ResourceID, entry.Status, entry.RequestID, entry.MetadataJSON,
			entry.PrevHash, entry.EntryHash, entry.CreatedAt,
		)
		if err != nil {
			return SelfhostAuditEntry{}, err
		}
		if err := tx.Commit(); err != nil {
			return SelfhostAuditEntry{}, err
		}
		return entry, nil
	}

	// In-memory fallback
	lastSeq := int64(0)
	lastHash := auditGenesisPrevHash
	if n := len(l.memLog); n > 0 {
		lastSeq = l.memLog[n-1].Seq
		lastHash = l.memLog[n-1].EntryHash
	}
	entry.Seq = lastSeq + 1
	entry.PrevHash = lastHash
	entry.EntryHash = computeAuditEntryHash(entry)
	l.memLog = append(l.memLog, entry)
	return entry, nil
}

func hydrateAuditMetadata(e *SelfhostAuditEntry) {
	if e.Metadata == nil {
		e.Metadata = map[string]any{}
	}
	if strings.TrimSpace(e.MetadataJSON) != "" {
		_ = json.Unmarshal([]byte(e.MetadataJSON), &e.Metadata)
	}
}

// Query returns paginated audit logs ordered by created_at DESC, seq DESC.
func (l *SelfhostAuditLogger) Query(ctx context.Context, filter SelfhostAuditFilter) ([]SelfhostAuditEntry, int, error) {
	if l == nil {
		return nil, 0, errors.New("audit logger not initialized")
	}
	if filter.Limit <= 0 {
		filter.Limit = defaultAuditPageSize
	}
	if filter.Limit > maxAuditPageSize {
		filter.Limit = maxAuditPageSize
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}

	if l.pg != nil {
		where := []string{"1=1"}
		args := []any{}
		addCond := func(col, op string, val any) {
			args = append(args, val)
			where = append(where, fmt.Sprintf("%s %s $%d", col, op, len(args)))
		}
		if filter.ChannelID != "" {
			addCond("channel_id", "=", filter.ChannelID)
		}
		if filter.Action != "" {
			addCond("action", "=", filter.Action)
		}
		if filter.ActorUserID != "" {
			addCond("actor_user_id", "=", filter.ActorUserID)
		}
		if filter.ResourceType != "" {
			addCond("resource_type", "=", filter.ResourceType)
		}
		if filter.FromMs > 0 {
			addCond("created_at", ">=", filter.FromMs)
		}
		if filter.ToMs > 0 {
			addCond("created_at", "<=", filter.ToMs)
		}
		whereSQL := strings.Join(where, " AND ")

		var total int
		if err := l.pg.QueryRow(ctx, "SELECT COUNT(*) FROM selfhost_audit_logs WHERE "+whereSQL, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
		args = append(args, filter.Limit, filter.Offset)
		query := fmt.Sprintf(`
			SELECT id, seq, service_instance_id, channel_id, actor_user_id, actor_handle, actor_ip,
			       action, resource_type, resource_id, status, request_id, metadata_json,
			       prev_hash, entry_hash, created_at
			FROM selfhost_audit_logs
			WHERE %s
			ORDER BY created_at DESC, seq DESC
			LIMIT $%d OFFSET $%d`, whereSQL, len(args)-1, len(args))
		rows, err := l.pg.Query(ctx, query, args...)
		if err != nil {
			return nil, 0, err
		}
		defer rows.Close()
		out := make([]SelfhostAuditEntry, 0)
		for rows.Next() {
			var e SelfhostAuditEntry
			if err := rows.Scan(
				&e.ID, &e.Seq, &e.ServiceInstanceID, &e.ChannelID, &e.ActorUserID, &e.ActorHandle, &e.ActorIP,
				&e.Action, &e.ResourceType, &e.ResourceID, &e.Status, &e.RequestID, &e.MetadataJSON,
				&e.PrevHash, &e.EntryHash, &e.CreatedAt,
			); err != nil {
				return nil, 0, err
			}
			hydrateAuditMetadata(&e)
			out = append(out, e)
		}
		return out, total, rows.Err()
	}

	if l.db != nil {
		where := []string{"1=1"}
		args := []any{}
		if filter.ChannelID != "" {
			where = append(where, "channel_id = ?")
			args = append(args, filter.ChannelID)
		}
		if filter.Action != "" {
			where = append(where, "action = ?")
			args = append(args, filter.Action)
		}
		if filter.ActorUserID != "" {
			where = append(where, "actor_user_id = ?")
			args = append(args, filter.ActorUserID)
		}
		if filter.ResourceType != "" {
			where = append(where, "resource_type = ?")
			args = append(args, filter.ResourceType)
		}
		if filter.FromMs > 0 {
			where = append(where, "created_at >= ?")
			args = append(args, filter.FromMs)
		}
		if filter.ToMs > 0 {
			where = append(where, "created_at <= ?")
			args = append(args, filter.ToMs)
		}
		whereSQL := strings.Join(where, " AND ")

		var total int
		if err := l.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM selfhost_audit_logs WHERE "+whereSQL, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
		args = append(args, filter.Limit, filter.Offset)
		query := fmt.Sprintf(`
			SELECT id, seq, service_instance_id, channel_id, actor_user_id, actor_handle, actor_ip,
			       action, resource_type, resource_id, status, request_id, metadata_json,
			       prev_hash, entry_hash, created_at
			FROM selfhost_audit_logs
			WHERE %s
			ORDER BY created_at DESC, seq DESC
			LIMIT ? OFFSET ?`, whereSQL)
		rows, err := l.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, 0, err
		}
		defer rows.Close()
		out := make([]SelfhostAuditEntry, 0)
		for rows.Next() {
			var e SelfhostAuditEntry
			if err := rows.Scan(
				&e.ID, &e.Seq, &e.ServiceInstanceID, &e.ChannelID, &e.ActorUserID, &e.ActorHandle, &e.ActorIP,
				&e.Action, &e.ResourceType, &e.ResourceID, &e.Status, &e.RequestID, &e.MetadataJSON,
				&e.PrevHash, &e.EntryHash, &e.CreatedAt,
			); err != nil {
				return nil, 0, err
			}
			hydrateAuditMetadata(&e)
			out = append(out, e)
		}
		return out, total, rows.Err()
	}

	l.mu.Lock()
	filtered := make([]SelfhostAuditEntry, 0, len(l.memLog))
	for _, e := range l.memLog {
		if filter.ChannelID != "" && e.ChannelID != filter.ChannelID {
			continue
		}
		if filter.Action != "" && e.Action != filter.Action {
			continue
		}
		if filter.ActorUserID != "" && e.ActorUserID != filter.ActorUserID {
			continue
		}
		if filter.ResourceType != "" && e.ResourceType != filter.ResourceType {
			continue
		}
		if filter.FromMs > 0 && e.CreatedAt < filter.FromMs {
			continue
		}
		if filter.ToMs > 0 && e.CreatedAt > filter.ToMs {
			continue
		}
		filtered = append(filtered, e)
	}
	l.mu.Unlock()
	sort.Slice(filtered, func(i, j int) bool {
		if filtered[i].CreatedAt != filtered[j].CreatedAt {
			return filtered[i].CreatedAt > filtered[j].CreatedAt
		}
		return filtered[i].Seq > filtered[j].Seq
	})
	total := len(filtered)
	if filter.Offset >= total {
		return []SelfhostAuditEntry{}, total, nil
	}
	end := filter.Offset + filter.Limit
	if end > total {
		end = total
	}
	return filtered[filter.Offset:end], total, nil
}

// VerifyChain validates sequential linkage and SHA-256 integrity across the audit chain for this instance.
func (l *SelfhostAuditLogger) VerifyChain(ctx context.Context) (AuditChainStatus, error) {
	if l == nil {
		return AuditChainStatus{}, errors.New("audit logger not initialized")
	}
	var entries []SelfhostAuditEntry

	if l.pg != nil {
		rows, err := l.pg.Query(ctx, `
			SELECT id, seq, service_instance_id, channel_id, actor_user_id, actor_handle, actor_ip,
			       action, resource_type, resource_id, status, request_id, metadata_json,
			       prev_hash, entry_hash, created_at
			FROM selfhost_audit_logs
			WHERE service_instance_id = $1
			ORDER BY seq ASC`, l.instanceID)
		if err != nil {
			return AuditChainStatus{}, err
		}
		defer rows.Close()
		for rows.Next() {
			var e SelfhostAuditEntry
			if err := rows.Scan(
				&e.ID, &e.Seq, &e.ServiceInstanceID, &e.ChannelID, &e.ActorUserID, &e.ActorHandle, &e.ActorIP,
				&e.Action, &e.ResourceType, &e.ResourceID, &e.Status, &e.RequestID, &e.MetadataJSON,
				&e.PrevHash, &e.EntryHash, &e.CreatedAt,
			); err != nil {
				return AuditChainStatus{}, err
			}
			entries = append(entries, e)
		}
		if err := rows.Err(); err != nil {
			return AuditChainStatus{}, err
		}
	} else if l.db != nil {
		rows, err := l.db.QueryContext(ctx, `
			SELECT id, seq, service_instance_id, channel_id, actor_user_id, actor_handle, actor_ip,
			       action, resource_type, resource_id, status, request_id, metadata_json,
			       prev_hash, entry_hash, created_at
			FROM selfhost_audit_logs
			WHERE service_instance_id = ?
			ORDER BY seq ASC`, l.instanceID)
		if err != nil {
			return AuditChainStatus{}, err
		}
		defer rows.Close()
		for rows.Next() {
			var e SelfhostAuditEntry
			if err := rows.Scan(
				&e.ID, &e.Seq, &e.ServiceInstanceID, &e.ChannelID, &e.ActorUserID, &e.ActorHandle, &e.ActorIP,
				&e.Action, &e.ResourceType, &e.ResourceID, &e.Status, &e.RequestID, &e.MetadataJSON,
				&e.PrevHash, &e.EntryHash, &e.CreatedAt,
			); err != nil {
				return AuditChainStatus{}, err
			}
			entries = append(entries, e)
		}
		if err := rows.Err(); err != nil {
			return AuditChainStatus{}, err
		}
	} else {
		l.mu.Lock()
		entries = append(entries, l.memLog...)
		l.mu.Unlock()
	}

	expectedPrev := auditGenesisPrevHash
	expectedSeq := int64(1)
	for _, e := range entries {
		if e.Seq != expectedSeq {
			return AuditChainStatus{
				Valid:        false,
				CheckedCount: len(entries),
				BrokenAtSeq:  e.Seq,
				BrokenReason: fmt.Sprintf("expected seq %d, got %d", expectedSeq, e.Seq),
			}, nil
		}
		if e.PrevHash != expectedPrev {
			return AuditChainStatus{
				Valid:        false,
				CheckedCount: len(entries),
				BrokenAtSeq:  e.Seq,
				BrokenReason: "prev_hash mismatch",
			}, nil
		}
		computed := computeAuditEntryHash(e)
		if e.EntryHash != computed {
			return AuditChainStatus{
				Valid:        false,
				CheckedCount: len(entries),
				BrokenAtSeq:  e.Seq,
				BrokenReason: "entry_hash mismatch (tampered record)",
			}, nil
		}
		expectedPrev = e.EntryHash
		expectedSeq++
	}
	return AuditChainStatus{
		Valid:        true,
		CheckedCount: len(entries),
		BrokenAtSeq:  0,
	}, nil
}

// RenderAuditCSV renders audit entries into a formula-injection-safe CSV document.
func RenderAuditCSV(entries []SelfhostAuditEntry) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	header := []string{
		"seq", "id", "created_at", "service_instance_id", "channel_id",
		"actor_user_id", "actor_handle", "actor_ip", "action",
		"resource_type", "resource_id", "status", "request_id",
		"metadata_json", "prev_hash", "entry_hash",
	}
	if err := w.Write(header); err != nil {
		return nil, err
	}
	for _, e := range entries {
		metaStr := e.MetadataJSON
		if metaStr == "" {
			metaStr = canonicalMetadataJSON(e.Metadata)
		}
		row := []string{
			strconv.FormatInt(e.Seq, 10),
			EscapeCSVFormula(e.ID),
			strconv.FormatInt(e.CreatedAt, 10),
			EscapeCSVFormula(e.ServiceInstanceID),
			EscapeCSVFormula(e.ChannelID),
			EscapeCSVFormula(e.ActorUserID),
			EscapeCSVFormula(e.ActorHandle),
			EscapeCSVFormula(e.ActorIP),
			EscapeCSVFormula(e.Action),
			EscapeCSVFormula(e.ResourceType),
			EscapeCSVFormula(e.ResourceID),
			EscapeCSVFormula(e.Status),
			EscapeCSVFormula(e.RequestID),
			EscapeCSVFormula(metaStr),
			EscapeCSVFormula(e.PrevHash),
			EscapeCSVFormula(e.EntryHash),
		}
		if err := w.Write(row); err != nil {
			return nil, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (s *Server) auditLogger() *SelfhostAuditLogger {
	gov := s.ensureSecurityGovernance(context.Background())
	return gov.audit
}

func (s *Server) appendSelfhostAudit(ctx context.Context, entry SelfhostAuditEntry) {
	logger := s.auditLogger()
	if logger == nil {
		return
	}
	_, _ = logger.Append(ctx, entry)
}

func parseAuditFilter(r *http.Request, channelID string) SelfhostAuditFilter {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
	if limit <= 0 {
		limit = defaultAuditPageSize
	}
	if limit > maxAuditPageSize {
		limit = maxAuditPageSize
	}
	offset, _ := strconv.Atoi(strings.TrimSpace(q.Get("offset")))
	if offset < 0 {
		offset = 0
	}
	fromMs, _ := strconv.ParseInt(strings.TrimSpace(q.Get("from")), 10, 64)
	toMs, _ := strconv.ParseInt(strings.TrimSpace(q.Get("to")), 10, 64)
	return SelfhostAuditFilter{
		ChannelID:    channelID,
		Action:       strings.TrimSpace(q.Get("action")),
		ActorUserID:  strings.TrimSpace(q.Get("actor_user_id")),
		ResourceType: strings.TrimSpace(q.Get("resource_type")),
		FromMs:       fromMs,
		ToMs:         toMs,
		Limit:        limit,
		Offset:       offset,
	}
}

func (s *Server) handleAdminAuditLogs(w http.ResponseWriter, r *http.Request, cctx ChannelContext, forceCSV bool) {
	// Re-verify live session on every audit log read/export.
	if cctx.Principal.SessionID != "" {
		if err := s.ValidateSession(r.Context(), cctx.Principal.SessionID, cctx.Principal.SessionVersion); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
	}

	logger := s.auditLogger()
	if logger == nil {
		WriteProblem(w, http.StatusServiceUnavailable, "audit_unavailable", "audit logger not initialized", GetRequestID(r.Context()), nil)
		return
	}

	filter := parseAuditFilter(r, cctx.ChannelID)
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if forceCSV {
		format = "csv"
	}
	if format != "" && format != "json" && format != "csv" {
		WriteProblem(w, http.StatusBadRequest, "validation_error", "format must be json or csv", GetRequestID(r.Context()), nil)
		return
	}

	items, total, err := logger.Query(r.Context(), filter)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}

	actorHandle := cctx.Principal.Handle
	if cctx.Member != nil && cctx.Member.Handle != "" {
		actorHandle = cctx.Member.Handle
	}
	auditAction := "admin.audit_logs.viewed"
	exportFmt := "json"
	if format == "csv" {
		auditAction = "admin.audit_logs.exported"
		exportFmt = "csv"
	}
	s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
		ChannelID:    cctx.ChannelID,
		ActorUserID:  cctx.Principal.UserID,
		ActorHandle:  actorHandle,
		ActorIP:      s.ClientIPString(r),
		Action:       auditAction,
		ResourceType: "audit_log",
		ResourceID:   cctx.ChannelID,
		Status:       "ok",
		RequestID:    GetRequestID(r.Context()),
		Metadata: map[string]any{
			"export_format":   exportFmt,
			"filter_action":   filter.Action,
			"filter_actor":    filter.ActorUserID,
			"filter_resource": filter.ResourceType,
			"limit":           filter.Limit,
			"offset":          filter.Offset,
			"count":           len(items),
		},
	})

	if format == "csv" {
		csvBytes, cErr := RenderAuditCSV(items)
		if cErr != nil {
			WriteProblemDetails(w, r, cErr)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="selfhost-audit-logs.csv"`)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(csvBytes)
		return
	}

	chainStatus := AuditChainStatus{Valid: true}
	if strings.ToLower(strings.TrimSpace(r.URL.Query().Get("verify_chain"))) != "false" {
		if st, vErr := logger.VerifyChain(r.Context()); vErr == nil {
			chainStatus = st
		}
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"items":               items,
		"total":               total,
		"limit":               filter.Limit,
		"offset":              filter.Offset,
		"service_instance_id": logger.InstanceID(),
		"chain_valid":         chainStatus.Valid,
		"chain_checked_count": chainStatus.CheckedCount,
		"chain_broken_at_seq": chainStatus.BrokenAtSeq,
		"chain_broken_reason": chainStatus.BrokenReason,
	})
}

func registerAuditRoutes(mux *http.ServeMux, s *Server) {
	gov := s.ensureSecurityGovernance(context.Background())
	gov.auditRoutesOnce.Do(func() {
		mux.HandleFunc("GET /api/v1/admin/audit-logs", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			s.handleAdminAuditLogs(w, r, cctx, false)
		}))
		mux.HandleFunc("GET /api/v1/admin/audit-logs/export", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			s.handleAdminAuditLogs(w, r, cctx, true)
		}))
	})
}
