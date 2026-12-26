package perm_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

type fakeWriteGate struct {
	err error
}

func (g *fakeWriteGate) AllowWrite(context.Context) error { return g.err }

 type permissionCountingStore struct {
	store.Store
	channelMemberLookups int
	guestVisibilityReads int
	membershipSetReads   int
	conversationChecks   int
}

func (s *permissionCountingStore) GetChannelMember(ctx context.Context, channelID, userID string) (store.ChannelMemberRecord, error) {
	s.channelMemberLookups++
	return s.Store.GetChannelMember(ctx, channelID, userID)
}

func (s *permissionCountingStore) GetGuestVisibility(ctx context.Context, channelID, userID string) (store.GuestVisibilityRecord, error) {
	s.guestVisibilityReads++
	return s.Store.GetGuestVisibility(ctx, channelID, userID)
}

func (s *permissionCountingStore) ListUserConversationMemberships(ctx context.Context, channelID, userID string) (map[string]struct{}, error) {
	s.membershipSetReads++
	return s.Store.ListUserConversationMemberships(ctx, channelID, userID)
}

func (s *permissionCountingStore) IsConversationMember(ctx context.Context, convID string, kind protocol.PrincipalKind, memberID string) (bool, error) {
	s.conversationChecks++
	return s.Store.IsConversationMember(ctx, convID, kind, memberID)
}

func setupPermTestEnv(t *testing.T) (context.Context, *sqlitestore.SQLiteStore, *perm.Service, *perm.Evaluator, string) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlitestore.Open(filepath.Join(t.TempDir(), "perm_test.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		_ = st.Close()
		t.Fatalf("migrate sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	nowMs := time.Now().UnixMilli()
	chnID := "chn_01PERM"
	_, err = st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{
			ID: chnID, SingletonLock: 1, Name: "PermChannel",
			DefaultChatStyle: protocol.ChatStyleBubble, OwnerUserID: "usr_owner",
			CreatedAt: nowMs, UpdatedAt: nowMs,
		},
		OwnerMember: store.ChannelMemberRecord{
			ChannelID: chnID, UserID: "usr_owner", Handle: "owner", DisplayName: "Owner",
			BaseRole: protocol.BaseRoleOwner, JoinedAt: nowMs, UpdatedAt: nowMs,
		},
		DefaultConversationID: "cnv_general",
		DefaultConversation:   "General",
	})
	if err != nil {
		t.Fatalf("CreateChannelSingleton: %v", err)
	}

	for _, m := range []store.ChannelMemberRecord{
		{UserID: "usr_admin", Handle: "admin", DisplayName: "Admin", BaseRole: protocol.BaseRoleAdmin},
		{UserID: "usr_alice", Handle: "alice", DisplayName: "Alice", BaseRole: protocol.BaseRoleMember},
		{UserID: "usr_bob", Handle: "bob", DisplayName: "Bob", BaseRole: protocol.BaseRoleMember},
		{UserID: "usr_guest", Handle: "guest1", DisplayName: "Guest 1", BaseRole: protocol.BaseRoleGuest},
	} {
		if _, _, err := st.JoinChannelWithQuotaCheck(ctx, chnID, "", m, 20, nowMs); err != nil {
			t.Fatalf("join %s: %v", m.UserID, err)
		}
	}

	svc := perm.NewService(st, st, st, nil, func() int64 { return nowMs })
	return ctx, st, svc, svc.Evaluator(), chnID
}

func TestRolesValidationAndAssignment(t *testing.T) {
	ctx, st, svc, eval, chnID := setupPermTestEnv(t)

	// Strict JSON validation rejects unknown RolePermissions branch
	_, err := perm.DecodeCreateRoleRequest([]byte(`{
		"name": "BadRole",
		"permissions": {
			"space_admin": [],
			"chat_access": [],
			"work_scm": [],
			"agent_device": [],
			"unknown_branch": ["x"]
		}
	}`))
	if !errors.Is(err, perm.ErrValidation) {
		t.Fatalf("expected ErrValidation on unknown RolePermissions branch, got %v", err)
	}

	// Member cannot create role -> 403 forbidden
	if _, err := svc.CreateRole(ctx, chnID, "usr_alice", protocol.CreateRoleRequest{
		Name: "Unauthorized",
		Permissions: protocol.RolePermissions{
			SpaceAdmin: []string{"manage_roles"},
		},
	}); !errors.Is(err, perm.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for member CreateRole, got %v", err)
	}

	// Owner creates 4-branch RoleTag
	roleDto, err := svc.CreateRole(ctx, chnID, "usr_owner", protocol.CreateRoleRequest{
		Name: "后端组",
		Permissions: protocol.RolePermissions{
			SpaceAdmin:  []string{},
			ChatAccess:  []string{"post_announcement"},
			WorkSCM:     []string{"manage_work"},
			AgentDevice: []string{"invoke_agent"},
		},
	})
	if err != nil {
		t.Fatalf("CreateRole: %v", err)
	}

	// PatchRole updates name
	newName := "后端研发组"
	patched, err := svc.PatchRole(ctx, chnID, "usr_admin", roleDto.ID, protocol.PatchRoleRequest{Name: &newName})
	if err != nil || patched.Name != newName {
		t.Fatalf("PatchRole failed: patched=%+v err=%v", patched, err)
	}

	// AssignMemberRoleTags verifies member and role existence
	if err := svc.AssignMemberRoleTags(ctx, chnID, "usr_owner", "usr_alice", []string{"rol_missing"}); !errors.Is(err, perm.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unknown role ID, got %v", err)
	}
	if err := svc.AssignMemberRoleTags(ctx, chnID, "usr_owner", "usr_alice", []string{roleDto.ID}); err != nil {
		t.Fatalf("AssignMemberRoleTags: %v", err)
	}
	aliceMem, _ := st.GetChannelMember(ctx, chnID, "usr_alice")
	if len(aliceMem.RoleTagIDs) != 1 || aliceMem.RoleTagIDs[0] != roleDto.ID {
		t.Fatalf("expected role assigned to alice, got %+v", aliceMem.RoleTagIDs)
	}

	// Announcement conversation write permission via ChatAccess RoleTag
	annConv, _ := st.CreateConversation(ctx, store.ConversationRecord{
		ID: "cnv_announce", ChannelID: chnID, Kind: protocol.ConversationKindAnnouncement,
		Title: "Announcements", Visibility: protocol.ConversationVisibilityMembers, CreatedBy: "usr_owner",
	}, nil)
	okAlice, _ := eval.CanWriteConversation(ctx, chnID, "usr_alice", annConv)
	okBob, _ := eval.CanWriteConversation(ctx, chnID, "usr_bob", annConv)
	if !okAlice || okBob {
		t.Fatalf("expected alice (with post_announcement) true and bob false, got alice=%v bob=%v", okAlice, okBob)
	}
}

