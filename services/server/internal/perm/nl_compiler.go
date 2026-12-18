package perm

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
)

var (
	mentionRegex = regexp.MustCompile(`@([a-zA-Z0-9_.-]{1,32})`)

	reWordRead     = regexp.MustCompile(`\b(read_workspace|read|view)\b`)
	reWordTest     = regexp.MustCompile(`\b(run_test|tests?)\b`)
	reWordEdit     = regexp.MustCompile(`\b(edit_code|edit_file|edit|write_file|write|modify)\b`)
	reWordEditCode = regexp.MustCompile(`\b(edit_code|edit_file|write_file|edit\s+code|modify\s+code|write\s+code)\b`)
	reWordAssign   = regexp.MustCompile(`\b(assign_task|assign)\b`)
	reWordChat     = regexp.MustCompile(`\bchat\b`)
	reWordInvoke   = regexp.MustCompile(`\binvoke\b`)

	reWordPush     = regexp.MustCompile(`\b(git_push|git\s+push|push)\b`)
	reWordRM       = regexp.MustCompile(`\b(rm|rm_rf)\b`)
	reWordDelete   = regexp.MustCompile(`\bdelete\b`)
	reWordFSRead   = regexp.MustCompile(`\bfs\.read\w*\b`)
	reWordFSWrite  = regexp.MustCompile(`\bfs\.(?:write|edit)\w*\b`)
	reWordFSDelete = regexp.MustCompile(`\bfs\.delete\w*\b`)
	reWordProdCfg  = regexp.MustCompile(`\b(prod_config|prod\s+config|production)\b`)
	reWordTerminal = regexp.MustCompile(`\b(terminal|bash|shell)\b`)
	reWordEveryone = regexp.MustCompile(`\b(everyone|all\s+members)\b`)
	reWordTrusted  = regexp.MustCompile(`\btrusted\b`)

	reDenyEN     = regexp.MustCompile(`\b(forbid|deny|disallow|prohibit|block|never|do\s+not|don['’]t|must\s+not|not\s+(?:allow|allowed|permit|permitted|edit|edit_code|edit_file|write|write_file|modify|delete|rm|rm_rf|push|git_push|run_test|test|tests|read|read_workspace|view|assign|assign_task|chat|invoke|terminal|bash|shell|fs\.\w+)|cannot|can['’]t|except)\b`)
	reApprovalEN = regexp.MustCompile(`\b(require\s+(?:owner\s+)?approval|needs?\s+(?:owner\s+)?approval|owner\s+approval|must\s+approve)\b`)
	reDirective  = regexp.MustCompile(`(?i)\b(allow|permit|grant|forbid|deny|disallow|prohibit|block|never|do\s+not|don['’]t|must\s+not|not\s+(?:allow|allowed|permit|permitted|edit|edit_code|edit_file|write|write_file|modify|delete|rm|rm_rf|push|git_push|run_test|test|tests|read|read_workspace|view|assign|assign_task|chat|invoke|terminal|bash|shell|fs\.\w+)|cannot|can['’]t|require|approval|approve)\b`)

	reSentencePeriod        = regexp.MustCompile(`\.(?:\s+|$)`)
	reSentencePeriodNoSpace = regexp.MustCompile(`([a-zA-Z0-9_\p{Han}])\.([A-Z]|\p{Han}|(?:forbid|deny|never|don['’]t|do|not|require|allow|except|prohibit|disallow)\b)`)
	reSplitBut              = regexp.MustCompile(`(?i)\s+(?:but|however)\s+`)
	reSplitExcept           = regexp.MustCompile(`(?i)\s+except\s+`)
	reSplitAndWord          = regexp.MustCompile(`(?i)\s+and\s+`)
)

type nlSubject struct {
	Kind  protocol.PermissionSubjectKind
	ID    string
	Label string
}

