package scm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

type keyedLockEntry struct {
	mu   sync.Mutex
	refs int
}

type keyedMutex struct {
	mu      sync.Mutex
	entries map[string]*keyedLockEntry
}

func newKeyedMutex() *keyedMutex {
	return &keyedMutex{entries: make(map[string]*keyedLockEntry)}
}

func (k *keyedMutex) lock(key string) func() {
	if k == nil {
		return func() {}
	}
	k.mu.Lock()
	entry, ok := k.entries[key]
	if !ok {
		entry = &keyedLockEntry{}
		k.entries[key] = entry
	}
	entry.refs++
	k.mu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		k.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(k.entries, key)
		}
		k.mu.Unlock()
	}
}

type inboundSyncCtxKey struct{}

func withInboundSyncContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, inboundSyncCtxKey{}, true)
}

func isInboundSyncContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(inboundSyncCtxKey{}).(bool)
	return v
}

type syncedSnapshot struct {
	Title         string
	DescriptionMD string
	ExternalState string
}

func (s *Service) recordSyncSnapshot(linkID, title, descMD, externalState string) {
	if linkID == "" {
		return
	}
	s.syncMu.Lock()
	s.lastSynced[linkID] = syncedSnapshot{
		Title:         title,
		DescriptionMD: descMD,
		ExternalState: externalState,
	}
	s.syncMu.Unlock()
}

func (s *Service) shouldSuppressOutbound(linkID, title, descMD, targetRemoteState string) bool {
	if linkID == "" {
		return false
	}
	s.syncMu.Lock()
	snap, ok := s.lastSynced[linkID]
	s.syncMu.Unlock()
	if !ok {
		return false
	}
	return snap.Title == title && snap.DescriptionMD == descMD && snap.ExternalState == targetRemoteState
}

var (
	workItemIDRegex = regexp.MustCompile(`wrk_[A-Za-z0-9]+`)
	issueNumRegex   = regexp.MustCompile(`#(\d+)`)
)

type inboundEventKind string

const (
	inboundKindIgnore      inboundEventKind = "ignore"
	inboundKindIssue       inboundEventKind = "issue"
	inboundKindPullRequest inboundEventKind = "pull_request"
	inboundKindPRComment   inboundEventKind = "pr_comment"
	inboundKindCIStatus    inboundEventKind = "ci_status"
)

type inboundSCMEvent struct {
	Kind           inboundEventKind
	Action         string
	ExternalNumber int64
	GiteeIssueID   int64
	Title          string
	DescriptionMD  string
	CommentBody    string
	Labels         []string
	ExternalURL    string
	ExternalState  string // open | closed | merged
	HeadBranch     string
	CIStatus       string // pending | success | failure
	PRNumbers      []int64
}

func parseInboundEvent(reg *Registry, conn scmConnectionRecord, hdr http.Header, rawBody []byte) (inboundSCMEvent, error) {
	if reg == nil {
		reg = DefaultRegistry()
	}
	p, ok := reg.Get(conn.Provider)
	if !ok {
		return inboundSCMEvent{Kind: inboundKindIgnore}, nil
	}
	return p.ParseEvent(conn.toRepoConfig(), hdr, rawBody)
}