func TestZeroVisibilityGuestRetainOrRevoke(t *testing.T) {
	ctx, st, svc, eval, channel := setupPermTestEnv(t)
	set := func(ids ...string) error {
		t.Helper()
		_, err := svc.PutGuestVisibility(ctx, channel, "usr_owner", "usr_guest", protocol.GuestVisibilityDto{ConversationIds: ids})
		return err
	}
	change := func(sql string) {
		t.Helper()
		if _, err := st.DB().ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if err := set("cnv_general"); err != nil {
		t.Fatal(err)
	}
	change(`UPDATE conversations SET archived = 1 WHERE id = 'cnv_general'`)
	if err := set("cnv_general"); err != nil {
		t.Fatalf("existing archived grant lost: %v", err)
	}
	if err := set("cnv_missing"); !errors.Is(err, perm.ErrValidation) {
		t.Fatalf("missing target: %v", err)
	}
	current, err := svc.GetGuestVisibility(ctx, channel, "usr_owner", "usr_guest")
	if err != nil || !slices.Equal(current.ConversationIds, []string{"cnv_general"}) {
		t.Fatalf("rejected replacement discarded old grant: %+v %v", current, err)
	}
	change(`UPDATE conversations SET kind = 'member_dm', archived = 0 WHERE id = 'cnv_general'`)
	scope, err := eval.GuestRestrictions(ctx, channel, "usr_guest")
	if err != nil || !scope.RestrictConv || len(scope.AllowedConvIDs) != 0 {
		t.Fatalf("legacy direct grant entered search scope: %+v %v", scope, err)
	}
	current, err = svc.GetGuestVisibility(ctx, channel, "usr_owner", "usr_guest")
	if err != nil || !slices.Contains(current.ConversationIds, "cnv_general") {
		t.Fatalf("operator cannot remove legacy grant: %+v %v", current, err)
	}
	if err := set("cnv_general"); !errors.Is(err, perm.ErrValidation) {
		t.Fatalf("reissued direct grant: %v", err)
	}
	change(`UPDATE conversations SET kind = 'group', archived = 1 WHERE id = 'cnv_general'`)
	if err := set(); err != nil {
		t.Fatal(err)
	}
	if err := set("cnv_general"); !errors.Is(err, perm.ErrValidation) {
		t.Fatalf("restored revoked archived grant: %v", err)
	}
}

func TestZeroVisibilityGuestWhitelistAndFilters(t *testing.T) {
	ctx, st, svc, eval, chnID := setupPermTestEnv(t)

	// Create private conversation, work item, milestone, and attachment
	privConv, err := st.CreateConversation(ctx, store.ConversationRecord{
		ID: "cnv_priv", ChannelID: chnID, Kind: protocol.ConversationKindGroup,
		Title: "Secret", Visibility: protocol.ConversationVisibilityPrivate, CreatedBy: "usr_owner",
	}, []store.ConversationMemberRecord{
		{ConversationID: "cnv_priv", MemberKind: protocol.PrincipalKindUser, MemberID: "usr_owner", Role: "owner"},
	})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	mls, _ := st.CreateWorkMilestone(ctx, store.WorkMilestoneRecord{
		ID: "mls_1", ChannelID: chnID, Title: "M1", TargetDate: 1000, State: protocol.MilestoneStateOpen,
	})
	wrk, _ := st.CreateWorkItemSequential(ctx, store.WorkItemRecord{
		ID: "wrk_1", ChannelID: chnID, Title: "Secret Task", Status: protocol.WorkItemStatusTodo, Priority: protocol.WorkItemPriorityHigh, CreatedBy: "usr_owner",
	})
	wrk2, _ := st.CreateWorkItemSequential(ctx, store.WorkItemRecord{
		ID: "wrk_2", ChannelID: chnID, Title: "Allowed Task", Status: protocol.WorkItemStatusTodo, Priority: protocol.WorkItemPriorityMedium, CreatedBy: "usr_owner",
	})

	// Guest default visibility = 0 conversations, 0 work items, 0 milestones
	allConvs, _ := st.ListConversations(ctx, chnID, "usr_guest")
	visConvs, err := eval.FilterVisibleConversations(ctx, chnID, "usr_guest", allConvs)
	if err != nil || len(visConvs) != 0 {
		t.Fatalf("expected 0 visible conversations for default guest, got %d err=%v", len(visConvs), err)
	}
	visWork, _ := eval.FilterVisibleWorkItems(ctx, chnID, "usr_guest", []protocol.WorkItemDto{wrk, wrk2})
	if len(visWork) != 0 {
		t.Fatalf("expected 0 visible work items for default guest, got %d", len(visWork))
	}
	visMls, _ := eval.FilterVisibleMilestones(ctx, chnID, "usr_guest", []protocol.WorkMilestoneDto{mls})
	if len(visMls) != 0 {
		t.Fatalf("expected 0 visible milestones for default guest, got %d", len(visMls))
	}
	if ok, _ := eval.CanWriteWork(ctx, chnID, "usr_guest"); ok {
		t.Fatalf("expected guest CanWriteWork false")
	}

	// PutGuestVisibility on non-guest -> 409 conflict; missing user -> 404 not_found
	if _, err := svc.PutGuestVisibility(ctx, chnID, "usr_owner", "usr_alice", protocol.GuestVisibilityDto{
		ConversationIds: []string{"cnv_general"},
	}); !errors.Is(err, perm.ErrConflict) {
		t.Fatalf("expected ErrConflict for non-guest PutGuestVisibility, got %v", err)
	}
	if _, err := svc.PutGuestVisibility(ctx, chnID, "usr_owner", "usr_missing", protocol.GuestVisibilityDto{}); !errors.Is(err, perm.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing user, got %v", err)
	}

	// Whitelist cnv_general & wrk_2 for guest, then revoke cnv_general -> PutGuestVisibility must remove it
	// even though conversation_members row remains (GetGuestVisibility is sole truth)!
	if _, err := svc.PutGuestVisibility(ctx, chnID, "usr_owner", "usr_guest", protocol.GuestVisibilityDto{
		ConversationIds: []string{"cnv_general"},
		WorkItemIds:     []string{wrk2.ID},
		MilestoneIds:    []string{mls.ID},
	}); err != nil {
		t.Fatalf("PutGuestVisibility 1: %v", err)
	}
	visConvs, _ = eval.FilterVisibleConversations(ctx, chnID, "usr_guest", allConvs)
	if len(visConvs) != 1 || visConvs[0].ID != "cnv_general" {
		t.Fatalf("expected only cnv_general visible to guest, got %+v", visConvs)
	}
	if ok, _ := eval.CanReadAttachment(ctx, chnID, "usr_guest", store.AttachmentRecord{
		ChannelID: chnID, ScopeKind: protocol.AttachmentScopeKindConversation, ScopeID: privConv.ID,
	}); ok {
		t.Fatalf("expected guest denied on private conversation attachment")
	}

	// Revoke cnv_general and verify guest can no longer see it
	if _, err := svc.PutGuestVisibility(ctx, chnID, "usr_owner", "usr_guest", protocol.GuestVisibilityDto{
		ConversationIds: []string{},
		WorkItemIds:     []string{wrk2.ID},
		MilestoneIds:    []string{},
	}); err != nil {
		t.Fatalf("PutGuestVisibility 2: %v", err)
	}
	visConvs, _ = eval.FilterVisibleConversations(ctx, chnID, "usr_guest", allConvs)
	if len(visConvs) != 0 {
		t.Fatalf("expected 0 visible conversations after whitelist revocation, got %+v", visConvs)
	}
}

func TestFilterVisibleConversationsBatchesMembershipLookups(t *testing.T) {
	ctx, st, _, _, chnID := setupPermTestEnv(t)
	_, err := st.CreateConversation(ctx, store.ConversationRecord{
		ID: "cnv_private_batch", ChannelID: chnID, Kind: protocol.ConversationKindGroup,
		Title: "Private", Visibility: protocol.ConversationVisibilityPrivate, CreatedBy: "usr_owner",
	}, []store.ConversationMemberRecord{
		{ConversationID: "cnv_private_batch", MemberKind: protocol.PrincipalKindUser, MemberID: "usr_owner", Role: "owner"},
	})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	counter := &permissionCountingStore{Store: st}
	eval := perm.NewEvaluator(counter, counter, counter)
	all, err := st.ListConversations(ctx, chnID, "usr_alice")
	if err != nil {
		t.Fatalf("ListConversations: %v", err)
	}
	visible, err := eval.FilterVisibleConversations(ctx, chnID, "usr_alice", all)
	if err != nil {
		t.Fatalf("FilterVisibleConversations: %v", err)
	}
	if len(visible) != 1 || visible[0].ID != "cnv_general" {
		t.Fatalf("expected only the members-visible conversation, got %+v", visible)
	}
	if counter.channelMemberLookups != 1 || counter.membershipSetReads != 1 || counter.conversationChecks != 0 || counter.guestVisibilityReads != 0 {
		t.Fatalf("expected one member and one batched membership lookup, got %+v", counter)
	}

	counter.channelMemberLookups = 0
	counter.guestVisibilityReads = 0
	counter.membershipSetReads = 0
	counter.conversationChecks = 0
	visible, err = eval.FilterVisibleConversations(ctx, chnID, "usr_guest", all)
	if err != nil {
		t.Fatalf("FilterVisibleConversations guest: %v", err)
	}
	if len(visible) != 0 {
		t.Fatalf("default guest visibility must remain empty, got %+v", visible)
	}
	if counter.channelMemberLookups != 1 || counter.guestVisibilityReads != 1 || counter.membershipSetReads != 0 || counter.conversationChecks != 0 {
		t.Fatalf("expected one member and one guest visibility lookup, got %+v", counter)
	}
}

func TestAgentsDeterministicNLCompilerAndRuntimeGrants(t *testing.T) {
	ctx, _, svc, eval, chnID := setupPermTestEnv(t)

	// Create role tag "后端组"
	backendRole, err := svc.CreateRole(ctx, chnID, "usr_owner", protocol.CreateRoleRequest{
		Name: "后端组",
	})
	if err != nil {
		t.Fatalf("CreateRole: %v", err)
	}
	if err := svc.AssignMemberRoleTags(ctx, chnID, "usr_owner", "usr_bob", []string{backendRole.ID}); err != nil {
		t.Fatalf("AssignMemberRoleTags: %v", err)
	}

	// Guest cannot register device or create agent
	if _, err := svc.RegisterDevice(ctx, chnID, "usr_guest", protocol.RegisterWorkerDeviceRequest{
		DisplayName: "GuestPC", OSPlatform: "windows",
	}, 3); !errors.Is(err, perm.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for guest RegisterDevice, got %v", err)
	}

	// Register worker device for usr_owner
	dev, err := svc.RegisterDevice(ctx, chnID, "usr_owner", protocol.RegisterWorkerDeviceRequest{
		DisplayName: "OwnerWorkstation", OSPlatform: "windows",
	}, 3)
	if err != nil {
		t.Fatalf("RegisterDevice: %v", err)
	}

	// CreateAgent with nonexistent worker_device_id -> 404 not_found
	if _, err := svc.CreateAgent(ctx, chnID, "usr_owner", protocol.CreateAgentProfileRequest{
		WorkerDeviceID: "dev_missing", CoreAgentSlug: "coder", Handle: "coder", DisplayName: "Coder",
	}); !errors.Is(err, perm.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing worker_device_id, got %v", err)
	}

	// CreateAgent success
	ag, err := svc.CreateAgent(ctx, chnID, "usr_owner", protocol.CreateAgentProfileRequest{
		WorkerDeviceID: dev.ID, CoreAgentSlug: "coder", Handle: "UNIQUE_CODER", DisplayName: "Coder Agent",
	})
	if err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}

	// Case-insensitive handle uniqueness -> 409 conflict
	if _, err := svc.CreateAgent(ctx, chnID, "usr_owner", protocol.CreateAgentProfileRequest{
		WorkerDeviceID: dev.ID, CoreAgentSlug: "coder2", Handle: "unique_coder", DisplayName: "Coder 2",
	}); !errors.Is(err, perm.ErrConflict) {
		t.Fatalf("expected ErrConflict on case-insensitive agent handle, got %v", err)
	}

	// Guest sees 0 agents by default
	guestAgents, err := svc.ListAgents(ctx, chnID, "usr_guest")
	if err != nil || len(guestAgents.Items) != 0 {
		t.Fatalf("expected 0 agents visible to guest, got %+v err=%v", guestAgents, err)
	}

	// CompileNL validation & 404s
	if _, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType: protocol.PermissionTargetTypeAgent, TargetID: ag.ID, Instruction: "   ",
	}); !errors.Is(err, perm.ErrValidation) {
		t.Fatalf("expected ErrValidation on empty instruction, got %v", err)
	}
	if _, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType: protocol.PermissionTargetTypeAgent, TargetID: "agt_missing", Instruction: "allow read",
	}); !errors.Is(err, perm.ErrAgentNotFound) {
		t.Fatalf("expected ErrAgentNotFound, got %v", err)
	}

	// CompileNL (Chinese) -> strictly read-only, deterministic grants + diff + warnings
	zhResp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType:  protocol.PermissionTargetTypeAgent,
		TargetID:    ag.ID,
		Instruction: "允许后端组和 @alice 跑测试，禁止修改生产配置，删除和 git push 必须问我审批",
	})
	if err != nil {
		t.Fatalf("CompileNL ZH: %v", err)
	}
	if len(zhResp.ProposedGrants) != 2 || len(zhResp.DiffSummary) != 2 {
		t.Fatalf("expected 2 proposed grants & diff entries (后端组 + @alice), got grants=%+v diff=%+v", zhResp.ProposedGrants, zhResp.DiffSummary)
	}
	if zhResp.DiffSummary[0].Op != protocol.PermissionDiffOpAdd {
		t.Fatalf("expected ADD diff op, got %+v", zhResp.DiffSummary[0])
	}
	// Verify DB was NOT mutated by CompileNL
	beforeGrants, err := svc.ListGrants(ctx, chnID, "usr_owner", protocol.PermissionTargetTypeAgent, ag.ID)
	if err != nil || len(beforeGrants.Items) != 0 {
		t.Fatalf("CompileNL must not mutate DB! got %+v err=%v", beforeGrants, err)
	}

	// CompileNL (English) with unresolved @nobody warning
	enResp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType:  protocol.PermissionTargetTypeAgent,
		TargetID:    ag.ID,
		Instruction: "Allow @nobody read and run_test on repo, require owner approval on git_push and rm",
	})
	if err != nil {
		t.Fatalf("CompileNL EN: %v", err)
	}
	if len(enResp.Warnings) == 0 {
		t.Fatalf("expected warning for unresolved @nobody")
	}

	// Persist ZH proposed grants via PutGrants
	saved, err := svc.PutGrants(ctx, chnID, "usr_owner", protocol.PutPermissionGrantsRequest{
		TargetType:   protocol.PermissionTargetTypeAgent,
		TargetID:     ag.ID,
		SourcePrompt: &zhResp.SourcePrompt,
		Grants:       zhResp.ProposedGrants,
	})
	if err != nil || len(saved.Items) != 2 {
		t.Fatalf("PutGrants failed: saved=%+v err=%v", saved, err)
	}
	if saved.Items[0].SourcePrompt == nil || *saved.Items[0].SourcePrompt != zhResp.SourcePrompt {
		t.Fatalf("expected source_prompt persisted, got %+v", saved.Items[0].SourcePrompt)
	}

	// Runtime enforcement:
	// - usr_alice (explicit user grant) and usr_bob (member of 后端组) can run_test without approval
	resTest, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_alice", ag.ID, "run_test")
	if err != nil || !resTest.Allowed || resTest.RequiresApproval {
		t.Fatalf("expected run_test allowed without approval, got %+v err=%v", resTest, err)
	}
	// - git_push requires owner approval
	resPush, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_bob", ag.ID, "git_push")
	if err != nil || !resPush.Allowed || !resPush.RequiresApproval {
		t.Fatalf("expected git_push to require owner approval, got %+v err=%v", resPush, err)
	}
	// - prod_config / edit_code denied by grant constraint
	resDeny, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_alice", ag.ID, "prod_config")
	if err != nil || resDeny.Allowed {
		t.Fatalf("expected prod_config denied, got %+v err=%v", resDeny, err)
	}
	// - guest cannot use agent without user grant
	if ok, _ := eval.CanUseAgent(ctx, chnID, "usr_guest", ag.ID); ok {
		t.Fatalf("expected guest denied CanUseAgent")
	}

	// PatchAgentCard disables agent -> CanUseAgent returns false even for owner
	disabled := protocol.AgentStateDisabled
	if _, err := svc.PatchAgentCard(ctx, chnID, "usr_owner", ag.ID, protocol.PatchAgentCardRequest{State: &disabled}); err != nil {
		t.Fatalf("PatchAgentCard: %v", err)
	}
	if ok, _ := eval.CanUseAgent(ctx, chnID, "usr_owner", ag.ID); ok {
		t.Fatalf("expected disabled agent to deny CanUseAgent")
	}

	// CanApproveExecution checks eligibleApproverIDs
	if !eval.CanApproveExecution("usr_owner", []string{"usr_owner"}, nil) || eval.CanApproveExecution("usr_alice", []string{"usr_owner"}, nil) {
		t.Fatalf("unexpected CanApproveExecution result")
	}

	// Re-compile against existing grants produces MODIFY diff entry
	modResp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType:  protocol.PermissionTargetTypeAgent,
		TargetID:    ag.ID,
		Instruction: "允许后端组和 @alice 查看和改代码",
	})
	if err != nil {
		t.Fatalf("CompileNL modify: %v", err)
	}
	if len(modResp.DiffSummary) != 2 || modResp.DiffSummary[0].Op != protocol.PermissionDiffOpModify {
		t.Fatalf("expected MODIFY diff entries, got %+v", modResp.DiffSummary)
	}
	if len(modResp.Warnings) == 0 {
		t.Fatalf("expected warning when edit_code enabled without approval gate")
	}

	// RoleTag target CompileNL + PutGrants
	rtResp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType:  protocol.PermissionTargetTypeRoleTag,
		TargetID:    backendRole.ID,
		Instruction: "Allow read and run_test on repo, require owner approval on git_push",
	})
	if err != nil || len(rtResp.ProposedGrants) != 1 || rtResp.ProposedGrants[0].SubjectKind != protocol.PermissionSubjectKindRoleTag {
		t.Fatalf("unexpected RoleTag CompileNL result: resp=%+v err=%v", rtResp, err)
	}
	if _, err := svc.PutGrants(ctx, chnID, "usr_owner", protocol.PutPermissionGrantsRequest{
		TargetType:   protocol.PermissionTargetTypeRoleTag,
		TargetID:     backendRole.ID,
		SourcePrompt: &rtResp.SourcePrompt,
		Grants:       rtResp.ProposedGrants,
	}); err != nil {
		t.Fatalf("RoleTag PutGrants failed: %v", err)
	}
}

