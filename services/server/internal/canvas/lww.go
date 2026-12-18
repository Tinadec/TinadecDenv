package canvas

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Base62Digits matches SpatialBoardCoordinator.cs exactly for deterministic fractional indexing.
const Base62Digits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// AllowedObjectKinds lists the exact 8 spatial object kinds supported by Tinadec.
var AllowedObjectKinds = map[string]struct{}{
	KindWork:      {},
	KindSection:   {},
	KindSticky:    {},
	KindText:      {},
	KindDrawing:   {},
	KindMedia:     {},
	KindConnector: {},
	KindBoard:     {},
}

// ForbiddenBoardPropKeys matches SpatialBoardCoordinator.cs (case-insensitive):
// board projection objects must never duplicate task lists inside props.
var ForbiddenBoardPropKeys = map[string]struct{}{
	"tasks":        {},
	"items":        {},
	"cards":        {},
	"columns_data": {},
	"columnsdata":  {},
	"task_list":    {},
	"tasklist":     {},
}

// IsAllowedObjectKind reports whether kind (already trimmed/lowercased) is allowed.
func IsAllowedObjectKind(kind string) bool {
	_, ok := AllowedObjectKinds[kind]
	return ok
}

// IsForbiddenBoardPropKey checks case-insensitively whether propKey is forbidden on `board` objects.
func IsForbiddenBoardPropKey(propKey string) bool {
	_, ok := ForbiddenBoardPropKeys[strings.ToLower(strings.TrimSpace(propKey))]
	return ok
}

// DefaultDimensionsForKind returns exact default (width, height) parity with SpatialBoardCoordinator.cs.
func DefaultDimensionsForKind(kind string) (float64, float64) {
	switch kind {
	case KindBoard:
		return 780, 480
	case KindSection:
		return 640, 420
	case KindWork:
		return 320, 180
	case KindSticky:
		return 220, 220
	case KindText:
		return 240, 56
	case KindMedia:
		return 320, 220
	case KindDrawing:
		return 200, 120
	case KindConnector:
		return 120, 40
	default:
		return 220, 160
	}
}

// CompareLww compares two LWW timestamps by Lamport ascending, then ordinal WriterID.
func CompareLww(a, b LwwTimestamp) int {
	if a.Lamport < b.Lamport {
		return -1
	}
	if a.Lamport > b.Lamport {
		return 1
	}
	return strings.Compare(a.WriterID, b.WriterID)
}

// ShouldWinLww returns true when incoming wins over existing (existing == nil || CompareLww >= 0).
func ShouldWinLww(incoming LwwTimestamp, existing *LwwTimestamp) bool {
	if existing == nil {
		return true
	}
	return CompareLww(incoming, *existing) >= 0
}

// NextFractionalKeyAfter generates a deterministic base-62 fractional index key strictly greater
// than lastKey, without trailing '0' so arbitrary midpoint insertions remain valid.
// Exact parity with SpatialBoardCoordinator.NextFractionalKeyAfter.
func NextFractionalKeyAfter(lastKey string) string {
	trimmed := strings.TrimSpace(lastKey)
	if trimmed == "" {
		return "V"
	}
	for i := 0; i < len(trimmed); i++ {
		digitIdx := strings.IndexByte(Base62Digits, trimmed[i])
		if digitIdx < 0 {
			return "V"
		}
		if digitIdx < len(Base62Digits)-1 {
			mid := (digitIdx + len(Base62Digits)) / 2
			return trimmed[:i] + string(Base62Digits[mid])
		}
	}
	return trimmed + "V"
}

// GenerateDeterministicSortKey picks a fractional key strictly greater than all non-deleted siblings
// sharing parentID (excluding excludeObjectID).
func GenerateDeterministicSortKey(objects map[string]*BoardObject, parentID *string, excludeObjectID string) string {
	var maxSiblingKey string
	hasMax := false
	for _, candidate := range objects {
		if candidate == nil || candidate.Deleted {
			continue
		}
		if candidate.ID == excludeObjectID {
			continue
		}
		if !stringPtrEqual(candidate.ParentID, parentID) {
			continue
		}
		if strings.TrimSpace(candidate.SortKey) == "" {
			continue
		}
		if !hasMax || strings.Compare(candidate.SortKey, maxSiblingKey) > 0 {
			maxSiblingKey = candidate.SortKey
			hasMax = true
		}
	}
	if !hasMax {
		return NextFractionalKeyAfter("")
	}
	return NextFractionalKeyAfter(maxSiblingKey)
}

// WouldCreateParentCycle checks if assigning candidateParentID as the parent of objectID
// would create a self-cycle or transitive cycle in the parent_id DAG.
func WouldCreateParentCycle(objectID string, candidateParentID *string, objects map[string]*BoardObject) bool {
	if candidateParentID == nil || *candidateParentID == "" {
		return false
	}
	if objectID == *candidateParentID {
		return true
	}
	visited := map[string]struct{}{objectID: {}}
	cursor := *candidateParentID
	for cursor != "" {
		if _, seen := visited[cursor]; seen {
			return true
		}
		visited[cursor] = struct{}{}
		parentObj, ok := objects[cursor]
		if !ok || parentObj == nil || parentObj.ParentID == nil {
			break
		}
		cursor = *parentObj.ParentID
	}
	return false
}

