package scm

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

// JSONRequester performs authenticated HTTP JSON requests against an SCM upstream API.
type JSONRequester interface {
	DoJSON(ctx context.Context, method, reqURL string, headers map[string]string, body any, out any) error
}

// RepoConfig captures provider-agnostic repository binding metadata passed to ScmProvider methods.
type RepoConfig struct {
	Provider      protocol.ScmProvider
	BaseURL       string
	RepoFullName  string
	WebhookSecret string
	SyncIssues    bool
	SyncPRs       bool
	SyncCI        bool
}

func (r scmConnectionRecord) toRepoConfig() RepoConfig {
	return RepoConfig{
		Provider:      r.Provider,
		BaseURL:       r.BaseURL,
		RepoFullName:  r.RepoFullName,
		WebhookSecret: r.WebhookSecret,
		SyncIssues:    r.SyncIssues,
		SyncPRs:       r.SyncPRs,
		SyncCI:        true,
	}
}

// SyncOptions controls remote issue/PR listing pagination and state filters.
type SyncOptions struct {
	State string // open | closed | all
	Page  int
	Limit int
}

// RemoteIssue is a normalized issue returned by ScmProvider.SyncIssues.
type RemoteIssue struct {
	Number        int64    `json:"number"`
	Title         string   `json:"title"`
	DescriptionMD string   `json:"description_md"`
	URL           string   `json:"url"`
	State         string   `json:"state"` // open | closed
	Labels        []string `json:"labels,omitempty"`
}

// RemotePullRequest is a normalized PR/MR returned by ScmProvider.ListPullRequests.
type RemotePullRequest struct {
	Number        int64  `json:"number"`
	Title         string `json:"title"`
	DescriptionMD string `json:"description_md"`
	URL           string `json:"url"`
	State         string `json:"state"` // open | closed | merged
	HeadBranch    string `json:"head_branch"`
	BaseBranch    string `json:"base_branch,omitempty"`
}

// RemoteCIStatus is a normalized commit/ref CI status returned by ScmProvider.GetCIStatus.
type RemoteCIStatus struct {
	Ref       string `json:"ref"`
	Status    string `json:"status"` // pending | success | failure
	TargetURL string `json:"target_url,omitempty"`
	Summary   string `json:"summary,omitempty"`
}

// CloudWorkspaceRequest describes an optional cloud development workspace launch (e.g. CNB cloud dev / Codespaces).
type CloudWorkspaceRequest struct {
	Branch     string `json:"branch"`
	Ref        string `json:"ref,omitempty"`
	MachineSpec string `json:"machine_spec,omitempty"`
}

// CloudWorkspaceInfo describes a provisioned remote cloud workspace.
type CloudWorkspaceInfo struct {
	WorkspaceID string `json:"workspace_id"`
	Provider    string `json:"provider"`
	Status      string `json:"status"`
	WebURL      string `json:"web_url,omitempty"`
	SSHCommand  string `json:"ssh_command,omitempty"`
}

// PipelineTriggerRequest describes an explicit CI/CD pipeline trigger request.
type PipelineTriggerRequest struct {
	Ref        string            `json:"ref"`
	WorkflowID string            `json:"workflow_id,omitempty"`
	Event      string            `json:"event,omitempty"`
	Variables  map[string]string `json:"variables,omitempty"`
}

// PipelineRunInfo describes a triggered CI/CD pipeline run.
type PipelineRunInfo struct {
	RunID    string `json:"run_id"`
	Provider string `json:"provider"`
	Status   string `json:"status"`
	WebURL   string `json:"web_url,omitempty"`
}