func TestCheckAgentToolGrantAllowlistAndDisabledReason(t *testing.T) {
	ctx, _, svc, eval, chnID := setupPermTestEnv(t)

	dev, err := svc.RegisterDevice(ctx, chnID, "usr_owner", protocol.RegisterWorkerDeviceRequest{
		DisplayName: "GrantRig", OSPlatform: "windows",
	}, 3)
	if err != nil {
		t.Fatalf("RegisterDevice: %v", err)
	}
	ag, err := svc.CreateAgent(ctx, chnID, "usr_owner", protocol.CreateAgentProfileRequest{
		WorkerDeviceID: dev.ID, CoreAgentSlug: "rig", Handle: "rig_bot", DisplayName: "Rig Bot",
	})
	if err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}

	// E2E-M2-F20-T2-004: owner invoke grant + repo_workspace read_workspace grant with deny_actions:["delete"]
	denyRaw, _ := json.Marshal([]string{"delete"})
	if _, err := svc.PutGrants(ctx, chnID, "usr_owner", protocol.PutPermissionGrantsRequest{
		TargetType: protocol.PermissionTargetTypeAgent,
		TargetID:   ag.ID,
		Grants: []protocol.PermissionGrantDto{
			{
				SubjectKind:  protocol.PermissionSubjectKindUser,
				SubjectID:    "usr_owner",
				ResourceKind: protocol.PermissionResourceKindAgent,
				ResourceID:   ag.ID,
				Actions:      []string{"invoke"},
				Constraints:  map[string]json.RawMessage{},
			},
			{
				SubjectKind:  protocol.PermissionSubjectKindAgent,
				SubjectID:    ag.ID,
				ResourceKind: protocol.PermissionResourceKindRepoWorkspace,
				ResourceID:   ag.ID,
				Actions:      []string{"read_workspace"},
				Constraints:  map[string]json.RawMessage{"deny_actions": denyRaw},
			},
		},
	}); err != nil {
		t.Fatalf("PutGrants T2-004: %v", err)
	}

	if res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_owner", ag.ID, "read_workspace"); err != nil || !res.Allowed || res.RequiresApproval {
		t.Fatalf("expected read_workspace allowed, got %+v err=%v", res, err)
	}
	if res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_owner", ag.ID, "delete"); err != nil || res.Allowed || res.Reason != "denied_by_grant_constraint" {
		t.Fatalf("expected delete denied_by_grant_constraint, got %+v err=%v", res, err)
	}
	if res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_owner", ag.ID, "rm_rf"); err != nil || res.Allowed || res.Reason != "denied_by_grant_constraint" {
		t.Fatalf("expected rm_rf denied_by_grant_constraint symmetrically, got %+v err=%v", res, err)
	}
	if res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_owner", ag.ID, "edit_code"); err != nil || res.Allowed || res.Reason != "tool_not_in_grant_actions" {
		t.Fatalf("expected edit_code tool_not_in_grant_actions, got %+v err=%v", res, err)
	}

	// E2E-M2-F20-T1-005 + deny precedence over require_owner_approval_on
	reqAppRaw, _ := json.Marshal([]string{"git_push"})
	denyPushRaw, _ := json.Marshal([]string{"git_push"})
	if _, err := svc.PutGrants(ctx, chnID, "usr_owner", protocol.PutPermissionGrantsRequest{
		TargetType: protocol.PermissionTargetTypeAgent,
		TargetID:   ag.ID,
		Grants: []protocol.PermissionGrantDto{
			{
				SubjectKind:  protocol.PermissionSubjectKindAgent,
				SubjectID:    ag.ID,
				ResourceKind: protocol.PermissionResourceKindRepoWorkspace,
				ResourceID:   ag.ID,
				Actions:      []string{"run_test"},
				Constraints:  map[string]json.RawMessage{"require_owner_approval_on": reqAppRaw},
			},
		},
	}); err != nil {
		t.Fatalf("PutGrants T1-005: %v", err)
	}
	if res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_owner", ag.ID, "run_test"); err != nil || !res.Allowed || res.RequiresApproval {
		t.Fatalf("expected run_test allowed without approval, got %+v err=%v", res, err)
	}
	if res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_owner", ag.ID, "git_push"); err != nil || !res.Allowed || !res.RequiresApproval {
		t.Fatalf("expected git_push allowed with RequiresApproval, got %+v err=%v", res, err)
	}
	if res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_owner", ag.ID, "edit_code"); err != nil || res.Allowed || res.Reason != "tool_not_in_grant_actions" {
		t.Fatalf("expected edit_code denied on run_test grant, got %+v err=%v", res, err)
	}

	// deny_actions must override require_owner_approval_on
	if _, err := svc.PutGrants(ctx, chnID, "usr_owner", protocol.PutPermissionGrantsRequest{
		TargetType: protocol.PermissionTargetTypeAgent,
		TargetID:   ag.ID,
		Grants: []protocol.PermissionGrantDto{
			{
				SubjectKind:  protocol.PermissionSubjectKindAgent,
				SubjectID:    ag.ID,
				ResourceKind: protocol.PermissionResourceKindRepoWorkspace,
				ResourceID:   ag.ID,
				Actions:      []string{"run_test"},
				Constraints: map[string]json.RawMessage{
					"require_owner_approval_on": reqAppRaw,
					"deny_actions":              denyPushRaw,
				},
			},
		},
	}); err != nil {
		t.Fatalf("PutGrants deny precedence: %v", err)
	}
	if res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_owner", ag.ID, "git_push"); err != nil || res.Allowed || res.Reason != "denied_by_grant_constraint" {
		t.Fatalf("expected deny_actions to override require_owner_approval_on, got %+v err=%v", res, err)
	}

	// Disabled agent returns agent_disabled reason
	disabled := protocol.AgentStateDisabled
	if _, err := svc.PatchAgentCard(ctx, chnID, "usr_owner", ag.ID, protocol.PatchAgentCardRequest{State: &disabled}); err != nil {
		t.Fatalf("PatchAgentCard: %v", err)
	}
	if res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_owner", ag.ID, "run_test"); err != nil || res.Allowed || res.Reason != "agent_disabled" {
		t.Fatalf("expected Reason=agent_disabled, got %+v err=%v", res, err)
	}
}

