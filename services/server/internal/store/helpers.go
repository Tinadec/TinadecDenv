package store

import (
	"encoding/json"
	"strings"
	"unicode"

	"tinadec.dev/denv/server/internal/protocol"
)

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilRawMap(m map[string]json.RawMessage) map[string]json.RawMessage {
	if m == nil {
		return map[string]json.RawMessage{}
	}
	return m
}

func normalizeRolePermissions(p protocol.RolePermissions) protocol.RolePermissions {
	p.SpaceAdmin = nonNilStrings(p.SpaceAdmin)
	p.ChatAccess = nonNilStrings(p.ChatAccess)
	p.WorkSCM = nonNilStrings(p.WorkSCM)
	p.AgentDevice = nonNilStrings(p.AgentDevice)
	return p
}

// MarshalJSONString marshals v to JSON string, returning fallback when v is nil.
func MarshalJSONString(v any, fallback string) (string, error) {
	if v == nil {
		return fallback, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	if string(b) == "null" {
		return fallback, nil
	}
	return string(b), nil
}

// UnmarshalJSONString unmarshals raw into dst; ignores empty/whitespace strings.
func UnmarshalJSONString(raw string, dst any) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	return json.Unmarshal([]byte(trimmed), dst)
}

// EscapeLikePattern escapes \, %, and _ for SQL LIKE / ILIKE ... ESCAPE '\'.
func EscapeLikePattern(q string) string {
	r := strings.NewReplacer(
		`\`, `\\`,
		`%`, `\%`,
		`_`, `\_`,
	)
	return r.Replace(q)
}

// HasCJK reports whether s contains any CJK Unified Ideograph, Hiragana, Katakana, or Hangul rune.
func HasCJK(s string) bool {
	for _, r := range s {
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			return true
		}
	}
	return false
}

// BuildFTS5MatchQuery turns an arbitrary user query into a safe parameterized FTS5 MATCH expression.
// Each whitespace-delimited token is quoted with internal double quotes doubled so FTS5 operators
// (*, -, :, AND, OR, NOT, NEAR, parentheses) cannot cause syntax errors.
func BuildFTS5MatchQuery(q string) string {
	fields := strings.Fields(q)
	if len(fields) == 0 {
		return ""
	}
	quoted := make([]string, 0, len(fields))
	for _, tok := range fields {
		escaped := strings.ReplaceAll(tok, `"`, `""`)
		quoted = append(quoted, `"`+escaped+`"`)
	}
	return strings.Join(quoted, " ")
}

// PreviewText truncates s safely by rune count for conversation last_preview_text.
func PreviewText(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= maxRunes {
		return string(runes)
	}
	return string(runes[:maxRunes])
}

// HasCycleFromSuccessor checks whether adding edge predecessor -> successor creates a cycle
// given existing outgoing adjacency map (predecessor -> []successor).
func HasCycleFromSuccessor(adj map[string][]string, predecessorID, successorID string) bool {
	if predecessorID == successorID {
		return true
	}
	visited := make(map[string]struct{})
	queue := []string{successorID}
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		if curr == predecessorID {
			return true
		}
		if _, seen := visited[curr]; seen {
			continue
		}
		visited[curr] = struct{}{}
		for _, next := range adj[curr] {
			if _, seen := visited[next]; !seen {
				queue = append(queue, next)
			}
		}
	}
	return false
}

// NormalizeStringsSet deduplicates and removes empty strings while preserving order.
func NormalizeStringsSet(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// NormalizeRawMap ensures non-nil map for JSON serialization.
func NormalizeRawMap(m map[string]json.RawMessage) map[string]json.RawMessage {
	return nonNilRawMap(m)
}

// NormalizeRolePerms ensures all 4 slice branches are non-nil.
func NormalizeRolePerms(p protocol.RolePermissions) protocol.RolePermissions {
	return normalizeRolePermissions(p)
}
