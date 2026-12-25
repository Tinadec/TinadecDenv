package sdk

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"tinadec.dev/denv/go-sdk/protocol"
)

// WorkItemComment is the server-confirmed entry in a task's discussion.
type WorkItemComment struct {
	ID         string `json:"id"`
	WorkItemID string `json:"work_item_id"`
	AuthorID   string `json:"author_id"`
	AuthorName string `json:"author_name"`
	Body       string `json:"body"`
	CreatedAt  int64  `json:"created_at"`
}

// CreateWorkItemFromMessage keeps the selected message as the reply target of the work card.
func (c *Client) CreateWorkItemFromMessage(ctx context.Context, title, conversationID, messageID string) (*protocol.WorkItemDto, error) {
	if conversationID == "" || IsGlobalDMID(conversationID) || messageID == "" {
		return nil, errors.New("a channel message is required")
	}
	req := protocol.CreateWorkItemRequest{
		Title:                strings.TrimSpace(title),
		SourceConversationID: &conversationID,
		SourceMessageIds:     []string{messageID},
	}
	var item protocol.WorkItemDto
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/work/items", true, req, &item); err != nil {
		return nil, err
	}
	return &item, nil
}

func (c *Client) GetWorkItem(ctx context.Context, id string) (*protocol.WorkItemDto, error) {
	var item protocol.WorkItemDto
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/work/items/"+url.PathEscape(id), true, nil, &item); err != nil {
		return nil, err
	}
	return &item, nil
}

func (c *Client) ListWorkItemComments(ctx context.Context, id string) ([]WorkItemComment, error) {
	var res struct {
		Items []WorkItemComment `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/work/items/"+url.PathEscape(id)+"/comments", true, nil, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}

// AddWorkItemComment accepts a stable clientMsgID so retrying an uncertain write is safe.
func (c *Client) AddWorkItemComment(ctx context.Context, id, clientMsgID, body string) (*WorkItemComment, error) {
	var comment WorkItemComment
	req := map[string]string{"client_msg_id": clientMsgID, "body": strings.TrimSpace(body)}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/work/items/"+url.PathEscape(id)+"/comments", true, req, &comment); err != nil {
		return nil, err
	}
	return &comment, nil
}
