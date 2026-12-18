package scm

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

// CNBProvider implements native Tencent CNB (`cnb.cool` / `api.cnb.cool`) integration:
//   - Multi-segment repository paths (`group/sub-group/repo`)
//   - Bearer OpenAPI authentication (`Authorization: Bearer <token>`)
//   - `.cnb.yml` webhook events (`pull_request`, `pull_request.update`, `pull_request.merged`,
//     `pull_request.closed`, `pull_request.comment`, `issues`, `build.status` / `pipeline`)
//   - Optional capability interfaces: CloudWorkspaceProvider & PipelineTriggerProvider.
type CNBProvider struct{}

func NewCNBProvider() *CNBProvider { return &CNBProvider{} }

func (p *CNBProvider) ID() protocol.ScmProvider { return protocol.ScmProviderCnb }
func (p *CNBProvider) Name() string             { return "CNB (cnb.cool)" }

func (p *CNBProvider) apiBase(baseURL string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if b == "" {
		return "https://api.cnb.cool"
	}
	if u, err := url.Parse(b); err == nil {
		host := strings.ToLower(u.Hostname())
		if host == "cnb.cool" || host == "www.cnb.cool" {
			return "https://api.cnb.cool"
		}
	}
	return b
}

func (p *CNBProvider) headers(token string) map[string]string {
	return map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/vnd.cnb.api+json, application/json",
	}
}

func (p *CNBProvider) ValidateRepo(baseURL, repoFullName string) (string, string, error) {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "https://cnb.cool"
	}
	normBase, err := normalizeBaseURL(baseURL)
	if err != nil {
		return "", "", err
	}
	normRepo, err := validateMultiSegmentRepo(repoFullName, 2, "CNB repo_full_name must be in group/repo or group/sub-group/repo format")
	if err != nil {
		return "", "", err
	}
	return normBase, normRepo, nil
}

func (p *CNBProvider) RegisterWebhook(ctx context.Context, client JSONRequester, cfg RepoConfig, token, webhookURL string) error {
	endpoint := fmt.Sprintf("%s/%s/-/webhooks", p.apiBase(cfg.BaseURL), cfg.RepoFullName)
	events := []string{"issues", "pull_request", "pull_request.update", "pull_request.merged", "pull_request.comment", "build.status"}
	payload := map[string]any{
		"url":    webhookURL,
		"secret": cfg.WebhookSecret,
		"active": true,
		"events": events,
	}
	return client.DoJSON(ctx, http.MethodPost, endpoint, p.headers(token), payload, nil)
}

func (p *CNBProvider) CreateIssue(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, item protocol.WorkItemDto) (remoteItemResult, error) {
	endpoint := fmt.Sprintf("%s/%s/-/issues", p.apiBase(cfg.BaseURL), cfg.RepoFullName)
	var res struct {
		Number  int64  `json:"number"`
		ID      int64  `json:"id"`
		HTMLURL string `json:"html_url"`
		WebURL  string `json:"web_url"`
		URL     string `json:"url"`
		State   string `json:"state"`
	}
	err := client.DoJSON(ctx, http.MethodPost, endpoint, p.headers(token), map[string]any{
		"title": item.Title,
		"body":  item.DescriptionMD,
	}, &res)
	if err != nil {
		return remoteItemResult{}, err
	}
	num := res.Number
	if num <= 0 {
		num = res.ID
	}
	issueURL := firstNonEmptyStr(res.HTMLURL, res.WebURL, res.URL)
	if issueURL == "" && num > 0 {
		issueURL = fmt.Sprintf("%s/%s/-/issues/%d", strings.TrimRight(cfg.BaseURL, "/"), cfg.RepoFullName, num)
	}
	return remoteItemResult{
		Number: num,
		URL:    issueURL,
		State:  normalizeRemoteState(res.State),
	}, nil
}

func (p *CNBProvider) UpdateIssueOrPR(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, link scmWorkLinkRecord, title, descMD, targetState string) error {
	kindSeg := "issues"
	if link.LinkKind == protocol.ScmLinkKindPullRequest {
		kindSeg = "pulls"
	}
	endpoint := fmt.Sprintf("%s/%s/-/%s/%d", p.apiBase(cfg.BaseURL), cfg.RepoFullName, kindSeg, link.ExternalNumber)
	body := map[string]any{
		"title": title,
		"state": targetState,
	}
	if descMD != "" {
		body["body"] = descMD
	}
	return client.DoJSON(ctx, http.MethodPatch, endpoint, p.headers(token), body, nil)
}

