package perm_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
)

func boolP(v bool) *bool { return &v }
func strP(v string) *string { return &v }

func TestDoc09_OrgHierarchy_DelegationAttenuation_Schemes_NLCompile(t *testing.T) {
	ctx, _, svc, _, chID := setupPermTestEnv(t)

	// 0. Verify PostgreSQL DDL export contains all Doc 09 org tables
	pgSQL := strings.Join(perm.BuildPGOrgSchemaSQL(), "\n")
	for _, want := range []string{"departments", "department_members", "delegated_admin_roles", "permission_schemes", "project_permission_bindings"} {
		if !strings.Contains(pgSQL, want) {
			t.Fatalf("BuildPGOrgSchemaSQL missing %q", want)
		}
	}

	// 1. Build multi-tier Department Tree: Engineering -> Backend / Frontend; Finance (confidential)
	eng, err := svc.CreateDepartment(ctx, chID, "usr_owner", protocol.CreateDepartmentRequest{
		Name: "研发中心",
		Slug: strP("engineering"),
	})
	if err != nil {
		t.Fatalf("CreateDepartment(eng): %v", err)
	}
	backend, err := svc.CreateDepartment(ctx, chID, "usr_owner", protocol.CreateDepartmentRequest{
		ParentID: &eng.ID,
		Name:     "后端组",
		Slug:     strP("backend"),
	})
	if err != nil {
		t.Fatalf("CreateDepartment(backend): %v", err)
	}
	confVis := protocol.DepartmentVisibilityModeConfidential
	finance, err := svc.CreateDepartment(ctx, chID, "usr_owner", protocol.CreateDepartmentRequest{
		Name:                   "财务审计部",
		Slug:                   strP("finance"),
		VisibilityMode:         &confVis,
		AllowParentLeadInherit: boolP(false),
	})
	if err != nil {
		t.Fatalf("CreateDepartment(finance): %v", err)
	}

	// Cycle guard: engineering.parent_id = backend.ID must fail with ErrConflict
	if _, err := svc.PatchDepartment(ctx, chID, "usr_owner", eng.ID, protocol.PatchDepartmentRequest{
		ParentID: &backend.ID,
	}); !errors.Is(err, perm.ErrConflict) {
		t.Fatalf("expected ErrConflict on department ancestor cycle, got %v", err)
	}

	// Confidential isolation: usr_alice (not in finance) must NOT see finance in ListDepartments
	aliceDepts, err := svc.ListDepartments(ctx, chID, "usr_alice")
	if err != nil {
		t.Fatalf("ListDepartments(alice): %v", err)
	}
	for _, d := range aliceDepts.Items {
		if d.ID == finance.ID {
			t.Fatalf("confidential department finance should be hidden from non-member usr_alice")
		}
	}

	// Multi-department membership (Alice is head of Engineering + member of Backend)
	headRole := protocol.DepartmentMemberRoleHead
	if _, err := svc.AssignDepartmentMember(ctx, chID, "usr_owner", eng.ID, protocol.AssignDepartmentMemberRequest{
		UserID:    "usr_alice",
		Role:      &headRole,
		IsPrimary: boolP(true),
		Title:     strP("VP of Engineering"),
	}); err != nil {
		t.Fatalf("AssignDepartmentMember(alice, eng): %v", err)
	}

	// 2. Feishu-style Delegated Admin Role Chain + Strict Attenuation (只收窄不放大)
	// Owner delegates Engineering subtree (structure + members + delegate + projects) to Alice
	engAdminRole, err := svc.CreateDelegatedAdminRole(ctx, chID, "usr_owner", protocol.CreateDelegatedAdminRoleRequest{
		Name: "研发中心分级管理员",
		Capabilities: []protocol.DelegatedCapability{
			protocol.DelegatedCapabilityDeptManageMembers,
			protocol.DelegatedCapabilityDeptManageStructure,
			protocol.DelegatedCapabilityDeptDelegatePermissions,
			protocol.DelegatedCapabilityDeptManageProjects,
		},
		ScopeDepartmentIds:    []string{eng.ID},
		IncludeSubDepartments: boolP(true),
		MemberUserIds:         []string{"usr_alice"},
	})
	if err != nil {
		t.Fatalf("CreateDelegatedAdminRole(engAdmin): %v", err)
	}

	// Alice CAN create a sub-department under Engineering ("前端组")!
	frontend, err := svc.CreateDepartment(ctx, chID, "usr_alice", protocol.CreateDepartmentRequest{
		ParentID: &eng.ID,
		Name:     "前端组",
		Slug:     strP("frontend"),
	})
	if err != nil {
		t.Fatalf("expected Alice (scoped sub-admin) to create sub-dept under Engineering, got %v", err)
	}

	// Alice CANNOT create a sub-department under sibling Finance!
	if _, err := svc.CreateDepartment(ctx, chID, "usr_alice", protocol.CreateDepartmentRequest{
		ParentID: &finance.ID,
		Name:     "非法子部门",
	}); !errors.Is(err, perm.ErrForbidden) {
		t.Fatalf("expected ErrForbidden when Alice creates sub-dept under Finance, got %v", err)
	}

	// Alice CAN further delegate a NARROWED subset (only manage_members on Frontend) to Bob!
	feSubRole, err := svc.CreateDelegatedAdminRole(ctx, chID, "usr_alice", protocol.CreateDelegatedAdminRoleRequest{
		Name:         "前端组长",
		ParentRoleID: &engAdminRole.ID,
		Capabilities: []protocol.DelegatedCapability{
			protocol.DelegatedCapabilityDeptManageMembers,
		},
		ScopeDepartmentIds:    []string{frontend.ID},
		IncludeSubDepartments: boolP(true),
		MemberUserIds:         []string{"usr_bob"},
	})
	if err != nil || feSubRole.ParentRoleID == nil || *feSubRole.ParentRoleID != engAdminRole.ID {
		t.Fatalf("expected Alice to delegate narrowed sub-role to Bob, err=%v role=%+v", err, feSubRole)
	}

	// STRICT ATTENUATION TEST 1: Alice CANNOT grant a capability she does NOT hold (dept.approve_gates)!
	if _, err := svc.CreateDelegatedAdminRole(ctx, chID, "usr_alice", protocol.CreateDelegatedAdminRoleRequest{
		Name:         "越权审批角色",
		ParentRoleID: &engAdminRole.ID,
		Capabilities: []protocol.DelegatedCapability{
			protocol.DelegatedCapabilityDeptApproveGates,
		},
		ScopeDepartmentIds: []string{frontend.ID},
		MemberUserIds:      []string{"usr_bob"},
	}); !errors.Is(err, perm.ErrForbidden) {
		t.Fatalf("expected ErrForbidden when Alice delegates capability she lacks, got %v", err)
	}

	// STRICT ATTENUATION TEST 2: Alice CANNOT delegate scope outside her subtree (Finance)!
	if _, err := svc.CreateDelegatedAdminRole(ctx, chID, "usr_alice", protocol.CreateDelegatedAdminRoleRequest{
		Name:         "跨部门越权角色",
		ParentRoleID: &engAdminRole.ID,
		Capabilities: []protocol.DelegatedCapability{
			protocol.DelegatedCapabilityDeptManageMembers,
		},
		ScopeDepartmentIds: []string{finance.ID},
		MemberUserIds:      []string{"usr_bob"},
	}); !errors.Is(err, perm.ErrForbidden) {
		t.Fatalf("expected ErrForbidden when Alice delegates sibling dept Finance, got %v", err)
	}

	// STRICT ATTENUATION TEST 3: Bob (does NOT have dept.delegate_permissions) CANNOT re-delegate!
	if _, err := svc.CreateDelegatedAdminRole(ctx, chID, "usr_bob", protocol.CreateDelegatedAdminRoleRequest{
		Name: "Bob非法再分权",
		Capabilities: []protocol.DelegatedCapability{
			protocol.DelegatedCapabilityDeptManageMembers,
		},
		ScopeDepartmentIds: []string{frontend.ID},
		MemberUserIds:      []string{"usr_bob"},
	}); !errors.Is(err, perm.ErrForbidden) {
		t.Fatalf("expected ErrForbidden when Bob without delegate capability tries to delegate, got %v", err)
	}

	// Bob CAN assign members in Frontend, but CANNOT assign members in Backend!
	if _, err := svc.AssignDepartmentMember(ctx, chID, "usr_bob", frontend.ID, protocol.AssignDepartmentMemberRequest{
		UserID: "usr_bob",
		Title:  strP("Frontend Lead"),
	}); err != nil {
		t.Fatalf("expected Bob to manage Frontend members, got %v", err)
	}
	if _, err := svc.AssignDepartmentMember(ctx, chID, "usr_bob", backend.ID, protocol.AssignDepartmentMemberRequest{
		UserID: "usr_bob",
	}); !errors.Is(err, perm.ErrForbidden) {
		t.Fatalf("expected ErrForbidden when Bob tries to manage Backend members, got %v", err)
	}

	// Effective Permissions Traceability for Alice
	effAlice, err := svc.GetEffectivePermissions(ctx, chID, "usr_alice", "usr_alice")
	if err != nil {
		t.Fatalf("GetEffectivePermissions(alice): %v", err)
	}
	if !slices.Contains(effAlice.GovernedDepartmentIds, eng.ID) || !slices.Contains(effAlice.GovernedDepartmentIds, backend.ID) || !slices.Contains(effAlice.GovernedDepartmentIds, frontend.ID) {
		t.Fatalf("expected Alice to govern eng+backend+frontend, got %+v", effAlice.GovernedDepartmentIds)
	}
	if slices.Contains(effAlice.GovernedDepartmentIds, finance.ID) {
		t.Fatalf("Alice must NOT govern Finance, got %+v", effAlice.GovernedDepartmentIds)
	}

	// 3. Jira / QwenWork Standard Permission Schemes & Project Permission Binding
	schemes, err := svc.ListPermissionSchemes(ctx, chID, "usr_owner")
	if err != nil || len(schemes.Items) < 3 {
		t.Fatalf("expected >=3 built-in permission schemes, got err=%v count=%d", err, len(schemes.Items))
	}
	// Built-in scheme cannot be deleted
	if _, err := svc.DeletePermissionScheme(ctx, chID, "usr_owner", schemes.Items[0].ID); err == nil {
		t.Fatalf("expected validation error when deleting built-in scheme")
	}

	// Alice (has dept.manage_projects on Engineering) CAN bind a project to Engineering + confidential_dept scheme
	binding, err := svc.PutProjectPermissionBinding(ctx, chID, "usr_alice", "prj_backend_api", protocol.PutProjectPermissionBindingRequest{
		DepartmentID: &backend.ID,
		SchemeID:     "confidential_dept",
		RoleBindings: []protocol.ProjectRoleBindingDto{
			{RoleKey: protocol.ProjectRoleKeyProjectAdmin, SubjectKind: protocol.PermissionSubjectKindDepartmentHead, SubjectID: eng.ID},
			{RoleKey: protocol.ProjectRoleKeyDeveloper, SubjectKind: protocol.PermissionSubjectKindDepartmentSubtree, SubjectID: backend.ID},
		},
	})
	if err != nil || binding.DepartmentID == nil || *binding.DepartmentID != backend.ID || len(binding.RoleBindings) != 2 {
		t.Fatalf("PutProjectPermissionBinding: err=%v binding=%+v", err, binding)
	}

	// 4. Natural-Language Org Delegation Compiler (Compile Diff -> Apply)
	compiled, err := svc.CompileOrgDelegation(ctx, chID, "usr_owner", protocol.CompileOrgDelegationRequest{
		Instruction: "把后端组的成员管理、项目管理、共享节点与门控审批权限下放给 @bob",
	})
	if err != nil || compiled.ProposedRole == nil || len(compiled.DiffSummary) == 0 {
		t.Fatalf("CompileOrgDelegation: err=%v resp=%+v", err, compiled)
	}
	applied, err := svc.ApplyOrgDelegation(ctx, chID, "usr_owner", protocol.ApplyOrgDelegationRequest{
		PlanID:       compiled.PlanID,
		ProposedRole: compiled.ProposedRole,
	})
	if err != nil || !applied.Ok || applied.CreatedRole == nil {
		t.Fatalf("ApplyOrgDelegation: err=%v resp=%+v", err, applied)
	}
	okGate, err := svc.CanPerformDeptCapability(ctx, chID, "usr_bob", backend.ID, protocol.DelegatedCapabilityDeptApproveGates)
	if err != nil || !okGate {
		t.Fatalf("expected Bob to hold dept.approve_gates on backend after NL apply, ok=%v err=%v", okGate, err)
	}
}