// IsDescendantOf reports whether objectID is equal to ancestorID or has ancestorID anywhere in its parent_id chain.
func IsDescendantOf(objectID string, ancestorID string, objects map[string]*BoardObject) bool {
	if objectID == "" || ancestorID == "" {
		return false
	}
	if objectID == ancestorID {
		return true
	}
	visited := map[string]struct{}{objectID: {}}
	obj, ok := objects[objectID]
	if !ok || obj == nil {
		return false
	}
	cursor := obj.ParentID
	for cursor != nil && *cursor != "" {
		if *cursor == ancestorID {
			return true
		}
		if _, seen := visited[*cursor]; seen {
			return false
		}
		visited[*cursor] = struct{}{}
		next, ok := objects[*cursor]
		if !ok || next == nil {
			break
		}
		cursor = next.ParentID
	}
	return false
}

func hasTimestampKey(timestamps map[string]LwwTimestamp, primaryKey, aliasKey string) bool {
	if len(timestamps) == 0 {
		return false
	}
	if _, ok := timestamps[primaryKey]; ok {
		return true
	}
	if aliasKey != "" {
		if _, ok := timestamps[aliasKey]; ok {
			return true
		}
	}
	return false
}

func normalizeTimestamp(ts *LwwTimestamp, fallbackWriterID string) *LwwTimestamp {
	if ts == nil {
		return nil
	}
	w := strings.TrimSpace(ts.WriterID)
	if w == "" {
		w = fallbackWriterID
	}
	cp := LwwTimestamp{Lamport: ts.Lamport, WriterID: w}
	return &cp
}

func resolveFieldTimestamp(timestamps map[string]LwwTimestamp, primaryKey, aliasKey, fallbackWriterID string, fallback LwwTimestamp) LwwTimestamp {
	if len(timestamps) > 0 {
		if exact, ok := timestamps[primaryKey]; ok {
			return *normalizeTimestamp(&exact, fallbackWriterID)
		}
		if aliasKey != "" {
			if alias, ok := timestamps[aliasKey]; ok {
				return *normalizeTimestamp(&alias, fallbackWriterID)
			}
		}
		if wildcard, ok := timestamps["*"]; ok {
			return *normalizeTimestamp(&wildcard, fallbackWriterID)
		}
	}
	return fallback
}

func resolvePropTimestamp(timestamps map[string]LwwTimestamp, propKey, fallbackWriterID string, fallback LwwTimestamp) LwwTimestamp {
	if len(timestamps) > 0 {
		if prefixed, ok := timestamps["props."+propKey]; ok {
			return *normalizeTimestamp(&prefixed, fallbackWriterID)
		}
		if direct, ok := timestamps[propKey]; ok {
			return *normalizeTimestamp(&direct, fallbackWriterID)
		}
		if groupTs, ok := timestamps["props"]; ok {
			return *normalizeTimestamp(&groupTs, fallbackWriterID)
		}
		if wildcard, ok := timestamps["*"]; ok {
			return *normalizeTimestamp(&wildcard, fallbackWriterID)
		}
	}
	return fallback
}

func getExistingFieldTimestamp(obj *BoardObject, primaryKey, aliasKey string) *LwwTimestamp {
	if obj == nil {
		return nil
	}
	if exact, ok := obj.PropTimestamps[primaryKey]; ok {
		cp := exact
		return &cp
	}
	if aliasKey != "" {
		if alias, ok := obj.PropTimestamps[aliasKey]; ok {
			cp := alias
			return &cp
		}
	}
	return nil
}

func getExistingPropTimestamp(obj *BoardObject, propKey string) *LwwTimestamp {
	if obj == nil {
		return nil
	}
	if prefixed, ok := obj.PropTimestamps["props."+propKey]; ok {
		cp := prefixed
		return &cp
	}
	if direct, ok := obj.PropTimestamps[propKey]; ok {
		cp := direct
		return &cp
	}
	return nil
}

func buildFallbackTimestamp(obj *BoardObject, op PropertyOp, writerID string) LwwTimestamp {
	var maxExisting int64
	if obj != nil {
		if obj.DeletedTs != nil && obj.DeletedTs.Lamport > maxExisting {
			maxExisting = obj.DeletedTs.Lamport
		}
		for _, ts := range obj.PropTimestamps {
			if ts.Lamport > maxExisting {
				maxExisting = ts.Lamport
			}
		}
	}

	var maxIncoming int64
	if op.DeletedTs != nil && op.DeletedTs.Lamport > maxIncoming {
		maxIncoming = op.DeletedTs.Lamport
	}
	for _, ts := range op.Timestamps {
		if ts.Lamport > maxIncoming {
			maxIncoming = ts.Lamport
		}
	}

	lamport := maxExisting + 1
	if maxIncoming > 0 {
		lamport = maxIncoming
	}
	return LwwTimestamp{Lamport: lamport, WriterID: writerID}
}

