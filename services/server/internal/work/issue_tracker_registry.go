package work

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"

	"tinadec.dev/denv/server/internal/protocol"
)

// IssueTrackerWebhookEvent represents a normalized inbound event parsed by an IssueTrackerConnector.
type IssueTrackerWebhookEvent struct {
	Provider       string
	EventType      string
	ExternalID     string
	ExternalKey    string
	Title          string
	DescriptionMD  string
	ExternalStatus string
	MappedStatus   protocol.WorkItemStatus
	ExternalURL    string
}

// IssueTrackerConnector is the compile-time plugin-ready boundary for external issue trackers
// (Jira, Linear, etc.) per Doc 07. Business logic talks only to this interface via
// IssueTrackerRegistry, with zero hardcoded provider switches and zero dynamic plugin loader.
type IssueTrackerConnector interface {
	ID() string
	Name() string
	Capabilities() []string
	MapExternalStatus(externalStatus string) protocol.WorkItemStatus
	ParseWebhookEvent(headers map[string]string, body []byte) (*IssueTrackerWebhookEvent, error)
}

// IssueTrackerRegistry stores compile-time registered IssueTrackerConnector implementations.
type IssueTrackerRegistry struct {
	mu         sync.RWMutex
	connectors map[string]IssueTrackerConnector
}

func NewIssueTrackerRegistry() *IssueTrackerRegistry {
	return &IssueTrackerRegistry{
		connectors: make(map[string]IssueTrackerConnector),
	}
}

func DefaultIssueTrackerRegistry() *IssueTrackerRegistry {
	reg := NewIssueTrackerRegistry()
	reg.Register(&jiraIssueTrackerConnector{})
	reg.Register(&linearIssueTrackerConnector{})
	return reg
}

func (r *IssueTrackerRegistry) Register(c IssueTrackerConnector) {
	if r == nil || c == nil {
		return
	}
	id := strings.ToLower(strings.TrimSpace(c.ID()))
	if id == "" {
		return
	}
	r.mu.Lock()
	r.connectors[id] = c
	r.mu.Unlock()
}

func (r *IssueTrackerRegistry) Get(id string) (IssueTrackerConnector, bool) {
	if r == nil {
		return nil, false
	}
	key := strings.ToLower(strings.TrimSpace(id))
	r.mu.RLock()
	c, ok := r.connectors[key]
	r.mu.RUnlock()
	return c, ok
}

func (r *IssueTrackerRegistry) List() []protocol.IssueTrackerConnectorInfoDto {
	if r == nil {
		return []protocol.IssueTrackerConnectorInfoDto{}
	}
	r.mu.RLock()
	ids := make([]string, 0, len(r.connectors))
	for id := range r.connectors {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]protocol.IssueTrackerConnectorInfoDto, 0, len(ids))
	for _, id := range ids {
		c := r.connectors[id]
		caps := append([]string(nil), c.Capabilities()...)
		if caps == nil {
			caps = []string{}
		}
		out = append(out, protocol.IssueTrackerConnectorInfoDto{
			ID:           c.ID(),
			Name:         c.Name(),
			Capabilities: caps,
		})
	}
	r.mu.RUnlock()
	return out
}

func (s *Service) IssueTrackers() *IssueTrackerRegistry {
	s.wiringMu.RLock()
	reg := s.trackerReg
	s.wiringMu.RUnlock()
	if reg == nil {
		reg = DefaultIssueTrackerRegistry()
		s.wiringMu.Lock()
		if s.trackerReg == nil {
			s.trackerReg = reg
		} else {
			reg = s.trackerReg
		}
		s.wiringMu.Unlock()
	}
	return reg
}

func (s *Service) ListIssueTrackerConnectors(ctx context.Context, channelID, actorID string) (protocol.IssueTrackerConnectorsResponse, error) {
	if _, _, err := s.requireNonGuestMember(ctx, channelID, actorID); err != nil {
		return protocol.IssueTrackerConnectorsResponse{}, err
	}
	return protocol.IssueTrackerConnectorsResponse{
		Items: s.IssueTrackers().List(),
	}, nil
}

// --- Built-in Jira IssueTrackerConnector ---

type jiraIssueTrackerConnector struct{}

func (j *jiraIssueTrackerConnector) ID() string   { return "jira" }
func (j *jiraIssueTrackerConnector) Name() string { return "Jira" }
func (j *jiraIssueTrackerConnector) Capabilities() []string {
	return []string{"status_mapping", "issue_hierarchy", "webhook_inbound", "bidirectional_links"}
}

