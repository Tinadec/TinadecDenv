package sdk

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"tinadec.dev/denv/go-sdk/protocol"
)

// ConversationMember keeps the identity kind separate from the role within the group.
type ConversationMember struct {
	Kind        protocol.PrincipalKind `json:"member_kind"`
	ID          string                 `json:"member_id"`
	Role        string                 `json:"role"`
	DisplayName string                 `json:"display_name"`
	Handle      string                 `json:"handle"`
}

type ConversationDetail struct {
	protocol.ConversationDto
	Topic    string               `json:"topic"`
	Archived bool                 `json:"archived"`
	Members  []ConversationMember `json:"members"`
}

func membersConfirmed(members []ConversationMember, requested []protocol.PrincipalRef) bool {
	if len(requested) == 0 {
		return true
	}
	missing := make(map[protocol.PrincipalRef]struct{}, len(requested))
	for _, ref := range requested {
		missing[ref] = struct{}{}
	}
	for _, member := range members {
		delete(missing, protocol.PrincipalRef{Kind: member.Kind, ID: member.ID})
	}
	return len(missing) == 0
}

func (c *Client) GetConversationDetail(ctx context.Context, id string) (*ConversationDetail, error) {
	if id == "" || IsGlobalDMID(id) {
		return nil, errors.New("expected a channel conversation")
	}
	scope := c.authSnapshot()
	var detail ConversationDetail
	if err := c.doJSONWith(ctx, http.MethodGet, "/api/v1/conversations/"+url.PathEscape(id), &scope, nil, &detail); err != nil {
		return nil, err
	}
	if detail.ID != id || detail.ChannelID != scope.channelID || detail.Members == nil {
		return nil, errors.New("invalid conversation detail receipt")
	}
	return &detail, nil
}

func (c *Client) AddConversationMembers(ctx context.Context, id string, refs []protocol.PrincipalRef) ([]ConversationMember, error) {
	if id == "" || IsGlobalDMID(id) || len(refs) == 0 {
		return nil, errors.New("expected a group and at least one member")
	}
	body := struct {
		Refs   []protocol.PrincipalRef `json:"member_refs"`
		Notice bool                    `json:"emit_notice"`
	}{refs, true}
	var ack struct {
		ID      string               `json:"conversation_id"`
		Members []ConversationMember `json:"members"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/conversations/"+url.PathEscape(id)+"/members", true, body, &ack); err != nil {
		return nil, err
	}
	if ack.ID != id || !membersConfirmed(ack.Members, refs) {
		return nil, errors.New("server did not confirm all selected members")
	}
	return ack.Members, nil
}

// RemoveConversationMember also handles leaving a group. IDs are scoped by kind.
func (c *Client) RemoveConversationMember(ctx context.Context, id string, member protocol.PrincipalRef) error {
	if id == "" || IsGlobalDMID(id) || member.ID == "" || (!member.Kind.Valid() && member.Kind != "companion") {
		return errors.New("expected a group and a member identity")
	}
	var ack struct {
		Removed bool                   `json:"removed"`
		ID      string                 `json:"conversation_id"`
		Member  string                 `json:"member_id"`
		Kind    protocol.PrincipalKind `json:"member_kind"`
	}
	path := "/api/v1/conversations/" + url.PathEscape(id) + "/members/" + url.PathEscape(member.ID) + "?kind=" + string(member.Kind)
	if err := c.doJSON(ctx, http.MethodDelete, path, true, nil, &ack); err != nil {
		return err
	}
	if !ack.Removed || ack.ID != id || ack.Member != member.ID || ack.Kind != member.Kind {
		return errors.New("invalid membership removal receipt")
	}
	return nil
}

// ConfirmedConversationDeletions checks only locally known IDs. Absence from
// the conversation list alone also covers archives and revoked access.
func (c *Client) ConfirmedConversationDeletions(ctx context.Context, userID string, ids []string) ([]string, error) {
	scope := c.authSnapshot()
	if userID == "" || scope.channelID == "" {
		return nil, errors.New("missing conversation deletion scope")
	}
	var confirmed []string
	for len(ids) > 0 {
		page := ids[:min(len(ids), 64)]
		ids = ids[len(page):]
		requested := make(map[string]bool, len(page))
		for _, id := range page {
			if id == "" || IsGlobalDMID(id) {
				return nil, errors.New("expected a channel conversation")
			}
			requested[id] = true
		}
		var res protocol.ConversationDeletionsResponse
		path := protocol.ApiRouteConversationDeletions + "?" + url.Values{"conversation_id": page}.Encode()
		if err := c.doJSONWith(ctx, http.MethodGet, path, &scope, nil, &res); err != nil {
			return nil, err
		}
		if res.ChannelID != scope.channelID || res.UserID != userID || res.ConversationIds == nil {
			return nil, errors.New("invalid conversation deletion receipt")
		}
		for _, id := range res.ConversationIds {
			if !requested[id] {
				return nil, errors.New("unexpected conversation deletion")
			}
			delete(requested, id)
		}
		confirmed = append(confirmed, res.ConversationIds...)
	}
	return confirmed, nil
}

func (c *Client) DissolveConversation(ctx context.Context, id string) error {
	if id == "" || IsGlobalDMID(id) {
		return errors.New("expected a group")
	}
	var ack struct {
		Deleted bool   `json:"deleted"`
		ID      string `json:"conversation_id"`
	}
	if err := c.doJSON(ctx, http.MethodDelete, "/api/v1/conversations/"+url.PathEscape(id), true, nil, &ack); err != nil {
		return err
	}
	if !ack.Deleted || ack.ID != id {
		return errors.New("invalid dissolution receipt")
	}
	return nil
}