// CompileNL deterministically compiles a Chinese or English natural-language permission
// instruction into proposed PermissionGrants, diff_summary, and warnings.
// CompileNL is strictly read-only and NEVER mutates the database.
func (s *Service) CompileNL(
	ctx context.Context,
	channelID, actorID string,
	req protocol.CompileNlPermissionsRequest,
) (protocol.CompileNlPermissionsResponse, error) {
	if !req.TargetType.Valid() || strings.TrimSpace(req.TargetID) == "" || strings.TrimSpace(req.Instruction) == "" {
		return protocol.CompileNlPermissionsResponse{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "target_type, target_id, and non-empty instruction are required", nil)
	}
	if err := s.ensureTargetExistsAndAuthorized(ctx, channelID, actorID, req.TargetType, req.TargetID, true); err != nil {
		return protocol.CompileNlPermissionsResponse{}, err
	}

	members, err := s.channels.ListChannelMembers(ctx, channelID)
	if err != nil {
		return protocol.CompileNlPermissionsResponse{}, err
	}
	roles, err := s.perms.ListRoleTags(ctx, channelID)
	if err != nil {
		return protocol.CompileNlPermissionsResponse{}, err
	}
	agents, err := s.perms.ListAgentProfiles(ctx, channelID)
	if err != nil {
		return protocol.CompileNlPermissionsResponse{}, err
	}
	existingResp, err := s.ListGrants(ctx, channelID, actorID, req.TargetType, req.TargetID)
	if err != nil {
		return protocol.CompileNlPermissionsResponse{}, err
	}

	var targetAgent *protocol.AgentProfileDto
	for i := range agents {
		if agents[i].ID == req.TargetID {
			targetAgent = &agents[i]
			break
		}
	}

	sourcePrompt := strings.TrimSpace(req.Instruction)
	clauses := splitNLClauses(sourcePrompt)

	var (
		allowSubjects   []nlSubject
		allowActions    []string
		denyActions     []string
		deniedPaths     []string
		approvalActions []string
		warnings        []string
	)

	seenWarn := make(map[string]struct{})
	addWarning := func(w string) {
		if _, ok := seenWarn[w]; !ok {
			seenWarn[w] = struct{}{}
			warnings = append(warnings, w)
		}
	}

	resolveSubjectsInText := func(text string) ([]nlSubject, string) {
		var found []nlSubject
		lower := strings.ToLower(text)

		// @handle mentions
		for _, m := range mentionRegex.FindAllStringSubmatch(text, -1) {
			handle := m[1]
			matched := false
			for _, mem := range members {
				if strings.EqualFold(mem.Handle, handle) {
					found = append(found, nlSubject{Kind: protocol.PermissionSubjectKindUser, ID: mem.UserID, Label: "@" + mem.Handle})
					matched = true
					break
				}
			}
			if !matched {
				for _, ag := range agents {
					if strings.EqualFold(ag.Handle, handle) {
						found = append(found, nlSubject{Kind: protocol.PermissionSubjectKindAgent, ID: ag.ID, Label: "@" + ag.Handle})
						matched = true
						break
					}
				}
			}
			if !matched {
				addWarning("unresolved subject @" + handle)
			}
		}

		// Role tags by name (mask mentions with equal-length spaces so byte offsets remain aligned)
		textWithoutMentionsLower := strings.ToLower(maskMentions(text))
		actionTextBytes := []byte(textWithoutMentionsLower)
		for _, r := range roles {
			if r.Name == "" {
				continue
			}
			matched, qualifiedSpans := matchRoleTagDetails(textWithoutMentionsLower, r.Name)
			if matched {
				found = append(found, nlSubject{Kind: protocol.PermissionSubjectKindRoleTag, ID: r.ID, Label: r.Name})
				for _, sp := range qualifiedSpans {
					for i := sp[0]; i < sp[1] && i < len(actionTextBytes); i++ {
						actionTextBytes[i] = ' '
					}
				}
			}
		}

		// Trusted peers on target agent
		if strings.Contains(text, "信任联系人") || reWordTrusted.MatchString(lower) {
			if targetAgent != nil && len(targetAgent.TrustedPeerIds) > 0 {
				for _, pid := range targetAgent.TrustedPeerIds {
					sk := protocol.PermissionSubjectKindUser
					if strings.HasPrefix(pid, protocol.IdPrefixAgentProfile) {
						sk = protocol.PermissionSubjectKindAgent
					}
					found = append(found, nlSubject{Kind: sk, ID: pid, Label: pid})
				}
			} else {
				addWarning("trusted peers requested but agent has empty trusted_peer_ids")
			}
		}

		// Everyone / members
		if strings.Contains(text, "所有人") || strings.Contains(text, "所有成员") || reWordEveryone.MatchString(lower) {
			if req.TargetType == protocol.PermissionTargetTypeRoleTag {
				found = append(found, nlSubject{Kind: protocol.PermissionSubjectKindRoleTag, ID: req.TargetID, Label: req.TargetID})
			} else {
				found = append(found, nlSubject{Kind: protocol.PermissionSubjectKindEveryoneMember, ID: "*", Label: "everyone_member"})
			}
		}

		return dedupSubjects(found), string(actionTextBytes)
	}

	hasAllowClause := false
	for _, clause := range clauses {
		subs, actionLower := resolveSubjectsInText(clause)

		isDeny := containsAnyZH(clause, "严禁", "禁止", "不允许", "不要", "别", "不能", "不得", "不可", "不准") || reDenyEN.MatchString(actionLower)
		isApproval := containsAnyZH(clause, "必须问我", "让我审批", "人工审批", "需要审批", "需审批") || reApprovalEN.MatchString(actionLower)

		if isDeny {
			acts, paths := extractRestrictedTokens(actionLower, actionLower)
			for _, a := range acts {
				if !slices.Contains(denyActions, a) {
					denyActions = append(denyActions, a)
				}
			}
			for _, p := range paths {
				if !slices.Contains(deniedPaths, p) {
					deniedPaths = append(deniedPaths, p)
				}
			}
			continue
		}

		if isApproval {
			acts, _ := extractRestrictedTokens(actionLower, actionLower)
			if len(acts) == 0 {
				acts = []string{"edit_code", "git_push", "rm"}
			}
			for _, a := range acts {
				if !slices.Contains(approvalActions, a) {
					approvalActions = append(approvalActions, a)
				}
			}
			continue
		}

		// Allow clause: only allow clauses contribute subjects to allowSubjects
		hasAllowClause = true
		for _, sub := range subs {
			allowSubjects = append(allowSubjects, sub)
		}
		for _, act := range extractAllowActions(actionLower, actionLower) {
			if !slices.Contains(allowActions, act) {
				allowActions = append(allowActions, act)
			}
		}
	}

	allowSubjects = dedupSubjects(allowSubjects)
	if len(allowSubjects) == 0 {
		if req.TargetType == protocol.PermissionTargetTypeRoleTag {
			allowSubjects = []nlSubject{{Kind: protocol.PermissionSubjectKindRoleTag, ID: req.TargetID, Label: req.TargetID}}
		} else {
			allowSubjects = []nlSubject{{Kind: protocol.PermissionSubjectKindEveryoneMember, ID: "*", Label: "everyone_member"}}
		}
	}
	if !hasAllowClause {
		allowActions = []string{}
	} else if len(allowActions) == 0 {
		allowActions = []string{"read_workspace", "invoke"}
	} else if req.TargetType == protocol.PermissionTargetTypeAgent && !slices.Contains(allowActions, "invoke") {
		allowActions = append(allowActions, "invoke")
	}

	if slices.Contains(allowActions, "edit_code") && len(approvalActions) == 0 {
		addWarning("write/edit_code action enabled without owner approval gate")
	}

	constraints := make(map[string]json.RawMessage)
	if len(denyActions) > 0 {
		b, _ := json.Marshal(denyActions)
		constraints["deny_actions"] = b
	}
	if len(deniedPaths) > 0 {
		b, _ := json.Marshal(deniedPaths)
		constraints["denied_paths"] = b
	}
	if len(approvalActions) > 0 {
		b, _ := json.Marshal(approvalActions)
		constraints["require_owner_approval_on"] = b
		bTarget, _ := json.Marshal("owner")
		constraints["approval_target"] = bTarget
	}

	resourceKind := protocol.PermissionResourceKindAgent
	resourceID := req.TargetID
	if req.TargetType == protocol.PermissionTargetTypeRoleTag {
		resourceKind = protocol.PermissionResourceKindRepoWorkspace
		resourceID = "*"
	}

	proposed := make([]protocol.PermissionGrantDto, 0, len(allowSubjects))
	for _, sub := range allowSubjects {
		cMap := make(map[string]json.RawMessage, len(constraints))
		for k, v := range constraints {
			cMap[k] = v
		}
		sp := sourcePrompt
		proposed = append(proposed, protocol.PermissionGrantDto{
			SubjectKind:  sub.Kind,
			SubjectID:    sub.ID,
			ResourceKind: resourceKind,
			ResourceID:   resourceID,
			Actions:      slices.Clone(allowActions),
			Constraints:  cMap,
			SourcePrompt: &sp,
		})
	}

	diffSummary := computeGrantDiff(existingResp.Items, proposed)
	if warnings == nil {
		warnings = []string{}
	}

	return protocol.CompileNlPermissionsResponse{
		ProposedGrants: proposed,
		DiffSummary:    diffSummary,
		Warnings:       warnings,
		SourcePrompt:   sourcePrompt,
	}, nil
}