func TestGuestEmptyAgentGrantAndCreateAgentHandleValidation(t *testing.T) {
	ctx, _, svc, eval, chnID := setupPermTestEnv(t)

	dev, err := svc.RegisterDevice(ctx, chnID, "usr_owner", protocol.RegisterWorkerDeviceRequest{
		DisplayName: "HandleRig", OSPlatform: "linux",
	}, 3)
	if err != nil {
		t.Fatalf("RegisterDevice: %v", err)
	}

	// Invalid agent handles -> 400 validation_error
	for _, badHandle := range []string{"bad handle @!", "a", strings.Repeat("x", 33)} {
		if _, err := svc.CreateAgent(ctx, chnID, "usr_owner", protocol.CreateAgentProfileRequest{
			WorkerDeviceID: dev.ID, CoreAgentSlug: "c", Handle: badHandle, DisplayName: "Bad",
		}); !errors.Is(err, perm.ErrValidation) {
			t.Fatalf("expected ErrValidation for handle %q, got %v", badHandle, err)
		}
	}

	ag, err := svc.CreateAgent(ctx, chnID, "usr_owner", protocol.CreateAgentProfileRequest{
		WorkerDeviceID: dev.ID, CoreAgentSlug: "c", Handle: "coder_v2.test-1", DisplayName: "Good",
	})
	if err != nil {
		t.Fatalf("CreateAgent valid handle: %v", err)
	}

	// Guest with empty Actions agent grant -> hidden in FilterVisibleAgents and CanUseAgent == false
	if _, err := svc.PutGrants(ctx, chnID, "usr_owner", protocol.PutPermissionGrantsRequest{
		TargetType: protocol.PermissionTargetTypeAgent,
		TargetID:   ag.ID,
		Grants: []protocol.PermissionGrantDto{
			{
				SubjectKind:  protocol.PermissionSubjectKindUser,
				SubjectID:    "usr_guest",
				ResourceKind: protocol.PermissionResourceKindAgent,
				ResourceID:   ag.ID,
				Actions:      []string{},
				Constraints:  map[string]json.RawMessage{},
			},
		},
	}); err != nil {
		t.Fatalf("PutGrants empty actions: %v", err)
	}
	guestList, err := svc.ListAgents(ctx, chnID, "usr_guest")
	if err != nil || len(guestList.Items) != 0 {
		t.Fatalf("expected 0 visible agents for guest with empty Actions, got %+v err=%v", guestList, err)
	}
	if ok, _ := eval.CanUseAgent(ctx, chnID, "usr_guest", ag.ID); ok {
		t.Fatalf("expected CanUseAgent false for guest with empty Actions")
	}

	// Grant invoke -> visible and usable
	if _, err := svc.PutGrants(ctx, chnID, "usr_owner", protocol.PutPermissionGrantsRequest{
		TargetType: protocol.PermissionTargetTypeAgent,
		TargetID:   ag.ID,
		Grants: []protocol.PermissionGrantDto{
			{
				SubjectKind:  protocol.PermissionSubjectKindUser,
				SubjectID:    "usr_guest",
				ResourceKind: protocol.PermissionResourceKindAgent,
				ResourceID:   ag.ID,
				Actions:      []string{"invoke"},
				Constraints:  map[string]json.RawMessage{},
			},
		},
	}); err != nil {
		t.Fatalf("PutGrants invoke: %v", err)
	}
	guestList2, err := svc.ListAgents(ctx, chnID, "usr_guest")
	if err != nil || len(guestList2.Items) != 1 || guestList2.Items[0].ID != ag.ID {
		t.Fatalf("expected 1 visible agent for guest with invoke, got %+v err=%v", guestList2, err)
	}
	if ok, _ := eval.CanUseAgent(ctx, chnID, "usr_guest", ag.ID); !ok {
		t.Fatalf("expected CanUseAgent true for guest with invoke")
	}
}

func TestCompileNLRegressionCases(t *testing.T) {
	ctx, _, svc, _, chnID := setupPermTestEnv(t)

	dev, err := svc.RegisterDevice(ctx, chnID, "usr_owner", protocol.RegisterWorkerDeviceRequest{
		DisplayName: "NLRig", OSPlatform: "windows",
	}, 3)
	if err != nil {
		t.Fatalf("RegisterDevice: %v", err)
	}
	ag, err := svc.CreateAgent(ctx, chnID, "usr_owner", protocol.CreateAgentProfileRequest{
		WorkerDeviceID: dev.ID, CoreAgentSlug: "nl", Handle: "nl_reg_bot", DisplayName: "NL Reg",
	})
	if err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}
	roleDto, err := svc.CreateRole(ctx, chnID, "usr_owner", protocol.CreateRoleRequest{Name: "QA"})
	if err != nil {
		t.Fatalf("CreateRole: %v", err)
	}

	// 1. Compound allow+approval with "但": preserves @bob, allow actions, and approval gate
	r1, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType:  protocol.PermissionTargetTypeAgent,
		TargetID:    ag.ID,
		Instruction: "允许 @bob 查看和改代码但改代码必须问我",
	})
	if err != nil {
		t.Fatalf("CompileNL mixed allow+approval: %v", err)
	}
	if len(r1.ProposedGrants) != 1 || r1.ProposedGrants[0].SubjectKind != protocol.PermissionSubjectKindUser || r1.ProposedGrants[0].SubjectID != "usr_bob" {
		t.Fatalf("expected usr_bob subject, got %+v", r1.ProposedGrants)
	}
	g1 := r1.ProposedGrants[0]
	if !slices.Contains(g1.Actions, "read_workspace") || !slices.Contains(g1.Actions, "edit_code") {
		t.Fatalf("expected read_workspace and edit_code in Actions, got %v", g1.Actions)
	}
	var app1 []string
	_ = json.Unmarshal(g1.Constraints["require_owner_approval_on"], &app1)
	if !slices.Contains(app1, "edit_code") {
		t.Fatalf("expected edit_code in require_owner_approval_on, got %v", app1)
	}
	if len(r1.Warnings) != 0 {
		t.Fatalf("expected no missing-approval warning when edit_code is gated, got %v", r1.Warnings)
	}

	// 2. Compound deny+approval with "且": separates delete deny from edit_code approval
	r2, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType:  protocol.PermissionTargetTypeAgent,
		TargetID:    ag.ID,
		Instruction: "禁止删除文件且修改代码需要审批",
	})
	if err != nil {
		t.Fatalf("CompileNL deny+approval: %v", err)
	}
	var deny2, app2 []string
	_ = json.Unmarshal(r2.ProposedGrants[0].Constraints["deny_actions"], &deny2)
	_ = json.Unmarshal(r2.ProposedGrants[0].Constraints["require_owner_approval_on"], &app2)
	if !slices.Contains(deny2, "delete") || slices.Contains(deny2, "edit_code") {
		t.Fatalf("expected deny_actions=[delete] without edit_code, got %v", deny2)
	}
	if !slices.Contains(app2, "edit_code") {
		t.Fatalf("expected edit_code in require_owner_approval_on, got %v", app2)
	}

	// 3. Missing negation keywords: "严禁" and "do not allow" must deny, not allow
	r3, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType:  protocol.PermissionTargetTypeAgent,
		TargetID:    ag.ID,
		Instruction: "严禁改代码，do not allow edit_code",
	})
	if err != nil {
		t.Fatalf("CompileNL negations: %v", err)
	}
	var deny3 []string
	_ = json.Unmarshal(r3.ProposedGrants[0].Constraints["deny_actions"], &deny3)
	if !slices.Contains(deny3, "edit_code") {
		t.Fatalf("expected edit_code in deny_actions, got %v", deny3)
	}
	if slices.Contains(r3.ProposedGrants[0].Actions, "edit_code") {
		t.Fatalf("edit_code must NOT be in Actions when negated, got %v", r3.ProposedGrants[0].Actions)
	}

	// 4. Word-boundary matching: "terminal" must NOT trigger "rm"
	r4, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType:  protocol.PermissionTargetTypeAgent,
		TargetID:    ag.ID,
		Instruction: "Require owner approval on terminal",
	})
	if err != nil {
		t.Fatalf("CompileNL terminal: %v", err)
	}
	var app4 []string
	_ = json.Unmarshal(r4.ProposedGrants[0].Constraints["require_owner_approval_on"], &app4)
	if slices.Contains(app4, "rm") {
		t.Fatalf("terminal must NOT trigger rm in require_owner_approval_on, got %v", app4)
	}

	// 5. "禁止修改生产配置" must NOT globally ban edit_code
	r5, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType:  protocol.PermissionTargetTypeAgent,
		TargetID:    ag.ID,
		Instruction: "允许 @bob 查看和改代码，禁止修改生产配置",
	})
	if err != nil {
		t.Fatalf("CompileNL prod_config: %v", err)
	}
	var deny5, paths5 []string
	_ = json.Unmarshal(r5.ProposedGrants[0].Constraints["deny_actions"], &deny5)
	_ = json.Unmarshal(r5.ProposedGrants[0].Constraints["denied_paths"], &paths5)
	if !slices.Contains(deny5, "prod_config") || !slices.Contains(paths5, "prod_config") {
		t.Fatalf("expected prod_config in deny_actions and denied_paths, got deny=%v paths=%v", deny5, paths5)
	}
	if slices.Contains(deny5, "edit_code") {
		t.Fatalf("禁止修改生产配置 must NOT add edit_code to deny_actions, got %v", deny5)
	}

	// 6. RoleTag target with "所有人" -> targets role_tag:<id> so ListGrants includes it
	r6, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType:  protocol.PermissionTargetTypeRoleTag,
		TargetID:    roleDto.ID,
		Instruction: "允许所有人查看",
	})
	if err != nil {
		t.Fatalf("CompileNL RoleTag everyone: %v", err)
	}
	if len(r6.ProposedGrants) != 1 || r6.ProposedGrants[0].SubjectKind != protocol.PermissionSubjectKindRoleTag || r6.ProposedGrants[0].SubjectID != roleDto.ID {
		t.Fatalf("expected role_tag:%s subject, got %+v", roleDto.ID, r6.ProposedGrants)
	}
	if _, err := svc.PutGrants(ctx, chnID, "usr_owner", protocol.PutPermissionGrantsRequest{
		TargetType: protocol.PermissionTargetTypeRoleTag,
		TargetID:   roleDto.ID,
		Grants:     r6.ProposedGrants,
	}); err != nil {
		t.Fatalf("PutGrants RoleTag: %v", err)
	}
	listed, err := svc.ListGrants(ctx, chnID, "usr_owner", protocol.PermissionTargetTypeRoleTag, roleDto.ID)
	if err != nil || len(listed.Items) != 1 {
		t.Fatalf("expected ListGrants to include saved role_tag grant, got %+v err=%v", listed, err)
	}
}

