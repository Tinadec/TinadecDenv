package canvas

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

const latestCanvasSchemaVersion = 1

// Store provides SQLite and PostgreSQL dual-compatible persistence for multiplayer spatial canvases:
//   - canvas_boards
//   - canvas_objects
//   - canvas_comments
//   - canvas_ops
type Store struct {
	db         *sql.DB
	ownedDB    bool
	isPostgres bool
}

var canvasV1Migrations = []string{
	`CREATE TABLE IF NOT EXISTS canvas_schema_migrations (
		version INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		applied_at BIGINT NOT NULL
	);`,
	`CREATE TABLE IF NOT EXISTS canvas_boards (
		board_id TEXT PRIMARY KEY,
		owner_kind TEXT NOT NULL DEFAULT 'space',
		space_id TEXT NOT NULL,
		project_id TEXT NOT NULL DEFAULT '',
		channel_id TEXT NOT NULL DEFAULT '',
		title TEXT NOT NULL DEFAULT 'Untitled Board',
		owner_user_id TEXT NOT NULL DEFAULT '',
		source_node_id TEXT NOT NULL DEFAULT '',
		source_office_board_id TEXT NOT NULL DEFAULT '',
		sync_mode TEXT NOT NULL DEFAULT 'local',
		seq BIGINT NOT NULL DEFAULT 0,
		archived INTEGER NOT NULL DEFAULT 0,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_canvas_boards_space ON canvas_boards(space_id, archived, updated_at DESC);`,
	`CREATE INDEX IF NOT EXISTS idx_canvas_boards_project ON canvas_boards(project_id, archived, updated_at DESC);`,
	`CREATE INDEX IF NOT EXISTS idx_canvas_boards_office_src ON canvas_boards(source_node_id, source_office_board_id);`,
	`CREATE TABLE IF NOT EXISTS canvas_objects (
		board_id TEXT NOT NULL,
		object_id TEXT NOT NULL,
		kind TEXT NOT NULL DEFAULT 'sticky',
		parent_id TEXT,
		sort_key TEXT NOT NULL DEFAULT 'V',
		x DOUBLE PRECISION NOT NULL DEFAULT 0,
		y DOUBLE PRECISION NOT NULL DEFAULT 0,
		width DOUBLE PRECISION NOT NULL DEFAULT 220,
		height DOUBLE PRECISION NOT NULL DEFAULT 160,
		rotation DOUBLE PRECISION NOT NULL DEFAULT 0,
		props_json TEXT NOT NULL DEFAULT '{}',
		prop_timestamps_json TEXT NOT NULL DEFAULT '{}',
		deleted INTEGER NOT NULL DEFAULT 0,
		deleted_lamport BIGINT,
		deleted_writer_id TEXT,
		updated_at BIGINT NOT NULL,
		PRIMARY KEY (board_id, object_id),
		FOREIGN KEY (board_id) REFERENCES canvas_boards(board_id) ON DELETE CASCADE
	);`,
	`CREATE INDEX IF NOT EXISTS idx_canvas_objects_board_parent ON canvas_objects(board_id, parent_id, sort_key);`,
	`CREATE TABLE IF NOT EXISTS canvas_comments (
		pin_id TEXT PRIMARY KEY,
		board_id TEXT NOT NULL,
		object_id TEXT,
		x DOUBLE PRECISION NOT NULL DEFAULT 0,
		y DOUBLE PRECISION NOT NULL DEFAULT 0,
		author_id TEXT NOT NULL DEFAULT 'owner',
		author_name TEXT NOT NULL DEFAULT 'User',
		author_kind TEXT NOT NULL DEFAULT 'human',
		body TEXT NOT NULL,
		mentions_json TEXT NOT NULL DEFAULT '[]',
		replies_json TEXT NOT NULL DEFAULT '[]',
		resolved INTEGER NOT NULL DEFAULT 0,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL,
		FOREIGN KEY (board_id) REFERENCES canvas_boards(board_id) ON DELETE CASCADE
	);`,
	`CREATE INDEX IF NOT EXISTS idx_canvas_comments_board ON canvas_comments(board_id, created_at ASC);`,
	`CREATE TABLE IF NOT EXISTS canvas_ops (
		board_id TEXT NOT NULL,
		seq BIGINT NOT NULL,
		client_id TEXT NOT NULL,
		actor_kind TEXT NOT NULL DEFAULT 'human',
		ops_json TEXT NOT NULL DEFAULT '[]',
		accepted_op_ids_json TEXT NOT NULL DEFAULT '[]',
		created_at BIGINT NOT NULL,
		PRIMARY KEY (board_id, seq),
		FOREIGN KEY (board_id) REFERENCES canvas_boards(board_id) ON DELETE CASCADE
	);`,
	`CREATE INDEX IF NOT EXISTS idx_canvas_ops_board_seq ON canvas_ops(board_id, seq ASC);`,
}

