package scm

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

type GitLabProvider struct{}

func NewGitLabProvider() *GitLabProvider { return &GitLabProvider{} }

func (p *GitLabProvider) ID() protocol.ScmProvider { return protocol.ScmProviderGitlab }
func (p *GitLabProvider) Name() string             { return "GitLab" }

func (p *GitLabProvider) apiBase(baseURL string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(b, "/api/v4") {
		return b
	}
	return b + "/api/v4"
}

func (p *GitLabProvider) ValidateRepo(baseURL, repoFullName string) (string, string, error) {
	normBase, err := normalizeBaseURL(baseURL)
	if err != nil {
		return "", "", err
	}
	normRepo, err := validateMultiSegmentRepo(repoFullName, 2, "repo_full_name must be in group/repo format")
	if err != nil {
		return "", "", err
	}
	return normBase, normRepo, nil
}

func (p *GitLabProvider) RegisterWebhook(ctx context.Context, client JSONRequester, cfg RepoConfig, token, webhookURL string) error {
	escaped := url.PathEscape(cfg.RepoFullName)
	endpoint := fmt.Sprintf("%s/projects/%s/hooks", p.apiBase(cfg.BaseURL), escaped)
	payload := map[string]any{
		"url":                   webhookURL,
		"token":                 cfg.WebhookSecret,
		"issues_events":         cfg.SyncIssues,
		"merge_requests_events": cfg.SyncPRs,
		"pipeline_events":       true,
		"push_events":           true,
	}
	return client.DoJSON(ctx, http.MethodPost, endpoint, map[string]string{
		"PRIVATE-TOKEN": token,
	}, payload, nil)
}

func (p *GitLabProvider) CreateIssue(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, item protocol.WorkItemDto) (remoteItemResult, error) {
	escaped := url.PathEscape(cfg.RepoFullName)
	endpoint := fmt.Sprintf("%s/projects/%s/issues", p.apiBase(cfg.BaseURL), escaped)
	var res struct {
		IID    int64  `json:"iid"`
		WebURL string `json:"web_url"`
		State  string `json:"state"`
	}
	err := client.DoJSON(ctx, http.MethodPost, endpoint, map[string]string{
		"PRIVATE-TOKEN": token,
	}, map[string]any{
		"title":       item.Title,
		"description": item.DescriptionMD,
	}, &res)
	if err != nil {
		return remoteItemResult{}, err
	}
	return remoteItemResult{Number: res.IID, URL: res.WebURL, State: normalizeRemoteState(res.State)}, nil
}

func (p *GitLabProvider) UpdateIssueOrPR(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, link scmWorkLinkRecord, title, descMD, targetState string) error {
	escaped := url.PathEscape(cfg.RepoFullName)
	kindSeg := "issues"
	if link.LinkKind == protocol.ScmLinkKindPullRequest {
		kindSeg = "merge_requests"
	}
	endpoint := fmt.Sprintf("%s/projects/%s/%s/%d", p.apiBase(cfg.BaseURL), escaped, kindSeg, link.ExternalNumber)
	stateEvent := "reopen"
	if targetState == "closed" {
		stateEvent = "close"
	}
	body := map[string]any{
		"title":       title,
		"state_event": stateEvent,
	}
	if descMD != "" {
		body["description"] = descMD
	}
	return client.DoJSON(ctx, http.MethodPut, endpoint, map[string]string{
		"PRIVATE-TOKEN": token,
	}, body, nil)
}

func (p *GitLabProvider) SyncIssues(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, opts SyncOptions) ([]RemoteIssue, error) {
	escaped := url.PathEscape(cfg.RepoFullName)
	state := strings.TrimSpace(opts.State)
	if state == "" || state == "open" {
		state = "opened"
	}
	limit := opts.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	page := opts.Page
	if page <= 0 {
		page = 1
	}
	endpoint := fmt.Sprintf("%s/projects/%s/issues?state=%s&per_page=%d&page=%d", p.apiBase(cfg.BaseURL), escaped, url.QueryEscape(state), limit, page)
	var raw []struct {
		IID         int64    `json:"iid"`
		Title       string   `json:"title"`
		Description string   `json:"description"`
		WebURL      string   `json:"web_url"`
		State       string   `json:"state"`
		Labels      []string `json:"labels"`
	}
	if err := client.DoJSON(ctx, http.MethodGet, endpoint, map[string]string{
		"PRIVATE-TOKEN": token,
	}, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]RemoteIssue, 0, len(raw))
	for _, it := range raw {
		out = append(out, RemoteIssue{
			Number:        it.IID,
			Title:         it.Title,
			DescriptionMD: it.Description,
			URL:           it.WebURL,
			State:         normalizeRemoteState(it.State),
			Labels:        it.Labels,
		})
	}
	return out, nil
}

