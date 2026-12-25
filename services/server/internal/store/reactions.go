package store

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
)

// MessageReactions maps each message in a page to emoji and the users who reacted.
type MessageReactions map[string]map[string][]string

// ListMessageReactions loads a complete page in one query for both SQL drivers.
func ListMessageReactions(ctx context.Context, db *sql.DB, channelID string, ids []string) (MessageReactions, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var query strings.Builder
	query.WriteString(`SELECT r.message_id, r.emoji, r.user_id
		FROM message_reactions r JOIN messages m ON m.id = r.message_id
		WHERE m.channel_id = $1 AND m.recalled_at IS NULL AND r.message_id IN (`)
	args := make([]any, len(ids)+1)
	args[0] = channelID
	for i, id := range ids {
		if i > 0 {
			query.WriteByte(',')
		}
		query.WriteByte('$')
		query.WriteString(strconv.Itoa(i + 2))
		args[i+1] = id
	}
	query.WriteString(`) ORDER BY r.message_id, r.emoji, r.user_id`)
	rows, err := db.QueryContext(ctx, query.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(MessageReactions)
	for rows.Next() {
		var id, emoji, userID string
		if err := rows.Scan(&id, &emoji, &userID); err != nil {
			return nil, err
		}
		if out[id] == nil {
			out[id] = make(map[string][]string)
		}
		out[id][emoji] = append(out[id][emoji], userID)
	}
	return out, rows.Err()
}