func splitSentencePeriods(instruction string) string {
	mentionLocs := mentionRegex.FindAllStringIndex(instruction, -1)
	inMention := func(pos int) bool {
		for _, m := range mentionLocs {
			if pos >= m[0] && pos < m[1] {
				return true
			}
		}
		return false
	}

	locs := reSentencePeriodNoSpace.FindAllStringSubmatchIndex(instruction, -1)
	if len(locs) > 0 {
		var b strings.Builder
		last := 0
		for _, loc := range locs {
			dotIdx := loc[3]
			if inMention(dotIdx) {
				continue
			}
			b.WriteString(instruction[last:dotIdx])
			b.WriteByte('\n')
			last = dotIdx + 1
		}
		b.WriteString(instruction[last:])
		instruction = b.String()
	}
	return reSentencePeriod.ReplaceAllString(instruction, "\n")
}

func splitNLClauses(instruction string) []string {
	normalized := splitSentencePeriods(instruction)
	replacer := strings.NewReplacer(
		"；", "\n",
		";", "\n",
		"。", "\n",
		"，", "\n",
		",", "\n",
		"、", "\n",
		"但是", "\n",
		"但", "\n",
		"不过", "\n",
		"并且", "\n",
		"而且", "\n",
		"且", "\n",
		"同时", "\n",
		"另外", "\n",
	)
	normalized = replacer.Replace(normalized)
	normalized = reSplitBut.ReplaceAllString(normalized, "\n")
	normalized = reSplitExcept.ReplaceAllString(normalized, "\nexcept ")

	rawParts := strings.Split(normalized, "\n")
	out := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		for _, sub := range splitConditionalConjunctions(strings.TrimSpace(p)) {
			if sub != "" {
				out = append(out, sub)
			}
		}
	}
	return out
}