// ScmProvider is the compile-time plugin-ready contract implemented by every built-in SCM backend
// (`github`, `cnb`, `gitee`, `gitlab`). Service business logic MUST dispatch exclusively via Registry
// with zero hardcoded `switch provider` blocks.
type ScmProvider interface {
	ID() protocol.ScmProvider
	Name() string
	ValidateRepo(baseURL, repoFullName string) (normBaseURL string, normRepo string, err error)
	RegisterWebhook(ctx context.Context, client JSONRequester, cfg RepoConfig, token, webhookURL string) error
	CreateIssue(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, item protocol.WorkItemDto) (remoteItemResult, error)
	UpdateIssueOrPR(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, link scmWorkLinkRecord, title, descMD, targetState string) error
	SyncIssues(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, opts SyncOptions) ([]RemoteIssue, error)
	ListPullRequests(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, opts SyncOptions) ([]RemotePullRequest, error)
	GetCIStatus(ctx context.Context, client JSONRequester, cfg RepoConfig, token, ref string) (RemoteCIStatus, error)
	VerifyWebhook(secret string, hdr http.Header, rawBody []byte, nowMs int64, window time.Duration) error
	ParseEvent(cfg RepoConfig, hdr http.Header, rawBody []byte) (inboundSCMEvent, error)
}

// CloudWorkspaceProvider is an optional Go capability interface discovered via type assertion
// for providers that offer cloud-native dev workspaces (e.g., CNB cnb.cool cloud workspaces).
type CloudWorkspaceProvider interface {
	ScmProvider
	CreateCloudWorkspace(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, req CloudWorkspaceRequest) (CloudWorkspaceInfo, error)
}

// PipelineTriggerProvider is an optional Go capability interface discovered via type assertion
// for providers that support remote CI/CD pipeline dispatch (e.g., `.cnb.yml`, GitHub Actions, GitLab CI).
type PipelineTriggerProvider interface {
	ScmProvider
	TriggerPipeline(ctx context.Context, client JSONRequester, cfg RepoConfig, token string, req PipelineTriggerRequest) (PipelineRunInfo, error)
}

// Registry stores compile-time registered ScmProvider implementations (no dynamic plugin loader).
type Registry struct {
	mu        sync.RWMutex
	providers map[protocol.ScmProvider]ScmProvider
}

// NewRegistry creates an empty ScmProvider Registry.
func NewRegistry() *Registry {
	return &Registry{
		providers: make(map[protocol.ScmProvider]ScmProvider),
	}
}

// DefaultRegistry creates a Registry pre-populated with all built-in providers:
// github, cnb (cnb.cool), gitee, and gitlab.
func DefaultRegistry() *Registry {
	r := NewRegistry()
	r.Register(NewGitHubProvider())
	r.Register(NewCNBProvider())
	r.Register(NewGiteeProvider())
	r.Register(NewGitLabProvider())
	return r
}

// Register adds or replaces an ScmProvider by its canonical ID.
func (r *Registry) Register(p ScmProvider) {
	if r == nil || p == nil {
		return
	}
	r.mu.Lock()
	r.providers[p.ID()] = p
	r.mu.Unlock()
}

// Get looks up a registered ScmProvider by ID.
func (r *Registry) Get(id protocol.ScmProvider) (ScmProvider, bool) {
	if r == nil {
		return nil, false
	}
	norm := protocol.ScmProvider(strings.ToLower(strings.TrimSpace(string(id))))
	r.mu.RLock()
	p, ok := r.providers[norm]
	r.mu.RUnlock()
	return p, ok
}

// List returns all registered ScmProviders sorted deterministically by ID.
func (r *Registry) List() []ScmProvider {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	out := make([]ScmProvider, 0, len(r.providers))
	for _, p := range r.providers {
		out = append(out, p)
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		return string(out[i].ID()) < string(out[j].ID())
	})
	return out
}

// FindCloudWorkspaceProviders returns all registered providers implementing CloudWorkspaceProvider.
func (r *Registry) FindCloudWorkspaceProviders() []CloudWorkspaceProvider {
	all := r.List()
	out := make([]CloudWorkspaceProvider, 0)
	for _, p := range all {
		if capProv, ok := p.(CloudWorkspaceProvider); ok {
			out = append(out, capProv)
		}
	}
	return out
}

// FindPipelineTriggerProviders returns all registered providers implementing PipelineTriggerProvider.
func (r *Registry) FindPipelineTriggerProviders() []PipelineTriggerProvider {
	all := r.List()
	out := make([]PipelineTriggerProvider, 0)
	for _, p := range all {
		if capProv, ok := p.(PipelineTriggerProvider); ok {
			out = append(out, capProv)
		}
	}
	return out
}
