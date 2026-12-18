package scm

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

type GitHubProvider struct{}

func NewGitHubProvider() *GitHubProvider { return &GitHubProvider{} }

func (p *GitHubProvider) ID() protocol.ScmProvider { return protocol.ScmProviderGithub }
func (p *GitHubProvider) Name() string             { return "GitHub" }

func (p *GitHubProvider) apiBase(baseURL string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if u, err := url.Parse(b); err == nil && strings.EqualFold(u.Hostname(), "github.com") {
		return "https://api.github.com"
	}
	return b
}

func (p *GitHubProvider) ValidateRepo(baseURL, repoFullName string) (string, string, error) {
	normBase, err := normalizeBaseURL(baseURL)
	if err != nil {
		return "", "", err
	}
	normRepo, err := validateExactSegmentRepo(repoFullName, 2, "repo_full_name must be in owner/repo format")
	if err != nil {
		return "", "", err
	}
	return normBase, normRepo, nil
}

func (p *GitHubProvider) RegisterWebhook(ctx context.Context, client JSONRequester, cfg RepoConfig, token, webhookURL string) error {
	endpoint := fmt.Sprintf("%s/repos/%s/hooks", p.apiBase(cfg.BaseURL), cfg.RepoFullName)
	payload := map[string]any{
		"name":   "web",
		"active": true,
		"events": []string{"issues", "issue_comment", "pull_request", "check_run", "check_suite", "status"},
		"config": map[string]any{
			"url":          webhookURL,
			"content_type": "json",
			"secret":       cfg.WebhookSecret,
		},
	}
	return client.DoJSON(ctx, http.MethodPost, endpoint, map[string]string{
		"Authorization": "Bearer " + token,
	}, payload, nil)
}

func (p *GitHubProvider) CreateIssue(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, item protocol.WorkItemDto) (remoteItemResult, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/issues", p.apiBase(cfg.BaseURL), cfg.RepoFullName)
	var res struct {
		Number  int64  `json:"number"`
		HTMLURL string `json:"html_url"`
		State   string `json:"state"`
	}
	err := client.DoJSON(ctx, http.MethodPost, endpoint, map[string]string{
		"Authorization": "Bearer " + token,
	}, map[string]any{
		"title": item.Title,
		"body":  item.DescriptionMD,
	}, &res)
	if err != nil {
		return remoteItemResult{}, err
	}
	return remoteItemResult{Number: res.Number, URL: res.HTMLURL, State: normalizeRemoteState(res.State)}, nil
}

