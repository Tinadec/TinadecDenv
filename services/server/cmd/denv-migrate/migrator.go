package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "modernc.org/sqlite"
)

// TargetBackend abstracts the destination database (PostgreSQL in production, SQLite adapter in unit tests).
type TargetBackend interface {
	Dialect() string // "postgres" or "sqlite"
	TableExists(ctx context.Context, table string) (bool, error)
	TableColumns(ctx context.Context, table string) (map[string]string, error)
	InsertBatch(ctx context.Context, table string, columns []string, pkColumns []string, rows [][]any) (int64, error)
	CountRows(ctx context.Context, table string) (int64, error)
	QueryAllRows(ctx context.Context, query string, args ...any) ([][]any, error)
	Exec(ctx context.Context, query string, args ...any) error
}

// PGTargetBackend executes migration writes and verification against PostgreSQL via pgxpool.
type PGTargetBackend struct {
	pool *pgxpool.Pool
}

func NewPGTargetBackend(pool *pgxpool.Pool) *PGTargetBackend {
	return &PGTargetBackend{pool: pool}
}

func (b *PGTargetBackend) Dialect() string { return "postgres" }

func (b *PGTargetBackend) TableExists(ctx context.Context, table string) (bool, error) {
	var exists bool
	err := b.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.tables
			WHERE table_schema = 'public' AND table_name = $1
		)`, table).Scan(&exists)
	return exists, err
}

func (b *PGTargetBackend) TableColumns(ctx context.Context, table string) (map[string]string, error) {
	rows, err := b.pool.Query(ctx, `
		SELECT column_name, data_type
		FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = $1`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := make(map[string]string)
	for rows.Next() {
		var name, dtype string
		if err := rows.Scan(&name, &dtype); err != nil {
			return nil, err
		}
		cols[name] = dtype
	}
	return cols, rows.Err()
}

func (b *PGTargetBackend) InsertBatch(ctx context.Context, table string, columns []string, pkColumns []string, rows [][]any) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := b.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	placeholders := make([]string, len(columns))
	for i := range columns {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
	}
	stmt := fmt.Sprintf(
		"INSERT INTO %s (%s) VALUES (%s) ON CONFLICT (%s) DO NOTHING",
		quoteIdent(table),
		joinIdents(columns),
		strings.Join(placeholders, ", "),
		joinIdents(pkColumns),
	)
	var inserted int64
	for _, row := range rows {
		tag, err := tx.Exec(ctx, stmt, row...)
		if err != nil {
			return 0, fmt.Errorf("pg insert %s: %w", table, err)
		}
		inserted += tag.RowsAffected()
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return inserted, nil
}

func (b *PGTargetBackend) CountRows(ctx context.Context, table string) (int64, error) {
	var n int64
	err := b.pool.QueryRow(ctx, "SELECT COUNT(*) FROM "+quoteIdent(table)).Scan(&n)
	return n, err
}

func (b *PGTargetBackend) QueryAllRows(ctx context.Context, query string, args ...any) ([][]any, error) {
	rows, err := b.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([][]any, 0)
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		cp := make([]any, len(vals))
		copy(cp, vals)
		out = append(out, cp)
	}
	return out, rows.Err()
}

func (b *PGTargetBackend) Exec(ctx context.Context, query string, args ...any) error {
	_, err := b.pool.Exec(ctx, query, args...)
	return err
}

// SQLiteTargetBackend allows full deterministic end-to-end migration & verification testing without external PG.
type SQLiteTargetBackend struct {
	db *sql.DB
}

func NewSQLiteTargetBackend(db *sql.DB) *SQLiteTargetBackend {
	return &SQLiteTargetBackend{db: db}
}

func (b *SQLiteTargetBackend) Dialect() string { return "sqlite" }

func (b *SQLiteTargetBackend) TableExists(ctx context.Context, table string) (bool, error) {
	var name string
	err := b.db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && name == table, err
}

func (b *SQLiteTargetBackend) TableColumns(ctx context.Context, table string) (map[string]string, error) {
	return sqliteTableColumns(ctx, b.db, table)
}

func (b *SQLiteTargetBackend) InsertBatch(ctx context.Context, table string, columns []string, pkColumns []string, rows [][]any) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	placeholders := make([]string, len(columns))
	for i := range columns {
		placeholders[i] = "?"
	}
	stmt := fmt.Sprintf(
		"INSERT INTO %s (%s) VALUES (%s) ON CONFLICT (%s) DO NOTHING",
		quoteIdent(table),
		joinIdents(columns),
		strings.Join(placeholders, ", "),
		joinIdents(pkColumns),
	)
	prep, err := tx.PrepareContext(ctx, stmt)
	if err != nil {
		return 0, fmt.Errorf("sqlite target prepare %s: %w", table, err)
	}
	defer prep.Close()

	var inserted int64
	for _, row := range rows {
		res, err := prep.ExecContext(ctx, row...)
		if err != nil {
			return 0, fmt.Errorf("sqlite target insert %s: %w", table, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			inserted += n
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return inserted, nil
}

func (b *SQLiteTargetBackend) CountRows(ctx context.Context, table string) (int64, error) {
	var n int64
	err := b.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+quoteIdent(table)).Scan(&n)
	return n, err
}

func (b *SQLiteTargetBackend) QueryAllRows(ctx context.Context, query string, args ...any) ([][]any, error) {
	return queryAllSQLiteRows(ctx, b.db, query, args...)
}

func (b *SQLiteTargetBackend) Exec(ctx context.Context, query string, args ...any) error {
	_, err := b.db.ExecContext(ctx, query, args...)
	return err
}

// Checkpoint records resumable migration progress atomically on disk.
type Checkpoint struct {
	ManifestVersion int               `json:"manifest_version"`
	CompletedTables []string          `json:"completed_tables"`
	CurrentTable    string            `json:"current_table,omitempty"`
	LastPKValues    []string          `json:"last_pk_values,omitempty"`
	RowsMigrated    map[string]int64  `json:"rows_migrated"`
	StartedAt       int64             `json:"started_at"`
	UpdatedAt       int64             `json:"updated_at"`
}

func loadCheckpoint(p string) (*Checkpoint, error) {
	if strings.TrimSpace(p) == "" {
		return &Checkpoint{
			ManifestVersion: SchemaManifestVersion,
			RowsMigrated:    make(map[string]int64),
			StartedAt:       time.Now().UnixMilli(),
		}, nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Checkpoint{
				ManifestVersion: SchemaManifestVersion,
				RowsMigrated:    make(map[string]int64),
				StartedAt:       time.Now().UnixMilli(),
			}, nil
		}
		return nil, err
	}
	var cp Checkpoint
	if err := json.Unmarshal(raw, &cp); err != nil {
		return nil, fmt.Errorf("migrate: corrupt checkpoint %s: %w", p, err)
	}
	if cp.RowsMigrated == nil {
		cp.RowsMigrated = make(map[string]int64)
	}
	return &cp, nil
}

func saveCheckpointAtomic(p string, cp *Checkpoint) error {
	if strings.TrimSpace(p) == "" {
		return nil
	}
	cp.UpdatedAt = time.Now().UnixMilli()
	raw, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, p)
}

// MigrateOptions configures a resumable SQLite -> Target migration run.
type MigrateOptions struct {
	Manifest       []TableSpec
	BatchSize      int
	CheckpointPath string
	BlobsDir       string
	SampleStride   int
	RebuildFTS     bool
	// AfterBatchHook is an optional test hook invoked after each committed batch + checkpoint save
	// (return a non-nil error to simulate mid-migration crash and test resume idempotency).
	AfterBatchHook func(table string, batchIndex int) error
}

// TableVerification captures deep verification results for a single migrated table.
type TableVerification struct {
	SQLiteTable      string `json:"sqlite_table"`
	PGTable          string `json:"pg_table"`
	SourceRowCount   int64  `json:"source_row_count"`
	TargetRowCount   int64  `json:"target_row_count"`
	PKDigestMatch    bool   `json:"pk_digest_match"`
	SampleHashMatch  bool   `json:"sample_hash_match"`
	SampledRows      int    `json:"sampled_rows"`
	SkippedOptional  bool   `json:"skipped_optional,omitempty"`
}

// VerificationReport summarizes all post-migration consistency checks.
type VerificationReport struct {
	OK                     bool                `json:"ok"`
	ManifestVersion        int                 `json:"manifest_version"`
	SchemaDrifts           []string            `json:"schema_drifts"`
	Tables                 []TableVerification `json:"tables"`
	FKOrphanCounts         map[string]int64    `json:"fk_orphan_counts"`
	SeqMonotonicityErrors  []string            `json:"seq_monotonicity_errors"`
	ClientMsgIDDuplicates  []string            `json:"client_msg_id_duplicates"`
	BlobCheckedCount       int                 `json:"blob_checked_count"`
	BlobErrors             []string            `json:"blob_errors"`
	FTSRebuilt             bool                `json:"fts_rebuilt"`
	FTSRebuildStatements   []string            `json:"fts_rebuild_statements,omitempty"`
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func joinIdents(cols []string) string {
	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = quoteIdent(c)
	}
	return strings.Join(quoted, ", ")
}

func sqliteTableExists(ctx context.Context, db *sql.DB, table string) (bool, error) {
	var name string
	err := db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && name == table, err
}

func sqliteTableColumns(ctx context.Context, db *sql.DB, table string) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+quoteIdent(table)+")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := make(map[string]string)
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[name] = ctype
	}
	return cols, rows.Err()
}

func queryAllSQLiteRows(ctx context.Context, db *sql.DB, query string, args ...any) ([][]any, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := make([][]any, 0)
	for rows.Next() {
		raw := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		for i, v := range raw {
			if b, ok := v.([]byte); ok {
				raw[i] = string(b)
			}
		}
		out = append(out, raw)
	}
	return out, rows.Err()
}

// ValidateSchemaManifest compares SQLite and Target schemas against the canonical Schema Manifest.
func ValidateSchemaManifest(ctx context.Context, src *sql.DB, dst TargetBackend, manifest []TableSpec) ([]string, error) {
	if err := ValidateTopologicalOrder(manifest); err != nil {
		return []string{err.Error()}, nil
	}
	drifts := make([]string, 0)
	for _, spec := range manifest {
		srcExists, err := sqliteTableExists(ctx, src, spec.SQLiteTable)
		if err != nil {
			return nil, err
		}
		dstExists, err := dst.TableExists(ctx, spec.PGTable)
		if err != nil {
			return nil, err
		}
		if !srcExists && !dstExists && spec.Optional {
			continue
		}
		if !srcExists {
			if spec.Optional {
				continue
			}
			drifts = append(drifts, fmt.Sprintf("sqlite missing required table %q", spec.SQLiteTable))
			continue
		}
		if !dstExists {
			drifts = append(drifts, fmt.Sprintf("target missing table %q (for sqlite %q)", spec.PGTable, spec.SQLiteTable))
			continue
		}
		srcCols, err := sqliteTableColumns(ctx, src, spec.SQLiteTable)
		if err != nil {
			return nil, err
		}
		dstCols, err := dst.TableColumns(ctx, spec.PGTable)
		if err != nil {
			return nil, err
		}
		for _, col := range spec.RequiredColumns {
			sType, sOK := srcCols[col.Name]
			if !sOK {
				drifts = append(drifts, fmt.Sprintf("sqlite table %q missing required column %q", spec.SQLiteTable, col.Name))
			} else if !isCompatibleColumnType(sType, col.Type) {
				drifts = append(drifts, fmt.Sprintf("sqlite table %q column %q incompatible type %q (want %s)", spec.SQLiteTable, col.Name, sType, col.Type))
			}
			dType, dOK := dstCols[col.Name]
			if !dOK {
				drifts = append(drifts, fmt.Sprintf("target table %q missing required column %q", spec.PGTable, col.Name))
			} else if !isCompatibleColumnType(dType, col.Type) {
				drifts = append(drifts, fmt.Sprintf("target table %q column %q incompatible type %q (want %s)", spec.PGTable, col.Name, dType, col.Type))
			}
		}
		for _, pk := range spec.PKColumns {
			if _, ok := srcCols[pk]; !ok {
				drifts = append(drifts, fmt.Sprintf("sqlite table %q missing PK column %q", spec.SQLiteTable, pk))
			}
			if _, ok := dstCols[pk]; !ok {
				drifts = append(drifts, fmt.Sprintf("target table %q missing PK column %q", spec.PGTable, pk))
			}
		}
	}
	return drifts, nil
}

func commonColumnsSorted(srcCols, dstCols map[string]string, pkCols []string) []string {
	common := make([]string, 0, len(srcCols))
	for name := range srcCols {
		if _, ok := dstCols[name]; ok {
			common = append(common, name)
		}
	}
	sort.Strings(common)
	// Ensure PK columns are always included.
	for _, pk := range pkCols {
		if !slices.Contains(common, pk) {
			common = append(common, pk)
		}
	}
	return common
}

func convertCellForTarget(val any, isBool bool, dialect string) any {
	if val == nil {
		return nil
	}
	if isBool && dialect == "postgres" {
		switch v := val.(type) {
		case bool:
			return v
		case int64:
			return v != 0
		case int:
			return v != 0
		case string:
			return v == "1" || strings.EqualFold(v, "true")
		}
	}
	return val
}

func canonicalCellString(val any, isBool bool) string {
	if val == nil {
		return "<NULL>"
	}
	if isBool {
		switch v := val.(type) {
		case bool:
			if v {
				return "true"
			}
			return "false"
		case int64:
			if v != 0 {
				return "true"
			}
			return "false"
		case int:
			if v != 0 {
				return "true"
			}
			return "false"
		case string:
			if v == "1" || strings.EqualFold(v, "true") {
				return "true"
			}
			return "false"
		}
	}
	switch v := val.(type) {
	case string:
		return v
	case []byte:
		return string(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case int:
		return strconv.Itoa(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		if v {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprint(v)
	}
}

func buildKeysetWhereSQL(pkCols []string, lastPK []string) (string, []any) {
	if len(lastPK) == 0 || len(lastPK) != len(pkCols) {
		return "", nil
	}
	if len(pkCols) == 1 {
		return fmt.Sprintf("WHERE %s > ?", quoteIdent(pkCols[0])), []any{lastPK[0]}
	}
	// Lexicographical keyset comparison: (c1 > v1) OR (c1 = v1 AND c2 > v2) OR ...
	clauses := make([]string, 0, len(pkCols))
	args := make([]any, 0, len(pkCols)*(len(pkCols)+1)/2)
	for i := 0; i < len(pkCols); i++ {
		parts := make([]string, 0, i+1)
		for j := 0; j < i; j++ {
			parts = append(parts, fmt.Sprintf("%s = ?", quoteIdent(pkCols[j])))
			args = append(args, lastPK[j])
		}
		parts = append(parts, fmt.Sprintf("%s > ?", quoteIdent(pkCols[i])))
		args = append(args, lastPK[i])
		clauses = append(clauses, "("+strings.Join(parts, " AND ")+")")
	}
	return "WHERE " + strings.Join(clauses, " OR "), args
}

// RunMigration executes topological, PK-range batched, transactional, checkpoint-resumable migration.
func RunMigration(ctx context.Context, src *sql.DB, dst TargetBackend, opts MigrateOptions) (*Checkpoint, error) {
	manifest := opts.Manifest
	if len(manifest) == 0 {
		manifest = CanonicalSchemaManifest()
	}
	if err := ValidateTopologicalOrder(manifest); err != nil {
		return nil, err
	}
	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = 500
	}

	drifts, err := ValidateSchemaManifest(ctx, src, dst, manifest)
	if err != nil {
		return nil, err
	}
	if len(drifts) > 0 {
		return nil, fmt.Errorf("migrate: schema manifest drift detected (%d issues): %s", len(drifts), strings.Join(drifts, "; "))
	}

	cp, err := loadCheckpoint(opts.CheckpointPath)
	if err != nil {
		return nil, err
	}

	completedSet := make(map[string]bool, len(cp.CompletedTables))
	for _, t := range cp.CompletedTables {
		completedSet[t] = true
	}

	for _, spec := range manifest {
		if completedSet[spec.PGTable] {
			continue
		}
		srcExists, err := sqliteTableExists(ctx, src, spec.SQLiteTable)
		if err != nil {
			return cp, err
		}
		if !srcExists && spec.Optional {
			cp.CompletedTables = append(cp.CompletedTables, spec.PGTable)
			completedSet[spec.PGTable] = true
			if err := saveCheckpointAtomic(opts.CheckpointPath, cp); err != nil {
				return cp, err
			}
			continue
		}

		srcCols, err := sqliteTableColumns(ctx, src, spec.SQLiteTable)
		if err != nil {
			return cp, err
		}
		dstCols, err := dst.TableColumns(ctx, spec.PGTable)
		if err != nil {
			return cp, err
		}
		cols := commonColumnsSorted(srcCols, dstCols, spec.PKColumns)
		pkIndices := make([]int, len(spec.PKColumns))
		for i, pk := range spec.PKColumns {
			idx := slices.Index(cols, pk)
			if idx < 0 {
				return cp, fmt.Errorf("migrate: PK column %q not found in common columns for %s", pk, spec.PGTable)
			}
			pkIndices[i] = idx
		}

		var lastPK []string
		if cp.CurrentTable == spec.PGTable && len(cp.LastPKValues) == len(spec.PKColumns) {
			lastPK = append([]string(nil), cp.LastPKValues...)
		} else {
			cp.CurrentTable = spec.PGTable
			cp.LastPKValues = nil
		}

		orderClause := joinIdents(spec.PKColumns)
		batchIdx := 0
		for {
			whereSQL, args := buildKeysetWhereSQL(spec.PKColumns, lastPK)
			query := fmt.Sprintf("SELECT %s FROM %s %s ORDER BY %s LIMIT %d",
				joinIdents(cols), quoteIdent(spec.SQLiteTable), whereSQL, orderClause, batchSize)
			rawRows, err := queryAllSQLiteRows(ctx, src, query, args...)
			if err != nil {
				return cp, fmt.Errorf("migrate: read %s batch %d: %w", spec.SQLiteTable, batchIdx, err)
			}
			if len(rawRows) == 0 {
				break
			}

			converted := make([][]any, len(rawRows))
			for rIdx, row := range rawRows {
				outRow := make([]any, len(cols))
				for cIdx, colName := range cols {
					outRow[cIdx] = convertCellForTarget(row[cIdx], spec.BoolColumns[colName], dst.Dialect())
				}
				converted[rIdx] = outRow
			}

			inserted, err := dst.InsertBatch(ctx, spec.PGTable, cols, spec.PKColumns, converted)
			if err != nil {
				return cp, err
			}

			lastRow := rawRows[len(rawRows)-1]
			nextPK := make([]string, len(pkIndices))
			for i, colIdx := range pkIndices {
				nextPK[i] = canonicalCellString(lastRow[colIdx], false)
			}
			lastPK = nextPK
			cp.CurrentTable = spec.PGTable
			cp.LastPKValues = nextPK
			cp.RowsMigrated[spec.PGTable] += inserted
			if err := saveCheckpointAtomic(opts.CheckpointPath, cp); err != nil {
				return cp, err
			}

			batchIdx++
			if opts.AfterBatchHook != nil {
				if err := opts.AfterBatchHook(spec.PGTable, batchIdx); err != nil {
					return cp, err
				}
			}
			if len(rawRows) < batchSize {
				break
			}
		}

		cp.CompletedTables = append(cp.CompletedTables, spec.PGTable)
		cp.CurrentTable = ""
		cp.LastPKValues = nil
		completedSet[spec.PGTable] = true
		if err := saveCheckpointAtomic(opts.CheckpointPath, cp); err != nil {
			return cp, err
		}
	}

	return cp, nil
}

// VerifyMigration runs deep post-migration consistency verification:
// schema manifest parity, row counts, PK set SHA-256 digest, sampled content hashes,
// FK orphan counts, message seq monotonicity, client_msg_id uniqueness, blob manifest check,
// and optional PostgreSQL tsvector FTS rebuild.
func VerifyMigration(ctx context.Context, src *sql.DB, dst TargetBackend, opts MigrateOptions) (VerificationReport, error) {
	manifest := opts.Manifest
	if len(manifest) == 0 {
		manifest = CanonicalSchemaManifest()
	}
	stride := opts.SampleStride
	if stride <= 0 {
		stride = 10
	}

	report := VerificationReport{
		OK:                    true,
		ManifestVersion:       SchemaManifestVersion,
		SchemaDrifts:          []string{},
		Tables:                make([]TableVerification, 0, len(manifest)),
		FKOrphanCounts:        make(map[string]int64),
		SeqMonotonicityErrors: []string{},
		ClientMsgIDDuplicates: []string{},
		BlobErrors:            []string{},
	}

	drifts, err := ValidateSchemaManifest(ctx, src, dst, manifest)
	if err != nil {
		return report, err
	}
	report.SchemaDrifts = drifts
	if len(drifts) > 0 {
		report.OK = false
	}

	for _, spec := range manifest {
		srcExists, err := sqliteTableExists(ctx, src, spec.SQLiteTable)
		if err != nil {
			return report, err
		}
		dstExists, err := dst.TableExists(ctx, spec.PGTable)
		if err != nil {
			return report, err
		}
		if (!srcExists || !dstExists) && spec.Optional {
			report.Tables = append(report.Tables, TableVerification{
				SQLiteTable:     spec.SQLiteTable,
				PGTable:         spec.PGTable,
				PKDigestMatch:   true,
				SampleHashMatch: true,
				SkippedOptional: true,
			})
			continue
		}
		if !srcExists || !dstExists {
			report.OK = false
			continue
		}

		var srcCount int64
		if err := src.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+quoteIdent(spec.SQLiteTable)).Scan(&srcCount); err != nil {
			return report, err
		}
		dstCount, err := dst.CountRows(ctx, spec.PGTable)
		if err != nil {
			return report, err
		}

		srcCols, err := sqliteTableColumns(ctx, src, spec.SQLiteTable)
		if err != nil {
			return report, err
		}
		dstCols, err := dst.TableColumns(ctx, spec.PGTable)
		if err != nil {
			return report, err
		}
		cols := commonColumnsSorted(srcCols, dstCols, spec.PKColumns)
		orderSQL := joinIdents(spec.PKColumns)

		srcPKRows, err := queryAllSQLiteRows(ctx, src, fmt.Sprintf("SELECT %s FROM %s ORDER BY %s", orderSQL, quoteIdent(spec.SQLiteTable), orderSQL))
		if err != nil {
			return report, err
		}
		dstPKRows, err := dst.QueryAllRows(ctx, fmt.Sprintf("SELECT %s FROM %s ORDER BY %s", orderSQL, quoteIdent(spec.PGTable), orderSQL))
		if err != nil {
			return report, err
		}
		srcPKDigest := hashRowMatrix(srcPKRows, nil, nil)
		dstPKDigest := hashRowMatrix(dstPKRows, nil, nil)
		pkMatch := srcPKDigest == dstPKDigest

		// Deterministic sampled content hash (first, last, and every Nth row).
		srcAll, err := queryAllSQLiteRows(ctx, src, fmt.Sprintf("SELECT %s FROM %s ORDER BY %s", joinIdents(cols), quoteIdent(spec.SQLiteTable), orderSQL))
		if err != nil {
			return report, err
		}
		dstAll, err := dst.QueryAllRows(ctx, fmt.Sprintf("SELECT %s FROM %s ORDER BY %s", joinIdents(cols), quoteIdent(spec.PGTable), orderSQL))
		if err != nil {
			return report, err
		}
		srcSample := sampleRows(srcAll, stride)
		dstSample := sampleRows(dstAll, stride)
		sampleMatch := len(srcSample) == len(dstSample) &&
			hashRowMatrix(srcSample, cols, spec.BoolColumns) == hashRowMatrix(dstSample, cols, spec.BoolColumns)

		if srcCount != dstCount || !pkMatch || !sampleMatch {
			report.OK = false
		}
		report.Tables = append(report.Tables, TableVerification{
			SQLiteTable:     spec.SQLiteTable,
			PGTable:         spec.PGTable,
			SourceRowCount:  srcCount,
			TargetRowCount:  dstCount,
			PKDigestMatch:   pkMatch,
			SampleHashMatch: sampleMatch,
			SampledRows:     len(srcSample),
		})

		// FK orphan checks on Target.
		for _, fk := range spec.ForeignKeys {
			parentExists, pErr := dst.TableExists(ctx, fk.ParentTable)
			if pErr != nil || !parentExists {
				continue
			}
			edgeKey := fmt.Sprintf("%s.%s->%s.%s", spec.PGTable, fk.Column, fk.ParentTable, fk.ParentColumn)
			q := fmt.Sprintf(
				`SELECT COUNT(*) FROM %s c LEFT JOIN %s p ON c.%s = p.%s WHERE c.%s IS NOT NULL AND c.%s != '' AND p.%s IS NULL`,
				quoteIdent(spec.PGTable), quoteIdent(fk.ParentTable),
				quoteIdent(fk.Column), quoteIdent(fk.ParentColumn),
				quoteIdent(fk.Column), quoteIdent(fk.Column),
				quoteIdent(fk.ParentColumn),
			)
			rows, qErr := dst.QueryAllRows(ctx, q)
			if qErr != nil {
				return report, fmt.Errorf("verify fk %s: %w", edgeKey, qErr)
			}
			var orphans int64
			if len(rows) > 0 && len(rows[0]) > 0 {
				orphans = toInt64(rows[0][0])
			}
			report.FKOrphanCounts[edgeKey] = orphans
			if orphans > 0 {
				report.OK = false
			}
		}
	}

	// Verify message seq strict monotonicity per (channel_id, conversation_id) and dm_messages per dm_id.
	if err := verifySeqMonotonicity(ctx, dst, &report); err != nil {
		return report, err
	}

	// Verify client_msg_id uniqueness per conversation/dm.
	if err := verifyClientMsgIDUniqueness(ctx, dst, &report); err != nil {
		return report, err
	}

	// Verify local blob manifest if BlobsDir is provided.
	if strings.TrimSpace(opts.BlobsDir) != "" {
		if err := verifyBlobManifest(ctx, dst, opts.BlobsDir, &report); err != nil {
			return report, err
		}
	}

	// Rebuild PostgreSQL tsvector FTS indexes before cutover when requested.
	if opts.RebuildFTS {
		stmts := PGFTSRebuildStatements()
		report.FTSRebuildStatements = stmts
		if dst.Dialect() == "postgres" {
			for _, stmt := range stmts {
				if err := dst.Exec(ctx, stmt); err != nil {
					report.OK = false
					return report, fmt.Errorf("rebuild pg tsvector FTS (%s): %w", stmt, err)
				}
			}
			report.FTSRebuilt = true
		}
	}

	return report, nil
}

func sampleRows(rows [][]any, stride int) [][]any {
	n := len(rows)
	if n == 0 {
		return nil
	}
	if stride <= 1 || n <= 2 {
		return rows
	}
	out := make([][]any, 0, n/stride+2)
	for i := 0; i < n; i++ {
		if i == 0 || i == n-1 || i%stride == 0 {
			out = append(out, rows[i])
		}
	}
	return out
}

func hashRowMatrix(rows [][]any, cols []string, boolCols map[string]bool) string {
	h := sha256.New()
	for _, row := range rows {
		for i, cell := range row {
			isBool := false
			if i < len(cols) && boolCols != nil {
				isBool = boolCols[cols[i]]
			}
			_, _ = h.Write([]byte(canonicalCellString(cell, isBool)))
			_, _ = h.Write([]byte{0x1f})
		}
		_, _ = h.Write([]byte{0x1e})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int32:
		return int64(n)
	case int:
		return int64(n)
	case uint64:
		return int64(n)
	case string:
		parsed, _ := strconv.ParseInt(n, 10, 64)
		return parsed
	default:
		parsed, _ := strconv.ParseInt(fmt.Sprint(v), 10, 64)
		return parsed
	}
}

func verifySeqMonotonicity(ctx context.Context, dst TargetBackend, report *VerificationReport) error {
	if exists, err := dst.TableExists(ctx, "messages"); err == nil && exists {
		rows, err := dst.QueryAllRows(ctx, `SELECT channel_id, conversation_id, seq, id FROM messages ORDER BY channel_id ASC, conversation_id ASC, seq ASC, id ASC`)
		if err != nil {
			return err
		}
		lastKey := ""
		var prevSeq int64
		for _, r := range rows {
			key := canonicalCellString(r[0], false) + "|" + canonicalCellString(r[1], false)
			seq := toInt64(r[2])
			id := canonicalCellString(r[3], false)
			if seq <= 0 {
				report.SeqMonotonicityErrors = append(report.SeqMonotonicityErrors, fmt.Sprintf("messages %s (%s) non-positive seq %d", key, id, seq))
				report.OK = false
			}
			if key == lastKey && seq <= prevSeq {
				report.SeqMonotonicityErrors = append(report.SeqMonotonicityErrors, fmt.Sprintf("messages %s duplicate/non-monotonic seq %d after %d (id=%s)", key, seq, prevSeq, id))
				report.OK = false
			}
			lastKey = key
			prevSeq = seq
		}
	}
	if exists, err := dst.TableExists(ctx, "dm_messages"); err == nil && exists {
		rows, err := dst.QueryAllRows(ctx, `SELECT dm_id, seq, id FROM dm_messages ORDER BY dm_id ASC, seq ASC, id ASC`)
		if err != nil {
			return err
		}
		lastDM := ""
		var prevSeq int64
		for _, r := range rows {
			dmID := canonicalCellString(r[0], false)
			seq := toInt64(r[1])
			id := canonicalCellString(r[2], false)
			if seq <= 0 {
				report.SeqMonotonicityErrors = append(report.SeqMonotonicityErrors, fmt.Sprintf("dm_messages %s (%s) non-positive seq %d", dmID, id, seq))
				report.OK = false
			}
			if dmID == lastDM && seq <= prevSeq {
				report.SeqMonotonicityErrors = append(report.SeqMonotonicityErrors, fmt.Sprintf("dm_messages %s duplicate/non-monotonic seq %d after %d (id=%s)", dmID, seq, prevSeq, id))
				report.OK = false
			}
			lastDM = dmID
			prevSeq = seq
		}
	}
	return nil
}

func verifyClientMsgIDUniqueness(ctx context.Context, dst TargetBackend, report *VerificationReport) error {
	if exists, err := dst.TableExists(ctx, "messages"); err == nil && exists {
		cols, _ := dst.TableColumns(ctx, "messages")
		if _, hasCol := cols["client_msg_id"]; hasCol {
			rows, err := dst.QueryAllRows(ctx, `
				SELECT channel_id, conversation_id, client_msg_id, COUNT(*)
				FROM messages
				WHERE client_msg_id IS NOT NULL AND client_msg_id != ''
				GROUP BY channel_id, conversation_id, client_msg_id
				HAVING COUNT(*) > 1`)
			if err != nil {
				return err
			}
			for _, r := range rows {
				report.ClientMsgIDDuplicates = append(report.ClientMsgIDDuplicates,
					fmt.Sprintf("messages (%s, %s, client_msg_id=%s) count=%d",
						canonicalCellString(r[0], false), canonicalCellString(r[1], false), canonicalCellString(r[2], false), toInt64(r[3])))
				report.OK = false
			}
		}
	}
	if exists, err := dst.TableExists(ctx, "dm_messages"); err == nil && exists {
		cols, _ := dst.TableColumns(ctx, "dm_messages")
		if _, hasCol := cols["client_msg_id"]; hasCol {
			rows, err := dst.QueryAllRows(ctx, `
				SELECT dm_id, client_msg_id, COUNT(*)
				FROM dm_messages
				WHERE client_msg_id IS NOT NULL AND client_msg_id != ''
				GROUP BY dm_id, client_msg_id
				HAVING COUNT(*) > 1`)
			if err != nil {
				return err
			}
			for _, r := range rows {
				report.ClientMsgIDDuplicates = append(report.ClientMsgIDDuplicates,
					fmt.Sprintf("dm_messages (%s, client_msg_id=%s) count=%d",
						canonicalCellString(r[0], false), canonicalCellString(r[1], false), toInt64(r[2])))
				report.OK = false
			}
		}
	}
	return nil
}

func verifyBlobManifest(ctx context.Context, dst TargetBackend, blobsDir string, report *VerificationReport) error {
	absRoot, err := filepath.Abs(filepath.Clean(blobsDir))
	if err != nil {
		return err
	}
	checkTable := func(table string) error {
		exists, err := dst.TableExists(ctx, table)
		if err != nil || !exists {
			return err
		}
		rows, err := dst.QueryAllRows(ctx, fmt.Sprintf(`
			SELECT storage_key, COALESCE(sha256_hex, '')
			FROM %s
			WHERE (COALESCE(storage_backend, '') = '' OR storage_backend = 'local')
			  AND COALESCE(storage_key, '') != ''`, quoteIdent(table)))
		if err != nil {
			return err
		}
		for _, r := range rows {
			rawKey := strings.TrimSpace(canonicalCellString(r[0], false))
			wantSHA := strings.ToLower(strings.TrimSpace(canonicalCellString(r[1], false)))
			report.BlobCheckedCount++
			if strings.ContainsAny(rawKey, `\`+"\x00") || strings.HasPrefix(rawKey, "/") || strings.Contains(rawKey, "..") {
				report.BlobErrors = append(report.BlobErrors, fmt.Sprintf("%s unsafe storage_key %q", table, rawKey))
				report.OK = false
				continue
			}
			relKey := path.Clean(rawKey)
			if strings.HasPrefix(relKey, "blobs/") && strings.EqualFold(filepath.Base(absRoot), "blobs") {
				relKey = strings.TrimPrefix(relKey, "blobs/")
			}
			fullPath := filepath.Clean(filepath.Join(absRoot, filepath.FromSlash(relKey)))
			rel, relErr := filepath.Rel(absRoot, fullPath)
			if relErr != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
				report.BlobErrors = append(report.BlobErrors, fmt.Sprintf("%s key escapes blobs dir: %q", table, rawKey))
				report.OK = false
				continue
			}
			f, fErr := os.Open(fullPath)
			if fErr != nil {
				report.BlobErrors = append(report.BlobErrors, fmt.Sprintf("%s missing blob %q", table, rawKey))
				report.OK = false
				continue
			}
			h := sha256.New()
			_, cErr := io.Copy(h, f)
			_ = f.Close()
			if cErr != nil {
				report.BlobErrors = append(report.BlobErrors, fmt.Sprintf("%s unreadable blob %q: %v", table, rawKey, cErr))
				report.OK = false
				continue
			}
			gotSHA := hex.EncodeToString(h.Sum(nil))
			if wantSHA != "" && gotSHA != wantSHA {
				report.BlobErrors = append(report.BlobErrors, fmt.Sprintf("%s sha256 mismatch for %q: want=%s got=%s", table, rawKey, wantSHA, gotSHA))
				report.OK = false
			}
		}
		return nil
	}
	if err := checkTable("attachments"); err != nil {
		return err
	}
	return checkTable("media_avatars")
}