func TestMatchToolOrActionSymmetricFamilies(t *testing.T) {
	ctx, _, svc, eval, chnID := setupPermTestEnv(t)

	dev, err := svc.RegisterDevice(ctx, chnID, "usr_owner", protocol.RegisterWorkerDeviceRequest{
		DisplayName: "SymRig", OSPlatform: "linux",
	}, 3)
	if err != nil {
		t.Fatalf("RegisterDevice: %v", err)
	}
	ag, err := svc.CreateAgent(ctx, chnID, "usr_owner", protocol.CreateAgentProfileRequest{
		WorkerDeviceID: dev.ID, CoreAgentSlug: "sym", Handle: "sym_bot", DisplayName: "Sym Bot",
	})
	if err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}

	// Wildcard actions with deny_actions: ["rm_rf", "fs.delete"] must block rm, rm_rf, delete, fs.delete, fs.delete_file
	denyDelRaw, _ := json.Marshal([]string{"rm_rf", "fs.delete"})
	if _, err := svc.PutGrants(ctx, chnID, "usr_owner", protocol.PutPermissionGrantsRequest{
		TargetType: protocol.PermissionTargetTypeAgent,
		TargetID:   ag.ID,
		Grants: []protocol.PermissionGrantDto{
			{
				SubjectKind:  protocol.PermissionSubjectKindAgent,
				SubjectID:    ag.ID,
				ResourceKind: protocol.PermissionResourceKindRepoWorkspace,
				ResourceID:   ag.ID,
				Actions:      []string{"*"},
				Constraints:  map[string]json.RawMessage{"deny_actions": denyDelRaw},
			},
		},
	}); err != nil {
		t.Fatalf("PutGrants wildcard+deny: %v", err)
	}
	for _, tool := range []string{"rm", "rm_rf", "delete", "fs.delete", "fs.delete_file"} {
		res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_owner", ag.ID, tool)
		if err != nil || res.Allowed || res.Reason != "denied_by_grant_constraint" {
			t.Fatalf("expected %s denied_by_grant_constraint, got %+v err=%v", tool, res, err)
		}
	}

	// Symmetric allow/approval/deny across read/write/test/push/rm families
	denyWriteRaw, _ := json.Marshal([]string{"write"})
	appPushRaw, _ := json.Marshal([]string{"push"})
	if _, err := svc.PutGrants(ctx, chnID, "usr_owner", protocol.PutPermissionGrantsRequest{
		TargetType: protocol.PermissionTargetTypeAgent,
		TargetID:   ag.ID,
		Grants: []protocol.PermissionGrantDto{
			{
				SubjectKind:  protocol.PermissionSubjectKindAgent,
				SubjectID:    ag.ID,
				ResourceKind: protocol.PermissionResourceKindRepoWorkspace,
				ResourceID:   ag.ID,
				Actions:      []string{"rm", "fs.read", "test", "fs.write"},
				Constraints: map[string]json.RawMessage{
					"deny_actions":              denyWriteRaw,
					"require_owner_approval_on": appPushRaw,
				},
			},
		},
	}); err != nil {
		t.Fatalf("PutGrants symmetric families: %v", err)
	}
	for _, allowedTool := range []string{"rm_rf", "fs.delete_file", "read_workspace", "view", "run_test"} {
		res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_owner", ag.ID, allowedTool)
		if err != nil || !res.Allowed || res.RequiresApproval {
			t.Fatalf("expected %s allowed without approval, got %+v err=%v", allowedTool, res, err)
		}
	}
	for _, deniedTool := range []string{"edit_code", "fs.write", "write"} {
		res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_owner", ag.ID, deniedTool)
		if err != nil || res.Allowed || res.Reason != "denied_by_grant_constraint" {
			t.Fatalf("expected %s denied_by_grant_constraint, got %+v err=%v", deniedTool, res, err)
		}
	}
	if res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_owner", ag.ID, "git_push"); err != nil || !res.Allowed || !res.RequiresApproval {
		t.Fatalf("expected git_push to require owner approval via push rule, got %+v err=%v", res, err)
	}
}