func parseGitHubWebhook(eventHeader string, rawBody []byte) (inboundSCMEvent, error) {
	ev := strings.ToLower(strings.TrimSpace(eventHeader))
	switch ev {
	case "ping":
		return inboundSCMEvent{Kind: inboundKindIgnore}, nil
	case "issues":
		var payload struct {
			Action string `json:"action"`
			Issue  struct {
				Number  int64  `json:"number"`
				Title   string `json:"title"`
				Body    string `json:"body"`
				HTMLURL string `json:"html_url"`
				State   string `json:"state"`
			} `json:"issue"`
		}
		if err := json.Unmarshal(rawBody, &payload); err != nil {
			return inboundSCMEvent{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid GitHub issues payload", err)
		}
		if payload.Issue.Number <= 0 {
			return inboundSCMEvent{Kind: inboundKindIgnore}, nil
		}
		state := normalizeRemoteState(payload.Issue.State)
		if strings.EqualFold(payload.Action, "closed") {
			state = "closed"
		} else if strings.EqualFold(payload.Action, "reopened") {
			state = "open"
		}
		return inboundSCMEvent{
			Kind:           inboundKindIssue,
			Action:         payload.Action,
			ExternalNumber: payload.Issue.Number,
			Title:          strings.TrimSpace(payload.Issue.Title),
			DescriptionMD:  payload.Issue.Body,
			ExternalURL:    payload.Issue.HTMLURL,
			ExternalState:  state,
		}, nil

	case "issue_comment":
		var payload struct {
			Action  string `json:"action"`
			Issue   struct {
				Number      int64           `json:"number"`
				Title       string          `json:"title"`
				HTMLURL     string          `json:"html_url"`
				PullRequest json.RawMessage `json:"pull_request"`
			} `json:"issue"`
			Comment struct {
				Body string `json:"body"`
			} `json:"comment"`
		}
		if err := json.Unmarshal(rawBody, &payload); err != nil {
			return inboundSCMEvent{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid GitHub issue_comment payload", err)
		}
		if len(payload.Issue.PullRequest) > 0 && string(payload.Issue.PullRequest) != "null" {
			return inboundSCMEvent{
				Kind:           inboundKindPRComment,
				Action:         payload.Action,
				ExternalNumber: payload.Issue.Number,
				Title:          strings.TrimSpace(payload.Issue.Title),
				CommentBody:    payload.Comment.Body,
				ExternalURL:    payload.Issue.HTMLURL,
			}, nil
		}
		return inboundSCMEvent{Kind: inboundKindIgnore}, nil

	case "pull_request":
		var payload struct {
			Action      string `json:"action"`
			Number      int64  `json:"number"`
			PullRequest struct {
				Number  int64  `json:"number"`
				Title   string `json:"title"`
				Body    string `json:"body"`
				HTMLURL string `json:"html_url"`
				State   string `json:"state"`
				Merged  bool   `json:"merged"`
				Head    struct {
					Ref string `json:"ref"`
				} `json:"head"`
			} `json:"pull_request"`
		}
		if err := json.Unmarshal(rawBody, &payload); err != nil {
			return inboundSCMEvent{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid GitHub pull_request payload", err)
		}
		num := payload.PullRequest.Number
		if num <= 0 {
			num = payload.Number
		}
		if num <= 0 {
			return inboundSCMEvent{Kind: inboundKindIgnore}, nil
		}
		state := normalizeRemoteState(payload.PullRequest.State)
		if payload.PullRequest.Merged {
			state = "merged"
		} else if strings.EqualFold(payload.Action, "closed") && state != "merged" {
			state = "closed"
		} else if strings.EqualFold(payload.Action, "reopened") {
			state = "open"
		}
		return inboundSCMEvent{
			Kind:           inboundKindPullRequest,
			Action:         payload.Action,
			ExternalNumber: num,
			Title:          strings.TrimSpace(payload.PullRequest.Title),
			DescriptionMD:  payload.PullRequest.Body,
			ExternalURL:    payload.PullRequest.HTMLURL,
			ExternalState:  state,
			HeadBranch:     payload.PullRequest.Head.Ref,
		}, nil

	case "check_run":
		var payload struct {
			Action   string `json:"action"`
			CheckRun struct {
				Status       string `json:"status"`
				Conclusion   string `json:"conclusion"`
				HeadBranch   string `json:"head_branch"`
				PullRequests []struct {
					Number int64 `json:"number"`
				} `json:"pull_requests"`
				CheckSuite struct {
					HeadBranch string `json:"head_branch"`
				} `json:"check_suite"`
			} `json:"check_run"`
		}
		if err := json.Unmarshal(rawBody, &payload); err != nil {
			return inboundSCMEvent{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid GitHub check_run payload", err)
		}
		var prNums []int64
		for _, pr := range payload.CheckRun.PullRequests {
			if pr.Number > 0 {
				prNums = append(prNums, pr.Number)
			}
		}
		branch := payload.CheckRun.HeadBranch
		if branch == "" {
			branch = payload.CheckRun.CheckSuite.HeadBranch
		}
		return inboundSCMEvent{
			Kind:       inboundKindCIStatus,
			Action:     payload.Action,
			HeadBranch: branch,
			CIStatus:   normalizeCIStatus(payload.CheckRun.Status, payload.CheckRun.Conclusion),
			PRNumbers:  prNums,
		}, nil

	case "check_suite":
		var payload struct {
			Action     string `json:"action"`
			CheckSuite struct {
				Status       string `json:"status"`
				Conclusion   string `json:"conclusion"`
				HeadBranch   string `json:"head_branch"`
				PullRequests []struct {
					Number int64 `json:"number"`
				} `json:"pull_requests"`
			} `json:"check_suite"`
		}
		if err := json.Unmarshal(rawBody, &payload); err != nil {
			return inboundSCMEvent{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid GitHub check_suite payload", err)
		}
		var prNums []int64
		for _, pr := range payload.CheckSuite.PullRequests {
			if pr.Number > 0 {
				prNums = append(prNums, pr.Number)
			}
		}
		return inboundSCMEvent{
			Kind:       inboundKindCIStatus,
			Action:     payload.Action,
			HeadBranch: payload.CheckSuite.HeadBranch,
			CIStatus:   normalizeCIStatus(payload.CheckSuite.Status, payload.CheckSuite.Conclusion),
			PRNumbers:  prNums,
		}, nil

	case "status":
		var payload struct {
			State    string `json:"state"`
			Branches []struct {
				Name string `json:"name"`
			} `json:"branches"`
			Ref string `json:"ref"`
		}
		if err := json.Unmarshal(rawBody, &payload); err != nil {
			return inboundSCMEvent{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid GitHub status payload", err)
		}
		branch := strings.TrimPrefix(payload.Ref, "refs/heads/")
		if branch == "" && len(payload.Branches) > 0 {
			branch = payload.Branches[0].Name
		}
		return inboundSCMEvent{
			Kind:       inboundKindCIStatus,
			HeadBranch: branch,
			CIStatus:   normalizeCIStatus(payload.State, payload.State),
		}, nil

	default:
		// Fallback if header omitted in direct test calls: infer from JSON structure
		if ev == "" {
			var probe map[string]json.RawMessage
			if err := json.Unmarshal(rawBody, &probe); err == nil {
				if _, ok := probe["issue"]; ok {
					return parseGitHubWebhook("issues", rawBody)
				}
				if _, ok := probe["pull_request"]; ok {
					return parseGitHubWebhook("pull_request", rawBody)
				}
				if _, ok := probe["check_run"]; ok {
					return parseGitHubWebhook("check_run", rawBody)
				}
				if _, ok := probe["check_suite"]; ok {
					return parseGitHubWebhook("check_suite", rawBody)
				}
			}
		}
		return inboundSCMEvent{Kind: inboundKindIgnore}, nil
	}
}

func parseGiteeWebhook(conn scmConnectionRecord, eventHeader string, rawBody []byte) (inboundSCMEvent, error) {
	var probe struct {
		HookName string `json:"hook_name"`
		Action   string `json:"action"`
		Issue    *struct {
			ID      int64           `json:"id"`
			Number  json.RawMessage `json:"number"`
			Title   string          `json:"title"`
			Body    string          `json:"body"`
			HTMLURL string          `json:"html_url"`
			State   string          `json:"state"`
		} `json:"issue"`
		PullRequest *struct {
			ID      int64  `json:"id"`
			Number  int64  `json:"number"`
			Title   string `json:"title"`
			Body    string `json:"body"`
			HTMLURL string `json:"html_url"`
			State   string `json:"state"`
			Merged  bool   `json:"merged"`
			Head    struct {
				Ref string `json:"ref"`
			} `json:"head"`
		} `json:"pull_request"`
		Build *struct {
			Status   string `json:"status"`
			Branch   string `json:"branch"`
			PRNumber int64  `json:"pr_number"`
		} `json:"build"`
		State  string `json:"state"`
		Branch string `json:"branch"`
	}
	if err := json.Unmarshal(rawBody, &probe); err != nil {
		return inboundSCMEvent{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid Gitee webhook payload", err)
	}

	ev := strings.ToLower(strings.TrimSpace(eventHeader))
	hk := strings.ToLower(strings.TrimSpace(probe.HookName))
	if probe.Issue != nil && (ev == "issue hook" || hk == "issue_hooks" || ev == "") {
		num, issueURL := giteeIssueReference(conn, probe.Issue.Number, probe.Issue.ID, probe.Issue.HTMLURL)
		if num <= 0 {
			return inboundSCMEvent{Kind: inboundKindIgnore}, nil
		}
		state := normalizeRemoteState(probe.Issue.State)
		if strings.EqualFold(probe.Action, "closed") || strings.EqualFold(probe.Action, "close") {
			state = "closed"
		} else if strings.EqualFold(probe.Action, "reopen") || strings.EqualFold(probe.Action, "open") {
			state = "open"
		}
		return inboundSCMEvent{
			Kind:           inboundKindIssue,
			Action:         probe.Action,
			ExternalNumber: num,
			GiteeIssueID:   probe.Issue.ID,
			Title:          strings.TrimSpace(probe.Issue.Title),
			DescriptionMD:  probe.Issue.Body,
			ExternalURL:    issueURL,
			ExternalState:  state,
		}, nil
	}
	if probe.PullRequest != nil && (ev == "merge request hook" || hk == "merge_request_hooks" || ev == "") {
		num := probe.PullRequest.Number
		if num <= 0 {
			num = probe.PullRequest.ID
		}
		if num <= 0 {
			return inboundSCMEvent{Kind: inboundKindIgnore}, nil
		}
		state := normalizeRemoteState(probe.PullRequest.State)
		if probe.PullRequest.Merged || strings.EqualFold(probe.Action, "merge") {
			state = "merged"
		} else if strings.EqualFold(probe.Action, "close") || strings.EqualFold(probe.Action, "closed") {
			state = "closed"
		}
		return inboundSCMEvent{
			Kind:           inboundKindPullRequest,
			Action:         probe.Action,
			ExternalNumber: num,
			Title:          strings.TrimSpace(probe.PullRequest.Title),
			DescriptionMD:  probe.PullRequest.Body,
			ExternalURL:    probe.PullRequest.HTMLURL,
			ExternalState:  state,
			HeadBranch:     probe.PullRequest.Head.Ref,
		}, nil
	}
	if probe.Build != nil {
		var prNums []int64
		if probe.Build.PRNumber > 0 {
			prNums = append(prNums, probe.Build.PRNumber)
		}
		return inboundSCMEvent{
			Kind:       inboundKindCIStatus,
			HeadBranch: probe.Build.Branch,
			CIStatus:   normalizeCIStatus(probe.Build.Status, probe.Build.Status),
			PRNumbers:  prNums,
		}, nil
	}
	return inboundSCMEvent{Kind: inboundKindIgnore}, nil
}

func parseGitLabWebhook(eventHeader string, rawBody []byte) (inboundSCMEvent, error) {
	var payload struct {
		ObjectKind       string `json:"object_kind"`
		ObjectAttributes struct {
			ID           int64  `json:"id"`
			IID          int64  `json:"iid"`
			Title        string `json:"title"`
			Description  string `json:"description"`
			URL          string `json:"url"`
			State        string `json:"state"`
			Action       string `json:"action"`
			SourceBranch string `json:"source_branch"`
			Status       string `json:"status"`
			Ref          string `json:"ref"`
		} `json:"object_attributes"`
		MergeRequest *struct {
			IID          int64  `json:"iid"`
			SourceBranch string `json:"source_branch"`
		} `json:"merge_request"`
	}
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		return inboundSCMEvent{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid GitLab webhook payload", err)
	}

	kind := strings.ToLower(strings.TrimSpace(payload.ObjectKind))
	if kind == "" {
		ev := strings.ToLower(strings.TrimSpace(eventHeader))
		switch ev {
		case "issue hook":
			kind = "issue"
		case "merge request hook":
			kind = "merge_request"
		case "pipeline hook":
			kind = "pipeline"
		}
	}

	switch kind {
	case "issue":
		num := payload.ObjectAttributes.IID
		if num <= 0 {
			num = payload.ObjectAttributes.ID
		}
		if num <= 0 {
			return inboundSCMEvent{Kind: inboundKindIgnore}, nil
		}
		state := normalizeRemoteState(payload.ObjectAttributes.State)
		if strings.EqualFold(payload.ObjectAttributes.Action, "close") {
			state = "closed"
		} else if strings.EqualFold(payload.ObjectAttributes.Action, "reopen") {
			state = "open"
		}
		return inboundSCMEvent{
			Kind:           inboundKindIssue,
			Action:         payload.ObjectAttributes.Action,
			ExternalNumber: num,
			Title:          strings.TrimSpace(payload.ObjectAttributes.Title),
			DescriptionMD:  payload.ObjectAttributes.Description,
			ExternalURL:    payload.ObjectAttributes.URL,
			ExternalState:  state,
		}, nil

	case "merge_request":
		num := payload.ObjectAttributes.IID
		if num <= 0 {
			num = payload.ObjectAttributes.ID
		}
		if num <= 0 {
			return inboundSCMEvent{Kind: inboundKindIgnore}, nil
		}
		state := normalizeRemoteState(payload.ObjectAttributes.State)
		if strings.EqualFold(payload.ObjectAttributes.Action, "merge") {
			state = "merged"
		} else if strings.EqualFold(payload.ObjectAttributes.Action, "close") && state != "merged" {
			state = "closed"
		}
		return inboundSCMEvent{
			Kind:           inboundKindPullRequest,
			Action:         payload.ObjectAttributes.Action,
			ExternalNumber: num,
			Title:          strings.TrimSpace(payload.ObjectAttributes.Title),
			DescriptionMD:  payload.ObjectAttributes.Description,
			ExternalURL:    payload.ObjectAttributes.URL,
			ExternalState:  state,
			HeadBranch:     payload.ObjectAttributes.SourceBranch,
		}, nil

	case "pipeline":
		var prNums []int64
		branch := strings.TrimPrefix(payload.ObjectAttributes.Ref, "refs/heads/")
		if payload.MergeRequest != nil {
			if payload.MergeRequest.IID > 0 {
				prNums = append(prNums, payload.MergeRequest.IID)
			}
			if branch == "" {
				branch = payload.MergeRequest.SourceBranch
			}
		}
		return inboundSCMEvent{
			Kind:       inboundKindCIStatus,
			HeadBranch: branch,
			CIStatus:   normalizeCIStatus(payload.ObjectAttributes.Status, payload.ObjectAttributes.Status),
			PRNumbers:  prNums,
		}, nil

	default:
		return inboundSCMEvent{Kind: inboundKindIgnore}, nil
	}
}

func normalizeCIStatus(status, conclusion string) string {
	c := strings.ToLower(strings.TrimSpace(conclusion))
	st := strings.ToLower(strings.TrimSpace(status))
	switch c {
	case "success", "passed", "neutral", "skipped":
		return "success"
	case "failure", "failed", "timed_out", "cancelled", "canceled", "action_required", "error":
		return "failure"
	}
	switch st {
	case "success", "passed":
		return "success"
	case "failure", "failed", "error", "canceled", "cancelled":
		return "failure"
	case "queued", "in_progress", "pending", "running", "waiting_for_resource", "preparing", "created":
		return "pending"
	case "completed":
		return "success"
	default:
		return "pending"
	}
}

func (s *Service) processInboundEvent(ctx context.Context, conn scmConnectionRecord, evt inboundSCMEvent) (int32, error) {
	if evt.Kind == inboundKindIgnore {
		return 0, nil
	}

	syncCtx := withInboundSyncContext(ctx)
	nowMs := s.clock()

	switch evt.Kind {
	case inboundKindIssue:
		if !conn.SyncIssues {
			return 0, nil
		}
		unlock := s.extLock.lock(fmt.Sprintf("%s:%s:%d", conn.ID, protocol.ScmLinkKindIssue, evt.ExternalNumber))
		defer unlock()
		wi, link, err := s.applyIssueEvent(syncCtx, conn, evt, nowMs)
		if err != nil {
			return 0, err
		}
		s.recordSyncSnapshot(link.ID, wi.Title, wi.DescriptionMD, link.ExternalState)
		s.afterInboundWorkSync(syncCtx, conn.ChannelID, wi)
		s.notifyAutopilotHook(syncCtx, conn, evt, wi.ID)
		return 1, nil

	case inboundKindPullRequest:
		if !conn.SyncPRs {
			return 0, nil
		}
		unlock := s.extLock.lock(fmt.Sprintf("%s:%s:%d", conn.ID, protocol.ScmLinkKindPullRequest, evt.ExternalNumber))
		defer unlock()
		wi, link, err := s.applyPullRequestEvent(syncCtx, conn, evt, nowMs)
		if err != nil {
			return 0, err
		}
		s.recordSyncSnapshot(link.ID, wi.Title, wi.DescriptionMD, link.ExternalState)
		s.afterInboundWorkSync(syncCtx, conn.ChannelID, wi)
		s.notifyAutopilotHook(syncCtx, conn, evt, wi.ID)
		return 1, nil

	case inboundKindPRComment:
		if !conn.SyncPRs {
			return 0, nil
		}
		var workItemID string
		if link, lErr := s.getSCMWorkLinkByExternal(syncCtx, conn.ID, protocol.ScmLinkKindPullRequest, evt.ExternalNumber); lErr == nil {
			workItemID = link.WorkItemID
		}
		s.notifyAutopilotHook(syncCtx, conn, evt, workItemID)
		return 1, nil

	case inboundKindCIStatus:
		links, err := s.findCIRelevantLinks(syncCtx, conn.ID, evt)
		if err != nil {
			return 0, err
		}
		if len(links) == 0 {
			if evt.CIStatus == "failure" {
				s.notifyAutopilotHook(syncCtx, conn, evt, "")
			}
			return 0, nil
		}
		seenWI := make(map[string]struct{})
		var processed int32
		for _, link := range links {
			if err := s.updateSCMWorkLinkCIStatus(syncCtx, link.ID, evt.CIStatus, nowMs); err != nil {
				return processed, err
			}
			processed++
			if _, ok := seenWI[link.WorkItemID]; !ok {
				seenWI[link.WorkItemID] = struct{}{}
				if wi, err := s.store.GetWorkItem(syncCtx, conn.ChannelID, link.WorkItemID); err == nil {
					s.afterInboundWorkSync(syncCtx, conn.ChannelID, wi)
				}
				if evt.CIStatus == "failure" {
					s.notifyAutopilotHook(syncCtx, conn, evt, link.WorkItemID)
				}
			}
		}
		return processed, nil

	default:
		return 0, nil
	}
}

func (s *Service) applyIssueEvent(ctx context.Context, conn scmConnectionRecord, evt inboundSCMEvent, nowMs int64) (protocol.WorkItemDto, scmWorkLinkRecord, error) {
	existingLink, err := s.getSCMWorkLinkByExternal(ctx, conn.ID, protocol.ScmLinkKindIssue, evt.ExternalNumber)
	if errors.Is(err, ErrNotFound) && evt.GiteeIssueID > 0 && evt.ExternalNumber >= giteeSurrogateBit {
		existingLink, err = s.getSCMWorkLinkByExternal(ctx, conn.ID, protocol.ScmLinkKindIssue, evt.GiteeIssueID)
		if err == nil {
			evt.ExternalNumber = existingLink.ExternalNumber
		}
	}
	if err != nil && !errors.Is(err, ErrNotFound) {
		return protocol.WorkItemDto{}, scmWorkLinkRecord{}, err
	}

	targetStatus := protocol.WorkItemStatusTodo
	var targetProgress int32 = 0
	if evt.ExternalState == "closed" {
		targetStatus = protocol.WorkItemStatusDone
		targetProgress = 100
	}

	var wi protocol.WorkItemDto
	if err == nil {
		cur, gErr := s.store.GetWorkItem(ctx, conn.ChannelID, existingLink.WorkItemID)
		if gErr == nil {
			patch := store.WorkItemPatch{}
			needPatch := false
			if evt.Title != "" && evt.Title != cur.Title {
				t := evt.Title
				patch.Title = &t
				needPatch = true
			}
			if evt.DescriptionMD != "" && evt.DescriptionMD != cur.DescriptionMD {
				patch.DescriptionMD = &evt.DescriptionMD
				needPatch = true
			}
			if evt.ExternalState == "closed" && cur.Status != protocol.WorkItemStatusDone && cur.Status != protocol.WorkItemStatusCancelled {
				st := protocol.WorkItemStatusDone
				pct := int32(100)
				patch.Status = &st
				patch.ProgressPct = &pct
				needPatch = true
			} else if evt.ExternalState == "open" && (cur.Status == protocol.WorkItemStatusDone || cur.Status == protocol.WorkItemStatusCancelled) {
				st := protocol.WorkItemStatusTodo
				pct := int32(0)
				patch.Status = &st
				patch.ProgressPct = &pct
				needPatch = true
			}
			if needPatch {
				wi, err = s.store.PatchWorkItem(ctx, conn.ChannelID, cur.ID, patch, nowMs)
				if err != nil {
					return protocol.WorkItemDto{}, scmWorkLinkRecord{}, err
				}
			} else {
				wi = cur
			}
		} else if !errors.Is(gErr, store.ErrNotFound) {
			return protocol.WorkItemDto{}, scmWorkLinkRecord{}, gErr
		}
	}

	if wi.ID == "" {
		title := evt.Title
		if title == "" {
			title = fmt.Sprintf("[%s] Issue #%d", conn.RepoFullName, evt.ExternalNumber)
		}
		defaultConv := s.pickBadgeConversationID(ctx, conn.ChannelID, nil)
		var srcConvPtr *string
		if defaultConv != "" {
			srcConvPtr = &defaultConv
		}
		wi, err = s.store.CreateWorkItemSequential(ctx, store.WorkItemRecord{
			ID:                   protocol.NewID(protocol.IdPrefixWorkItem),
			ChannelID:            conn.ChannelID,
			Title:                title,
			DescriptionMD:        evt.DescriptionMD,
			Status:               targetStatus,
			Priority:             protocol.WorkItemPriorityMedium,
			ProgressPct:          targetProgress,
			SourceConversationID: srcConvPtr,
			Labels:               []string{"scm:" + string(conn.Provider)},
			CreatedBy:            "system",
			CreatedAt:            nowMs,
			UpdatedAt:            nowMs,
		})
		if err != nil {
			return protocol.WorkItemDto{}, scmWorkLinkRecord{}, err
		}
	}

	link, err := s.upsertSCMWorkLink(ctx, scmWorkLinkRecord{
		ChannelID:       conn.ChannelID,
		WorkItemID:      wi.ID,
		SCMConnectionID: conn.ID,
		Provider:        conn.Provider,
		LinkKind:        protocol.ScmLinkKindIssue,
		ExternalNumber:  evt.ExternalNumber,
		ExternalURL:     evt.ExternalURL,
		ExternalState:   evt.ExternalState,
		UpdatedAt:       nowMs,
	})
	if err != nil {
		return protocol.WorkItemDto{}, scmWorkLinkRecord{}, err
	}
	return wi, link, nil
}

func (s *Service) applyPullRequestEvent(ctx context.Context, conn scmConnectionRecord, evt inboundSCMEvent, nowMs int64) (protocol.WorkItemDto, scmWorkLinkRecord, error) {
	var wi protocol.WorkItemDto
	existingLink, err := s.getSCMWorkLinkByExternal(ctx, conn.ID, protocol.ScmLinkKindPullRequest, evt.ExternalNumber)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return protocol.WorkItemDto{}, scmWorkLinkRecord{}, err
	}
	if err == nil {
		if cur, gErr := s.store.GetWorkItem(ctx, conn.ChannelID, existingLink.WorkItemID); gErr == nil {
			wi = cur
		}
	}

	// Try matching existing work item by explicit wrk_... ID or #N issue reference in PR title/body
	if wi.ID == "" {
		combined := evt.Title + "\n" + evt.DescriptionMD
		if wid := workItemIDRegex.FindString(combined); wid != "" {
			if cur, gErr := s.store.GetWorkItem(ctx, conn.ChannelID, wid); gErr == nil {
				wi = cur
			}
		}
	}
	if wi.ID == "" {
		combined := evt.Title + "\n" + evt.DescriptionMD
		for _, m := range issueNumRegex.FindAllStringSubmatch(combined, -1) {
			if len(m) < 2 {
				continue
			}
			num, pErr := strconv.ParseInt(m[1], 10, 64)
			if pErr != nil || num <= 0 {
				continue
			}
			if issueLink, lErr := s.getSCMWorkLinkByExternal(ctx, conn.ID, protocol.ScmLinkKindIssue, num); lErr == nil {
				if cur, gErr := s.store.GetWorkItem(ctx, conn.ChannelID, issueLink.WorkItemID); gErr == nil {
					wi = cur
					break
				}
			}
		}
	}

	if wi.ID == "" {
		title := evt.Title
		if title == "" {
			title = fmt.Sprintf("[%s] PR #%d", conn.RepoFullName, evt.ExternalNumber)
		}
		st := protocol.WorkItemStatusInReview
		var pct int32 = 50
		if evt.ExternalState == "merged" {
			st = protocol.WorkItemStatusDone
			pct = 100
		} else if evt.ExternalState == "closed" {
			st = protocol.WorkItemStatusCancelled
		}
		defaultConv := s.pickBadgeConversationID(ctx, conn.ChannelID, nil)
		var srcConvPtr *string
		if defaultConv != "" {
			srcConvPtr = &defaultConv
		}
		var cErr error
		wi, cErr = s.store.CreateWorkItemSequential(ctx, store.WorkItemRecord{
			ID:                   protocol.NewID(protocol.IdPrefixWorkItem),
			ChannelID:            conn.ChannelID,
			Title:                title,
			DescriptionMD:        evt.DescriptionMD,
			Status:               st,
			Priority:             protocol.WorkItemPriorityMedium,
			ProgressPct:          pct,
			SourceConversationID: srcConvPtr,
			Labels:               []string{"scm:" + string(conn.Provider)},
			CreatedBy:            "system",
			CreatedAt:            nowMs,
			UpdatedAt:            nowMs,
		})
		if cErr != nil {
			return protocol.WorkItemDto{}, scmWorkLinkRecord{}, cErr
		}
	} else {
		patch := store.WorkItemPatch{}
		needPatch := false
		switch evt.ExternalState {
		case "merged":
			if wi.Status != protocol.WorkItemStatusDone {
				st := protocol.WorkItemStatusDone
				pct := int32(100)
				patch.Status = &st
				patch.ProgressPct = &pct
				needPatch = true
			}
		case "open":
			if wi.Status == protocol.WorkItemStatusBacklog || wi.Status == protocol.WorkItemStatusTodo || wi.Status == protocol.WorkItemStatusInProgress {
				st := protocol.WorkItemStatusInReview
				patch.Status = &st
				needPatch = true
			}
		}
		if needPatch {
			var pErr error
			wi, pErr = s.store.PatchWorkItem(ctx, conn.ChannelID, wi.ID, patch, nowMs)
			if pErr != nil {
				return protocol.WorkItemDto{}, scmWorkLinkRecord{}, pErr
			}
		}
	}

	link, err := s.upsertSCMWorkLink(ctx, scmWorkLinkRecord{
		ChannelID:       conn.ChannelID,
		WorkItemID:      wi.ID,
		SCMConnectionID: conn.ID,
		Provider:        conn.Provider,
		LinkKind:        protocol.ScmLinkKindPullRequest,
		ExternalNumber:  evt.ExternalNumber,
		ExternalURL:     evt.ExternalURL,
		ExternalState:   evt.ExternalState,
		HeadBranch:      evt.HeadBranch,
		UpdatedAt:       nowMs,
	})
	if err != nil {
		return protocol.WorkItemDto{}, scmWorkLinkRecord{}, err
	}
	return wi, link, nil
}

func (s *Service) findCIRelevantLinks(ctx context.Context, connID string, evt inboundSCMEvent) ([]scmWorkLinkRecord, error) {
	seen := make(map[string]struct{})
	var out []scmWorkLinkRecord
	for _, prNum := range evt.PRNumbers {
		link, err := s.getSCMWorkLinkByExternal(ctx, connID, protocol.ScmLinkKindPullRequest, prNum)
		if err == nil {
			if _, ok := seen[link.ID]; !ok {
				seen[link.ID] = struct{}{}
				out = append(out, link)
			}
		}
	}
	if evt.HeadBranch != "" {
		branchLinks, err := s.listSCMPRLinksByBranch(ctx, connID, evt.HeadBranch)
		if err != nil {
			return nil, err
		}
		for _, link := range branchLinks {
			if _, ok := seen[link.ID]; !ok {
				seen[link.ID] = struct{}{}
				out = append(out, link)
			}
		}
	}
	return out, nil
}

func (s *Service) afterInboundWorkSync(ctx context.Context, channelID string, wi protocol.WorkItemDto) {
	if b := s.getBroadcaster(); b != nil {
		wiCopy := wi
		wid := wi.ID
		b.BroadcastWorkUpdated(channelID, protocol.ExecWorkUpdatedPayload{
			ChannelID:  channelID,
			ChangeKind: protocol.ExecWorkChangeKindSCMSynced,
			WorkItem:   &wiCopy,
			WorkItemID: &wid,
		})
	}
	s.syncWorkCardBadge(ctx, channelID, wi)
}

func (s *Service) pickBadgeConversationID(ctx context.Context, channelID string, hint *string) string {
	if hint != nil && strings.TrimSpace(*hint) != "" {
		return strings.TrimSpace(*hint)
	}
	convs, err := s.store.ListConversations(ctx, channelID, "")
	if err != nil || len(convs) == 0 {
		return ""
	}
	for _, c := range convs {
		if c.Kind == protocol.ConversationKindGroup && c.Visibility == protocol.ConversationVisibilityMembers {
			return c.ID
		}
	}
	for _, c := range convs {
		if c.Kind != protocol.ConversationKindMemberDM && c.Kind != protocol.ConversationKindAgentDM {
			return c.ID
		}
	}
	return convs[0].ID
}

func (s *Service) syncWorkCardBadge(ctx context.Context, channelID string, wi protocol.WorkItemDto) {
	bridge := s.getIMBridge()
	if bridge == nil {
		return
	}
	unlock := s.badgeLock.lock(wi.ID)
	defer unlock()
	convID := s.pickBadgeConversationID(ctx, channelID, wi.SourceConversationID)
	if convID == "" {
		return
	}
	links, err := s.listSCMWorkLinksByWorkItem(ctx, channelID, wi.ID)
	if err != nil {
		return
	}
	linkDtos := make([]protocol.ScmWorkLinkDto, 0, len(links))
	var summaryParts []string
	for _, l := range links {
		linkDtos = append(linkDtos, l.toDto())
		part := fmt.Sprintf("%s#%d(%s)", l.LinkKind, l.ExternalNumber, l.ExternalState)
		if l.CIStatus != nil && *l.CIStatus != "" {
			part += " CI:" + *l.CIStatus
		}
		summaryParts = append(summaryParts, part)
	}
	bodyText := fmt.Sprintf("[SCM] %s [%s]", wi.Title, wi.Status)
	if len(summaryParts) > 0 {
		bodyText += " — " + strings.Join(summaryParts, ", ")
	}
	payloadJSON := map[string]json.RawMessage{}
	if raw, err := json.Marshal(wi.ID); err == nil {
		payloadJSON["work_item_id"] = raw
	}
	if raw, err := json.Marshal(wi.Title); err == nil {
		payloadJSON["title"] = raw
	}
	if raw, err := json.Marshal(wi.Status); err == nil {
		payloadJSON["status"] = raw
	}
	if raw, err := json.Marshal(linkDtos); err == nil {
		payloadJSON["scm_links"] = raw
	}

	clientMsgID := "scm_badge_" + wi.ID
	if msgID, err := s.findSCMBadgeMessageID(ctx, channelID, convID, clientMsgID); err == nil && msgID != "" {
		if _, editErr := bridge.EditMessage(ctx, channelID, "system", msgID, bodyText, payloadJSON); editErr == nil {
			return
		}
	}
	_, _ = bridge.PostSystemOrAgentMessage(ctx, im.SystemMessageParams{
		ChannelID:    channelID,
		Conversation: convID,
		SenderKind:   protocol.MessageSenderKindSystem,
		SenderID:     "system",
		ClientMsgID:  clientMsgID,
		Kind:         protocol.MessageKindWorkCard,
		BodyText:     bodyText,
		PayloadJSON:  payloadJSON,
	})
}
