package shared

import (
	"encoding/json"
	"net/http"
	"testing"

	"tinadec.dev/denv/server/internal/protocol"
)

func TestDoc09_OrgHierarchyAndDelegationRESTRoutesEndToEnd(t *testing.T) {
	ts, _, tok, chID, _ := newSelfhostOfficeBridgeTestEnv(t)

	// 1. Create root & child departments
	d1Resp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/org/departments", tok, protocol.CreateDepartmentRequest{
		Name: "研发中心",
	})
	defer d1Resp.Body.Close()
	if d1Resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/org/departments (root): expected 201, got %d", d1Resp.StatusCode)
	}
	var eng protocol.DepartmentDto
	if err := json.NewDecoder(d1Resp.Body).Decode(&eng); err != nil {
		t.Fatalf("decode eng dept: %v", err)
	}

	d2Resp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/org/departments", tok, protocol.CreateDepartmentRequest{
		ParentID: &eng.ID,
		Name:     "后端组",
	})
	defer d2Resp.Body.Close()
	if d2Resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/org/departments (child): expected 201, got %d", d2Resp.StatusCode)
	}
	var backend protocol.DepartmentDto
	_ = json.NewDecoder(d2Resp.Body).Decode(&backend)

	// 2. List departments & assign member
	listResp := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/org/departments", tok, nil)
	defer listResp.Body.Close()
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/org/departments: expected 200, got %d", listResp.StatusCode)
	}
	var depts protocol.DepartmentsListResponse
	if err := json.NewDecoder(listResp.Body).Decode(&depts); err != nil || len(depts.Items) != 2 {
		t.Fatalf("unexpected departments list: err=%v count=%d", err, len(depts.Items))
	}

	// 3. Create Delegated Admin Role + Effective Permissions Audit
	incSub := true
	drResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/org/delegated-roles", tok, protocol.CreateDelegatedAdminRoleRequest{
		Name: "研发部管理员",
		Capabilities: []protocol.DelegatedCapability{
			protocol.DelegatedCapabilityDeptManageMembers,
			protocol.DelegatedCapabilityDeptManageProjects,
		},
		ScopeDepartmentIds:    []string{eng.ID},
		IncludeSubDepartments: &incSub,
	})
	defer drResp.Body.Close()
	if drResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/org/delegated-roles: expected 201, got %d", drResp.StatusCode)
	}

	effResp := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/org/effective-permissions", tok, nil)
	defer effResp.Body.Close()
	if effResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/org/effective-permissions: expected 200, got %d", effResp.StatusCode)
	}
	var eff protocol.EffectivePermissionsSummaryResponse
	if err := json.NewDecoder(effResp.Body).Decode(&eff); err != nil || !eff.IsOrgAdmin || len(eff.GovernedDepartmentIds) != 2 {
		t.Fatalf("unexpected effective permissions: err=%v eff=%+v", err, eff)
	}

	// 4. Built-in Permission Schemes + Project bound to Department & Scheme
	scResp := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/org/permission-schemes", tok, nil)
	defer scResp.Body.Close()
	if scResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/org/permission-schemes: expected 200, got %d", scResp.StatusCode)
	}
	var schemes protocol.PermissionSchemesListResponse
	if err := json.NewDecoder(scResp.Body).Decode(&schemes); err != nil || len(schemes.Items) < 3 {
		t.Fatalf("expected >=3 built-in permission schemes, got err=%v count=%d", err, len(schemes.Items))
	}

	pResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/projects", tok, protocol.CreateProjectRequest{
		SpaceID:            chID,
		Slug:               "org-dept-proj",
		Name:               "Backend Core",
		DepartmentID:       &backend.ID,
		PermissionSchemeID: &schemes.Items[0].ID,
	})
	defer pResp.Body.Close()
	if pResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/projects with department_id: expected 201, got %d", pResp.StatusCode)
	}
	var proj protocol.ProjectDto
	_ = json.NewDecoder(pResp.Body).Decode(&proj)
	if proj.DepartmentID == nil || *proj.DepartmentID != backend.ID {
		t.Fatalf("expected hydrated project.department_id=%s, got %+v", backend.ID, proj.DepartmentID)
	}

	pbResp := doAuthedJSON(t, http.MethodPut, ts.URL+"/api/v1/projects/"+proj.ID+"/permission-binding", tok, protocol.PutProjectPermissionBindingRequest{
		DepartmentID: &backend.ID,
		SchemeID:     "confidential_dept",
		RoleBindings: []protocol.ProjectRoleBindingDto{
			{RoleKey: protocol.ProjectRoleKeyDeveloper, SubjectKind: protocol.PermissionSubjectKindDepartmentSubtree, SubjectID: backend.ID},
		},
	})
	defer pbResp.Body.Close()
	if pbResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT project permission-binding: expected 200, got %d", pbResp.StatusCode)
	}

	// 5. Natural-language Org Delegation Compile + Apply
	nlCmp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/org/nl-compile", tok, protocol.CompileOrgDelegationRequest{
		Instruction: "把后端组设为机密部门，并下放成员管理和项目管理权限",
	})
	defer nlCmp.Body.Close()
	if nlCmp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/org/nl-compile: expected 200, got %d", nlCmp.StatusCode)
	}
	var plan protocol.CompileOrgDelegationResponse
	if err := json.NewDecoder(nlCmp.Body).Decode(&plan); err != nil || len(plan.DiffSummary) == 0 {
		t.Fatalf("decode nl-compile: err=%v plan=%+v", err, plan)
	}

	nlApp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/org/nl-apply", tok, protocol.ApplyOrgDelegationRequest{
		PlanID:                    plan.PlanID,
		ProposedRole:              plan.ProposedRole,
		ConfidentialDepartmentIds: plan.ConfidentialDepartmentIds,
	})
	defer nlApp.Body.Close()
	if nlApp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/org/nl-apply: expected 200, got %d", nlApp.StatusCode)
	}
}