// BuildPGSchemaSQL returns the idempotent PostgreSQL DDL statements for the canvas tables.
func BuildPGSchemaSQL() []string {
	out := make([]string, len(canvasV1Migrations))
	copy(out, canvasV1Migrations)
	return out
}

// NewStoreFromDB creates a canvas Store backed by an existing SQLite *sql.DB.
func NewStoreFromDB(ctx context.Context, db *sql.DB) (*Store, error) {
	if db == nil {
		return nil, errors.New("canvas: nil *sql.DB")
	}
	s := &Store{db: db, ownedDB: false, isPostgres: false}
	if err := s.Migrate(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// NewStoreFromPGPool creates a canvas Store backed by a PostgreSQL *pgxpool.Pool.
func NewStoreFromPGPool(ctx context.Context, pool *pgxpool.Pool) (*Store, error) {
	if pool == nil {
		return nil, errors.New("canvas: nil *pgxpool.Pool")
	}
	db := stdlib.OpenDBFromPool(pool)
	s := &Store{db: db, ownedDB: true, isPostgres: true}
	if err := s.Migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// OpenSQLiteStore opens a dedicated SQLite database for standalone runs and tests.
func OpenSQLiteStore(ctx context.Context, pathOrDSN string) (*Store, error) {
	if !strings.HasPrefix(pathOrDSN, "file:") && pathOrDSN != ":memory:" {
		if dir := filepath.Dir(pathOrDSN); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("canvas: mkdir: %w", err)
			}
		}
	}
	dsn := buildSQLiteDSN(pathOrDSN)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("canvas: open sqlite: %w", err)
	}
	if pathOrDSN == ":memory:" || strings.Contains(pathOrDSN, "mode=memory") {
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
	} else {
		db.SetMaxOpenConns(4)
		db.SetMaxIdleConns(2)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("canvas: ping sqlite: %w", err)
	}
	s := &Store{db: db, ownedDB: true, isPostgres: false}
	if err := s.Migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func buildSQLiteDSN(pathOrDSN string) string {
	pragmas := []string{
		"journal_mode(WAL)",
		"synchronous(NORMAL)",
		"foreign_keys(1)",
		"busy_timeout(5000)",
	}
	if strings.HasPrefix(pathOrDSN, "file:") {
		if strings.Contains(pathOrDSN, "_pragma=") {
			return pathOrDSN
		}
		sep := "?"
		if strings.Contains(pathOrDSN, "?") {
			sep = "&"
		}
		var b strings.Builder
		b.WriteString(pathOrDSN)
		for i, p := range pragmas {
			if i == 0 {
				b.WriteString(sep)
			} else {
				b.WriteByte('&')
			}
			b.WriteString("_pragma=")
			b.WriteString(url.QueryEscape(p))
		}
		return b.String()
	}
	if pathOrDSN == ":memory:" {
		return "file:" + newCanvasID("canvas_mem_") + "?mode=memory&cache=shared&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	}
	q := url.Values{}
	for _, p := range pragmas {
		q.Add("_pragma", p)
	}
	return pathOrDSN + "?" + q.Encode()
}

// Close closes the underlying database if owned by the Store.
func (s *Store) Close() error {
	if s == nil || !s.ownedDB || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// q converts `?` placeholders to PostgreSQL `$1, $2, ...` when running against Postgres.
func (s *Store) q(query string) string {
	if !s.isPostgres {
		return query
	}
	return convertPlaceholdersToPG(query)
}

func convertPlaceholdersToPG(query string) string {
	var b strings.Builder
	b.Grow(len(query) + 16)
	idx := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(idx))
			idx++
		} else {
			b.WriteByte(query[i])
		}
	}
	return b.String()
}