func TestCompileNLIteration3Regressions(t *testing.T) {
	ctx, st, svc, _, chnID := setupPermTestEnv(t)

	dev, err := svc.RegisterDevice(ctx, chnID, "usr_owner", protocol.RegisterWorkerDeviceRequest{
		DisplayName: "NL3Rig", OSPlatform: "windows",
	}, 3)
	if err != nil {
		t.Fatalf("RegisterDevice: %v", err)
	}
	ag, err := svc.CreateAgent(ctx, chnID, "usr_owner", protocol.CreateAgentProfileRequest{
		WorkerDeviceID: dev.ID, CoreAgentSlug: "nl3", Handle: "nl3_bot", DisplayName: "NL3",
	})
	if err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}

	// Dotted handle member for identifier-safe period splitting
	if _, _, err := st.JoinChannelWithQuotaCheck(ctx, chnID, "", store.ChannelMemberRecord{
		UserID: "usr_alicedev", Handle: "alice.dev", DisplayName: "Alice Dev", BaseRole: protocol.BaseRoleMember,
	}, 20, time.Now().UnixMilli()); err != nil {
		t.Fatalf("join alice.dev: %v", err)
	}

	// RoleTag named "test" to verify non-collision with "allow @bob to run test" / "run_test"
	testRole, err := svc.CreateRole(ctx, chnID, "usr_owner", protocol.CreateRoleRequest{Name: "test"})
	if err != nil {
		t.Fatalf("CreateRole test: %v", err)
	}

	denyCases := []string{
		"允许 @bob 查看，不要改代码",
		"允许 @bob 查看，别改代码",
		"Allow @bob to read_workspace, never write",
		"Allow @bob to read_workspace, do not permit edit_code",
		"Allow @bob to read_workspace, don't permit edit_code",
		"Allow @bob to read_workspace, don’t permit edit_code",
		"Allow @bob to read_workspace, not permit edit_code",
	}
	for _, instr := range denyCases {
		resp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
			TargetType:  protocol.PermissionTargetTypeAgent,
			TargetID:    ag.ID,
			Instruction: instr,
		})
		if err != nil {
			t.Fatalf("CompileNL(%q): %v", instr, err)
		}
		if len(resp.ProposedGrants) != 1 || resp.ProposedGrants[0].SubjectID != "usr_bob" {
			t.Fatalf("CompileNL(%q): expected only usr_bob, got %+v", instr, resp.ProposedGrants)
		}
		g := resp.ProposedGrants[0]
		if !slices.Contains(g.Actions, "read_workspace") || slices.Contains(g.Actions, "edit_code") {
			t.Fatalf("CompileNL(%q): expected read_workspace without edit_code, got %v", instr, g.Actions)
		}
		var denied []string
		_ = json.Unmarshal(g.Constraints["deny_actions"], &denied)
		if !slices.Contains(denied, "edit_code") {
			t.Fatalf("CompileNL(%q): expected edit_code in deny_actions, got %v", instr, denied)
		}
	}

	// Period-separated sentences preserve run_test and deny edit_code
	p1, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType:  protocol.PermissionTargetTypeAgent,
		TargetID:    ag.ID,
		Instruction: "Allow @bob to run_test. Forbid edit_code.",
	})
	if err != nil {
		t.Fatalf("CompileNL period+forbid: %v", err)
	}
	if !slices.Contains(p1.ProposedGrants[0].Actions, "run_test") || slices.Contains(p1.ProposedGrants[0].Actions, "edit_code") {
		t.Fatalf("expected run_test without edit_code, got %v", p1.ProposedGrants[0].Actions)
	}
	var p1Deny []string
	_ = json.Unmarshal(p1.ProposedGrants[0].Constraints["deny_actions"], &p1Deny)
	if !slices.Contains(p1Deny, "edit_code") {
		t.Fatalf("expected edit_code in deny_actions, got %v", p1Deny)
	}

	// Period-separated approval + dunhao-separated approval preserve run_test
	for _, instr := range []string{
		"Allow @bob to run_test. Require owner approval on edit_code.",
		"允许 @bob 跑测试、修改代码需要审批",
	} {
		resp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
			TargetType:  protocol.PermissionTargetTypeAgent,
			TargetID:    ag.ID,
			Instruction: instr,
		})
		if err != nil {
			t.Fatalf("CompileNL(%q): %v", instr, err)
		}
		if !slices.Contains(resp.ProposedGrants[0].Actions, "run_test") {
			t.Fatalf("CompileNL(%q): expected run_test in Actions, got %v", instr, resp.ProposedGrants[0].Actions)
		}
		var app []string
		_ = json.Unmarshal(resp.ProposedGrants[0].Constraints["require_owner_approval_on"], &app)
		if !slices.Contains(app, "edit_code") {
			t.Fatalf("CompileNL(%q): expected edit_code in require_owner_approval_on, got %v", instr, app)
		}
	}

	// Dotted handle and dotted action token are NOT split on periods
	dottedResp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType:  protocol.PermissionTargetTypeAgent,
		TargetID:    ag.ID,
		Instruction: "Allow @alice.dev to fs.write in v1.0.",
	})
	if err != nil {
		t.Fatalf("CompileNL dotted: %v", err)
	}
	if len(dottedResp.ProposedGrants) != 1 || dottedResp.ProposedGrants[0].SubjectID != "usr_alicedev" {
		t.Fatalf("expected @alice.dev resolved to usr_alicedev, got %+v", dottedResp.ProposedGrants)
	}
	if !slices.Contains(dottedResp.ProposedGrants[0].Actions, "edit_code") {
		t.Fatalf("expected fs.write to enable edit_code, got %v", dottedResp.ProposedGrants[0].Actions)
	}

	// RoleTag named "test" must NOT falsely match "allow @bob to run test" or "allow @bob to run_test"
	for _, instr := range []string{"allow @bob to run test", "allow @bob to run_test"} {
		resp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
			TargetType:  protocol.PermissionTargetTypeAgent,
			TargetID:    ag.ID,
			Instruction: instr,
		})
		if err != nil {
			t.Fatalf("CompileNL(%q): %v", instr, err)
		}
		if len(resp.ProposedGrants) != 1 || resp.ProposedGrants[0].SubjectKind != protocol.PermissionSubjectKindUser || resp.ProposedGrants[0].SubjectID != "usr_bob" {
			t.Fatalf("CompileNL(%q): RoleTag 'test' falsely collided! got %+v", instr, resp.ProposedGrants)
		}
	}

	// Explicit RoleTag "test" as subject resolves only when explicitly qualified as a role
	roleSubjResp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType:  protocol.PermissionTargetTypeAgent,
		TargetID:    ag.ID,
		Instruction: "allow role test to read_workspace",
	})
	if err != nil {
		t.Fatalf("CompileNL explicit role test: %v", err)
	}
	if len(roleSubjResp.ProposedGrants) != 1 || roleSubjResp.ProposedGrants[0].SubjectKind != protocol.PermissionSubjectKindRoleTag || roleSubjResp.ProposedGrants[0].SubjectID != testRole.ID {
		t.Fatalf("expected explicit RoleTag 'test' (%s) subject, got %+v", testRole.ID, roleSubjResp.ProposedGrants)
	}
	if slices.Contains(roleSubjResp.ProposedGrants[0].Actions, "run_test") {
		t.Fatalf("expected role qualifier 'role test' not to enable run_test, got %v", roleSubjResp.ProposedGrants[0].Actions)
	}
}

func TestCompileNLIteration4NegationsRoleCollisionsAndPeriodNoSpace(t *testing.T) {
	ctx, _, svc, _, chnID := setupPermTestEnv(t)

	dev, err := svc.RegisterDevice(ctx, chnID, "usr_owner", protocol.RegisterWorkerDeviceRequest{
		DisplayName: "NL4Rig", OSPlatform: "windows",
	}, 3)
	if err != nil {
		t.Fatalf("RegisterDevice: %v", err)
	}
	ag, err := svc.CreateAgent(ctx, chnID, "usr_owner", protocol.CreateAgentProfileRequest{
		WorkerDeviceID: dev.ID, CoreAgentSlug: "nl4", Handle: "nl4_bot", DisplayName: "NL4",
	})
	if err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}

	// Create action-keyword RoleTags "write" and "read_workspace", plus non-action RoleTags "backend" & "qa-team"
	writeRole, err := svc.CreateRole(ctx, chnID, "usr_owner", protocol.CreateRoleRequest{Name: "write"})
	if err != nil {
		t.Fatalf("CreateRole write: %v", err)
	}
	if _, err := svc.CreateRole(ctx, chnID, "usr_owner", protocol.CreateRoleRequest{Name: "read_workspace"}); err != nil {
		t.Fatalf("CreateRole read_workspace: %v", err)
	}
	backendRole, err := svc.CreateRole(ctx, chnID, "usr_owner", protocol.CreateRoleRequest{Name: "backend"})
	if err != nil {
		t.Fatalf("CreateRole backend: %v", err)
	}
	qaTeamRole, err := svc.CreateRole(ctx, chnID, "usr_owner", protocol.CreateRoleRequest{Name: "qa-team"})
	if err != nil {
		t.Fatalf("CreateRole qa-team: %v", err)
	}

	// 1. Broadened English negations & missing-space period splitting
	negCases := []struct {
		instr      string
		wantAllow  string
		wantDenied string
	}{
		{"Allow @bob to read_workspace, do not edit_code", "read_workspace", "edit_code"},
		{"Allow @bob to read_workspace, don't write", "read_workspace", "edit_code"},
		{"Allow @bob to read_workspace and do not edit_code", "read_workspace", "edit_code"},
		{"Allow @bob to read_workspace, not write", "read_workspace", "edit_code"},
		{"Allow @bob to run_test.Forbid edit_code.", "run_test", "edit_code"},
	}
	for _, tc := range negCases {
		resp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
			TargetType:  protocol.PermissionTargetTypeAgent,
			TargetID:    ag.ID,
			Instruction: tc.instr,
		})
		if err != nil {
			t.Fatalf("CompileNL(%q): %v", tc.instr, err)
		}
		if len(resp.ProposedGrants) != 1 || resp.ProposedGrants[0].SubjectKind != protocol.PermissionSubjectKindUser || resp.ProposedGrants[0].SubjectID != "usr_bob" {
			t.Fatalf("CompileNL(%q): expected only usr_bob, got %+v", tc.instr, resp.ProposedGrants)
		}
		g := resp.ProposedGrants[0]
		if !slices.Contains(g.Actions, tc.wantAllow) || slices.Contains(g.Actions, tc.wantDenied) {
			t.Fatalf("CompileNL(%q): expected %s without %s, got %v", tc.instr, tc.wantAllow, tc.wantDenied, g.Actions)
		}
		var denied []string
		_ = json.Unmarshal(g.Constraints["deny_actions"], &denied)
		if !slices.Contains(denied, tc.wantDenied) {
			t.Fatalf("CompileNL(%q): expected %s in deny_actions, got %v", tc.instr, tc.wantDenied, denied)
		}
	}

	// 2. Action-keyword RoleTags "write" & "read_workspace" must NOT collide on bare action words
	noCollisionCases := []struct {
		instr       string
		wantActions []string
		wantDenied  []string
	}{
		{"Allow @bob to read_workspace, never write", []string{"read_workspace", "invoke"}, []string{"edit_code"}},
		{"Allow @bob to read and write", []string{"read_workspace", "edit_code", "invoke"}, nil},
		{"Allow @bob to run_test, forbid write", []string{"run_test", "invoke"}, []string{"edit_code"}},
		{"Allow @bob to read_workspace", []string{"read_workspace", "invoke"}, nil},
	}
	for _, tc := range noCollisionCases {
		resp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
			TargetType:  protocol.PermissionTargetTypeAgent,
			TargetID:    ag.ID,
			Instruction: tc.instr,
		})
		if err != nil {
			t.Fatalf("CompileNL(%q): %v", tc.instr, err)
		}
		if len(resp.ProposedGrants) != 1 || resp.ProposedGrants[0].SubjectKind != protocol.PermissionSubjectKindUser || resp.ProposedGrants[0].SubjectID != "usr_bob" {
			t.Fatalf("CompileNL(%q): action-keyword RoleTag falsely matched! got %+v", tc.instr, resp.ProposedGrants)
		}
		for _, wantAct := range tc.wantActions {
			if !slices.Contains(resp.ProposedGrants[0].Actions, wantAct) {
				t.Fatalf("CompileNL(%q): expected action %s in %v", tc.instr, wantAct, resp.ProposedGrants[0].Actions)
			}
		}
		if len(tc.wantDenied) > 0 {
			var denied []string
			_ = json.Unmarshal(resp.ProposedGrants[0].Constraints["deny_actions"], &denied)
			for _, wd := range tc.wantDenied {
				if !slices.Contains(denied, wd) {
					t.Fatalf("CompileNL(%q): expected %s in deny_actions, got %v", tc.instr, wd, denied)
				}
			}
		}
	}

	// 3. Explicitly qualified action-keyword RoleTag "role write" DOES match RoleTag "write" without enabling edit_code
	for _, qualInstr := range []string{
		"Allow role write to read_workspace",
		"Allow role_tag write to read_workspace",
		"Allow write role to read_workspace",
		"允许角色 write 查看",
		"允许 write组 查看",
	} {
		resp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
			TargetType:  protocol.PermissionTargetTypeAgent,
			TargetID:    ag.ID,
			Instruction: qualInstr,
		})
		if err != nil {
			t.Fatalf("CompileNL(%q): %v", qualInstr, err)
		}
		if len(resp.ProposedGrants) != 1 || resp.ProposedGrants[0].SubjectKind != protocol.PermissionSubjectKindRoleTag || resp.ProposedGrants[0].SubjectID != writeRole.ID {
			t.Fatalf("CompileNL(%q): expected RoleTag 'write' (%s), got %+v", qualInstr, writeRole.ID, resp.ProposedGrants)
		}
		if !slices.Contains(resp.ProposedGrants[0].Actions, "read_workspace") || slices.Contains(resp.ProposedGrants[0].Actions, "edit_code") {
			t.Fatalf("CompileNL(%q): expected read_workspace without edit_code, got %v", qualInstr, resp.ProposedGrants[0].Actions)
		}
	}

	// 4. Non-action RoleTags ("backend", "qa-team") continue matching normally with boundary checks
	nonActionResp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType:  protocol.PermissionTargetTypeAgent,
		TargetID:    ag.ID,
		Instruction: "Allow backend and qa-team to read_workspace",
	})
	if err != nil {
		t.Fatalf("CompileNL non-action roles: %v", err)
	}
	if len(nonActionResp.ProposedGrants) != 2 {
		t.Fatalf("expected 2 role grants (backend + qa-team), got %+v", nonActionResp.ProposedGrants)
	}
	gotIDs := []string{nonActionResp.ProposedGrants[0].SubjectID, nonActionResp.ProposedGrants[1].SubjectID}
	if !slices.Contains(gotIDs, backendRole.ID) || !slices.Contains(gotIDs, qaTeamRole.ID) {
		t.Fatalf("expected backend (%s) and qa-team (%s), got %v", backendRole.ID, qaTeamRole.ID, gotIDs)
	}
}