func (p *GitLabProvider) ListPullRequests(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, opts SyncOptions) ([]RemotePullRequest, error) {
	escaped := url.PathEscape(cfg.RepoFullName)
	state := strings.TrimSpace(opts.State)
	if state == "" || state == "open" {
		state = "opened"
	}
	limit := opts.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	page := opts.Page
	if page <= 0 {
		page = 1
	}
	endpoint := fmt.Sprintf("%s/projects/%s/merge_requests?state=%s&per_page=%d&page=%d", p.apiBase(cfg.BaseURL), escaped, url.QueryEscape(state), limit, page)
	var raw []struct {
		IID          int64  `json:"iid"`
		Title        string `json:"title"`
		Description  string `json:"description"`
		WebURL       string `json:"web_url"`
		State        string `json:"state"`
		SourceBranch string `json:"source_branch"`
		TargetBranch string `json:"target_branch"`
	}
	if err := client.DoJSON(ctx, http.MethodGet, endpoint, map[string]string{
		"PRIVATE-TOKEN": token,
	}, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]RemotePullRequest, 0, len(raw))
	for _, mr := range raw {
		out = append(out, RemotePullRequest{
			Number:        mr.IID,
			Title:         mr.Title,
			DescriptionMD: mr.Description,
			URL:           mr.WebURL,
			State:         normalizeRemoteState(mr.State),
			HeadBranch:    mr.SourceBranch,
			BaseBranch:    mr.TargetBranch,
		})
	}
	return out, nil
}

func (p *GitLabProvider) GetCIStatus(ctx context.Context, client JSONRequester, cfg RepoConfig, token, ref string) (RemoteCIStatus, error) {
	escaped := url.PathEscape(cfg.RepoFullName)
	endpoint := fmt.Sprintf("%s/projects/%s/pipelines?ref=%s&per_page=1", p.apiBase(cfg.BaseURL), escaped, url.QueryEscape(strings.TrimSpace(ref)))
	var raw []struct {
		Status string `json:"status"`
		WebURL string `json:"web_url"`
	}
	if err := client.DoJSON(ctx, http.MethodGet, endpoint, map[string]string{
		"PRIVATE-TOKEN": token,
	}, nil, &raw); err != nil {
		return RemoteCIStatus{}, err
	}
	if len(raw) == 0 {
		return RemoteCIStatus{Ref: ref, Status: "pending"}, nil
	}
	return RemoteCIStatus{
		Ref:       ref,
		Status:    normalizeCIStatus(raw[0].Status, raw[0].Status),
		TargetURL: raw[0].WebURL,
	}, nil
}

func (p *GitLabProvider) TriggerPipeline(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, req PipelineTriggerRequest) (PipelineRunInfo, error) {
	escaped := url.PathEscape(cfg.RepoFullName)
	ref := strings.TrimSpace(req.Ref)
	if ref == "" {
		ref = "main"
	}
	endpoint := fmt.Sprintf("%s/projects/%s/pipeline", p.apiBase(cfg.BaseURL), escaped)
	var res struct {
		ID     int64  `json:"id"`
		Status string `json:"status"`
		WebURL string `json:"web_url"`
	}
	if err := client.DoJSON(ctx, http.MethodPost, endpoint, map[string]string{
		"PRIVATE-TOKEN": token,
	}, map[string]any{
		"ref": ref,
	}, &res); err != nil {
		return PipelineRunInfo{}, err
	}
	return PipelineRunInfo{
		RunID:    strconv.FormatInt(res.ID, 10),
		Provider: string(protocol.ScmProviderGitlab),
		Status:   firstNonEmptyStr(res.Status, "queued"),
		WebURL:   res.WebURL,
	}, nil
}

func (p *GitLabProvider) VerifyWebhook(secret string, hdr http.Header, _ []byte, _ int64, _ time.Duration) error {
	if strings.TrimSpace(secret) == "" {
		return ErrInvalidWebhookSignature
	}
	tok := strings.TrimSpace(hdr.Get("X-Gitlab-Token"))
	if tok == "" {
		return ErrInvalidWebhookSignature
	}
	if subtle.ConstantTimeCompare([]byte(tok), []byte(secret)) != 1 {
		return ErrInvalidWebhookSignature
	}
	return nil
}

func (p *GitLabProvider) ParseEvent(_ RepoConfig, hdr http.Header, rawBody []byte) (inboundSCMEvent, error) {
	return parseGitLabWebhook(hdr.Get("X-Gitlab-Event"), rawBody)
}
