package work

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

var (
	projectSlugRegex = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	scmRepoSegRegex  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// RepoValidatorFunc validates (provider, baseURL, repoFullName) via the scm.Registry without creating an import cycle.
type RepoValidatorFunc func(provider protocol.ScmProvider, baseURL, repoFullName string) (string, string, error)

func (s *Service) SetRepoValidator(fn RepoValidatorFunc) {
	s.wiringMu.Lock()
	s.repoValidator = fn
	s.wiringMu.Unlock()
}

func (s *Service) validateProjectRepo(provider protocol.ScmProvider, baseURL, repoFullName string) (string, string, error) {
	s.wiringMu.RLock()
	fn := s.repoValidator
	s.wiringMu.RUnlock()
	if fn != nil {
		return fn(provider, baseURL, repoFullName)
	}
	return defaultValidateProjectRepo(provider, baseURL, repoFullName)
}

func defaultValidateProjectRepo(provider protocol.ScmProvider, baseURL, repoFullName string) (string, string, error) {
	trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmedBase == "" && provider == protocol.ScmProviderCnb {
		trimmedBase = "https://cnb.cool"
	}
	u, err := url.Parse(trimmedBase)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Hostname()) == "" || u.User != nil {
		return "", "", newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "base_url must be a valid http/https URL", err)
	}
	trimmedRepo := strings.TrimSpace(repoFullName)
	if trimmedRepo == "" || strings.ContainsAny(trimmedRepo, "?#\\% \t\r\n") {
		return "", "", newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid repo_full_name", nil)
	}
	segs := strings.Split(trimmedRepo, "/")
	if len(segs) < 2 {
		return "", "", newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "repo_full_name must have at least two path segments", nil)
	}
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." || !scmRepoSegRegex.MatchString(seg) {
			return "", "", newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "repo_full_name contains invalid path segment", nil)
		}
	}
	return trimmedBase, trimmedRepo, nil
}

func (s *Service) requireNonGuestMember(ctx context.Context, channelID, actorID string) (string, store.ChannelMemberRecord, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return "", store.ChannelMemberRecord{}, err
	}
	m, err := s.store.GetChannelMember(ctx, cid, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", store.ChannelMemberRecord{}, ErrForbidden
		}
		return "", store.ChannelMemberRecord{}, err
	}
	if m.BaseRole == protocol.BaseRoleGuest {
		return "", store.ChannelMemberRecord{}, ErrForbidden
	}
	return cid, m, nil
}

// --- First-Class Projects CRUD (Doc 06) ---

func (s *Service) ListProjects(ctx context.Context, channelID, actorID, spaceID string, includeArchived bool) (protocol.ProjectsListResponse, error) {
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectsListResponse{}, err
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.ProjectsListResponse{}, err
	}
	h := s.projectDB()
	if h == nil {
		return protocol.ProjectsListResponse{Items: []protocol.ProjectDto{}}, nil
	}

	var conds []string
	var args []any
	conds = append(conds, "channel_id = ?")
	args = append(args, cid)
	if sp := strings.TrimSpace(spaceID); sp != "" {
		conds = append(conds, "space_id = ?")
		args = append(args, sp)
	}
	if !includeArchived {
		conds = append(conds, "archived = 0")
	}
	q := `SELECT id, channel_id, space_id, slug, name, description_md, default_node_id, default_mode_slug, COALESCE(governance_mode, 'lightweight'), COALESCE(require_spec_review, 0), COALESCE(department_id, ''), COALESCE(permission_scheme_id, ''), workflow_config_json, archived, created_at, updated_at
		FROM projects WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY updated_at DESC, created_at DESC`
	rows, err := h.db.QueryContext(ctx, h.q(q), args...)
	if err != nil {
		return protocol.ProjectsListResponse{}, err
	}
	defer rows.Close()

	items := make([]protocol.ProjectDto, 0)
	for rows.Next() {
		dto, err := scanProjectDto(rows)
		if err != nil {
			return protocol.ProjectsListResponse{}, err
		}
		items = append(items, dto)
	}
	return protocol.ProjectsListResponse{Items: items}, rows.Err()
}