// Migrate applies idempotent DDL for canvas_boards, canvas_objects, canvas_comments, and canvas_ops.
func (s *Store) Migrate(ctx context.Context) error {
	nowMs := time.Now().UnixMilli()
	for _, stmt := range canvasV1Migrations {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("canvas: migrate v1 failed: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO canvas_schema_migrations (version, name, applied_at)
		VALUES (?, ?, ?)
		ON CONFLICT(version) DO NOTHING`),
		latestCanvasSchemaVersion, "001_canvas_boards_objects_comments_ops", nowMs,
	); err != nil {
		return fmt.Errorf("canvas: record migration v1 failed: %w", err)
	}
	return nil
}

// SchemaVersion returns the highest applied canvas migration version.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var v sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(version) FROM canvas_schema_migrations`).Scan(&v); err != nil {
		return 0, err
	}
	if !v.Valid {
		return 0, nil
	}
	return int(v.Int64), nil
}

const boardSelectCols = `board_id, owner_kind, space_id, project_id, channel_id, title, owner_user_id, source_node_id, source_office_board_id, sync_mode, seq, archived, created_at, updated_at`

// UpsertBoard inserts or updates a board header record.
func (s *Store) UpsertBoard(ctx context.Context, rec BoardRecord) error {
	archived := 0
	if rec.Archived {
		archived = 1
	}
	ownerKind := NormalizeOwnerKind(rec.OwnerKind, rec.ProjectID, rec.ChannelID)
	_, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO canvas_boards (
			board_id, owner_kind, space_id, project_id, channel_id, title, owner_user_id,
			source_node_id, source_office_board_id, sync_mode, seq, archived, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(board_id) DO UPDATE SET
			owner_kind = excluded.owner_kind,
			space_id = excluded.space_id,
			project_id = excluded.project_id,
			channel_id = excluded.channel_id,
			title = excluded.title,
			owner_user_id = excluded.owner_user_id,
			source_node_id = excluded.source_node_id,
			source_office_board_id = excluded.source_office_board_id,
			sync_mode = excluded.sync_mode,
			seq = excluded.seq,
			archived = excluded.archived,
			updated_at = excluded.updated_at`),
		rec.BoardID, ownerKind, rec.SpaceID, rec.ProjectID, rec.ChannelID, rec.Title, rec.OwnerUserID,
		rec.SourceNodeID, rec.SourceOfficeBoardID, NormalizeSyncMode(rec.SyncMode),
		rec.Seq, archived, rec.CreatedAtUnixMs, rec.UpdatedAtUnixMs,
	)
	return err
}

// GetBoard fetches a board header by board_id.
func (s *Store) GetBoard(ctx context.Context, boardID string) (BoardRecord, error) {
	row := s.db.QueryRowContext(ctx, s.q(`SELECT `+boardSelectCols+` FROM canvas_boards WHERE board_id = ?`), boardID)
	rec, err := scanBoardRecord(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return BoardRecord{}, ErrBoardNotFound
	}
	return rec, err
}

// FindBoardByOfficeSource looks up a board published from a specific Office node & personal board ID.
func (s *Store) FindBoardByOfficeSource(ctx context.Context, sourceNodeID, sourceOfficeBoardID string) (BoardRecord, error) {
	row := s.db.QueryRowContext(ctx, s.q(`
		SELECT `+boardSelectCols+` FROM canvas_boards
		WHERE source_node_id = ? AND source_office_board_id = ?
		ORDER BY updated_at DESC LIMIT 1`),
		sourceNodeID, sourceOfficeBoardID,
	)
	rec, err := scanBoardRecord(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return BoardRecord{}, ErrBoardNotFound
	}
	return rec, err
}

// ListBoards lists boards filtered by spaceID and/or projectID.
func (s *Store) ListBoards(ctx context.Context, spaceID, projectID string, includeArchived bool) ([]BoardRecord, error) {
	var conds []string
	var args []any
	if strings.TrimSpace(spaceID) != "" {
		conds = append(conds, "space_id = ?")
		args = append(args, strings.TrimSpace(spaceID))
	}
	if strings.TrimSpace(projectID) != "" {
		conds = append(conds, "project_id = ?")
		args = append(args, strings.TrimSpace(projectID))
	}
	if !includeArchived {
		conds = append(conds, "archived = 0")
	}
	query := "SELECT " + boardSelectCols + " FROM canvas_boards"
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY updated_at DESC, board_id ASC"

	rows, err := s.db.QueryContext(ctx, s.q(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]BoardRecord, 0)
	for rows.Next() {
		rec, err := scanBoardRecord(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func scanBoardRecord(scan func(dest ...any) error) (BoardRecord, error) {
	var rec BoardRecord
	var archived int
	if err := scan(
		&rec.BoardID, &rec.OwnerKind, &rec.SpaceID, &rec.ProjectID, &rec.ChannelID, &rec.Title,
		&rec.OwnerUserID, &rec.SourceNodeID, &rec.SourceOfficeBoardID,
		&rec.SyncMode, &rec.Seq, &archived, &rec.CreatedAtUnixMs, &rec.UpdatedAtUnixMs,
	); err != nil {
		return BoardRecord{}, err
	}
	rec.Archived = archived != 0
	return rec, nil
}

// LoadBoardState loads all persisted objects and comments for boardID.
func (s *Store) LoadBoardState(ctx context.Context, boardID string) (BoardRecord, map[string]*BoardObject, map[string]CommentPin, error) {
	board, err := s.GetBoard(ctx, boardID)
	if err != nil {
		return BoardRecord{}, nil, nil, err
	}

	objects := make(map[string]*BoardObject)
	objRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT object_id, kind, parent_id, sort_key, x, y, width, height, rotation,
		       props_json, prop_timestamps_json, deleted, deleted_lamport, deleted_writer_id, updated_at
		FROM canvas_objects
		WHERE board_id = ?`), boardID)
	if err != nil {
		return BoardRecord{}, nil, nil, err
	}
	defer objRows.Close()

	for objRows.Next() {
		var (
			objID, kind, sortKey, propsJSON, tsJSON string
			parentID, delWriter                     sql.NullString
			x, y, w, h, rot                         float64
			deletedInt                              int
			delLamport                              sql.NullInt64
			updatedAt                               int64
		)
		if err := objRows.Scan(
			&objID, &kind, &parentID, &sortKey, &x, &y, &w, &h, &rot,
			&propsJSON, &tsJSON, &deletedInt, &delLamport, &delWriter, &updatedAt,
		); err != nil {
			return BoardRecord{}, nil, nil, err
		}
		if !IsAllowedObjectKind(kind) {
			kind = KindSticky
		}
		if strings.TrimSpace(sortKey) == "" {
			sortKey = "V"
		}
		var parentPtr *string
		if parentID.Valid && strings.TrimSpace(parentID.String) != "" {
			v := parentID.String
			parentPtr = &v
		}
		var delTs *LwwTimestamp
		if delLamport.Valid {
			delTs = &LwwTimestamp{
				Lamport:  delLamport.Int64,
				WriterID: delWriter.String,
			}
		}
		props := make(map[string]json.RawMessage)
		_ = json.Unmarshal([]byte(propsJSON), &props)
		if props == nil {
			props = make(map[string]json.RawMessage)
		}
		propTs := make(map[string]LwwTimestamp)
		_ = json.Unmarshal([]byte(tsJSON), &propTs)
		if propTs == nil {
			propTs = make(map[string]LwwTimestamp)
		}
		objects[objID] = &BoardObject{
			ID:              objID,
			Kind:            kind,
			ParentID:        parentPtr,
			SortKey:         sortKey,
			X:               x,
			Y:               y,
			Width:           w,
			Height:          h,
			Rotation:        rot,
			Props:           props,
			PropTimestamps:  propTs,
			Deleted:         deletedInt != 0,
			DeletedTs:       delTs,
			UpdatedAtUnixMs: updatedAt,
		}
	}
	if err := objRows.Err(); err != nil {
		return BoardRecord{}, nil, nil, err
	}

	comments := make(map[string]CommentPin)
	cmtRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT pin_id, board_id, object_id, x, y, author_id, author_name, author_kind,
		       body, mentions_json, replies_json, resolved, created_at, updated_at
		FROM canvas_comments
		WHERE board_id = ?`), boardID)
	if err != nil {
		return BoardRecord{}, nil, nil, err
	}
	defer cmtRows.Close()

	for cmtRows.Next() {
		var (
			pin                              CommentPin
			objID                            sql.NullString
			mentionsJSON, repliesJSON        string
			resolvedInt                      int
		)
		if err := cmtRows.Scan(
			&pin.PinID, &pin.BoardID, &objID, &pin.X, &pin.Y,
			&pin.AuthorID, &pin.AuthorName, &pin.AuthorKind,
			&pin.Body, &mentionsJSON, &repliesJSON, &resolvedInt,
			&pin.CreatedAtUnixMs, &pin.UpdatedAtUnixMs,
		); err != nil {
			return BoardRecord{}, nil, nil, err
		}
		if objID.Valid && strings.TrimSpace(objID.String) != "" {
			v := objID.String
			pin.ObjectID = &v
		}
		pin.Resolved = resolvedInt != 0
		_ = json.Unmarshal([]byte(mentionsJSON), &pin.Mentions)
		if pin.Mentions == nil {
			pin.Mentions = []string{}
		}
		_ = json.Unmarshal([]byte(repliesJSON), &pin.Replies)
		if pin.Replies == nil {
			pin.Replies = []CommentReply{}
		}
		comments[pin.PinID] = pin
	}
	if err := cmtRows.Err(); err != nil {
		return BoardRecord{}, nil, nil, err
	}

	return board, objects, comments, nil
}

// PersistOpsBatch atomically persists dirty objects, appends the op-log entry to `canvas_ops`,
// and advances `canvas_boards.seq` inside a single SQL transaction.
func (s *Store) PersistOpsBatch(ctx context.Context, board BoardRecord, dirtyObjects []*BoardObject, opEntry OpLogEntry) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := upsertBoardTx(ctx, tx, s.q, board); err != nil {
		return err
	}

	for _, obj := range dirtyObjects {
		if obj == nil {
			continue
		}
		propsBytes, err := json.Marshal(obj.Props)
		if err != nil {
			return err
		}
		tsBytes, err := json.Marshal(obj.PropTimestamps)
		if err != nil {
			return err
		}
		var parentVal any
		if obj.ParentID != nil && *obj.ParentID != "" {
			parentVal = *obj.ParentID
		}
		var delLamport any
		var delWriter any
		if obj.DeletedTs != nil {
			delLamport = obj.DeletedTs.Lamport
			delWriter = obj.DeletedTs.WriterID
		}
		deletedInt := 0
		if obj.Deleted {
			deletedInt = 1
		}

		if _, err := tx.ExecContext(ctx, s.q(`
			INSERT INTO canvas_objects (
				board_id, object_id, kind, parent_id, sort_key, x, y, width, height, rotation,
				props_json, prop_timestamps_json, deleted, deleted_lamport, deleted_writer_id, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(board_id, object_id) DO UPDATE SET
				kind = excluded.kind,
				parent_id = excluded.parent_id,
				sort_key = excluded.sort_key,
				x = excluded.x,
				y = excluded.y,
				width = excluded.width,
				height = excluded.height,
				rotation = excluded.rotation,
				props_json = excluded.props_json,
				prop_timestamps_json = excluded.prop_timestamps_json,
				deleted = excluded.deleted,
				deleted_lamport = excluded.deleted_lamport,
				deleted_writer_id = excluded.deleted_writer_id,
				updated_at = excluded.updated_at`),
			board.BoardID, obj.ID, obj.Kind, parentVal, obj.SortKey,
			obj.X, obj.Y, obj.Width, obj.Height, obj.Rotation,
			string(propsBytes), string(tsBytes), deletedInt, delLamport, delWriter, obj.UpdatedAtUnixMs,
		); err != nil {
			return err
		}
	}

	opsBytes, err := json.Marshal(opEntry.Ops)
	if err != nil {
		return err
	}
	accBytes, err := json.Marshal(opEntry.AcceptedOpIDs)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, s.q(`
		INSERT INTO canvas_ops (board_id, seq, client_id, actor_kind, ops_json, accepted_op_ids_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(board_id, seq) DO UPDATE SET
			client_id = excluded.client_id,
			actor_kind = excluded.actor_kind,
			ops_json = excluded.ops_json,
			accepted_op_ids_json = excluded.accepted_op_ids_json,
			created_at = excluded.created_at`),
		opEntry.BoardID, opEntry.Seq, opEntry.ClientID, opEntry.ActorKind,
		string(opsBytes), string(accBytes), opEntry.CreatedAtUnixMs,
	); err != nil {
		return err
	}

	return tx.Commit()
}

// PersistCommentUpsert atomically saves a comment pin and updates board seq.
func (s *Store) PersistCommentUpsert(ctx context.Context, board BoardRecord, pin CommentPin) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := upsertBoardTx(ctx, tx, s.q, board); err != nil {
		return err
	}

	mentionsBytes, err := json.Marshal(pin.Mentions)
	if err != nil {
		return err
	}
	repliesBytes, err := json.Marshal(pin.Replies)
	if err != nil {
		return err
	}
	var objVal any
	if pin.ObjectID != nil && *pin.ObjectID != "" {
		objVal = *pin.ObjectID
	}
	resolvedInt := 0
	if pin.Resolved {
		resolvedInt = 1
	}

	if _, err := tx.ExecContext(ctx, s.q(`
		INSERT INTO canvas_comments (
			pin_id, board_id, object_id, x, y, author_id, author_name, author_kind,
			body, mentions_json, replies_json, resolved, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(pin_id) DO UPDATE SET
			board_id = excluded.board_id,
			object_id = excluded.object_id,
			x = excluded.x,
			y = excluded.y,
			author_id = excluded.author_id,
			author_name = excluded.author_name,
			author_kind = excluded.author_kind,
			body = excluded.body,
			mentions_json = excluded.mentions_json,
			replies_json = excluded.replies_json,
			resolved = excluded.resolved,
			updated_at = excluded.updated_at`),
		pin.PinID, pin.BoardID, objVal, pin.X, pin.Y,
		pin.AuthorID, pin.AuthorName, pin.AuthorKind,
		pin.Body, string(mentionsBytes), string(repliesBytes), resolvedInt,
		pin.CreatedAtUnixMs, pin.UpdatedAtUnixMs,
	); err != nil {
		return err
	}

	return tx.Commit()
}

// PersistCommentDelete atomically deletes a comment pin and updates board seq.
func (s *Store) PersistCommentDelete(ctx context.Context, board BoardRecord, pinID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, s.q(`DELETE FROM canvas_comments WHERE board_id = ? AND pin_id = ?`), board.BoardID, pinID); err != nil {
		return err
	}
	if err := upsertBoardTx(ctx, tx, s.q, board); err != nil {
		return err
	}
	return tx.Commit()
}

// ListOpsSince returns op-log entries for boardID with seq > sinceSeq ordered by seq ASC.
func (s *Store) ListOpsSince(ctx context.Context, boardID string, sinceSeq int64, limit int) ([]OpLogEntry, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT board_id, seq, client_id, actor_kind, ops_json, accepted_op_ids_json, created_at
		FROM canvas_ops
		WHERE board_id = ? AND seq > ?
		ORDER BY seq ASC
		LIMIT ?`),
		boardID, sinceSeq, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]OpLogEntry, 0)
	for rows.Next() {
		var (
			entry             OpLogEntry
			opsJSON, accJSON  string
		)
		if err := rows.Scan(&entry.BoardID, &entry.Seq, &entry.ClientID, &entry.ActorKind, &opsJSON, &accJSON, &entry.CreatedAtUnixMs); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(opsJSON), &entry.Ops)
		if entry.Ops == nil {
			entry.Ops = []PropertyOp{}
		}
		_ = json.Unmarshal([]byte(accJSON), &entry.AcceptedOpIDs)
		if entry.AcceptedOpIDs == nil {
			entry.AcceptedOpIDs = []string{}
		}
		out = append(out, entry)
	}
	return out, rows.Err()
}

