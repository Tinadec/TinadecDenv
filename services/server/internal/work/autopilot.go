package work

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

// AutopilotEvent describes a cron tick or inbound SCM event evaluated against project_autopilot_rules.
type AutopilotEvent struct {
	Kind         protocol.AutopilotTriggerKind
	ChannelID    string
	ProjectID    string // optional: if empty, resolved via RepoFullName or evaluated across all channel projects
	RepoFullName string
	WorkItemID   string
	Action       string
	Labels       []string
	CommentBody  string
	Branch       string
	WorkflowName string
	Now          time.Time
}

// AutopilotTriggerResult records a rule match and the enqueued DispatchRecord.
type AutopilotTriggerResult struct {
	RuleID    string         `json:"rule_id"`
	RuleName  string         `json:"rule_name"`
	ProjectID string         `json:"project_id"`
	Dispatch  DispatchRecord `json:"dispatch"`
}

// EvaluateAutopilotRules evaluates all enabled rules matching evt.Kind (`cron | scm_issue | scm_pr_comment | scm_ci_failed`)
// and automatically enqueues a Dispatch Queue item for every matching rule.
func (s *Service) EvaluateAutopilotRules(ctx context.Context, evt AutopilotEvent) ([]AutopilotTriggerResult, error) {
	if !evt.Kind.Valid() {
		return nil, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid autopilot trigger kind", nil)
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return nil, err
	}
	h := s.projectDB()
	if h == nil {
		return nil, nil
	}
	now := evt.Now
	if now.IsZero() {
		now = time.UnixMilli(s.clock()).UTC()
	}
	nowMs := now.UnixMilli()

	// Resolve candidate project IDs.
	projectIDs := make([]string, 0)
	if pid := strings.TrimSpace(evt.ProjectID); pid != "" {
		projectIDs = append(projectIDs, pid)
	} else if repo := strings.TrimSpace(evt.RepoFullName); repo != "" {
		rows, err := h.db.QueryContext(ctx, h.q(`
			SELECT DISTINCT project_id FROM project_scm_bindings
			WHERE channel_id = ? AND lower(repo_full_name) = lower(?)`),
			evt.ChannelID, repo,
		)
		if err == nil {
			for rows.Next() {
				var pid string
				if rows.Scan(&pid) == nil && pid != "" {
					projectIDs = append(projectIDs, pid)
				}
			}
			rows.Close()
		}
	} else {
		rows, err := h.db.QueryContext(ctx, h.q(`SELECT id FROM projects WHERE channel_id = ? AND archived = 0`), evt.ChannelID)
		if err == nil {
			for rows.Next() {
				var pid string
				if rows.Scan(&pid) == nil && pid != "" {
					projectIDs = append(projectIDs, pid)
				}
			}
			rows.Close()
		}
	}
	if len(projectIDs) == 0 {
		return []AutopilotTriggerResult{}, nil
	}

	type ruleRow struct {
		dto             protocol.ProjectAutopilotRuleDto
		lastTriggeredAt int64
	}
	var candidates []ruleRow
	for _, pid := range projectIDs {
		rows, err := h.db.QueryContext(ctx, h.q(`
			SELECT id, project_id, name, trigger_kind, trigger_config_json, target_node_id, target_mode_slug, target_squad_id, enabled, created_at, last_triggered_at
			FROM project_autopilot_rules
			WHERE channel_id = ? AND project_id = ? AND trigger_kind = ? AND enabled = 1`),
			evt.ChannelID, pid, string(evt.Kind),
		)
		if err != nil {
			continue
		}
		for rows.Next() {
			var dto protocol.ProjectAutopilotRuleDto
			var kind, cfgJSON, nodeID, squadID string
			var en int
			var lastTrig int64
			if rows.Scan(&dto.ID, &dto.ProjectID, &dto.Name, &kind, &cfgJSON, &nodeID, &dto.TargetModeSlug, &squadID, &en, &dto.CreatedAt, &lastTrig) == nil {
				dto.TriggerKind = protocol.AutopilotTriggerKind(kind)
				dto.TriggerConfigJSON = unmarshalJSONMap(cfgJSON)
				dto.TargetNodeID = strPtrOrNil(nodeID)
				dto.TargetSquadID = strPtrOrNil(squadID)
				dto.Enabled = en != 0
				candidates = append(candidates, ruleRow{dto: dto, lastTriggeredAt: lastTrig})
			}
		}
		rows.Close()
	}

	results := make([]AutopilotTriggerResult, 0)
	for _, cand := range candidates {
		if !matchAutopilotRule(cand.dto, cand.lastTriggeredAt, evt, now) {
			continue
		}
		disp, err := s.enqueueDispatchInternal(ctx, evt.ChannelID, EnqueueDispatchRequest{
			ProjectID:  cand.dto.ProjectID,
			WorkItemID: evt.WorkItemID,
			NodeID:     derefStrOrEmpty(cand.dto.TargetNodeID),
			ModeSlug:   cand.dto.TargetModeSlug,
			SquadID:    derefStrOrEmpty(cand.dto.TargetSquadID),
		}, dispatchInput{})
		if err != nil {
			continue
		}
		_, _ = h.db.ExecContext(ctx, h.q(`UPDATE project_autopilot_rules SET last_triggered_at = ? WHERE id = ?`), nowMs, cand.dto.ID)
		results = append(results, AutopilotTriggerResult{
			RuleID:    cand.dto.ID,
			RuleName:  cand.dto.Name,
			ProjectID: cand.dto.ProjectID,
			Dispatch:  disp,
		})
	}
	return results, nil
}