func (s *Service) CreateProject(ctx context.Context, channelID, actorID string, req protocol.CreateProjectRequest) (protocol.ProjectDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ProjectDto{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.ProjectDto{}, err
	}
	if !canWrite {
		return protocol.ProjectDto{}, ErrForbidden
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.ProjectDto{}, err
	}
	h := s.projectDB()
	if h == nil {
		return protocol.ProjectDto{}, newWorkError(500, "store_unsupported", "SQLite or PostgreSQL store required for projects", nil)
	}

	name := strings.TrimSpace(req.Name)
	slug := strings.ToLower(strings.TrimSpace(req.Slug))
	spaceID := strings.TrimSpace(req.SpaceID)
	if spaceID == "" {
		spaceID = cid
	}
	if name == "" || !projectSlugRegex.MatchString(slug) {
		return protocol.ProjectDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "name and valid lowercase slug are required", nil)
	}
	defaultMode := derefStrOrEmpty(req.DefaultModeSlug)
	if defaultMode == "" {
		defaultMode = "team"
	}
	govMode := protocol.ProjectGovernanceModeLightweight
	if req.GovernanceMode != nil {
		if !req.GovernanceMode.Valid() {
			return protocol.ProjectDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid governance_mode", nil)
		}
		govMode = *req.GovernanceMode
	}
	reqSpec := govMode == protocol.ProjectGovernanceModeStructured
	if req.RequireSpecReview != nil {
		reqSpec = *req.RequireSpecReview
	}
	nowMs := s.clock()
	id := protocol.NewID(protocol.IdPrefixProject)
	wfJSON := marshalJSONMap(req.WorkflowConfigJSON)

	_, err = h.db.ExecContext(ctx, h.q(`
		INSERT INTO projects (
			id, channel_id, space_id, slug, name, description_md,
			default_node_id, default_mode_slug, governance_mode, require_spec_review,
			department_id, permission_scheme_id,
			workflow_config_json, archived, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)`),
		id, cid, spaceID, slug, name, derefStrOrEmpty(req.DescriptionMD),
		derefStrOrEmpty(req.DefaultNodeID), defaultMode, string(govMode), boolToIntVal(reqSpec),
		derefStrOrEmpty(req.DepartmentID), derefStrOrEmpty(req.PermissionSchemeID),
		wfJSON, nowMs, nowMs,
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return protocol.ProjectDto{}, ErrConflict
		}
		return protocol.ProjectDto{}, err
	}
	return s.GetProject(ctx, cid, actorID, id)
}

func (s *Service) GetProject(ctx context.Context, channelID, actorID, projectID string) (protocol.ProjectDto, error) {
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectDto{}, err
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.ProjectDto{}, err
	}
	return s.getProjectRaw(ctx, cid, projectID)
}

func (s *Service) getProjectRaw(ctx context.Context, channelID, projectID string) (protocol.ProjectDto, error) {
	h := s.projectDB()
	if h == nil {
		return protocol.ProjectDto{}, ErrNotFound
	}
	row := h.db.QueryRowContext(ctx, h.q(`
		SELECT id, channel_id, space_id, slug, name, description_md, default_node_id, default_mode_slug, COALESCE(governance_mode, 'lightweight'), COALESCE(require_spec_review, 0), COALESCE(department_id, ''), COALESCE(permission_scheme_id, ''), workflow_config_json, archived, created_at, updated_at
		FROM projects WHERE channel_id = ? AND id = ?`), channelID, strings.TrimSpace(projectID))
	dto, err := scanProjectDto(row)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.ProjectDto{}, ErrNotFound
	}
	return dto, err
}