// ValidateBoardObjectProps validates the entire batch before mutation, simulating effective kind
// transitions and rejecting any `board` object with ForbiddenBoardPropKeys (exact parity with
// SpatialBoardCoordinator.ValidateBoardObjectPropsOrThrow).
func ValidateBoardObjectProps(ops []PropertyOp, existingObjects map[string]*BoardObject, writerID string) error {
	type simKind struct {
		kind string
		ts   *LwwTimestamp
	}
	simulated := make(map[string]simKind)

	for _, op := range ops {
		objectID := strings.TrimSpace(op.ObjectID)
		if objectID == "" || len(objectID) > 128 {
			continue
		}

		var normalizedKind string
		hasKind := false
		if op.Kind != nil && strings.TrimSpace(*op.Kind) != "" {
			normalizedKind = strings.ToLower(strings.TrimSpace(*op.Kind))
			if !IsAllowedObjectKind(normalizedKind) {
				continue
			}
			hasKind = true
		}

		existingObj := existingObjects[objectID]
		var currentKind string
		var currentKindTs *LwwTimestamp

		if sim, ok := simulated[objectID]; ok {
			currentKind = sim.kind
			currentKindTs = sim.ts
		} else if existingObj != nil {
			currentKind = existingObj.Kind
			currentKindTs = getExistingFieldTimestamp(existingObj, "kind", "")
		} else {
			if hasKind {
				currentKind = normalizedKind
			} else {
				currentKind = KindSticky
			}
			currentKindTs = nil
		}

		effectiveKind := currentKind
		effectiveKindTs := currentKindTs
		if hasKind {
			var fallback LwwTimestamp
			if existingObj != nil {
				fallback = buildFallbackTimestamp(existingObj, op, writerID)
			} else {
				fallback = LwwTimestamp{Lamport: 1, WriterID: writerID}
			}
			incomingKindTs := resolveFieldTimestamp(op.Timestamps, "kind", "", writerID, fallback)
			if ShouldWinLww(incomingKindTs, currentKindTs) {
				effectiveKind = normalizedKind
				tsCopy := incomingKindTs
				effectiveKindTs = &tsCopy
			}
		}

		simulated[objectID] = simKind{kind: effectiveKind, ts: effectiveKindTs}
		if effectiveKind != KindBoard {
			continue
		}

		for propKey := range op.Props {
			trimmed := strings.TrimSpace(propKey)
			if trimmed == "" {
				continue
			}
			if IsForbiddenBoardPropKey(trimmed) {
				return &ValidationError{
					Code:    CodeBoardPropsInvalid,
					Message: fmt.Sprintf("Spatial object '%s' of kind 'board' must only store view projection metadata in props; forbidden task payload key '%s' is not allowed.", objectID, trimmed),
				}
			}
		}

		if existingObj != nil && existingObj.Kind != KindBoard {
			for existingKey := range existingObj.Props {
				trimmed := strings.TrimSpace(existingKey)
				if IsForbiddenBoardPropKey(trimmed) {
					return &ValidationError{
						Code:    CodeBoardPropsInvalid,
						Message: fmt.Sprintf("Spatial object '%s' cannot be converted to kind 'board' while props contain forbidden task payload key '%s'.", objectID, trimmed),
					}
				}
			}
		}
	}

	return nil
}

func stringPtrEqual(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func cloneRawMessage(raw json.RawMessage) json.RawMessage {
	if raw == nil {
		return nil
	}
	cp := make(json.RawMessage, len(raw))
	copy(cp, raw)
	return cp
}

func cloneBoardObject(src *BoardObject) BoardObject {
	if src == nil {
		return BoardObject{}
	}
	out := *src
	if src.ParentID != nil {
		p := *src.ParentID
		out.ParentID = &p
	}
	if src.DeletedTs != nil {
		dt := *src.DeletedTs
		out.DeletedTs = &dt
	}
	out.Props = make(map[string]json.RawMessage, len(src.Props))
	for k, v := range src.Props {
		out.Props[k] = cloneRawMessage(v)
	}
	out.PropTimestamps = make(map[string]LwwTimestamp, len(src.PropTimestamps))
	for k, v := range src.PropTimestamps {
		out.PropTimestamps[k] = v
	}
	return out
}

func cloneCommentPin(src CommentPin) CommentPin {
	out := src
	if src.ObjectID != nil {
		oid := *src.ObjectID
		out.ObjectID = &oid
	}
	out.Mentions = make([]string, len(src.Mentions))
	copy(out.Mentions, src.Mentions)
	out.Replies = make([]CommentReply, len(src.Replies))
	for i, r := range src.Replies {
		rCopy := r
		rCopy.Mentions = make([]string, len(r.Mentions))
		copy(rCopy.Mentions, r.Mentions)
		out.Replies[i] = rCopy
	}
	return out
}