func (p *CNBProvider) SyncIssues(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, opts SyncOptions) ([]RemoteIssue, error) {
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
	endpoint := fmt.Sprintf("%s/%s/-/issues?state=%s&page_size=%d&page=%d", p.apiBase(cfg.BaseURL), cfg.RepoFullName, url.QueryEscape(state), limit, page)
	var raw []struct {
		Number  int64  `json:"number"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
		WebURL  string `json:"web_url"`
		State   string `json:"state"`
		Labels  []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := client.DoJSON(ctx, http.MethodGet, endpoint, p.headers(token), nil, &raw); err != nil {
		return nil, err
	}
	out := make([]RemoteIssue, 0, len(raw))
	for _, it := range raw {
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
			URL:           firstNonEmptyStr(it.HTMLURL, it.WebURL),
			State:         normalizeRemoteState(it.State),
			Labels:        labels,
		})
	}
	return out, nil
}

func (p *CNBProvider) ListPullRequests(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, opts SyncOptions) ([]RemotePullRequest, error) {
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
	endpoint := fmt.Sprintf("%s/%s/-/pulls?state=%s&page_size=%d&page=%d", p.apiBase(cfg.BaseURL), cfg.RepoFullName, url.QueryEscape(state), limit, page)
	var raw []struct {
		Number  int64  `json:"number"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
		WebURL  string `json:"web_url"`
		State   string `json:"state"`
		Merged  bool   `json:"merged"`
		Head    struct {
			Ref string `json:"ref"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := client.DoJSON(ctx, http.MethodGet, endpoint, p.headers(token), nil, &raw); err != nil {
		return nil, err
	}
	out := make([]RemotePullRequest, 0, len(raw))
	for _, pr := range raw {
		st := normalizeRemoteState(pr.State)
		if pr.Merged {
			st = "merged"
		}
		out = append(out, RemotePullRequest{
			Number:        pr.Number,
			Title:         pr.Title,
			DescriptionMD: pr.Body,
			URL:           firstNonEmptyStr(pr.HTMLURL, pr.WebURL),
			State:         st,
			HeadBranch:    pr.Head.Ref,
			BaseBranch:    pr.Base.Ref,
		})
	}
	return out, nil
}

func (p *CNBProvider) GetCIStatus(ctx context.Context, client JSONRequester, cfg RepoConfig, token, ref string) (RemoteCIStatus, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		ref = "main"
	}
	endpoint := fmt.Sprintf("%s/%s/-/build/status/%s", p.apiBase(cfg.BaseURL), cfg.RepoFullName, url.PathEscape(ref))
	var res struct {
		Status    string `json:"status"`
		State     string `json:"state"`
		BuildURL  string `json:"build_url"`
		TargetURL string `json:"target_url"`
		Message   string `json:"message"`
	}
	if err := client.DoJSON(ctx, http.MethodGet, endpoint, p.headers(token), nil, &res); err != nil {
		return RemoteCIStatus{}, err
	}
	st := firstNonEmptyStr(res.Status, res.State)
	return RemoteCIStatus{
		Ref:       ref,
		Status:    normalizeCIStatus(st, st),
		TargetURL: firstNonEmptyStr(res.BuildURL, res.TargetURL),
		Summary:   res.Message,
	}, nil
}

// CreateCloudWorkspace implements CloudWorkspaceProvider for CNB cloud-native dev environments.
func (p *CNBProvider) CreateCloudWorkspace(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, req CloudWorkspaceRequest) (CloudWorkspaceInfo, error) {
	endpoint := fmt.Sprintf("%s/%s/-/workspace/start", p.apiBase(cfg.BaseURL), cfg.RepoFullName)
	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		branch = "main"
	}
	body := map[string]any{
		"branch": branch,
	}
	if req.Ref != "" {
		body["ref"] = req.Ref
	}
	if req.MachineSpec != "" {
		body["spec"] = req.MachineSpec
	}
	var res struct {
		SN         string `json:"sn"`
		ID         string `json:"id"`
		Status     string `json:"status"`
		WebURL     string `json:"web_url"`
		SSHCommand string `json:"ssh_command"`
	}
	if err := client.DoJSON(ctx, http.MethodPost, endpoint, p.headers(token), body, &res); err != nil {
		return CloudWorkspaceInfo{}, err
	}
	return CloudWorkspaceInfo{
		WorkspaceID: firstNonEmptyStr(res.SN, res.ID),
		Provider:    string(protocol.ScmProviderCnb),
		Status:      firstNonEmptyStr(res.Status, "starting"),
		WebURL:      res.WebURL,
		SSHCommand:  res.SSHCommand,
	}, nil
}

// TriggerPipeline implements PipelineTriggerProvider for `.cnb.yml` builds.
func (p *CNBProvider) TriggerPipeline(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, req PipelineTriggerRequest) (PipelineRunInfo, error) {
	endpoint := fmt.Sprintf("%s/%s/-/build/start", p.apiBase(cfg.BaseURL), cfg.RepoFullName)
	branch := strings.TrimSpace(req.Ref)
	if branch == "" {
		branch = "main"
	}
	event := strings.TrimSpace(req.Event)
	if event == "" {
		event = "api_trigger"
	}
	body := map[string]any{
		"branch": branch,
		"event":  event,
	}
	if len(req.Variables) > 0 {
		body["env"] = req.Variables
	}
	var res struct {
		SN       string `json:"sn"`
		BuildID  string `json:"build_id"`
		Status   string `json:"status"`
		BuildURL string `json:"build_url"`
	}
	if err := client.DoJSON(ctx, http.MethodPost, endpoint, p.headers(token), body, &res); err != nil {
		return PipelineRunInfo{}, err
	}
	return PipelineRunInfo{
		RunID:    firstNonEmptyStr(res.SN, res.BuildID),
		Provider: string(protocol.ScmProviderCnb),
		Status:   firstNonEmptyStr(res.Status, "queued"),
		WebURL:   res.BuildURL,
	}, nil
}

func (p *CNBProvider) VerifyWebhook(secret string, hdr http.Header, rawBody []byte, _ int64, _ time.Duration) error {
	if strings.TrimSpace(secret) == "" {
		return ErrInvalidWebhookSignature
	}
	// Support X-CNB-Signature-256 (HMAC-SHA256) or X-CNB-Token (shared secret header).
	if sig := strings.TrimSpace(hdr.Get("X-CNB-Signature-256")); sig != "" {
		hexPart := sig
		if strings.HasPrefix(strings.ToLower(sig), "sha256=") {
			hexPart = strings.TrimSpace(sig[len("sha256="):])
		}
		got, err := hex.DecodeString(hexPart)
		if err != nil || len(got) != sha256.Size {
			return ErrInvalidWebhookSignature
		}
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write(rawBody)
		if !hmac.Equal(got, mac.Sum(nil)) {
			return ErrInvalidWebhookSignature
		}
		return nil
	}
	if tok := strings.TrimSpace(hdr.Get("X-CNB-Token")); tok != "" {
		if subtle.ConstantTimeCompare([]byte(tok), []byte(secret)) != 1 {
			return ErrInvalidWebhookSignature
		}
		return nil
	}
	return ErrInvalidWebhookSignature
}

func (p *CNBProvider) ParseEvent(cfg RepoConfig, hdr http.Header, rawBody []byte) (inboundSCMEvent, error) {
	var payload struct {
		Event  string `json:"event"`
		Action string `json:"action"`
		Issue  *struct {
			Number  int64    `json:"number"`
			Title   string   `json:"title"`
			Body    string   `json:"body"`
			HTMLURL string   `json:"html_url"`
			WebURL  string   `json:"web_url"`
			State   string   `json:"state"`
			Labels  []struct {
				Name string `json:"name"`
			} `json:"labels"`
		} `json:"issue"`
		PullRequest *struct {
			Number  int64  `json:"number"`
			Title   string `json:"title"`
			Body    string `json:"body"`
			HTMLURL string `json:"html_url"`
			WebURL  string `json:"web_url"`
			State   string `json:"state"`
			Merged  bool   `json:"merged"`
			Head    struct {
				Ref string `json:"ref"`
			} `json:"head"`
		} `json:"pull_request"`
		Comment *struct {
			Body string `json:"body"`
		} `json:"comment"`
		Build *struct {
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			Branch     string `json:"branch"`
			Ref        string `json:"ref"`
			PRNumber   int64  `json:"pr_number"`
		} `json:"build"`
		Pipeline *struct {
			Status   string `json:"status"`
			Branch   string `json:"branch"`
			PRNumber int64  `json:"pr_number"`
		} `json:"pipeline"`
	}
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		return inboundSCMEvent{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid CNB webhook payload", err)
	}

	ev := strings.ToLower(strings.TrimSpace(hdr.Get("X-CNB-Event")))
	if ev == "" {
		ev = strings.ToLower(strings.TrimSpace(payload.Event))
	}

	// Comment on PR (`pull_request.comment` / `issue_comment`)
	if (ev == "pull_request.comment" || ev == "pr.comment") && payload.Comment != nil && payload.PullRequest != nil {
		return inboundSCMEvent{
			Kind:           inboundKindPRComment,
			Action:         firstNonEmptyStr(payload.Action, "created"),
			ExternalNumber: payload.PullRequest.Number,
			Title:          strings.TrimSpace(payload.PullRequest.Title),
			CommentBody:    payload.Comment.Body,
			ExternalURL:    firstNonEmptyStr(payload.PullRequest.HTMLURL, payload.PullRequest.WebURL),
			HeadBranch:     payload.PullRequest.Head.Ref,
		}, nil
	}

	// Pull request lifecycle events (`.cnb.yml`: pull_request, pull_request.update, pull_request.merged, pull_request.closed)
	if payload.PullRequest != nil && (strings.HasPrefix(ev, "pull_request") || ev == "") {
		num := payload.PullRequest.Number
		if num <= 0 {
			return inboundSCMEvent{Kind: inboundKindIgnore}, nil
		}
		state := normalizeRemoteState(payload.PullRequest.State)
		if payload.PullRequest.Merged || ev == "pull_request.merged" || strings.EqualFold(payload.Action, "merged") {
			state = "merged"
		} else if ev == "pull_request.closed" || strings.EqualFold(payload.Action, "closed") {
			if state != "merged" {
				state = "closed"
			}
		} else if ev == "pull_request.reopened" || strings.EqualFold(payload.Action, "reopened") {
			state = "open"
		}
		prURL := firstNonEmptyStr(payload.PullRequest.HTMLURL, payload.PullRequest.WebURL)
		if prURL == "" {
			prURL = fmt.Sprintf("%s/%s/-/pulls/%d", strings.TrimRight(cfg.BaseURL, "/"), cfg.RepoFullName, num)
		}
		return inboundSCMEvent{
			Kind:           inboundKindPullRequest,
			Action:         firstNonEmptyStr(payload.Action, ev),
			ExternalNumber: num,
			Title:          strings.TrimSpace(payload.PullRequest.Title),
			DescriptionMD:  payload.PullRequest.Body,
			ExternalURL:    prURL,
			ExternalState:  state,
			HeadBranch:     payload.PullRequest.Head.Ref,
		}, nil
	}

	// Issue events
	if payload.Issue != nil && (strings.HasPrefix(ev, "issue") || ev == "") {
		num := payload.Issue.Number
		if num <= 0 {
			return inboundSCMEvent{Kind: inboundKindIgnore}, nil
		}
		state := normalizeRemoteState(payload.Issue.State)
		if strings.EqualFold(payload.Action, "closed") || ev == "issue.closed" {
			state = "closed"
		} else if strings.EqualFold(payload.Action, "reopened") || ev == "issue.reopened" {
			state = "open"
		}
		labels := make([]string, 0, len(payload.Issue.Labels))
		for _, lb := range payload.Issue.Labels {
			if lb.Name != "" {
				labels = append(labels, lb.Name)
			}
		}
		issueURL := firstNonEmptyStr(payload.Issue.HTMLURL, payload.Issue.WebURL)
		if issueURL == "" {
			issueURL = fmt.Sprintf("%s/%s/-/issues/%d", strings.TrimRight(cfg.BaseURL, "/"), cfg.RepoFullName, num)
		}
		return inboundSCMEvent{
			Kind:           inboundKindIssue,
			Action:         firstNonEmptyStr(payload.Action, ev),
			ExternalNumber: num,
			Title:          strings.TrimSpace(payload.Issue.Title),
			DescriptionMD:  payload.Issue.Body,
			ExternalURL:    issueURL,
			ExternalState:  state,
			Labels:         labels,
		}, nil
	}

	// CI / `.cnb.yml` build status events
	if payload.Build != nil {
		branch := strings.TrimPrefix(firstNonEmptyStr(payload.Build.Branch, payload.Build.Ref), "refs/heads/")
		var prNums []int64
		if payload.Build.PRNumber > 0 {
			prNums = append(prNums, payload.Build.PRNumber)
		}
		return inboundSCMEvent{
			Kind:       inboundKindCIStatus,
			Action:     firstNonEmptyStr(payload.Action, ev),
			HeadBranch: branch,
			CIStatus:   normalizeCIStatus(payload.Build.Status, payload.Build.Conclusion),
			PRNumbers:  prNums,
		}, nil
	}
	if payload.Pipeline != nil {
		var prNums []int64
		if payload.Pipeline.PRNumber > 0 {
			prNums = append(prNums, payload.Pipeline.PRNumber)
		}
		return inboundSCMEvent{
			Kind:       inboundKindCIStatus,
			Action:     firstNonEmptyStr(payload.Action, ev),
			HeadBranch: strings.TrimPrefix(payload.Pipeline.Branch, "refs/heads/"),
			CIStatus:   normalizeCIStatus(payload.Pipeline.Status, payload.Pipeline.Status),
			PRNumbers:  prNums,
		}, nil
	}

	return inboundSCMEvent{Kind: inboundKindIgnore}, nil
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