func (s *Service) PatchProject(ctx context.Context, channelID, actorID, projectID string, req protocol.PatchProjectRequest) (protocol.ProjectDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ProjectDto{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.ProjectDto{}, err
	}
	if !canWrite {
		return protocol.ProjectDto{}, ErrForbidden
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.ProjectDto{}, err
	}
	cur, err := s.getProjectRaw(ctx, cid, projectID)
	if err != nil {
		return protocol.ProjectDto{}, err
	}
	h := s.projectDB()

	slug := cur.Slug
	if req.Slug != nil {
		slug = strings.ToLower(strings.TrimSpace(*req.Slug))
		if !projectSlugRegex.MatchString(slug) {
			return protocol.ProjectDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid project slug", nil)
		}
	}
	name := cur.Name
	if req.Name != nil {
		name = strings.TrimSpace(*req.Name)
		if name == "" {
			return protocol.ProjectDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "project name cannot be empty", nil)
		}
	}
	desc := cur.DescriptionMD
	if req.DescriptionMD != nil {
		desc = *req.DescriptionMD
	}
	defNode := derefStrOrEmpty(cur.DefaultNodeID)
	if req.DefaultNodeID != nil {
		defNode = strings.TrimSpace(*req.DefaultNodeID)
	}
	defMode := cur.DefaultModeSlug
	if req.DefaultModeSlug != nil && strings.TrimSpace(*req.DefaultModeSlug) != "" {
		defMode = strings.TrimSpace(*req.DefaultModeSlug)
	}
	govMode := protocol.ProjectGovernanceModeLightweight
	if cur.GovernanceMode != nil && cur.GovernanceMode.Valid() {
		govMode = *cur.GovernanceMode
	}
	if req.GovernanceMode != nil {
		if !req.GovernanceMode.Valid() {
			return protocol.ProjectDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid governance_mode", nil)
		}
		govMode = *req.GovernanceMode
	}
	reqSpec := cur.RequireSpecReview != nil && *cur.RequireSpecReview
	if req.RequireSpecReview != nil {
		reqSpec = *req.RequireSpecReview
	}
	deptID := derefStrOrEmpty(cur.DepartmentID)
	if req.DepartmentID != nil {
		deptID = strings.TrimSpace(*req.DepartmentID)
	}
	schemeID := derefStrOrEmpty(cur.PermissionSchemeID)
	if req.PermissionSchemeID != nil {
		schemeID = strings.TrimSpace(*req.PermissionSchemeID)
	}
	wf := cur.WorkflowConfigJSON
	if req.WorkflowConfigJSON != nil {
		wf = req.WorkflowConfigJSON
	}
	arch := cur.Archived
	if req.Archived != nil {
		arch = *req.Archived
	}

	_, err = h.db.ExecContext(ctx, h.q(`
		UPDATE projects
		SET slug = ?, name = ?, description_md = ?, default_node_id = ?, default_mode_slug = ?,
		    governance_mode = ?, require_spec_review = ?, department_id = ?, permission_scheme_id = ?, workflow_config_json = ?, archived = ?, updated_at = ?
		WHERE channel_id = ? AND id = ?`),
		slug, name, desc, defNode, defMode, string(govMode), boolToIntVal(reqSpec), deptID, schemeID, marshalJSONMap(wf), boolToIntVal(arch), s.clock(), cid, cur.ID,
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return protocol.ProjectDto{}, ErrConflict
		}
		return protocol.ProjectDto{}, err
	}
	return s.getProjectRaw(ctx, cid, cur.ID)
}

func (s *Service) DeleteProject(ctx context.Context, channelID, actorID, projectID string) (protocol.DeleteResult, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if !canWrite {
		return protocol.DeleteResult{}, ErrForbidden
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	h := s.projectDB()
	if h == nil {
		return protocol.DeleteResult{}, ErrNotFound
	}
	pid := strings.TrimSpace(projectID)
	res, err := h.db.ExecContext(ctx, h.q(`DELETE FROM projects WHERE channel_id = ? AND id = ?`), cid, pid)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return protocol.DeleteResult{}, ErrNotFound
	}
	_, _ = h.db.ExecContext(ctx, h.q(`DELETE FROM project_scm_bindings WHERE channel_id = ? AND project_id = ?`), cid, pid)
	_, _ = h.db.ExecContext(ctx, h.q(`DELETE FROM project_autopilot_rules WHERE channel_id = ? AND project_id = ?`), cid, pid)
	_, _ = h.db.ExecContext(ctx, h.q(`DELETE FROM project_knowledge_cards WHERE channel_id = ? AND project_id = ?`), cid, pid)
	_, _ = h.db.ExecContext(ctx, h.q(`DELETE FROM project_assets WHERE channel_id = ? AND project_id = ?`), cid, pid)
	_, _ = h.db.ExecContext(ctx, h.q(`DELETE FROM project_squads WHERE channel_id = ? AND project_id = ?`), cid, pid)
	_, _ = h.db.ExecContext(ctx, h.q(`DELETE FROM work_item_wakeups WHERE channel_id = ? AND project_id = ?`), cid, pid)
	return protocol.DeleteResult{Deleted: true, ID: pid}, nil
}

