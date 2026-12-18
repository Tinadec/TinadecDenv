package work

import (
	"context"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
)

// RuntimeNodeSummary is a decoupled projection of a connected compute node for the Runtime Panel.
type RuntimeNodeSummary struct {
	NodeID               string   `json:"node_id"`
	NodeName             string   `json:"node_name"`
	SpaceID              string   `json:"space_id"`
	Ring                 string   `json:"ring"`
	Online               bool     `json:"online"`
	Paused               bool     `json:"paused"`
	ProviderProxyEnabled bool     `json:"provider_proxy_enabled"`
	ExternalAgents       []string `json:"external_agents,omitempty"`
	LastSeenAt           int64    `json:"last_seen_at"`
}

// RuntimeThreadSummary is a decoupled projection of an active work thread / worktree session.
type RuntimeThreadSummary struct {
	ThreadID             string `json:"thread_id"`
	SpaceID              string `json:"space_id"`
	ParentConversationID string `json:"parent_conversation_id"`
	Title                string `json:"title"`
	NodeID               string `json:"node_id"`
	ProjectID            string `json:"project_id"`
	ExecutorKind         string `json:"executor_kind,omitempty"`
	ModeSlug             string `json:"mode_slug,omitempty"`
	ExternalAgentID      string `json:"external_agent_id,omitempty"`
	Status               string `json:"status"`
	UpdatedAt            int64  `json:"updated_at"`
}

// RuntimeNodeSource is supplied by cmd/shared (adapting officebridge.Service) to avoid import cycles.
type RuntimeNodeSource interface {
	ListRuntimeNodes(ctx context.Context, channelID, spaceID string) ([]RuntimeNodeSummary, error)
	ListRuntimeActiveThreads(ctx context.Context, channelID, spaceID string) ([]RuntimeThreadSummary, error)
}

// RuntimePanelSnapshot aggregates online nodes, active work threads, dispatch queue backlog/failures,
// and autopilot status into one unified Runtime Panel view (Doc 06).
type RuntimePanelSnapshot struct {
	ChannelID            string                 `json:"channel_id"`
	SpaceID              string                 `json:"space_id,omitempty"`
	OnlineNodeCount      int                    `json:"online_node_count"`
	TotalNodeCount       int                    `json:"total_node_count"`
	Nodes                []RuntimeNodeSummary   `json:"nodes"`
	ActiveThreads        []RuntimeThreadSummary `json:"active_threads"`
	QueueCounts          map[string]int         `json:"queue_counts"`
	Dispatches           []DispatchRecord       `json:"dispatches"`
	RetryableDispatches  []DispatchRecord       `json:"retryable_dispatches"`
	ProjectCount         int                    `json:"project_count"`
	ActiveAutopilotRules int                    `json:"active_autopilot_rules"`
	GeneratedAt          int64                  `json:"generated_at"`
}

func (s *Service) SetRuntimeNodeSource(src RuntimeNodeSource) {
	s.wiringMu.Lock()
	s.runtimeNodes = src
	s.wiringMu.Unlock()
}

func (s *Service) getRuntimeNodeSource() RuntimeNodeSource {
	s.wiringMu.RLock()
	src := s.runtimeNodes
	s.wiringMu.RUnlock()
	return src
}

// GetRuntimePanel builds the unified Runtime Panel snapshot for a channel/space (non-guests only).
func (s *Service) GetRuntimePanel(ctx context.Context, channelID, actorID, spaceID string) (RuntimePanelSnapshot, error) {
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return RuntimePanelSnapshot{}, err
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return RuntimePanelSnapshot{}, err
	}

	nodes := []RuntimeNodeSummary{}
	threads := []RuntimeThreadSummary{}
	if src := s.getRuntimeNodeSource(); src != nil {
		if nList, nErr := src.ListRuntimeNodes(ctx, cid, spaceID); nErr == nil && nList != nil {
			nodes = nList
		}
		if tList, tErr := src.ListRuntimeActiveThreads(ctx, cid, spaceID); tErr == nil && tList != nil {
			threads = tList
		}
	}
	onlineCount := 0
	for _, n := range nodes {
		if n.Online {
			onlineCount++
		}
	}

	dispatches, err := s.listDispatchesRaw(ctx, cid, "", nil)
	if err != nil {
		dispatches = []DispatchRecord{}
	}
	queueCounts := map[string]int{
		string(protocol.DispatchLifecycleStatusQueued):        0,
		string(protocol.DispatchLifecycleStatusClaimed):       0,
		string(protocol.DispatchLifecycleStatusWorktreeReady): 0,
		string(protocol.DispatchLifecycleStatusRunning):       0,
		string(protocol.DispatchLifecycleStatusInReview):      0,
		string(protocol.DispatchLifecycleStatusDone):          0,
		string(protocol.DispatchLifecycleStatusBlocked):       0,
		string(protocol.DispatchLifecycleStatusFailed):        0,
	}
	retryable := make([]DispatchRecord, 0)
	for _, d := range dispatches {
		queueCounts[string(d.Status)]++
		if d.Status == protocol.DispatchLifecycleStatusBlocked || d.Status == protocol.DispatchLifecycleStatusFailed {
			retryable = append(retryable, d)
		}
	}

	projectCount := 0
	activeRules := 0
	if h := s.projectDB(); h != nil {
		_ = h.db.QueryRowContext(ctx, h.q(`SELECT COUNT(*) FROM projects WHERE channel_id = ? AND archived = 0`), cid).Scan(&projectCount)
		_ = h.db.QueryRowContext(ctx, h.q(`SELECT COUNT(*) FROM project_autopilot_rules WHERE channel_id = ? AND enabled = 1`), cid).Scan(&activeRules)
	}

	return RuntimePanelSnapshot{
		ChannelID:            cid,
		SpaceID:              strings.TrimSpace(spaceID),
		OnlineNodeCount:      onlineCount,
		TotalNodeCount:       len(nodes),
		Nodes:                nodes,
		ActiveThreads:        threads,
		QueueCounts:          queueCounts,
		Dispatches:           dispatches,
		RetryableDispatches:  retryable,
		ProjectCount:         projectCount,
		ActiveAutopilotRules: activeRules,
		GeneratedAt:          s.clock(),
	}, nil
}