func TestGuestCanonicalActionFamilyAgentVisibilityAndToolGrants(t *testing.T) {
	ctx, _, svc, eval, chnID := setupPermTestEnv(t)

	dev, err := svc.RegisterDevice(ctx, chnID, "usr_owner", protocol.RegisterWorkerDeviceRequest{
		DisplayName: "GuestFS", OSPlatform: "linux",
	}, 3)
	if err != nil {
		t.Fatalf("RegisterDevice: %v", err)
	}
	ag, err := svc.CreateAgent(ctx, chnID, "usr_owner", protocol.CreateAgentProfileRequest{
		WorkerDeviceID: dev.ID, CoreAgentSlug: "gfs", Handle: "gfs_bot", DisplayName: "GFS Bot",
	})
	if err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}

	// Grant guest Actions:["fs.read"] with deny_actions:["fs.write"]
	denyFSWrite, _ := json.Marshal([]string{"fs.write"})
	if _, err := svc.PutGrants(ctx, chnID, "usr_owner", protocol.PutPermissionGrantsRequest{
		TargetType: protocol.PermissionTargetTypeAgent,
		TargetID:   ag.ID,
		Grants: []protocol.PermissionGrantDto{
			{
				SubjectKind:  protocol.PermissionSubjectKindUser,
				SubjectID:    "usr_guest",
				ResourceKind: protocol.PermissionResourceKindAgent,
				ResourceID:   ag.ID,
				Actions:      []string{"fs.read"},
				Constraints:  map[string]json.RawMessage{"deny_actions": denyFSWrite},
			},
		},
	}); err != nil {
		t.Fatalf("PutGrants fs.read: %v", err)
	}

	if ok, err := eval.CanUseAgent(ctx, chnID, "usr_guest", ag.ID); err != nil || !ok {
		t.Fatalf("expected CanUseAgent true for guest with fs.read, got ok=%v err=%v", ok, err)
	}
	visAgents, err := svc.ListAgents(ctx, chnID, "usr_guest")
	if err != nil || len(visAgents.Items) != 1 || visAgents.Items[0].ID != ag.ID {
		t.Fatalf("expected agent visible in ListAgents/FilterVisibleAgents for guest with fs.read, got %+v err=%v", visAgents, err)
	}
	if res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_guest", ag.ID, "fs.read"); err != nil || !res.Allowed || res.RequiresApproval {
		t.Fatalf("expected CheckAgentToolGrant(..., 'fs.read') allowed, got %+v err=%v", res, err)
	}
	if res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_guest", ag.ID, "fs.read_file"); err != nil || !res.Allowed || res.RequiresApproval {
		t.Fatalf("expected CheckAgentToolGrant(..., 'fs.read_file') allowed, got %+v err=%v", res, err)
	}
	if res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_guest", ag.ID, "fs.write_file"); err != nil || res.Allowed || res.Reason != "denied_by_grant_constraint" {
		t.Fatalf("expected CheckAgentToolGrant(..., 'fs.write_file') denied_by_grant_constraint, got %+v err=%v", res, err)
	}

	// Verify other canonical action aliases also satisfy CanUseAgent and FilterVisibleAgents for guests
	for _, actionAlias := range []string{"fs.write", "read", "write", "test", "push", "fs.delete"} {
		if _, err := svc.PutGrants(ctx, chnID, "usr_owner", protocol.PutPermissionGrantsRequest{
			TargetType: protocol.PermissionTargetTypeAgent,
			TargetID:   ag.ID,
			Grants: []protocol.PermissionGrantDto{
				{
					SubjectKind:  protocol.PermissionSubjectKindUser,
					SubjectID:    "usr_guest",
					ResourceKind: protocol.PermissionResourceKindAgent,
					ResourceID:   ag.ID,
					Actions:      []string{actionAlias},
					Constraints:  map[string]json.RawMessage{},
				},
			},
		}); err != nil {
			t.Fatalf("PutGrants(%s): %v", actionAlias, err)
		}
		if ok, err := eval.CanUseAgent(ctx, chnID, "usr_guest", ag.ID); err != nil || !ok {
			t.Fatalf("expected CanUseAgent true for guest with %q, got ok=%v err=%v", actionAlias, ok, err)
		}
		listed, err := svc.ListAgents(ctx, chnID, "usr_guest")
		if err != nil || len(listed.Items) != 1 {
			t.Fatalf("expected FilterVisibleAgents=1 for guest with %q, got %+v err=%v", actionAlias, listed, err)
		}
	}
}