func (p *GitHubProvider) UpdateIssueOrPR(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, link scmWorkLinkRecord, title, descMD, targetState string) error {
	kindSeg := "issues"
	if link.LinkKind == protocol.ScmLinkKindPullRequest {
		kindSeg = "pulls"
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/%d", p.apiBase(cfg.BaseURL), cfg.RepoFullName, kindSeg, link.ExternalNumber)
	body := map[string]any{
		"title": title,
		"state": targetState,
	}
	if descMD != "" && link.LinkKind == protocol.ScmLinkKindIssue {
		body["body"] = descMD
	}
	return client.DoJSON(ctx, http.MethodPatch, endpoint, map[string]string{
		"Authorization": "Bearer " + token,
	}, body, nil)
}

func (p *GitHubProvider) SyncIssues(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, opts SyncOptions) ([]RemoteIssue, error) {
	state := strings.TrimSpace(opts.State)
	if state == "" {
		state = "open"
	}
	limit := opts.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	page := opts.Page
	if page <= 0 {
		page = 1
	}
	endpoint := fmt.Sprintf("%s/repos/%s/issues?state=%s&per_page=%d&page=%d", p.apiBase(cfg.BaseURL), cfg.RepoFullName, url.QueryEscape(state), limit, page)
	var raw []struct {
		Number      int64           `json:"number"`
		Title       string          `json:"title"`
		Body        string          `json:"body"`
		HTMLURL     string          `json:"html_url"`
		State       string          `json:"state"`
		PullRequest json.RawMessage `json:"pull_request"`
		Labels      []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := client.DoJSON(ctx, http.MethodGet, endpoint, map[string]string{
		"Authorization": "Bearer " + token,
	}, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]RemoteIssue, 0, len(raw))
	for _, it := range raw {
		if len(it.PullRequest) > 0 && string(it.PullRequest) != "null" {
			continue
		}
		labels := make([]string, 0, len(it.Labels))
		for _, lb := range it.Labels {
			if lb.Name != "" {
				labels = append(labels, lb.Name)
			}
		}
		out = append(out, RemoteIssue{
			Number:        it.Number,
			Title:         it.Title,
			DescriptionMD: it.Body,
			URL:           it.HTMLURL,
			State:         normalizeRemoteState(it.State),
			Labels:        labels,
		})
	}
	return out, nil
}

func (p *GitHubProvider) ListPullRequests(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, opts SyncOptions) ([]RemotePullRequest, error) {
	state := strings.TrimSpace(opts.State)
	if state == "" {
		state = "open"
	}
	limit := opts.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	page := opts.Page
	if page <= 0 {
		page = 1
	}
	endpoint := fmt.Sprintf("%s/repos/%s/pulls?state=%s&per_page=%d&page=%d", p.apiBase(cfg.BaseURL), cfg.RepoFullName, url.QueryEscape(state), limit, page)
	var raw []struct {
		Number   int64  `json:"number"`
		Title    string `json:"title"`
		Body     string `json:"body"`
		HTMLURL  string `json:"html_url"`
		State    string `json:"state"`
		MergedAt string `json:"merged_at"`
		Head     struct {
			Ref string `json:"ref"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := client.DoJSON(ctx, http.MethodGet, endpoint, map[string]string{
		"Authorization": "Bearer " + token,
	}, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]RemotePullRequest, 0, len(raw))
	for _, pr := range raw {
		st := normalizeRemoteState(pr.State)
		if pr.MergedAt != "" {
			st = "merged"
		}
		out = append(out, RemotePullRequest{
			Number:        pr.Number,
			Title:         pr.Title,
			DescriptionMD: pr.Body,
			URL:           pr.HTMLURL,
			State:         st,
			HeadBranch:    pr.Head.Ref,
			BaseBranch:    pr.Base.Ref,
		})
	}
	return out, nil
}

func (p *GitHubProvider) GetCIStatus(ctx context.Context, client JSONRequester, cfg RepoConfig, token, ref string) (RemoteCIStatus, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		ref = "HEAD"
	}
	endpoint := fmt.Sprintf("%s/repos/%s/commits/%s/status", p.apiBase(cfg.BaseURL), cfg.RepoFullName, url.PathEscape(ref))
	var res struct {
		State    string `json:"state"`
		Statuses []struct {
			TargetURL   string `json:"target_url"`
			Description string `json:"description"`
		} `json:"statuses"`
	}
	if err := client.DoJSON(ctx, http.MethodGet, endpoint, map[string]string{
		"Authorization": "Bearer " + token,
	}, nil, &res); err != nil {
		return RemoteCIStatus{}, err
	}
	ci := RemoteCIStatus{
		Ref:    ref,
		Status: normalizeCIStatus(res.State, res.State),
	}
	if len(res.Statuses) > 0 {
		ci.TargetURL = res.Statuses[0].TargetURL
		ci.Summary = res.Statuses[0].Description
	}
	return ci, nil
}

func (p *GitHubProvider) TriggerPipeline(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, req PipelineTriggerRequest) (PipelineRunInfo, error) {
	wf := strings.TrimSpace(req.WorkflowID)
	if wf == "" {
		wf = "ci.yml"
	}
	ref := strings.TrimSpace(req.Ref)
	if ref == "" {
		ref = "main"
	}
	endpoint := fmt.Sprintf("%s/repos/%s/actions/workflows/%s/dispatches", p.apiBase(cfg.BaseURL), cfg.RepoFullName, url.PathEscape(wf))
	body := map[string]any{
		"ref": ref,
	}
	if len(req.Variables) > 0 {
		body["inputs"] = req.Variables
	}
	if err := client.DoJSON(ctx, http.MethodPost, endpoint, map[string]string{
		"Authorization": "Bearer " + token,
	}, body, nil); err != nil {
		return PipelineRunInfo{}, err
	}
	return PipelineRunInfo{
		RunID:    "gh_dispatch_" + ref,
		Provider: string(protocol.ScmProviderGithub),
		Status:   "queued",
	}, nil
}

func (p *GitHubProvider) VerifyWebhook(secret string, hdr http.Header, rawBody []byte, _ int64, _ time.Duration) error {
	if strings.TrimSpace(secret) == "" {
		return ErrInvalidWebhookSignature
	}
	sig := strings.TrimSpace(hdr.Get("X-Hub-Signature-256"))
	if !strings.HasPrefix(strings.ToLower(sig), "sha256=") {
		return ErrInvalidWebhookSignature
	}
	hexPart := strings.TrimSpace(sig[len("sha256="):])
	got, err := hex.DecodeString(hexPart)
	if err != nil || len(got) != sha256.Size {
		return ErrInvalidWebhookSignature
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(rawBody)
	expected := mac.Sum(nil)
	if !hmac.Equal(got, expected) {
		return ErrInvalidWebhookSignature
	}
	return nil
}

func (p *GitHubProvider) ParseEvent(_ RepoConfig, hdr http.Header, rawBody []byte) (inboundSCMEvent, error) {
	return parseGitHubWebhook(hdr.Get("X-GitHub-Event"), rawBody)
}
