package scm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
)

type remoteItemResult struct {
	Number int64
	URL    string
	State  string
}

var repoSegmentRegex = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

const giteeSurrogateBit = 1 << 52

var giteeIssueCode = regexp.MustCompile(`^[A-Za-z0-9]+$`)
var giteeIssuePath = regexp.MustCompile(`/issues/([A-Za-z0-9]+)/?$`)

func normalizeBaseURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, "base_url is required", nil)
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, "base_url must be a valid http or https URL", err)
	}
	if strings.TrimSpace(u.Hostname()) == "" {
		return "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, "base_url must include a valid hostname", nil)
	}
	if u.User != nil {
		return "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, "base_url must not contain embedded credentials", nil)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(trimmed, "?#") {
		return "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, "base_url must not contain query or fragment", nil)
	}
	return trimmed, nil
}

func validateExactSegmentRepo(raw string, expectedSegments int, errMsg string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "?#\\% \t\r\n") {
		return "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, errMsg, nil)
	}
	segments := strings.Split(trimmed, "/")
	if len(segments) != expectedSegments {
		return "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, errMsg, nil)
	}
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." || !repoSegmentRegex.MatchString(seg) {
			return "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, "repo_full_name contains invalid path segment", nil)
		}
	}
	return trimmed, nil
}

func validateMultiSegmentRepo(raw string, minSegments int, errMsg string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "?#\\% \t\r\n") {
		return "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, errMsg, nil)
	}
	segments := strings.Split(trimmed, "/")
	if len(segments) < minSegments {
		return "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, errMsg, nil)
	}
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." || !repoSegmentRegex.MatchString(seg) {
			return "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, "repo_full_name contains invalid path segment", nil)
		}
	}
	return trimmed, nil
}

// ValidateRepoWithRegistry validates baseURL and repoFullName via the compile-time ScmProvider registry.
func ValidateRepoWithRegistry(reg *Registry, provider protocol.ScmProvider, baseURL, repoFullName string) (string, string, error) {
	if reg == nil {
		reg = DefaultRegistry()
	}
	p, ok := reg.Get(provider)
	if !ok {
		return "", "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, "unsupported SCM provider", nil)
	}
	return p.ValidateRepo(baseURL, repoFullName)
}

func splitOwnerRepo(repoFullName string) (owner, repo string) {
	idx := strings.LastIndex(repoFullName, "/")
	if idx <= 0 || idx >= len(repoFullName)-1 {
		return "", repoFullName
	}
	return repoFullName[:idx], repoFullName[idx+1:]
}

// DoJSON implements JSONRequester on *Service.
func (s *Service) DoJSON(ctx context.Context, method, reqURL string, headers map[string]string, body any, out any) error {
	return s.doJSONRequest(ctx, method, reqURL, headers, body, out)
}

func (s *Service) doJSONRequest(ctx context.Context, method, reqURL string, headers map[string]string, body any, out any) error {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, reqURL, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", "TinadecDenv-SCM/1.0")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, fmt.Sprintf("SCM request %s %s failed", method, reqURL), err)
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, fmt.Sprintf("SCM upstream returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes))), nil)
	}
	if out != nil && len(bytes.TrimSpace(respBytes)) > 0 {
		if err := json.Unmarshal(respBytes, out); err != nil {
			return newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, "failed to decode SCM upstream JSON response", err)
		}
	}
	return nil
}

func (s *Service) providerFor(id protocol.ScmProvider) (ScmProvider, error) {
	p, ok := s.registry.Get(id)
	if !ok {
		return nil, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "unsupported SCM provider", nil)
	}
	return p, nil
}

func (s *Service) registerRemoteWebhook(ctx context.Context, rec scmConnectionRecord, token, webhookURL string) error {
	p, err := s.providerFor(rec.Provider)
	if err != nil {
		return err
	}
	return p.RegisterWebhook(ctx, s, rec.toRepoConfig(), token, webhookURL)
}

func (s *Service) createRemoteIssue(ctx context.Context, conn scmConnectionRecord, token string, item protocol.WorkItemDto) (remoteItemResult, error) {
	p, err := s.providerFor(conn.Provider)
	if err != nil {
		return remoteItemResult{}, err
	}
	return p.CreateIssue(ctx, s, conn.toRepoConfig(), token, item)
}

func (s *Service) updateRemoteIssueOrPR(ctx context.Context, conn scmConnectionRecord, token string, link scmWorkLinkRecord, title, descMD, targetState string) error {
	p, err := s.providerFor(conn.Provider)
	if err != nil {
		return err
	}
	return p.UpdateIssueOrPR(ctx, s, conn.toRepoConfig(), token, link, title, descMD, targetState)
}

func giteeCodeFromURL(rawURL string) string {
	if parsed, err := url.Parse(rawURL); err == nil {
		if match := giteeIssuePath.FindStringSubmatch(parsed.Path); match != nil {
			return match[1]
		}
	}
	return ""
}

func giteeIssueReference(conn scmConnectionRecord, raw json.RawMessage, id int64, issueURL string) (int64, string) {
	var code string
	if err := json.Unmarshal(raw, &code); err != nil {
		code = string(raw)
	}
	code = strings.TrimSpace(code)
	if !giteeIssueCode.MatchString(code) {
		code = giteeCodeFromURL(issueURL)
	}
	if code == "" {
		return id, issueURL
	}
	number := parseFlexibleNumber(code)
	if number == 0 {
		return id, issueURL
	}
	if giteeCodeFromURL(issueURL) == "" {
		issueURL = fmt.Sprintf("%s/%s/issues/%s", strings.TrimSuffix(conn.BaseURL, "/api/v5"), conn.RepoFullName, code)
	}
	return number, issueURL
}

func parseFlexibleNumber(code string) int64 {
	if number, err := strconv.ParseInt(code, 10, 64); err == nil {
		return number
	}
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(strings.ToUpper(code)))
	return int64(hash.Sum64()&(giteeSurrogateBit-1) | giteeSurrogateBit)
}

func normalizeRemoteState(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "merged":
		return "merged"
	case "closed", "close":
		return "closed"
	case "open", "opened", "reopened":
		return "open"
	default:
		if raw == "" {
			return "open"
		}
		return strings.ToLower(strings.TrimSpace(raw))
	}
}