func hasDirectiveKeyword(s string) bool {
	if containsAnyZH(s, "允许", "严禁", "禁止", "不允许", "不要", "别", "不能", "不得", "不可", "不准", "必须问我", "让我审批", "人工审批", "需要审批", "需审批", "审批") {
		return true
	}
	return reDirective.MatchString(s)
}

func splitConditionalConjunctions(clause string) []string {
	if clause == "" {
		return nil
	}
	// First split on " and " only when the immediate next segment introduces a new directive.
	andLocs := reSplitAndWord.FindAllStringIndex(clause, -1)
	var parts []string
	start := 0
	for i, loc := range andLocs {
		segEnd := len(clause)
		if i+1 < len(andLocs) {
			segEnd = andLocs[i+1][0]
		}
		nextSeg := strings.TrimSpace(clause[loc[1]:segEnd])
		if hasDirectiveKeyword(nextSeg) {
			if left := strings.TrimSpace(clause[start:loc[0]]); left != "" {
				parts = append(parts, left)
			}
			start = loc[1]
		}
	}
	if tail := strings.TrimSpace(clause[start:]); tail != "" {
		parts = append(parts, tail)
	}

	// Similarly split on Chinese "并" when followed by a directive keyword.
	var finalParts []string
	for _, p := range parts {
		cur := p
		for {
			idx := strings.Index(cur, "并")
			if idx < 0 {
				if t := strings.TrimSpace(cur); t != "" {
					finalParts = append(finalParts, t)
				}
				break
			}
			rest := cur[idx+len("并"):]
			nextEnd := strings.Index(rest, "并")
			nextSeg := rest
			if nextEnd >= 0 {
				nextSeg = rest[:nextEnd]
			}
			if hasDirectiveKeyword(nextSeg) {
				if left := strings.TrimSpace(cur[:idx]); left != "" {
					finalParts = append(finalParts, left)
				}
				cur = strings.TrimSpace(rest)
				continue
			}
			// Keep this "并" inside the current segment; check if a later "并" splits.
			if nextEnd < 0 {
				if t := strings.TrimSpace(cur); t != "" {
					finalParts = append(finalParts, t)
				}
				break
			}
			// Advance past this non-splitting "并"
			prefixEnd := idx + len("并")
			foundLater := false
			searchFrom := prefixEnd
			for searchFrom < len(cur) {
				rel := strings.Index(cur[searchFrom:], "并")
				if rel < 0 {
					break
				}
				absIdx := searchFrom + rel
				r2 := cur[absIdx+len("并"):]
				seg2 := r2
				if n2 := strings.Index(r2, "并"); n2 >= 0 {
					seg2 = r2[:n2]
				}
				if hasDirectiveKeyword(seg2) {
					if left := strings.TrimSpace(cur[:absIdx]); left != "" {
						finalParts = append(finalParts, left)
					}
					cur = strings.TrimSpace(r2)
					foundLater = true
					break
				}
				searchFrom = absIdx + len("并")
			}
			if !foundLater {
				if t := strings.TrimSpace(cur); t != "" {
					finalParts = append(finalParts, t)
				}
				break
			}
		}
	}
	return finalParts
}

