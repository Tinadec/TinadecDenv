package shared

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
)

func TestWorkItemCommentsRespectItemReadPolicy(t *testing.T) {
	ts, server, token, channelID, _ := newSelfhostOfficeBridgeTestEnv(t)
	code, body := doAvatarJSONReq(t, http.MethodPost, ts.URL+"/api/v1/work/items", token, protocol.CreateWorkItemRequest{Title: "Private discussion"})
	if code != http.StatusCreated {
		t.Fatalf("create work item: %d %s", code, body)
	}
	var item protocol.WorkItemDto
	if err := json.Unmarshal(body, &item); err != nil {
		t.Fatal(err)
	}
	path := ts.URL + "/api/v1/work/items/" + item.ID + "/comments"
	post := map[string]string{"client_msg_id": "first-comment", "body": "A discussion should be as private as its task."}
	code, body = doAvatarJSONReq(t, http.MethodPost, path, token, post)
	if code != http.StatusCreated {
		t.Fatalf("write comment before denial: %d %s", code, body)
	}
	_, err := server.permSvc.PutResourceOverride(context.Background(), channelID, item.CreatedBy, perm.ResourceOverrideDto{
		ResourceKind: "work_item", ResourceID: item.ID, SubjectKind: "user", SubjectID: item.CreatedBy,
		Action: "issue.read", Effect: "deny", AccessLevel: string(perm.AccessNone),
	})
	if err != nil {
		t.Fatal(err)
	}
	code, body = doAvatarJSONReq(t, http.MethodGet, path, token, nil)
	if code != http.StatusForbidden {
		t.Fatalf("read after denial: %d %s", code, body)
	}
	post["client_msg_id"] = "denied-comment"
	code, body = doAvatarJSONReq(t, http.MethodPost, path, token, post)
	if code != http.StatusForbidden {
		t.Fatalf("write after denial: %d %s", code, body)
	}
}
