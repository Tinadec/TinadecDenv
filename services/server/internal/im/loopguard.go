package im

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const (
	DefaultMaxDelegationDepth     = 5
	DefaultMaxAutonomousWakeCount = 5
)

// LoopGuard enforces anti-loop safety invariants across agent delegation chains (Rule 1)
// and autonomous_observe conversations (Rule 2).
type LoopGuard struct {
	execs         store.ExecStore
	perms         store.PermStore
	maxDepth      int
	maxAutoWakes  int
	mu            sync.Mutex
	autoWakeCount map[string]int
}

func NewLoopGuard(execs store.ExecStore, perms store.PermStore) *LoopGuard {
	return &LoopGuard{
		execs:         execs,
		perms:         perms,
		maxDepth:      DefaultMaxDelegationDepth,
		maxAutoWakes:  DefaultMaxAutonomousWakeCount,
		autoWakeCount: make(map[string]int),
	}
}

// CheckDelegation enforces Rule 1:
//   - Walks execution ancestry via ExecStore.GetExecutionAncestors.
//   - Rejects chains whose next depth exceeds MaxDelegationDepth (5) with ErrLoopGuardMaxDepth (409 loop_guard_max_depth).
//   - Rejects any delegation back to an agent already present in the ancestor chain with ErrLoopGuardCycle (409 loop_guard_cycle_detected).
//   - Checks immediate parent agent's TrustedPeerIds allowlist when non-empty.
func (g *LoopGuard) CheckDelegation(ctx context.Context, channelID string, targetAgent protocol.AgentProfileDto, parentExecutionID *string) error {
	if parentExecutionID == nil || strings.TrimSpace(*parentExecutionID) == "" {
		return nil
	}
	parentID := strings.TrimSpace(*parentExecutionID)
	ancestors, err := g.execs.GetExecutionAncestors(ctx, channelID, parentID)
	if err != nil {
		return err
	}
	if len(ancestors) == 0 {
		return newIMError(ErrNotFound.HTTPStatus, ErrNotFound.Code, "parent execution not found", nil)
	}

	// Next execution depth = len(ancestors). Depth 0..5 allowed (up to 6 executions); depth > 5 rejected.
	if len(ancestors) > g.maxDepth {
		return ErrLoopGuardMaxDepth
	}

	ancProfiles := make(map[string]protocol.AgentProfileDto, len(ancestors))
	targetSlug := strings.TrimSpace(targetAgent.CoreAgentSlug)

	for _, anc := range ancestors {
		if anc.AgentID == targetAgent.ID {
			return ErrLoopGuardCycle
		}
		if g.perms != nil && targetAgent.WorkerDeviceID != "" && targetSlug != "" {
			ancAgent, ok := ancProfiles[anc.AgentID]
			if !ok {
				fetched, gErr := g.perms.GetAgentProfile(ctx, channelID, anc.AgentID)
				if gErr != nil {
					if !errors.Is(gErr, store.ErrNotFound) {
						return gErr
					}
					continue
				}
				ancAgent = fetched
				ancProfiles[anc.AgentID] = ancAgent
			}
			if (ancAgent.WorkerDeviceID == targetAgent.WorkerDeviceID || anc.WorkerDeviceID == targetAgent.WorkerDeviceID) &&
				strings.TrimSpace(ancAgent.CoreAgentSlug) == targetSlug {
				return ErrLoopGuardCycle
			}
		}
	}

	if g.perms != nil {
		parentAgent, ok := ancProfiles[ancestors[0].AgentID]
		if !ok {
			fetched, err := g.perms.GetAgentProfile(ctx, channelID, ancestors[0].AgentID)
			if err != nil {
				if !errors.Is(err, store.ErrNotFound) {
					return err
				}
			} else {
				parentAgent = fetched
				ok = true
			}
		}
		if ok && len(parentAgent.TrustedPeerIds) > 0 && !slices.Contains(parentAgent.TrustedPeerIds, targetAgent.ID) {
			return newIMError(ErrForbidden.HTTPStatus, ErrForbidden.Code, "target agent is not in parent agent trusted_peer_ids", nil)
		}
	}

	return nil
}

// IsAutonomousOutput reports whether msg carries payload_json["is_autonomous_output"] == true.
func IsAutonomousOutput(msg protocol.MessageDto) bool {
	if len(msg.PayloadJSON) == 0 {
		return false
	}
	raw, ok := msg.PayloadJSON["is_autonomous_output"]
	if !ok || len(raw) == 0 {
		return false
	}
	var flag bool
	if err := json.Unmarshal(raw, &flag); err != nil {
		return false
	}
	return flag
}

// RecordHumanTurn resets per-conversation autonomous wake cooldown when a human speaks.
func (g *LoopGuard) RecordHumanTurn(conversationID string) {
	if conversationID == "" {
		return
	}
	g.mu.Lock()
	g.autoWakeCount[conversationID] = 0
	g.mu.Unlock()
}

// EvaluateAutonomousObserve enforces Rule 2:
//   - Autonomous outputs (is_autonomous_output == true) and non-human messages MUST NOT wake autonomous_observe agents.
//   - A human message resets the per-conversation autonomous wake counter and evaluates active autonomous_observe agents
//     configured on the conversation (excluding any agent IDs already triggered explicitly via @mention on this turn).
func (g *LoopGuard) EvaluateAutonomousObserve(
	ctx context.Context,
	channelID, conversationID string,
	msg protocol.MessageDto,
	autonomousAgentIDs []string,
	explicitlyMentionedAgentIDs []string,
) ([]protocol.AgentProfileDto, error) {
	if msg.SenderKind != protocol.MessageSenderKindUser {
		return nil, nil
	}
	if IsAutonomousOutput(msg) {
		return nil, nil
	}

	// Human anchor resets cooldown for this conversation.
	g.mu.Lock()
	g.autoWakeCount[conversationID] = 0
	g.mu.Unlock()

	if len(autonomousAgentIDs) == 0 || g.perms == nil {
		return nil, nil
	}

	var triggered []protocol.AgentProfileDto
	for _, agentID := range store.NormalizeStringsSet(autonomousAgentIDs) {
		if slices.Contains(explicitlyMentionedAgentIDs, agentID) {
			continue
		}
		ag, err := g.perms.GetAgentProfile(ctx, channelID, agentID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			return nil, err
		}
		if ag.State != protocol.AgentStateActive || ag.DefaultReplyMode != protocol.AgentReplyModeAutonomousObserve {
			continue
		}
		if !g.TryConsumeAutonomousWake(conversationID) {
			break
		}
		triggered = append(triggered, ag)
	}
	return triggered, nil
}

// TryConsumeAutonomousWake checks and increments the per-conversation autonomous wake counter.
func (g *LoopGuard) TryConsumeAutonomousWake(conversationID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.autoWakeCount[conversationID] >= g.maxAutoWakes {
		return false
	}
	g.autoWakeCount[conversationID]++
	return true
}

// AutonomousWakeCount returns the current per-conversation autonomous wake count (useful for diagnostics/tests).
func (g *LoopGuard) AutonomousWakeCount(conversationID string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.autoWakeCount[conversationID]
}
