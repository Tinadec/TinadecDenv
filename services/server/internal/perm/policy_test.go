package perm_test

import (
	"testing"

	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
)

func TestUnifiedPolicy_P0_P1_P2_EndToEnd(t *testing.T) {
	ctx, _, svc, _, chnID := setupPermTestEnv(t)
	if err := svc.EnsureOrgSchema(ctx); err != nil {
		t.Fatalf("EnsureOrgSchema: %v", err)
	}
	if err := svc.EnsurePolicySchema(ctx); err != nil {
		t.Fatalf("EnsurePolicySchema: %v", err)
	}

	// Seeded by setupPermTestEnv: usr_owner, usr_admin, usr_alice (member), usr_bob (member), usr_guest (guest)

	// ---- P0.1: DeleteRoleTag works on dual DB handle & enforces anti-escalation ----
	leadOrder := int32(50)
	highRole, err := svc.CreateRole(ctx, chnID, "usr_owner", protocol.CreateRoleRequest{
		Name:      "SpaceLead",
		SortOrder: &leadOrder,
		Permissions: protocol.RolePermissions{
			SpaceAdmin: []string{"manage_roles"},
		},
	})
	if err != nil {
		t.Fatalf("CreateRole high: %v", err)
	}
	if err := svc.AssignMemberRoleTags(ctx, chnID, "usr_owner", "usr_alice", []string{highRole.ID}); err != nil {
		t.Fatalf("AssignMemberRoleTags alice: %v", err)
	}
	tooHigh := int32(60)
	if _, err := svc.CreateRole(ctx, chnID, "usr_alice", protocol.CreateRoleRequest{
		Name:      "Escalated",
		SortOrder: &tooHigh,
	}); err == nil {
		t.Fatalf("expected role hierarchy violation when alice creates role with sort_order=60")
	}
	lowOrder := int32(10)
	lowRole, err := svc.CreateRole(ctx, chnID, "usr_alice", protocol.CreateRoleRequest{
		Name:      "Helper",
		SortOrder: &lowOrder,
	})
	if err != nil {
		t.Fatalf("alice create lower role failed: %v", err)
	}
	if _, err := svc.DeleteRoleTag(ctx, chnID, "usr_alice", highRole.ID); err == nil {
		t.Fatalf("expected hierarchy denial deleting equal/higher role")
	}
	if _, err := svc.DeleteRoleTag(ctx, chnID, "usr_alice", lowRole.ID); err != nil {
		t.Fatalf("DeleteRoleTag lower role failed: %v", err)
	}

	// ---- P0.2: Private Project Isolation + Inherited Child Resources + Impact Preview ----
	if _, err := svc.PutResourcePolicy(ctx, chnID, "usr_owner", perm.ResourcePolicyDto{
		ResourceKind:       "project",
		ResourceID:         "prj_secret",
		IsPrivate:          true,
		InheritParent:      true,
		SecurityLevel:      "internal",
		DefaultAccessLevel: "edit",
		OwnerUserID:        "usr_owner",
	}); err != nil {
		t.Fatalf("PutResourcePolicy project: %v", err)
	}
	dec, err := svc.EvaluatePolicy(ctx, perm.PolicyRequest{
		ChannelID: chnID, ActorUserID: "usr_bob",
		ResourceKind: "work_item", ResourceID: "wi_1", Action: "issue.read",
		ParentKind: "project", ParentID: "prj_secret",
	})
	if err != nil || dec.Allowed || dec.ReasonCode != "private_resource_denied" {
		t.Fatalf("expected private_resource_denied for bob on child work_item, got %+v (err=%v)", dec, err)
	}
	if _, err := svc.PutResourceOverride(ctx, chnID, "usr_owner", perm.ResourceOverrideDto{
		ResourceKind: "project", ResourceID: "prj_secret",
		SubjectKind: "user", SubjectID: "usr_alice",
		Action: "*", Effect: "allow", AccessLevel: "comment",
	}); err != nil {
		t.Fatalf("PutResourceOverride allow alice: %v", err)
	}
	if dec, _ := svc.EvaluatePolicy(ctx, perm.PolicyRequest{
		ChannelID: chnID, ActorUserID: "usr_alice",
		ResourceKind: "knowledge_card", ResourceID: "doc_1", Action: "doc.comment",
		ParentKind: "project", ParentID: "prj_secret",
	}); !dec.Allowed {
		t.Fatalf("expected alice comment allowed on inherited child doc, got %+v", dec)
	}
	if dec, _ := svc.EvaluatePolicy(ctx, perm.PolicyRequest{
		ChannelID: chnID, ActorUserID: "usr_alice",
		ResourceKind: "knowledge_card", ResourceID: "doc_1", Action: "doc.edit",
		ParentKind: "project", ParentID: "prj_secret",
	}); dec.Allowed {
		t.Fatalf("expected alice edit denied (only has comment tier), got %+v", dec)
	}
	if _, err := svc.PutResourceOverride(ctx, chnID, "usr_owner", perm.ResourceOverrideDto{
		ResourceKind: "knowledge_card", ResourceID: "doc_1",
		SubjectKind: "user", SubjectID: "usr_alice",
		Action: "doc.comment", Effect: "deny",
	}); err != nil {
		t.Fatalf("PutResourceOverride deny: %v", err)
	}
	if dec, _ := svc.EvaluatePolicy(ctx, perm.PolicyRequest{
		ChannelID: chnID, ActorUserID: "usr_alice",
		ResourceKind: "knowledge_card", ResourceID: "doc_1", Action: "doc.comment",
		ParentKind: "project", ParentID: "prj_secret",
	}); dec.Allowed || dec.ReasonCode != "explicit_deny_override" {
		t.Fatalf("expected explicit_deny_override, got %+v", dec)
	}
	if prev, err := svc.PreviewPolicyImpact(ctx, chnID, "usr_owner", "project", "prj_secret", "project.read", "public"); err != nil || len(prev.WillGainAccess) == 0 {
		t.Fatalf("expected impact preview to show gaining access, got %+v err=%v", prev, err)
	}

	// ---- P0.3: AI Agent Dual Boundary + Visibility + Secret Rotation + Budget Circuit Breaker ----
	dev, err := svc.RegisterDevice(ctx, chnID, "usr_bob", protocol.RegisterWorkerDeviceRequest{
		DisplayName: "BobNode", OSPlatform: "linux",
	}, 10)
	if err != nil {
		t.Fatalf("RegisterDevice: %v", err)
	}
	agent, err := svc.CreateAgent(ctx, chnID, "usr_bob", protocol.CreateAgentProfileRequest{
		WorkerDeviceID: dev.ID,
		CoreAgentSlug:  "coder",
		Handle:         "bob_bot",
		DisplayName:    "Bob Bot",
	})
	if err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}
	if _, err := svc.PutAgentPolicy(ctx, chnID, "usr_bob", perm.AgentPolicyDto{
		AgentID:                 agent.ID,
		VisibilityScope:         "specific_subjects",
		AllowedUserIDs:          []string{"usr_alice"},
		EnforceDualBoundary:     true,
		MemoryScopeMode:         "project_isolated",
		SecretRotationOnlyOwner: true,
		DeniedTools:             []string{"fs.delete"},
		DailyBudgetTokens:       1000,
		MonthlyBudgetCents:      500,
	}); err != nil {
		t.Fatalf("PutAgentPolicy: %v", err)
	}
	if dec, _ := svc.EvaluatePolicy(ctx, perm.PolicyRequest{
		ChannelID: chnID, ActorUserID: "usr_guest", AgentID: agent.ID,
		ResourceKind: "agent", ResourceID: agent.ID, Action: "agent.invoke",
	}); dec.Allowed {
		t.Fatalf("expected guest denied on specific_subjects agent, got %+v", dec)
	}
	if dec, _ := svc.EvaluatePolicy(ctx, perm.PolicyRequest{
		ChannelID: chnID, ActorUserID: "usr_alice", AgentID: agent.ID,
		ResourceKind: "work_item", ResourceID: "wi_1", Action: "agent.invoke",
		ParentKind: "project", ParentID: "prj_secret",
	}); dec.Allowed || dec.ReasonCode != "dual_boundary_owner_missing" {
		t.Fatalf("expected dual_boundary_owner_missing, got %+v", dec)
	}
	if dec, _ := svc.EvaluatePolicy(ctx, perm.PolicyRequest{
		ChannelID: chnID, ActorUserID: "usr_alice", AgentID: agent.ID,
		ResourceKind: "agent", ResourceID: agent.ID, Action: "secret.rotate",
	}); dec.Allowed || dec.ReasonCode != "secret_rotation_owner_only" {
		t.Fatalf("expected secret_rotation_owner_only, got %+v", dec)
	}
	if err := svc.RecordAgentUsage(ctx, chnID, agent.ID, 950, 100); err != nil {
		t.Fatalf("RecordAgentUsage: %v", err)
	}
	if dec, _ := svc.EvaluatePolicy(ctx, perm.PolicyRequest{
		ChannelID: chnID, ActorUserID: "usr_alice", AgentID: agent.ID,
		ResourceKind: "agent", ResourceID: agent.ID, Action: "agent.invoke",
		EstimatedToken: 100,
	}); dec.Allowed || dec.ReasonCode != "agent_daily_token_budget_exceeded" {
		t.Fatalf("expected budget exceeded, got %+v", dec)
	}

	// ---- P1: Page Lock, Sanctions, Granular Admin Caps, Categories, Workflow Guards, Share Links ----
	if _, err := svc.PutResourcePolicy(ctx, chnID, "usr_owner", perm.ResourcePolicyDto{
		ResourceKind: "knowledge_card", ResourceID: "doc_locked", IsLocked: true, DefaultAccessLevel: "edit",
	}); err != nil {
		t.Fatalf("PutResourcePolicy locked: %v", err)
	}
	if dec, _ := svc.EvaluatePolicy(ctx, perm.PolicyRequest{
		ChannelID: chnID, ActorUserID: "usr_bob", ResourceKind: "knowledge_card", ResourceID: "doc_locked", Action: "doc.edit",
	}); dec.Allowed || dec.ReasonCode != "resource_locked" {
		t.Fatalf("expected resource_locked, got %+v", dec)
	}

	if _, err := svc.PutAdminCapabilities(ctx, chnID, "usr_owner", perm.AdminCapabilitiesDto{
		UserID: "usr_alice", Capabilities: []string{"mute_users"},
	}); err != nil {
		t.Fatalf("PutAdminCapabilities: %v", err)
	}
	if !svc.HasGranularAdminCap(ctx, chnID, "usr_alice", "mute_users") {
		t.Fatalf("expected alice to have mute_users cap")
	}
	if _, err := svc.CreateSanction(ctx, chnID, "usr_alice", perm.MemberSanctionDto{
		UserID: "usr_bob", ScopeKind: "space", Kind: "mute", Reason: "spam",
	}); err != nil {
		t.Fatalf("alice with mute_users cap should be able to mute bob: %v", err)
	}
	if dec, _ := svc.EvaluatePolicy(ctx, perm.PolicyRequest{
		ChannelID: chnID, ActorUserID: "usr_bob", ResourceKind: "conversation", ResourceID: "c1", Action: "message.send",
	}); dec.Allowed || dec.ReasonCode != "member_sanctioned_mute" {
		t.Fatalf("expected member_sanctioned_mute, got %+v", dec)
	}

	if _, err := svc.SaveWorkflowGuard(ctx, chnID, "usr_owner", perm.WorkflowGuardDto{
		ProjectID: "prj_main", GuardKind: "transition", FromState: "in_progress", ToState: "done",
		AllowedRoles: []string{"owner", "admin"}, RequiredFields: []string{"assignee_id"}, Enabled: true,
	}); err != nil {
		t.Fatalf("SaveWorkflowGuard transition: %v", err)
	}
	if tDec := svc.CheckWorkflowTransition(ctx, chnID, "usr_bob", "prj_main", "in_progress", "done", []string{"title"}); tDec.Allowed {
		t.Fatalf("expected missing required field denial")
	}
	if tDec := svc.CheckWorkflowTransition(ctx, chnID, "usr_bob", "prj_main", "in_progress", "done", []string{"assignee_id"}); tDec.Allowed {
		t.Fatalf("expected role restriction denial for bob")
	}
	if _, err := svc.SaveWorkflowGuard(ctx, chnID, "usr_owner", perm.WorkflowGuardDto{
		ProjectID: "prj_main", GuardKind: "field_edit", FieldName: "priority",
		AllowedRoles: []string{"owner", "admin"}, Enabled: true,
	}); err != nil {
		t.Fatalf("SaveWorkflowGuard field: %v", err)
	}
	if fDec := svc.CheckFieldEditAllowed(ctx, chnID, "usr_bob", "prj_main", "priority"); fDec.Allowed {
		t.Fatalf("expected priority field lock for bob")
	}

	lnk, plain, err := svc.CreateShareLink(ctx, chnID, "usr_owner", perm.ShareLinkDto{
		ResourceKind: "knowledge_card", ResourceID: "doc_pub", AccessLevel: "view",
		MaxUses: 1, WatermarkEnabled: true, NoIndex: true,
	}, "s3cret!")
	if err != nil || plain == "" {
		t.Fatalf("CreateShareLink: %v", err)
	}
	if _, err := svc.VerifyShareLink(ctx, plain, "wrong"); err == nil {
		t.Fatalf("expected wrong password rejection")
	}
	if got, err := svc.VerifyShareLink(ctx, plain, "s3cret!"); err != nil || got.ID != lnk.ID {
		t.Fatalf("expected valid share link verification, got %+v err=%v", got, err)
	}
	if _, err := svc.VerifyShareLink(ctx, plain, "s3cret!"); err == nil {
		t.Fatalf("expected max_uses limit enforcement")
	}

	// ---- P2: Service Principals, Scoped PATs, Approval Chains, Access Reviews, Offboarding ----
	sp, spPlain, err := svc.CreateServicePrincipal(ctx, chnID, "usr_owner", perm.ServicePrincipalDto{
		Name: "Nightly Autopilot", Kind: "autopilot", Scopes: []string{"work:read", "work:comment"},
	})
	if err != nil || spPlain == "" || sp.TokenPrefix == "" {
		t.Fatalf("CreateServicePrincipal: %v", err)
	}
	pat, patPlain, err := svc.CreateApiToken(ctx, chnID, "usr_bob", perm.ApiTokenDto{
		Name: "Bob CLI", Scopes: []string{"work:read"},
	})
	if err != nil || patPlain == "" || pat.ID == "" {
		t.Fatalf("CreateApiToken: %v", err)
	}
	if _, err := svc.SaveApprovalChain(ctx, chnID, "usr_owner", perm.ApprovalChainDto{
		Name: "Prod Deploy Gate", ResourceKind: "project", ActionPattern: "project.admin",
		Steps: []perm.ApprovalChainStep{{Name: "Lead", ApproverRoles: []string{"owner"}, MinApprovals: 2}}, Enabled: true,
	}); err != nil {
		t.Fatalf("SaveApprovalChain: %v", err)
	}
	rev, err := svc.CreateAccessReview(ctx, chnID, "usr_owner", "Q4 Review", "all", 0)
	if err != nil || len(rev.Items) == 0 {
		t.Fatalf("CreateAccessReview expected items, got %+v err=%v", rev, err)
	}
	ev, err := svc.ExecuteOffboarding(ctx, chnID, "usr_owner", "usr_bob", "usr_owner")
	if err != nil {
		t.Fatalf("ExecuteOffboarding: %v", err)
	}
	if ev.Summary["revoked_api_tokens"] != int64(1) || ev.Summary["reassigned_agents"] != int64(1) {
		t.Fatalf("unexpected offboarding summary: %+v", ev.Summary)
	}
	if dec, _ := svc.EvaluatePolicy(ctx, perm.PolicyRequest{
		ChannelID: chnID, ActorUserID: "usr_bob", ResourceKind: "project", ResourceID: "prj_any", Action: "project.read",
	}); dec.Allowed || dec.ReasonCode != "member_sanctioned_ban" {
		t.Fatalf("expected offboarded bob to be banned, got %+v", dec)
	}
}