// --- Project SCM Bindings CRUD (GitHub / CNB / Gitee / GitLab via scm.Registry) ---

func (s *Service) ListProjectScmBindings(ctx context.Context, channelID, actorID, projectID string) (protocol.ProjectScmBindingsListResponse, error) {
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectScmBindingsListResponse{}, err
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.ProjectScmBindingsListResponse{}, err
	}
	if _, err := s.getProjectRaw(ctx, cid, projectID); err != nil {
		return protocol.ProjectScmBindingsListResponse{}, err
	}
	h := s.projectDB()
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, project_id, provider, base_url, repo_full_name, credential_ref, sync_issues, sync_prs, sync_ci, webhook_secret_ref, created_at
		FROM project_scm_bindings WHERE channel_id = ? AND project_id = ? ORDER BY created_at ASC`),
		cid, strings.TrimSpace(projectID),
	)
	if err != nil {
		return protocol.ProjectScmBindingsListResponse{}, err
	}
	defer rows.Close()
	items := make([]protocol.ProjectScmBindingDto, 0)
	for rows.Next() {
		dto, err := scanProjectScmBindingDto(rows)
		if err != nil {
			return protocol.ProjectScmBindingsListResponse{}, err
		}
		items = append(items, dto)
	}
	return protocol.ProjectScmBindingsListResponse{Items: items}, rows.Err()
}

func (s *Service) CreateProjectScmBinding(ctx context.Context, channelID, actorID, projectID string, req protocol.CreateProjectScmBindingRequest) (protocol.CreateProjectScmBindingResponse, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.CreateProjectScmBindingResponse{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.CreateProjectScmBindingResponse{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.CreateProjectScmBindingResponse{}, err
	}
	if !canWrite {
		return protocol.CreateProjectScmBindingResponse{}, ErrForbidden
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.CreateProjectScmBindingResponse{}, err
	}
	proj, err := s.getProjectRaw(ctx, cid, projectID)
	if err != nil {
		return protocol.CreateProjectScmBindingResponse{}, err
	}
	if !req.Provider.Valid() {
		return protocol.CreateProjectScmBindingResponse{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid SCM provider", nil)
	}
	normBase, normRepo, err := s.validateProjectRepo(req.Provider, req.BaseURL, req.RepoFullName)
	if err != nil {
		return protocol.CreateProjectScmBindingResponse{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, err.Error(), err)
	}
	token := strings.TrimSpace(req.AccessToken)
	if token == "" {
		return protocol.CreateProjectScmBindingResponse{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "access_token is required", nil)
	}
	credEnc, err := s.sealProjectSecret(cid, token)
	if err != nil {
		return protocol.CreateProjectScmBindingResponse{}, err
	}
	bindingID := protocol.NewID(protocol.IdPrefixProjectSCMBinding)
	credRef := "cred_" + bindingID
	var whRef, whEnc string
	if req.WebhookSecret != nil && strings.TrimSpace(*req.WebhookSecret) != "" {
		whRef = "whsec_" + bindingID
		whEnc, err = s.sealProjectSecret(cid, strings.TrimSpace(*req.WebhookSecret))
		if err != nil {
			return protocol.CreateProjectScmBindingResponse{}, err
		}
	}
	syncIssues := true
	if req.SyncIssues != nil {
		syncIssues = *req.SyncIssues
	}
	syncPRs := true
	if req.SyncPRs != nil {
		syncPRs = *req.SyncPRs
	}
	syncCI := true
	if req.SyncCI != nil {
		syncCI = *req.SyncCI
	}
	nowMs := s.clock()
	h := s.projectDB()
	_, err = h.db.ExecContext(ctx, h.q(`
		INSERT INTO project_scm_bindings (
			id, project_id, channel_id, provider, base_url, repo_full_name,
			credential_ref, credential_enc, sync_issues, sync_prs, sync_ci,
			webhook_secret_ref, webhook_secret_enc, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		bindingID, proj.ID, cid, string(req.Provider), normBase, normRepo,
		credRef, credEnc, boolToIntVal(syncIssues), boolToIntVal(syncPRs), boolToIntVal(syncCI),
		whRef, whEnc, nowMs,
	)
	if err != nil {
		return protocol.CreateProjectScmBindingResponse{}, err
	}
	dto := protocol.ProjectScmBindingDto{
		ID:               bindingID,
		ProjectID:        proj.ID,
		Provider:         req.Provider,
		BaseURL:          normBase,
		RepoFullName:     normRepo,
		CredentialRef:    credRef,
		SyncIssues:       syncIssues,
		SyncPRs:          syncPRs,
		SyncCI:           syncCI,
		WebhookSecretRef: strPtrOrNil(whRef),
		CreatedAt:        nowMs,
	}
	return protocol.CreateProjectScmBindingResponse{
		Binding:    dto,
		WebhookURL: fmt.Sprintf("/api/v1/webhooks/scm/%s/%s", req.Provider, bindingID),
	}, nil
}