func TestCompileNLIteration5AndEvaluatorAliases(t *testing.T) {
	ctx, st, svc, eval, chnID := setupPermTestEnv(t)

	dev, err := svc.RegisterDevice(ctx, chnID, "usr_owner", protocol.RegisterWorkerDeviceRequest{
		DisplayName: "NL5Rig", OSPlatform: "windows",
	}, 3)
	if err != nil {
		t.Fatalf("RegisterDevice: %v", err)
	}
	ag, err := svc.CreateAgent(ctx, chnID, "usr_owner", protocol.CreateAgentProfileRequest{
		WorkerDeviceID: dev.ID, CoreAgentSlug: "nl5", Handle: "nl5_bot", DisplayName: "NL5",
	})
	if err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}

	if _, _, err := st.JoinChannelWithQuotaCheck(ctx, chnID, "", store.ChannelMemberRecord{
		UserID: "usr_alicedev", Handle: "Alice.Dev", DisplayName: "Alice Dev", BaseRole: protocol.BaseRoleMember,
	}, 20, time.Now().UnixMilli()); err != nil {
		t.Fatalf("join Alice.Dev: %v", err)
	}

	if _, err := svc.CreateRole(ctx, chnID, "usr_owner", protocol.CreateRoleRequest{Name: "backend"}); err != nil {
		t.Fatalf("CreateRole backend: %v", err)
	}
	if _, err := svc.CreateRole(ctx, chnID, "usr_owner", protocol.CreateRoleRequest{Name: "write"}); err != nil {
		t.Fatalf("CreateRole write: %v", err)
	}
	zhEditRole, err := svc.CreateRole(ctx, chnID, "usr_owner", protocol.CreateRoleRequest{Name: "写代码"})
	if err != nil {
		t.Fatalf("CreateRole 写代码: %v", err)
	}

	// 1. fs.write_file / fs.read_file / fs.delete_file allow, deny, and approval extraction
	rFSAllowWrite, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType: protocol.PermissionTargetTypeAgent, TargetID: ag.ID,
		Instruction: "Allow @bob to fs.write_file",
	})
	if err != nil {
		t.Fatalf("CompileNL fs.write_file allow: %v", err)
	}
	if !slices.Contains(rFSAllowWrite.ProposedGrants[0].Actions, "edit_code") {
		t.Fatalf("expected fs.write_file to map to edit_code, got %v", rFSAllowWrite.ProposedGrants[0].Actions)
	}

	rFSAllowRead, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType: protocol.PermissionTargetTypeAgent, TargetID: ag.ID,
		Instruction: "Allow @Alice.Dev to fs.read_file in v1.0.",
	})
	if err != nil {
		t.Fatalf("CompileNL fs.read_file allow: %v", err)
	}
	if len(rFSAllowRead.ProposedGrants) != 1 || rFSAllowRead.ProposedGrants[0].SubjectID != "usr_alicedev" {
		t.Fatalf("expected @Alice.Dev resolved cleanly, got %+v", rFSAllowRead.ProposedGrants)
	}
	if !slices.Contains(rFSAllowRead.ProposedGrants[0].Actions, "read_workspace") {
		t.Fatalf("expected fs.read_file to map to read_workspace, got %v", rFSAllowRead.ProposedGrants[0].Actions)
	}

	rFSAllowDel, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType: protocol.PermissionTargetTypeAgent, TargetID: ag.ID,
		Instruction: "Allow @bob to fs.delete_file",
	})
	if err != nil {
		t.Fatalf("CompileNL fs.delete_file allow: %v", err)
	}
	if !slices.Contains(rFSAllowDel.ProposedGrants[0].Actions, "delete") {
		t.Fatalf("expected fs.delete_file to map to delete, got %v", rFSAllowDel.ProposedGrants[0].Actions)
	}

	for _, tc := range []struct {
		instr      string
		wantDenied string
	}{
		{"Allow @bob to read_workspace, not fs.write_file", "edit_code"},
		{"Allow @bob to read_workspace, forbid fs.write_file", "edit_code"},
		{"Allow @bob to read_workspace, forbid fs.delete_file", "delete"},
		{"Allow @bob to run_test, forbid fs.read_file", "read_workspace"},
		{"Allow @bob to read_workspace, do not run_test", "run_test"},
	} {
		resp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
			TargetType: protocol.PermissionTargetTypeAgent, TargetID: ag.ID, Instruction: tc.instr,
		})
		if err != nil {
			t.Fatalf("CompileNL(%q): %v", tc.instr, err)
		}
		var denied []string
		_ = json.Unmarshal(resp.ProposedGrants[0].Constraints["deny_actions"], &denied)
		if !slices.Contains(denied, tc.wantDenied) {
			t.Fatalf("CompileNL(%q): expected %s in deny_actions, got %v", tc.instr, tc.wantDenied, denied)
		}
	}

	rFSApp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType: protocol.PermissionTargetTypeAgent, TargetID: ag.ID,
		Instruction: "Allow @bob to run_test, require owner approval on fs.write_file and rm",
	})
	if err != nil {
		t.Fatalf("CompileNL fs.write_file approval: %v", err)
	}
	var appFS []string
	_ = json.Unmarshal(rFSApp.ProposedGrants[0].Constraints["require_owner_approval_on"], &appFS)
	if !slices.Contains(appFS, "edit_code") || !slices.Contains(appFS, "rm") {
		t.Fatalf("expected edit_code and rm in require_owner_approval_on, got %v", appFS)
	}

	// 2. Complete `not <action>` allowlist (comma and "and" splitting)
	notCases := []struct {
		instr      string
		wantAllow  string
		wantDenied string
	}{
		{"Allow @bob to read_workspace, not tests", "read_workspace", "run_test"},
		{"Allow @bob to read_workspace and not tests", "read_workspace", "run_test"},
		{"Allow @bob to read_workspace, not allowed to edit_code", "read_workspace", "edit_code"},
		{"Allow @bob to read_workspace and not allowed to edit_code", "read_workspace", "edit_code"},
		{"Allow @bob to run_test, not read", "run_test", "read_workspace"},
		{"Allow @bob to run_test and not read", "run_test", "read_workspace"},
		{"Allow @bob to run_test, not view", "run_test", "read_workspace"},
		{"Allow @bob to run_test and not view", "run_test", "read_workspace"},
		{"Allow @bob to read_workspace, not assign_task", "read_workspace", "assign_task"},
		{"Allow @bob to read_workspace and not assign_task", "read_workspace", "assign_task"},
		{"Allow @bob to read_workspace, not chat", "read_workspace", "chat"},
		{"Allow @bob to read_workspace and not chat", "read_workspace", "chat"},
	}
	for _, tc := range notCases {
		resp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
			TargetType: protocol.PermissionTargetTypeAgent, TargetID: ag.ID, Instruction: tc.instr,
		})
		if err != nil {
			t.Fatalf("CompileNL(%q): %v", tc.instr, err)
		}
		g := resp.ProposedGrants[0]
		if !slices.Contains(g.Actions, tc.wantAllow) || slices.Contains(g.Actions, tc.wantDenied) {
			t.Fatalf("CompileNL(%q): expected allow=%s without %s, got %v", tc.instr, tc.wantAllow, tc.wantDenied, g.Actions)
		}
		var denied []string
		_ = json.Unmarshal(g.Constraints["deny_actions"], &denied)
		if !slices.Contains(denied, tc.wantDenied) {
			t.Fatalf("CompileNL(%q): expected %s in deny_actions, got %v", tc.instr, tc.wantDenied, denied)
		}
	}

	// 3. No subject leakage from isDeny / isApproval clauses
	for _, instr := range []string{
		"Allow @bob to read_workspace, except @alice",
		"Allow @bob to read_workspace, forbid backend from write",
		"Allow @bob to read_workspace, require approval on role write",
	} {
		resp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
			TargetType: protocol.PermissionTargetTypeAgent, TargetID: ag.ID, Instruction: instr,
		})
		if err != nil {
			t.Fatalf("CompileNL(%q): %v", instr, err)
		}
		if len(resp.ProposedGrants) != 1 || resp.ProposedGrants[0].SubjectKind != protocol.PermissionSubjectKindUser || resp.ProposedGrants[0].SubjectID != "usr_bob" {
			t.Fatalf("CompileNL(%q): leaked subject from deny/approval clause! got %+v", instr, resp.ProposedGrants)
		}
	}

	// 4. Chinese action-keyword RoleTag "写代码" requires role qualifier
	zhBareResp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
		TargetType: protocol.PermissionTargetTypeAgent, TargetID: ag.ID,
		Instruction: "允许 @bob 写代码",
	})
	if err != nil {
		t.Fatalf("CompileNL ZH bare action: %v", err)
	}
	if len(zhBareResp.ProposedGrants) != 1 || zhBareResp.ProposedGrants[0].SubjectKind != protocol.PermissionSubjectKindUser || zhBareResp.ProposedGrants[0].SubjectID != "usr_bob" {
		t.Fatalf("ZH RoleTag '写代码' falsely matched bare action! got %+v", zhBareResp.ProposedGrants)
	}
	if !slices.Contains(zhBareResp.ProposedGrants[0].Actions, "edit_code") {
		t.Fatalf("expected edit_code in Actions, got %v", zhBareResp.ProposedGrants[0].Actions)
	}

	for _, qualInstr := range []string{"允许角色 写代码 查看", "允许 写代码组 查看"} {
		resp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
			TargetType: protocol.PermissionTargetTypeAgent, TargetID: ag.ID, Instruction: qualInstr,
		})
		if err != nil {
			t.Fatalf("CompileNL(%q): %v", qualInstr, err)
		}
		if len(resp.ProposedGrants) != 1 || resp.ProposedGrants[0].SubjectKind != protocol.PermissionSubjectKindRoleTag || resp.ProposedGrants[0].SubjectID != zhEditRole.ID {
			t.Fatalf("CompileNL(%q): expected RoleTag '写代码' (%s), got %+v", qualInstr, zhEditRole.ID, resp.ProposedGrants)
		}
		if !slices.Contains(resp.ProposedGrants[0].Actions, "read_workspace") || slices.Contains(resp.ProposedGrants[0].Actions, "edit_code") {
			t.Fatalf("CompileNL(%q): expected read_workspace without edit_code, got %v", qualInstr, resp.ProposedGrants[0].Actions)
		}
	}

	// 5. Missing-space period splits before lowercase directives and Han characters
	for _, instr := range []string{
		"Allow @bob to run_test.forbid edit_code.",
		"Allow @bob to run_test.don't write.",
		"允许@bob跑测试.不要改代码",
	} {
		resp, err := svc.CompileNL(ctx, chnID, "usr_owner", protocol.CompileNlPermissionsRequest{
			TargetType: protocol.PermissionTargetTypeAgent, TargetID: ag.ID, Instruction: instr,
		})
		if err != nil {
			t.Fatalf("CompileNL(%q): %v", instr, err)
		}
		g := resp.ProposedGrants[0]
		if !slices.Contains(g.Actions, "run_test") || slices.Contains(g.Actions, "edit_code") {
			t.Fatalf("CompileNL(%q): expected run_test without edit_code, got %v", instr, g.Actions)
		}
		var denied []string
		_ = json.Unmarshal(g.Constraints["deny_actions"], &denied)
		if !slices.Contains(denied, "edit_code") {
			t.Fatalf("CompileNL(%q): expected edit_code in deny_actions, got %v", instr, denied)
		}
	}

	// 6. Evaluator canonicalActionFamily blocks write_file, edit_file, fs.edit, fs.edit_file under deny_actions:["edit_code"]
	denyEditRaw, _ := json.Marshal([]string{"edit_code"})
	if _, err := svc.PutGrants(ctx, chnID, "usr_owner", protocol.PutPermissionGrantsRequest{
		TargetType: protocol.PermissionTargetTypeAgent,
		TargetID:   ag.ID,
		Grants: []protocol.PermissionGrantDto{
			{
				SubjectKind:  protocol.PermissionSubjectKindUser,
				SubjectID:    "usr_bob",
				ResourceKind: protocol.PermissionResourceKindAgent,
				ResourceID:   ag.ID,
				Actions:      []string{"*"},
				Constraints:  map[string]json.RawMessage{"deny_actions": denyEditRaw},
			},
		},
	}); err != nil {
		t.Fatalf("PutGrants deny edit_code: %v", err)
	}
	for _, tool := range []string{"edit_code", "write", "write_file", "edit_file", "fs.write", "fs.write_file", "fs.edit", "fs.edit_file"} {
		res, err := eval.CheckAgentToolGrant(ctx, chnID, "usr_bob", ag.ID, tool)
		if err != nil || res.Allowed || res.Reason != "denied_by_grant_constraint" {
			t.Fatalf("expected %s denied_by_grant_constraint, got %+v err=%v", tool, res, err)
		}
	}
}