func containsAnyZH(orig string, tokens ...string) bool {
	for _, t := range tokens {
		if strings.Contains(orig, t) {
			return true
		}
	}
	return false
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func maskMentions(text string) string {
	locs := mentionRegex.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return text
	}
	b := []byte(text)
	for _, loc := range locs {
		for i := loc[0]; i < loc[1]; i++ {
			b[i] = ' '
		}
	}
	return string(b)
}

func isActionKeywordRoleName(roleLower string) bool {
	switch roleLower {
	case "read_workspace", "edit_code", "run_test", "git_push", "prod_config",
		"fs.read", "fs.read_file", "fs.write", "fs.write_file", "fs.edit", "fs.edit_file", "fs.delete", "fs.delete_file",
		"read", "view", "test", "tests", "edit", "edit_file", "write", "write_file", "modify", "assign", "assign_task",
		"chat", "invoke", "push", "rm", "rm_rf", "delete",
		"terminal", "bash", "shell", "approval", "approve",
		"写代码", "改代码", "修改", "修改代码", "查看", "只读", "测试", "跑测试", "集成测试",
		"删除", "删除文件", "审批", "派活", "指派", "对话", "聊天", "调用", "终端":
		return true
	default:
		return false
	}
}

func hasASCIIKeywordSuffix(s, kw string) bool {
	if !strings.HasSuffix(s, kw) {
		return false
	}
	if len(s) == len(kw) {
		return true
	}
	prev := s[len(s)-len(kw)-1]
	return !isASCIIWordByte(prev) && prev != '.' && prev != '-' && prev != '@'
}

func hasASCIIKeywordPrefix(s, kw string) bool {
	if !strings.HasPrefix(s, kw) {
		return false
	}
	if len(s) == len(kw) {
		return true
	}
	next := s[len(kw)]
	return !isASCIIWordByte(next) && next != '.' && next != '-'
}

func qualifiedRoleSpan(textLower string, idx, end int) (int, int, bool) {
	before := strings.TrimRight(textLower[:idx], " \t:：")
	for _, kw := range []string{"role_tag", "role-tag", "role tag", "roletag", "role"} {
		if hasASCIIKeywordSuffix(before, kw) {
			return len(before) - len(kw), end, true
		}
	}
	for _, kw := range []string{"角色", "标签"} {
		if strings.HasSuffix(before, kw) {
			return len(before) - len(kw), end, true
		}
	}

	afterRaw := textLower[end:]
	after := strings.TrimLeft(afterRaw, " \t")
	wsLen := len(afterRaw) - len(after)
	for _, kw := range []string{"role_tag", "role-tag", "role tag", "roletag", "role"} {
		if hasASCIIKeywordPrefix(after, kw) {
			return idx, end + wsLen + len(kw), true
		}
	}
	for _, kw := range []string{"组", "角色", "标签"} {
		if strings.HasPrefix(after, kw) {
			return idx, end + wsLen + len(kw), true
		}
	}
	return 0, 0, false
}

func matchRoleTagName(textWithoutMentionsLower, roleName string) bool {
	matched, _ := matchRoleTagDetails(textWithoutMentionsLower, roleName)
	return matched
}