func (s *Service) PatchProjectScmBinding(ctx context.Context, channelID, actorID, projectID, bindingID string, req protocol.PatchProjectScmBindingRequest) (protocol.ProjectScmBindingDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ProjectScmBindingDto{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectScmBindingDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.ProjectScmBindingDto{}, err
	}
	if !canWrite {
		return protocol.ProjectScmBindingDto{}, ErrForbidden
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.ProjectScmBindingDto{}, err
	}
	h := s.projectDB()
	row := h.db.QueryRowContext(ctx, h.q(`
		SELECT id, project_id, provider, base_url, repo_full_name, credential_ref, sync_issues, sync_prs, sync_ci, webhook_secret_ref, created_at
		FROM project_scm_bindings WHERE channel_id = ? AND project_id = ? AND id = ?`),
		cid, strings.TrimSpace(projectID), strings.TrimSpace(bindingID),
	)
	cur, err := scanProjectScmBindingDto(row)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.ProjectScmBindingDto{}, ErrNotFound
	}
	if err != nil {
		return protocol.ProjectScmBindingDto{}, err
	}

	baseURL := cur.BaseURL
	if req.BaseURL != nil {
		baseURL = *req.BaseURL
	}
	repoFull := cur.RepoFullName
	if req.RepoFullName != nil {
		repoFull = *req.RepoFullName
	}
	normBase, normRepo, err := s.validateProjectRepo(cur.Provider, baseURL, repoFull)
	if err != nil {
		return protocol.ProjectScmBindingDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, err.Error(), err)
	}
	syncIssues := cur.SyncIssues
	if req.SyncIssues != nil {
		syncIssues = *req.SyncIssues
	}
	syncPRs := cur.SyncPRs
	if req.SyncPRs != nil {
		syncPRs = *req.SyncPRs
	}
	syncCI := cur.SyncCI
	if req.SyncCI != nil {
		syncCI = *req.SyncCI
	}
	_, err = h.db.ExecContext(ctx, h.q(`
		UPDATE project_scm_bindings
		SET base_url = ?, repo_full_name = ?, sync_issues = ?, sync_prs = ?, sync_ci = ?
		WHERE channel_id = ? AND project_id = ? AND id = ?`),
		normBase, normRepo, boolToIntVal(syncIssues), boolToIntVal(syncPRs), boolToIntVal(syncCI),
		cid, cur.ProjectID, cur.ID,
	)
	if err != nil {
		return protocol.ProjectScmBindingDto{}, err
	}
	if req.AccessToken != nil && strings.TrimSpace(*req.AccessToken) != "" {
		if enc, sErr := s.sealProjectSecret(cid, strings.TrimSpace(*req.AccessToken)); sErr == nil {
			_, _ = h.db.ExecContext(ctx, h.q(`UPDATE project_scm_bindings SET credential_enc = ? WHERE channel_id = ? AND id = ?`), enc, cid, cur.ID)
		}
	}
	if req.WebhookSecret != nil && strings.TrimSpace(*req.WebhookSecret) != "" {
		if enc, sErr := s.sealProjectSecret(cid, strings.TrimSpace(*req.WebhookSecret)); sErr == nil {
			ref := "whsec_" + cur.ID
			_, _ = h.db.ExecContext(ctx, h.q(`UPDATE project_scm_bindings SET webhook_secret_ref = ?, webhook_secret_enc = ? WHERE channel_id = ? AND id = ?`), ref, enc, cid, cur.ID)
			cur.WebhookSecretRef = &ref
		}
	}
	cur.BaseURL = normBase
	cur.RepoFullName = normRepo
	cur.SyncIssues = syncIssues
	cur.SyncPRs = syncPRs
	cur.SyncCI = syncCI
	return cur, nil
}

