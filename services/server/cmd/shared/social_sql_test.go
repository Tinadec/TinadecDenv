package shared

import "testing"

func TestRewriteSQLForPG(t *testing.T) {
	got := rewriteSQLForPG(`SELECT id FROM invites WHERE channel_id = ? AND code = ? AND label != 'what?'`)
	want := `SELECT id FROM invites WHERE channel_id = $1 AND code = $2 AND label != 'what?'`
	if got != want {
		t.Fatalf("placeholder rewrite mismatch:\ngot:  %s\nwant: %s", got, want)
	}

	gotInsert := rewriteSQLForPG(`
		INSERT OR IGNORE INTO spaces (id, channel_id, name, created_at)
		VALUES (?, ?, 'it''s?', ?)`)
	wantInsert := `INSERT INTO spaces (id, channel_id, name, created_at)
		VALUES ($1, $2, 'it''s?', $3) ON CONFLICT DO NOTHING`
	if gotInsert != wantInsert {
		t.Fatalf("insert or ignore rewrite mismatch:\ngot:  %s\nwant: %s", gotInsert, wantInsert)
	}
}