func matchRoleTagDetails(textWithoutMentionsLower, roleName string) (bool, [][2]int) {
	roleLower := strings.ToLower(strings.TrimSpace(roleName))
	if roleLower == "" {
		return false, nil
	}
	isActionWord := isActionKeywordRoleName(roleLower)
	if !isASCIIString(roleLower) {
		if !isActionWord {
			return strings.Contains(textWithoutMentionsLower, roleLower), nil
		}
		var qualifiedSpans [][2]int
		matched := false
		searchFrom := 0
		for searchFrom < len(textWithoutMentionsLower) {
			rel := strings.Index(textWithoutMentionsLower[searchFrom:], roleLower)
			if rel < 0 {
				break
			}
			idx := searchFrom + rel
			end := idx + len(roleLower)
			searchFrom = end
			if spanStart, spanEnd, ok := qualifiedRoleSpan(textWithoutMentionsLower, idx, end); ok {
				matched = true
				qualifiedSpans = append(qualifiedSpans, [2]int{spanStart, spanEnd})
			}
		}
		return matched, qualifiedSpans
	}

	leftWord := isASCIIWordByte(roleLower[0])
	rightWord := isASCIIWordByte(roleLower[len(roleLower)-1])

	var qualifiedSpans [][2]int
	matched := false

	searchFrom := 0
	for searchFrom < len(textWithoutMentionsLower) {
		rel := strings.Index(textWithoutMentionsLower[searchFrom:], roleLower)
		if rel < 0 {
			break
		}
		idx := searchFrom + rel
		end := idx + len(roleLower)
		searchFrom = idx + 1

		if leftWord && idx > 0 {
			prev := textWithoutMentionsLower[idx-1]
			if isASCIIWordByte(prev) || prev == '.' || prev == '-' || prev == '@' {
				continue
			}
		}
		if rightWord && end < len(textWithoutMentionsLower) {
			next := textWithoutMentionsLower[end]
			if isASCIIWordByte(next) || next == '.' || next == '-' {
				continue
			}
		}
		if isActionWord {
			if spanStart, spanEnd, ok := qualifiedRoleSpan(textWithoutMentionsLower, idx, end); ok {
				matched = true
				qualifiedSpans = append(qualifiedSpans, [2]int{spanStart, spanEnd})
			}
			continue
		}
		return true, nil
	}
	return matched, qualifiedSpans
}

func extractAllowActions(clause, lower string) []string {
	var actions []string
	add := func(a string) {
		if !slices.Contains(actions, a) {
			actions = append(actions, a)
		}
	}
	if containsAnyZH(clause, "查看", "只读") || reWordRead.MatchString(lower) || reWordFSRead.MatchString(lower) {
		add("read_workspace")
	}
	if containsAnyZH(clause, "跑测试", "集成测试", "测试") || reWordTest.MatchString(lower) {
		add("run_test")
	}
	if containsAnyZH(clause, "改代码", "修改", "写代码") || reWordEdit.MatchString(lower) || reWordFSWrite.MatchString(lower) {
		add("edit_code")
	}
	if containsAnyZH(clause, "删除文件", "删除") || reWordDelete.MatchString(lower) || reWordFSDelete.MatchString(lower) {
		add("delete")
	}
	if containsAnyZH(clause, "派活", "指派") || reWordAssign.MatchString(lower) {
		add("assign_task")
	}
	if containsAnyZH(clause, "对话", "聊天") || reWordChat.MatchString(lower) {
		add("chat")
	}
	if containsAnyZH(clause, "调用") || reWordInvoke.MatchString(lower) {
		add("invoke")
	}
	return actions
}

func extractRestrictedTokens(clause, lower string) (actions []string, paths []string) {
	addAct := func(a string) {
		if !slices.Contains(actions, a) {
			actions = append(actions, a)
		}
	}
	addPath := func(p string) {
		if !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	if reWordPush.MatchString(lower) {
		addAct("git_push")
	}
	if reWordRM.MatchString(lower) {
		addAct("rm")
	}
	if containsAnyZH(clause, "删除文件", "删除") || reWordDelete.MatchString(lower) || reWordFSDelete.MatchString(lower) {
		addAct("delete")
	}
	if containsAnyZH(clause, "查看", "只读") || reWordRead.MatchString(lower) || reWordFSRead.MatchString(lower) {
		addAct("read_workspace")
	}
	if containsAnyZH(clause, "跑测试", "集成测试", "测试") || reWordTest.MatchString(lower) {
		addAct("run_test")
	}
	if containsAnyZH(clause, "派活", "指派") || reWordAssign.MatchString(lower) {
		addAct("assign_task")
	}
	if containsAnyZH(clause, "对话", "聊天") || reWordChat.MatchString(lower) {
		addAct("chat")
	}
	if containsAnyZH(clause, "调用") || reWordInvoke.MatchString(lower) {
		addAct("invoke")
	}

	isProdConfig := strings.Contains(clause, "生产配置") || reWordProdCfg.MatchString(lower)
	if isProdConfig {
		addPath("prod_config")
		addAct("prod_config")
	}

	hasExplicitCodeEdit := containsAnyZH(clause, "改代码", "修改代码", "写代码") || reWordEditCode.MatchString(lower) || reWordFSWrite.MatchString(lower)
	hasGenericEdit := strings.Contains(clause, "修改") || reWordEdit.MatchString(lower)
	if hasExplicitCodeEdit || (hasGenericEdit && !isProdConfig) {
		addAct("edit_code")
	}

	if containsAnyZH(clause, "终端") || reWordTerminal.MatchString(lower) {
		addAct("terminal")
	}
	return actions, paths
}

func dedupSubjects(in []nlSubject) []nlSubject {
	seen := make(map[string]struct{}, len(in))
	out := make([]nlSubject, 0, len(in))
	for _, s := range in {
		key := string(s.Kind) + ":" + s.ID
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, s)
	}
	return out
}