func (s *Service) DeleteProjectScmBinding(ctx context.Context, channelID, actorID, projectID, bindingID string) (protocol.DeleteResult, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if !canWrite {
		return protocol.DeleteResult{}, ErrForbidden
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	h := s.projectDB()
	bid := strings.TrimSpace(bindingID)
	res, err := h.db.ExecContext(ctx, h.q(`DELETE FROM project_scm_bindings WHERE channel_id = ? AND project_id = ? AND id = ?`), cid, strings.TrimSpace(projectID), bid)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return protocol.DeleteResult{}, ErrNotFound
	}
	return protocol.DeleteResult{Deleted: true, ID: bid}, nil
}

// --- Project Autopilot Rules CRUD ---

func (s *Service) ListProjectAutopilotRules(ctx context.Context, channelID, actorID, projectID string) (protocol.ProjectAutopilotRulesListResponse, error) {
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectAutopilotRulesListResponse{}, err
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.ProjectAutopilotRulesListResponse{}, err
	}
	if _, err := s.getProjectRaw(ctx, cid, projectID); err != nil {
		return protocol.ProjectAutopilotRulesListResponse{}, err
	}
	h := s.projectDB()
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, project_id, name, trigger_kind, trigger_config_json, target_node_id, target_mode_slug, target_squad_id, enabled, created_at
		FROM project_autopilot_rules WHERE channel_id = ? AND project_id = ? ORDER BY created_at ASC`),
		cid, strings.TrimSpace(projectID),
	)
	if err != nil {
		return protocol.ProjectAutopilotRulesListResponse{}, err
	}
	defer rows.Close()
	items := make([]protocol.ProjectAutopilotRuleDto, 0)
	for rows.Next() {
		dto, err := scanAutopilotRuleDto(rows)
		if err != nil {
			return protocol.ProjectAutopilotRulesListResponse{}, err
		}
		items = append(items, dto)
	}
	return protocol.ProjectAutopilotRulesListResponse{Items: items}, rows.Err()
}

func (s *Service) CreateProjectAutopilotRule(ctx context.Context, channelID, actorID, projectID string, req protocol.CreateProjectAutopilotRuleRequest) (protocol.ProjectAutopilotRuleDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ProjectAutopilotRuleDto{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectAutopilotRuleDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.ProjectAutopilotRuleDto{}, err
	}
	if !canWrite {
		return protocol.ProjectAutopilotRuleDto{}, ErrForbidden
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.ProjectAutopilotRuleDto{}, err
	}
	proj, err := s.getProjectRaw(ctx, cid, projectID)
	if err != nil {
		return protocol.ProjectAutopilotRuleDto{}, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || !req.TriggerKind.Valid() {
		return protocol.ProjectAutopilotRuleDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "name and valid trigger_kind are required", nil)
	}
	modeSlug := derefStrOrEmpty(req.TargetModeSlug)
	if modeSlug == "" {
		modeSlug = proj.DefaultModeSlug
		if modeSlug == "" {
			modeSlug = "team"
		}
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	ruleID := protocol.NewID(protocol.IdPrefixProjectAutopilotRule)
	nowMs := s.clock()
	h := s.projectDB()
	_, err = h.db.ExecContext(ctx, h.q(`
		INSERT INTO project_autopilot_rules (
			id, project_id, channel_id, name, trigger_kind, trigger_config_json,
			target_node_id, target_mode_slug, target_squad_id, enabled, last_triggered_at, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`),
		ruleID, proj.ID, cid, name, string(req.TriggerKind), marshalJSONMap(req.TriggerConfigJSON),
		derefStrOrEmpty(req.TargetNodeID), modeSlug, derefStrOrEmpty(req.TargetSquadID),
		boolToIntVal(enabled), nowMs,
	)
	if err != nil {
		return protocol.ProjectAutopilotRuleDto{}, err
	}
	return protocol.ProjectAutopilotRuleDto{
		ID:                ruleID,
		ProjectID:         proj.ID,
		Name:              name,
		TriggerKind:       req.TriggerKind,
		TriggerConfigJSON: unmarshalJSONMap(marshalJSONMap(req.TriggerConfigJSON)),
		TargetNodeID:      strPtrOrNil(derefStrOrEmpty(req.TargetNodeID)),
		TargetModeSlug:    modeSlug,
		TargetSquadID:     strPtrOrNil(derefStrOrEmpty(req.TargetSquadID)),
		Enabled:           enabled,
		CreatedAt:         nowMs,
	}, nil
}

func (s *Service) PatchProjectAutopilotRule(ctx context.Context, channelID, actorID, projectID, ruleID string, req protocol.PatchProjectAutopilotRuleRequest) (protocol.ProjectAutopilotRuleDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ProjectAutopilotRuleDto{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectAutopilotRuleDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.ProjectAutopilotRuleDto{}, err
	}
	if !canWrite {
		return protocol.ProjectAutopilotRuleDto{}, ErrForbidden
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.ProjectAutopilotRuleDto{}, err
	}
	h := s.projectDB()
	row := h.db.QueryRowContext(ctx, h.q(`
		SELECT id, project_id, name, trigger_kind, trigger_config_json, target_node_id, target_mode_slug, target_squad_id, enabled, created_at
		FROM project_autopilot_rules WHERE channel_id = ? AND project_id = ? AND id = ?`),
		cid, strings.TrimSpace(projectID), strings.TrimSpace(ruleID),
	)
	cur, err := scanAutopilotRuleDto(row)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.ProjectAutopilotRuleDto{}, ErrNotFound
	}
	if err != nil {
		return protocol.ProjectAutopilotRuleDto{}, err
	}
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" {
			return protocol.ProjectAutopilotRuleDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "rule name cannot be empty", nil)
		}
		cur.Name = n
	}
	if req.TriggerKind != nil {
		if !req.TriggerKind.Valid() {
			return protocol.ProjectAutopilotRuleDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid trigger_kind", nil)
		}
		cur.TriggerKind = *req.TriggerKind
	}
	if req.TriggerConfigJSON != nil {
		cur.TriggerConfigJSON = req.TriggerConfigJSON
	}
	if req.TargetNodeID != nil {
		cur.TargetNodeID = strPtrOrNil(*req.TargetNodeID)
	}
	if req.TargetModeSlug != nil && strings.TrimSpace(*req.TargetModeSlug) != "" {
		cur.TargetModeSlug = strings.TrimSpace(*req.TargetModeSlug)
	}
	if req.TargetSquadID != nil {
		cur.TargetSquadID = strPtrOrNil(*req.TargetSquadID)
	}
	if req.Enabled != nil {
		cur.Enabled = *req.Enabled
	}
	_, err = h.db.ExecContext(ctx, h.q(`
		UPDATE project_autopilot_rules
		SET name = ?, trigger_kind = ?, trigger_config_json = ?, target_node_id = ?, target_mode_slug = ?, target_squad_id = ?, enabled = ?
		WHERE channel_id = ? AND project_id = ? AND id = ?`),
		cur.Name, string(cur.TriggerKind), marshalJSONMap(cur.TriggerConfigJSON),
		derefStrOrEmpty(cur.TargetNodeID), cur.TargetModeSlug, derefStrOrEmpty(cur.TargetSquadID),
		boolToIntVal(cur.Enabled), cid, cur.ProjectID, cur.ID,
	)
	if err != nil {
		return protocol.ProjectAutopilotRuleDto{}, err
	}
	return cur, nil
}

func (s *Service) DeleteProjectAutopilotRule(ctx context.Context, channelID, actorID, projectID, ruleID string) (protocol.DeleteResult, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if !canWrite {
		return protocol.DeleteResult{}, ErrForbidden
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	h := s.projectDB()
	rid := strings.TrimSpace(ruleID)
	res, err := h.db.ExecContext(ctx, h.q(`DELETE FROM project_autopilot_rules WHERE channel_id = ? AND project_id = ? AND id = ?`), cid, strings.TrimSpace(projectID), rid)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return protocol.DeleteResult{}, ErrNotFound
	}
	return protocol.DeleteResult{Deleted: true, ID: rid}, nil
}

type sqlRowScanner interface {
	Scan(dest ...any) error
}

func scanProjectDto(sc sqlRowScanner) (protocol.ProjectDto, error) {
	var dto protocol.ProjectDto
	var defNode, govModeStr, deptID, schemeID, wfJSON string
	var reqSpec, arch int
	err := sc.Scan(
		&dto.ID, &dto.ChannelID, &dto.SpaceID, &dto.Slug, &dto.Name, &dto.DescriptionMD,
		&defNode, &dto.DefaultModeSlug, &govModeStr, &reqSpec, &deptID, &schemeID, &wfJSON, &arch, &dto.CreatedAt, &dto.UpdatedAt,
	)
	if err != nil {
		return protocol.ProjectDto{}, err
	}
	dto.DefaultNodeID = strPtrOrNil(defNode)
	gm := protocol.ProjectGovernanceMode(strings.TrimSpace(govModeStr))
	if !gm.Valid() {
		gm = protocol.ProjectGovernanceModeLightweight
	}
	dto.GovernanceMode = &gm
	rs := reqSpec != 0
	dto.RequireSpecReview = &rs
	dto.DepartmentID = strPtrOrNil(deptID)
	dto.PermissionSchemeID = strPtrOrNil(schemeID)
	dto.WorkflowConfigJSON = unmarshalJSONMap(wfJSON)
	dto.Archived = arch != 0
	return dto, nil
}

func scanProjectScmBindingDto(sc sqlRowScanner) (protocol.ProjectScmBindingDto, error) {
	var dto protocol.ProjectScmBindingDto
	var prov, whRef string
	var si, sp, sci int
	err := sc.Scan(
		&dto.ID, &dto.ProjectID, &prov, &dto.BaseURL, &dto.RepoFullName,
		&dto.CredentialRef, &si, &sp, &sci, &whRef, &dto.CreatedAt,
	)
	if err != nil {
		return protocol.ProjectScmBindingDto{}, err
	}
	dto.Provider = protocol.ScmProvider(prov)
	dto.SyncIssues = si != 0
	dto.SyncPRs = sp != 0
	dto.SyncCI = sci != 0
	dto.WebhookSecretRef = strPtrOrNil(whRef)
	return dto, nil
}

func scanAutopilotRuleDto(sc sqlRowScanner) (protocol.ProjectAutopilotRuleDto, error) {
	var dto protocol.ProjectAutopilotRuleDto
	var kind, cfgJSON, nodeID, squadID string
	var en int
	err := sc.Scan(
		&dto.ID, &dto.ProjectID, &dto.Name, &kind, &cfgJSON,
		&nodeID, &dto.TargetModeSlug, &squadID, &en, &dto.CreatedAt,
	)
	if err != nil {
		return protocol.ProjectAutopilotRuleDto{}, err
	}
	dto.TriggerKind = protocol.AutopilotTriggerKind(kind)
	dto.TriggerConfigJSON = unmarshalJSONMap(cfgJSON)
	dto.TargetNodeID = strPtrOrNil(nodeID)
	dto.TargetSquadID = strPtrOrNil(squadID)
	dto.Enabled = en != 0
	return dto, nil
}
