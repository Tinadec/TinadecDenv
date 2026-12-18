package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "modernc.org/sqlite"
)

func main() {
	var (
		sqlitePath     = flag.String("sqlite", "", "Path to source SQLite database file")
		pgDSN          = flag.String("pg", "", "PostgreSQL destination connection DSN")
		checkpointPath = flag.String("checkpoint", "", "Path to checkpoint JSON file for resumable migration")
		blobsDir       = flag.String("blobs-dir", "", "Optional path to local blobs directory for blob manifest verification")
		batchSize      = flag.Int("batch-size", 500, "Number of rows per PK-range transactional batch")
		sampleStride   = flag.Int("sample-stride", 10, "Row stride for deterministic content hash sampling")
		verifyOnly     = flag.Bool("verify-only", false, "Skip data copy and run post-migration verification only")
		rebuildFTS     = flag.Bool("rebuild-fts", true, "Rebuild PostgreSQL tsvector GIN full-text search indexes before cutover")
		timeout        = flag.Duration("timeout", 30*time.Minute, "Overall migration timeout")
	)
	flag.Parse()

	if strings.TrimSpace(*sqlitePath) == "" || strings.TrimSpace(*pgDSN) == "" {
		fmt.Fprintln(os.Stderr, "usage: denv-migrate --sqlite <path> --pg <postgres-dsn> [--checkpoint <path>] [--blobs-dir <dir>] [--batch-size 500] [--verify-only] [--rebuild-fts]")
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	srcDB, err := sql.Open("sqlite", *sqlitePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open sqlite: %v\n", err)
		os.Exit(1)
	}
	defer srcDB.Close()
	_, _ = srcDB.ExecContext(ctx, `PRAGMA query_only = ON`)

	pool, err := pgxpool.New(ctx, *pgDSN)
	if err != nil {
		fmt.Fprintf(os.Stderr, "connect postgres: %v\n", err)
		os.Exit(1)
	}
	defer pool.Close()

	dst := NewPGTargetBackend(pool)
	opts := MigrateOptions{
		Manifest:       CanonicalSchemaManifest(),
		BatchSize:      *batchSize,
		CheckpointPath: *checkpointPath,
		BlobsDir:       *blobsDir,
		SampleStride:   *sampleStride,
		RebuildFTS:     *rebuildFTS,
	}

	var cp *Checkpoint
	if !*verifyOnly {
		cp, err = RunMigration(ctx, srcDB, dst, opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "migration failed: %v\n", err)
			os.Exit(1)
		}
	}

	report, err := VerifyMigration(ctx, srcDB, dst, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "verification failed: %v\n", err)
		os.Exit(1)
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]any{
		"checkpoint":   cp,
		"verification": report,
	})
	if !report.OK {
		os.Exit(1)
	}
}