func grantKey(g protocol.PermissionGrantDto) string {
	return fmt.Sprintf("%s|%s|%s|%s", g.SubjectKind, g.SubjectID, g.ResourceKind, g.ResourceID)
}

func computeGrantDiff(existing, proposed []protocol.PermissionGrantDto) []protocol.PermissionDiffEntry {
	existingByKey := make(map[string]protocol.PermissionGrantDto, len(existing))
	for _, g := range existing {
		existingByKey[grantKey(g)] = g
	}
	proposedByKey := make(map[string]protocol.PermissionGrantDto, len(proposed))
	for _, g := range proposed {
		proposedByKey[grantKey(g)] = g
	}

	diff := make([]protocol.PermissionDiffEntry, 0, len(proposed)+len(existing))
	for _, p := range proposed {
		k := grantKey(p)
		ex, ok := existingByKey[k]
		if !ok {
			diff = append(diff, protocol.PermissionDiffEntry{
				Op:           protocol.PermissionDiffOpAdd,
				SubjectKind:  string(p.SubjectKind),
				SubjectID:    p.SubjectID,
				ResourceKind: string(p.ResourceKind),
				ResourceID:   p.ResourceID,
				AfterActions: slices.Clone(p.Actions),
				Constraints:  p.Constraints,
				Summary:      fmt.Sprintf("ADD %s:%s -> %s:%s actions=%v", p.SubjectKind, p.SubjectID, p.ResourceKind, p.ResourceID, p.Actions),
			})
			continue
		}
		exCanon, _ := protocol.CanonicalJSON(ex.Constraints)
		pCanon, _ := protocol.CanonicalJSON(p.Constraints)
		if !slices.Equal(ex.Actions, p.Actions) || string(exCanon) != string(pCanon) {
			diff = append(diff, protocol.PermissionDiffEntry{
				Op:            protocol.PermissionDiffOpModify,
				SubjectKind:   string(p.SubjectKind),
				SubjectID:     p.SubjectID,
				ResourceKind:  string(p.ResourceKind),
				ResourceID:    p.ResourceID,
				BeforeActions: slices.Clone(ex.Actions),
				AfterActions:  slices.Clone(p.Actions),
				Constraints:   p.Constraints,
				Summary:       fmt.Sprintf("MODIFY %s:%s -> %s:%s before=%v after=%v", p.SubjectKind, p.SubjectID, p.ResourceKind, p.ResourceID, ex.Actions, p.Actions),
			})
		}
	}
	for _, ex := range existing {
		k := grantKey(ex)
		if _, ok := proposedByKey[k]; !ok {
			diff = append(diff, protocol.PermissionDiffEntry{
				Op:            protocol.PermissionDiffOpRemove,
				SubjectKind:   string(ex.SubjectKind),
				SubjectID:     ex.SubjectID,
				ResourceKind:  string(ex.ResourceKind),
				ResourceID:    ex.ResourceID,
				BeforeActions: slices.Clone(ex.Actions),
				Constraints:   ex.Constraints,
				Summary:       fmt.Sprintf("REMOVE %s:%s -> %s:%s before=%v", ex.SubjectKind, ex.SubjectID, ex.ResourceKind, ex.ResourceID, ex.Actions),
			})
		}
	}
	return diff
}