func matchAutopilotRule(rule protocol.ProjectAutopilotRuleDto, lastTriggeredAt int64, evt AutopilotEvent, now time.Time) bool {
	switch rule.TriggerKind {
	case protocol.AutopilotTriggerKindCron:
		var cfg struct {
			Expression string `json:"expression"`
			Cron       string `json:"cron"`
		}
		decodeRuleConfig(rule.TriggerConfigJSON, &cfg)
		expr := strings.TrimSpace(cfg.Expression)
		if expr == "" {
			expr = strings.TrimSpace(cfg.Cron)
		}
		if expr == "" || !matchesCronExpression(expr, now.UTC()) {
			return false
		}
		// Prevent duplicate triggers within the same UTC minute.
		if lastTriggeredAt > 0 && lastTriggeredAt/60000 == now.UnixMilli()/60000 {
			return false
		}
		return true

	case protocol.AutopilotTriggerKindSCMIssue:
		var cfg struct {
			Labels  []string `json:"labels"`
			Actions []string `json:"actions"`
		}
		decodeRuleConfig(rule.TriggerConfigJSON, &cfg)
		if len(cfg.Actions) > 0 && !containsIgnoreCase(cfg.Actions, evt.Action) {
			return false
		}
		if len(cfg.Labels) > 0 {
			matched := false
			for _, want := range cfg.Labels {
				if containsIgnoreCase(evt.Labels, want) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
		return true

	case protocol.AutopilotTriggerKindSCMPRComment:
		var cfg struct {
			Contains string `json:"contains"`
			Pattern  string `json:"pattern"`
		}
		decodeRuleConfig(rule.TriggerConfigJSON, &cfg)
		body := evt.CommentBody
		if cfg.Contains != "" && !strings.Contains(strings.ToLower(body), strings.ToLower(cfg.Contains)) {
			return false
		}
		if cfg.Pattern != "" {
			re, err := regexp.Compile(cfg.Pattern)
			if err != nil || !re.MatchString(body) {
				return false
			}
		}
		return true

	case protocol.AutopilotTriggerKindSCMCIFailed:
		var cfg struct {
			Branches  []string `json:"branches"`
			Workflows []string `json:"workflows"`
		}
		decodeRuleConfig(rule.TriggerConfigJSON, &cfg)
		if len(cfg.Branches) > 0 && !containsIgnoreCase(cfg.Branches, evt.Branch) {
			return false
		}
		if len(cfg.Workflows) > 0 && !containsIgnoreCase(cfg.Workflows, evt.WorkflowName) {
			return false
		}
		return true
	default:
		return false
	}
}

func decodeRuleConfig(m map[string]json.RawMessage, out any) {
	if len(m) == 0 {
		return
	}
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	_ = json.Unmarshal(b, out)
}

func containsIgnoreCase(list []string, target string) bool {
	t := strings.TrimSpace(target)
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), t) {
			return true
		}
	}
	return false
}

// matchesCronExpression evaluates standard 5-field UTC cron (`min hour dom month dow`).
func matchesCronExpression(expr string, t time.Time) bool {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return false
	}
	return matchCronField(fields[0], t.Minute(), 0, 59) &&
		matchCronField(fields[1], t.Hour(), 0, 23) &&
		matchCronField(fields[2], t.Day(), 1, 31) &&
		matchCronField(fields[3], int(t.Month()), 1, 12) &&
		matchCronField(fields[4], int(t.Weekday()), 0, 6)
}

func matchCronField(field string, val, minVal, maxVal int) bool {
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		step := 1
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			s, err := strconv.Atoi(part[idx+1:])
			if err != nil || s <= 0 {
				return false
			}
			step = s
			part = part[:idx]
		}
		if part == "*" {
			if (val-minVal)%step == 0 {
				return true
			}
			continue
		}
		if idx := strings.IndexByte(part, '-'); idx >= 0 {
			lo, err1 := strconv.Atoi(part[:idx])
			hi, err2 := strconv.Atoi(part[idx+1:])
			if err1 != nil || err2 != nil || lo > hi {
				return false
			}
			if val >= lo && val <= hi && (val-lo)%step == 0 {
				return true
			}
			continue
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return false
		}
		if n == 7 && maxVal == 6 {
			n = 0 // Sunday alias
		}
		if n == val {
			return true
		}
	}
	return false
}
