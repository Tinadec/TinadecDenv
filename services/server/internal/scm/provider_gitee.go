package scm

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

type GiteeProvider struct{}

func NewGiteeProvider() *GiteeProvider { return &GiteeProvider{} }

func (p *GiteeProvider) ID() protocol.ScmProvider { return protocol.ScmProviderGitee }
func (p *GiteeProvider) Name() string             { return "Gitee" }

func (p *GiteeProvider) apiBase(baseURL string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(b, "/api/v5") {
		return b
	}
	return b + "/api/v5"
}

func (p *GiteeProvider) ValidateRepo(baseURL, repoFullName string) (string, string, error) {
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

func (p *GiteeProvider) RegisterWebhook(ctx context.Context, client JSONRequester, cfg RepoConfig, token, webhookURL string) error {
	endpoint := fmt.Sprintf("%s/repos/%s/hooks", p.apiBase(cfg.BaseURL), cfg.RepoFullName)
	payload := map[string]any{
		"url":                   webhookURL,
		"password":              cfg.WebhookSecret,
		"encryption_type":       1,
		"push_events":           true,
		"issues_events":         cfg.SyncIssues,
		"merge_requests_events": cfg.SyncPRs,
		"access_token":          token,
	}
	return client.DoJSON(ctx, http.MethodPost, endpoint, map[string]string{
		"Authorization": "Bearer " + token,
	}, payload, nil)
}

func (p *GiteeProvider) CreateIssue(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, item protocol.WorkItemDto) (remoteItemResult, error) {
	owner, repo := splitOwnerRepo(cfg.RepoFullName)
	endpoint := fmt.Sprintf("%s/repos/%s/issues", p.apiBase(cfg.BaseURL), owner)
	var res struct {
		ID      int64           `json:"id"`
		Number  json.RawMessage `json:"number"`
		HTMLURL string          `json:"html_url"`
		State   string          `json:"state"`
	}
	err := client.DoJSON(ctx, http.MethodPost, endpoint, map[string]string{
		"Authorization": "Bearer " + token,
	}, map[string]any{
		"repo":         repo,
		"title":        item.Title,
		"body":         item.DescriptionMD,
		"access_token": token,
	}, &res)
	if err != nil {
		return remoteItemResult{}, err
	}
	num, issueURL := giteeIssueReference(scmConnectionRecord{BaseURL: cfg.BaseURL, RepoFullName: cfg.RepoFullName}, res.Number, res.ID, res.HTMLURL)
	return remoteItemResult{Number: num, URL: issueURL, State: normalizeRemoteState(res.State)}, nil
}

func (p *GiteeProvider) UpdateIssueOrPR(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, link scmWorkLinkRecord, title, descMD, targetState string) error {
	owner, repo := splitOwnerRepo(cfg.RepoFullName)
	var endpoint string
	body := map[string]any{
		"title":        title,
		"state":        targetState,
		"access_token": token,
	}
	if link.LinkKind == protocol.ScmLinkKindPullRequest {
		endpoint = fmt.Sprintf("%s/repos/%s/pulls/%d", p.apiBase(cfg.BaseURL), cfg.RepoFullName, link.ExternalNumber)
	} else {
		code := giteeCodeFromURL(link.ExternalURL)
		if code == "" {
			code = strconv.FormatInt(link.ExternalNumber, 10)
		}
		endpoint = fmt.Sprintf("%s/repos/%s/issues/%s", p.apiBase(cfg.BaseURL), owner, code)
		body["repo"] = repo
		if descMD != "" {
			body["body"] = descMD
		}
	}
	return client.DoJSON(ctx, http.MethodPatch, endpoint, map[string]string{
		"Authorization": "Bearer " + token,
	}, body, nil)
}

func (p *GiteeProvider) SyncIssues(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, opts SyncOptions) ([]RemoteIssue, error) {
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
	endpoint := fmt.Sprintf("%s/repos/%s/issues?state=%s&per_page=%d&page=%d&access_token=%s",
		p.apiBase(cfg.BaseURL), cfg.RepoFullName, url.QueryEscape(state), limit, page, url.QueryEscape(token))
	var raw []struct {
		ID      int64           `json:"id"`
		Number  json.RawMessage `json:"number"`
		Title   string          `json:"title"`
		Body    string          `json:"body"`
		HTMLURL string          `json:"html_url"`
		State   string          `json:"state"`
	}
	if err := client.DoJSON(ctx, http.MethodGet, endpoint, map[string]string{
		"Authorization": "Bearer " + token,
	}, nil, &raw); err != nil {
		return nil, err
	}
	conn := scmConnectionRecord{BaseURL: cfg.BaseURL, RepoFullName: cfg.RepoFullName}
	out := make([]RemoteIssue, 0, len(raw))
	for _, it := range raw {
		num, issueURL := giteeIssueReference(conn, it.Number, it.ID, it.HTMLURL)
		out = append(out, RemoteIssue{
			Number:        num,
			Title:         it.Title,
			DescriptionMD: it.Body,
			URL:           issueURL,
			State:         normalizeRemoteState(it.State),
		})
	}
	return out, nil
}

func (p *GiteeProvider) ListPullRequests(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, opts SyncOptions) ([]RemotePullRequest, error) {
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
	endpoint := fmt.Sprintf("%s/repos/%s/pulls?state=%s&per_page=%d&page=%d&access_token=%s",
		p.apiBase(cfg.BaseURL), cfg.RepoFullName, url.QueryEscape(state), limit, page, url.QueryEscape(token))
	var raw []struct {
		Number  int64  `json:"number"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
		State   string `json:"state"`
		Merged  bool   `json:"merged"`
		Head    struct {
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
		if pr.Merged {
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

func (p *GiteeProvider) GetCIStatus(_ context.Context, _ JSONRequester, _ RepoConfig, _, ref string) (RemoteCIStatus, error) {
	return RemoteCIStatus{Ref: ref, Status: "pending"}, nil
}

func (p *GiteeProvider) VerifyWebhook(secret string, hdr http.Header, _ []byte, nowMs int64, window time.Duration) error {
	if strings.TrimSpace(secret) == "" {
		return ErrInvalidWebhookSignature
	}
	tok := strings.TrimSpace(hdr.Get("X-Gitee-Token"))
	if tok == "" {
		return ErrInvalidWebhookSignature
	}
	tsStr := strings.TrimSpace(hdr.Get("X-Gitee-Timestamp"))
	if tsStr != "" {
		tsVal, err := strconv.ParseInt(tsStr, 10, 64)
		if err != nil || tsVal <= 0 {
			return ErrInvalidWebhookSignature
		}
		tsMs := tsVal
		if tsMs < 1_000_000_000_000 {
			tsMs *= 1000
		}
		if window > 0 {
			winMs := window.Milliseconds()
			if winMs < 0 {
				winMs = 0
			}
			var absDiff uint64
			if nowMs >= tsMs {
				absDiff = uint64(nowMs) - uint64(tsMs)
			} else {
				absDiff = uint64(tsMs) - uint64(nowMs)
			}
			if absDiff > uint64(winMs) {
				return ErrInvalidWebhookSignature
			}
		}
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write([]byte(tsStr + "\n" + secret))
		expectedB64 := base64.StdEncoding.EncodeToString(mac.Sum(nil))
		if subtle.ConstantTimeCompare([]byte(tok), []byte(expectedB64)) != 1 {
			return ErrInvalidWebhookSignature
		}
		return nil
	}
	if subtle.ConstantTimeCompare([]byte(tok), []byte(secret)) != 1 {
		return ErrInvalidWebhookSignature
	}
	return nil
}

func (p *GiteeProvider) ParseEvent(cfg RepoConfig, hdr http.Header, rawBody []byte) (inboundSCMEvent, error) {
	return parseGiteeWebhook(scmConnectionRecord{BaseURL: cfg.BaseURL, RepoFullName: cfg.RepoFullName}, hdr.Get("X-Gitee-Event"), rawBody)
}