func (j *jiraIssueTrackerConnector) MapExternalStatus(externalStatus string) protocol.WorkItemStatus {
	s := strings.ToLower(strings.TrimSpace(externalStatus))
	switch s {
	case "done", "closed", "resolved", "complete", "completed":
		return protocol.WorkItemStatusDone
	case "in review", "code review", "review", "qa", "testing":
		return protocol.WorkItemStatusInReview
	case "in progress", "doing", "active", "development":
		return protocol.WorkItemStatusInProgress
	case "cancelled", "canceled", "won't do", "wontfix":
		return protocol.WorkItemStatusCancelled
	case "backlog", "icebox", "blocked", "on hold", "impeded":
		return protocol.WorkItemStatusBacklog
	default:
		return protocol.WorkItemStatusTodo
	}
}

func (j *jiraIssueTrackerConnector) ParseWebhookEvent(_ map[string]string, body []byte) (*IssueTrackerWebhookEvent, error) {
	var payload struct {
		WebhookEvent string `json:"webhookEvent"`
		Issue        struct {
			ID     string `json:"id"`
			Key    string `json:"key"`
			Self   string `json:"self"`
			Fields struct {
				Summary     string `json:"summary"`
				Description string `json:"description"`
				Status      struct {
					Name string `json:"name"`
				} `json:"status"`
			} `json:"fields"`
		} `json:"issue"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	if strings.TrimSpace(payload.Issue.Key) == "" && strings.TrimSpace(payload.Issue.ID) == "" {
		return nil, errors.New("jira webhook missing issue key/id")
	}
	return &IssueTrackerWebhookEvent{
		Provider:       j.ID(),
		EventType:      strings.TrimSpace(payload.WebhookEvent),
		ExternalID:     strings.TrimSpace(payload.Issue.ID),
		ExternalKey:    strings.TrimSpace(payload.Issue.Key),
		Title:          strings.TrimSpace(payload.Issue.Fields.Summary),
		DescriptionMD:  strings.TrimSpace(payload.Issue.Fields.Description),
		ExternalStatus: strings.TrimSpace(payload.Issue.Fields.Status.Name),
		MappedStatus:   j.MapExternalStatus(payload.Issue.Fields.Status.Name),
		ExternalURL:    strings.TrimSpace(payload.Issue.Self),
	}, nil
}

// --- Built-in Linear IssueTrackerConnector ---

type linearIssueTrackerConnector struct{}

func (l *linearIssueTrackerConnector) ID() string   { return "linear" }
func (l *linearIssueTrackerConnector) Name() string { return "Linear" }
func (l *linearIssueTrackerConnector) Capabilities() []string {
	return []string{"status_mapping", "sub_issues", "webhook_inbound", "cycles"}
}

func (l *linearIssueTrackerConnector) MapExternalStatus(externalStatus string) protocol.WorkItemStatus {
	s := strings.ToLower(strings.TrimSpace(externalStatus))
	switch s {
	case "done", "completed":
		return protocol.WorkItemStatusDone
	case "in review", "review":
		return protocol.WorkItemStatusInReview
	case "in progress", "started":
		return protocol.WorkItemStatusInProgress
	case "canceled", "cancelled", "duplicate":
		return protocol.WorkItemStatusCancelled
	case "backlog", "triage", "blocked":
		return protocol.WorkItemStatusBacklog
	default:
		return protocol.WorkItemStatusTodo
	}
}

func (l *linearIssueTrackerConnector) ParseWebhookEvent(_ map[string]string, body []byte) (*IssueTrackerWebhookEvent, error) {
	var payload struct {
		Action string `json:"action"`
		Type   string `json:"type"`
		URL    string `json:"url"`
		Data   struct {
			ID          string `json:"id"`
			Identifier  string `json:"identifier"`
			Title       string `json:"title"`
			Description string `json:"description"`
			State       struct {
				Name string `json:"name"`
				Type string `json:"type"`
			} `json:"state"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	if strings.TrimSpace(payload.Data.ID) == "" && strings.TrimSpace(payload.Data.Identifier) == "" {
		return nil, errors.New("linear webhook missing issue id/identifier")
	}
	statusName := strings.TrimSpace(payload.Data.State.Name)
	if statusName == "" {
		statusName = strings.TrimSpace(payload.Data.State.Type)
	}
	return &IssueTrackerWebhookEvent{
		Provider:       l.ID(),
		EventType:      strings.TrimSpace(payload.Type + "." + payload.Action),
		ExternalID:     strings.TrimSpace(payload.Data.ID),
		ExternalKey:    strings.TrimSpace(payload.Data.Identifier),
		Title:          strings.TrimSpace(payload.Data.Title),
		DescriptionMD:  strings.TrimSpace(payload.Data.Description),
		ExternalStatus: statusName,
		MappedStatus:   l.MapExternalStatus(statusName),
		ExternalURL:    strings.TrimSpace(payload.URL),
	}, nil
}
