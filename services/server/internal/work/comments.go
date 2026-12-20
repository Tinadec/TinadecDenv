package work

import (
	"context"
	"errors"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
)

type WorkItemComment struct {
	ID         string `json:"id"`
	WorkItemID string `json:"work_item_id"`
	AuthorID   string `json:"author_id"`
	AuthorName string `json:"author_name"`
	Body       string `json:"body"`
	CreatedAt  int64  `json:"created_at"`
}

func (s *Service) commentDB(ctx context.Context, channelID, actorID, itemID string) (*workDBHandle, string, error) {
	item, err := s.GetWorkItem(ctx, channelID, actorID, itemID)
	if err != nil {
		return nil, "", err
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return nil, "", err
	}
	h := s.projectDB()
	if h == nil {
		return nil, "", errors.New("work: comment storage unavailable")
	}
	return h, item.ChannelID, nil
}

func (s *Service) ListWorkItemComments(ctx context.Context, channelID, actorID, itemID string) ([]WorkItemComment, error) {
	h, cid, err := s.commentDB(ctx, channelID, actorID, itemID)
	if err != nil {
		return nil, err
	}
	rows, err := h.db.QueryContext(ctx, h.q(`SELECT id, author_id, author_name, body, created_at FROM work_item_comments
		WHERE channel_id = ? AND work_item_id = ? ORDER BY created_at, id`), cid, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []WorkItemComment{}
	for rows.Next() {
		c := WorkItemComment{WorkItemID: itemID}
		if err := rows.Scan(&c.ID, &c.AuthorID, &c.AuthorName, &c.Body, &c.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, c)
	}
	return items, rows.Err()
}

func (s *Service) AddWorkItemComment(ctx context.Context, channelID, actorID, itemID, clientID, body string) (WorkItemComment, error) {
	body, clientID = strings.TrimSpace(body), strings.TrimSpace(clientID)
	if body == "" || len(body) > 16384 || clientID == "" || len(clientID) > 128 {
		return WorkItemComment{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "body (1-16384 bytes) and client_msg_id (1-128 bytes) are required", nil)
	}
	if err := s.allowWrite(ctx); err != nil {
		return WorkItemComment{}, err
	}
	cid, member, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return WorkItemComment{}, err
	}
	h, _, err := s.commentDB(ctx, cid, actorID, itemID)
	if err != nil {
		return WorkItemComment{}, err
	}
	name := member.DisplayName
	if name == "" {
		name = member.Handle
	}
	_, err = h.db.ExecContext(ctx, h.q(`INSERT INTO work_item_comments
		(id, channel_id, work_item_id, author_id, author_name, client_msg_id, body, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(channel_id, work_item_id, author_id, client_msg_id) DO NOTHING`),
		protocol.NewID(protocol.IdPrefixWorkItemComment), cid, itemID, actorID, name, clientID, body, s.clock())
	if err != nil {
		return WorkItemComment{}, err
	}
	c := WorkItemComment{WorkItemID: itemID, AuthorID: actorID}
	err = h.db.QueryRowContext(ctx, h.q(`SELECT id, author_name, body, created_at FROM work_item_comments
		WHERE channel_id = ? AND work_item_id = ? AND author_id = ? AND client_msg_id = ?`),
		cid, itemID, actorID, clientID).Scan(&c.ID, &c.AuthorName, &c.Body, &c.CreatedAt)
	if err != nil {
		return WorkItemComment{}, err
	}
	if c.Body != body {
		return WorkItemComment{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "client_msg_id is already used for another comment", nil)
	}
	return c, nil
}