func upsertBoardTx(ctx context.Context, tx *sql.Tx, q func(string) string, rec BoardRecord) error {
	archived := 0
	if rec.Archived {
		archived = 1
	}
	ownerKind := NormalizeOwnerKind(rec.OwnerKind, rec.ProjectID, rec.ChannelID)
	_, err := tx.ExecContext(ctx, q(`
		INSERT INTO canvas_boards (
			board_id, owner_kind, space_id, project_id, channel_id, title, owner_user_id,
			source_node_id, source_office_board_id, sync_mode, seq, archived, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(board_id) DO UPDATE SET
			owner_kind = excluded.owner_kind,
			space_id = excluded.space_id,
			project_id = excluded.project_id,
			channel_id = excluded.channel_id,
			title = excluded.title,
			owner_user_id = excluded.owner_user_id,
			source_node_id = excluded.source_node_id,
			source_office_board_id = excluded.source_office_board_id,
			sync_mode = excluded.sync_mode,
			seq = excluded.seq,
			archived = excluded.archived,
			updated_at = excluded.updated_at`),
		rec.BoardID, ownerKind, rec.SpaceID, rec.ProjectID, rec.ChannelID, rec.Title, rec.OwnerUserID,
		rec.SourceNodeID, rec.SourceOfficeBoardID, NormalizeSyncMode(rec.SyncMode),
		rec.Seq, archived, rec.CreatedAtUnixMs, rec.UpdatedAtUnixMs,
	)
	return err
}
