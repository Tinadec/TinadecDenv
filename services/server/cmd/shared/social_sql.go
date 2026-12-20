package shared

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
)

// socialQuerier abstracts query execution across SQLite (*sql.DB / *sql.Conn)
// and PostgreSQL (pgx stdlib *sql.DB / *sql.Tx) with transparent dialect rewriting.
type socialQuerier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type socialSQL struct {
	db   *sql.DB
	isPG bool
}

type socialSQLTx struct {
	execer socialQuerier
	isPG   bool
}

func (s *Server) socialDB() *socialSQL {
	if sq, ok := s.store.(interface{ DB() *sql.DB }); ok {
		if db := sq.DB(); db != nil {
			return &socialSQL{db: db, isPG: false}
		}
	}
	if pg, ok := s.store.(interface{ SocialSQLDB() *sql.DB }); ok {
		if db := pg.SocialSQLDB(); db != nil {
			return &socialSQL{db: db, isPG: true}
		}
	}
	return nil
}

func (q *socialSQL) IsPG() bool { return q != nil && q.isPG }

func (q *socialSQL) UsersTable() string {
	if q != nil && q.isPG {
		return "users"
	}
	return "local_users"
}

func (q *socialSQL) SessionsTable() string {
	if q != nil && q.isPG {
		return "auth_sessions"
	}
	return "local_auth_sessions"
}

func (q *socialSQL) rewrite(query string) string {
	if !q.isPG {
		return query
	}
	return rewriteSQLForPG(query)
}

func (q *socialSQL) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return q.db.ExecContext(ctx, q.rewrite(query), args...)
}

func (q *socialSQL) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return q.db.QueryContext(ctx, q.rewrite(query), args...)
}

func (q *socialSQL) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return q.db.QueryRowContext(ctx, q.rewrite(query), args...)
}

func (t *socialSQLTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if t.isPG {
		query = rewriteSQLForPG(query)
	}
	return t.execer.ExecContext(ctx, query, args...)
}

func (t *socialSQLTx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if t.isPG {
		query = rewriteSQLForPG(query)
	}
	return t.execer.QueryContext(ctx, query, args...)
}

func (t *socialSQLTx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if t.isPG {
		query = rewriteSQLForPG(query)
	}
	return t.execer.QueryRowContext(ctx, query, args...)
}

func (s *Server) withSocialTx(ctx context.Context, fn func(tx socialQuerier) error) error {
	sdb := s.socialDB()
	if sdb == nil {
		return NewHTTPError(http.StatusNotImplemented, "not_implemented", "operation requires SQL store", nil, nil)
	}
	if !sdb.isPG {
		return s.withSQLiteImmediateTx(ctx, func(conn *sql.Conn) error {
			return fn(&socialSQLTx{execer: conn, isPG: false})
		})
	}
	tx, err := sdb.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if err := fn(&socialSQLTx{execer: tx, isPG: true}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	return nil
}

// rewriteSQLForPG converts SQLite-style `?` placeholders (outside string literals)
// to PostgreSQL `$1, $2, ...` placeholders, and rewrites `INSERT OR IGNORE INTO ...`
// into `INSERT INTO ... ON CONFLICT DO NOTHING`.
func rewriteSQLForPG(query string) string {
	trimmed := strings.TrimSpace(query)
	upper := strings.ToUpper(trimmed)
	insertOrIgnore := false
	if idx := strings.Index(upper, "INSERT OR IGNORE INTO"); idx >= 0 {
		query = trimmed[:idx] + "INSERT INTO" + trimmed[idx+len("INSERT OR IGNORE INTO"):]
		insertOrIgnore = true
	}

	var b strings.Builder
	b.Grow(len(query) + 16)
	inSingleQuote := false
	argIdx := 0
	for i := 0; i < len(query); i++ {
		ch := query[i]
		if ch == '\'' {
			b.WriteByte(ch)
			if inSingleQuote && i+1 < len(query) && query[i+1] == '\'' {
				// Escaped single quote ''
				i++
				b.WriteByte(query[i])
			} else {
				inSingleQuote = !inSingleQuote
			}
			continue
		}
		if ch == '?' && !inSingleQuote {
			argIdx++
			fmt.Fprintf(&b, "$%d", argIdx)
			continue
		}
		b.WriteByte(ch)
	}
	out := b.String()
	if insertOrIgnore && !strings.Contains(strings.ToUpper(out), "ON CONFLICT") {
		out = strings.TrimRight(out, " \t\r\n;") + " ON CONFLICT DO NOTHING"
	}
	return out
}
