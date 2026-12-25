import { readFileSync } from 'node:fs'
import path from 'node:path'
import { createPinia, setActivePinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  InteractionGateKindValues,
  NodeBusFrame,
  type InteractionGateDto,
} from '@denv/ui-core/generated/contracts.gen'
import { session } from './client'
import {
  applyNetworkWizardConfig,
  networkWizardConfig,
  recommendedTransportOrder,
  resetNetworkWizardForTest,
  setNetworkWizardMode,
} from './networkWizard'
import {
  activeProjectId,
  allAutopilotRules,
  applyAgentConfig,
  assetsByProjectId,
  assistantDigestByProjectId,
  bootstrapProjectRepoWiki,
  cancelWorkItemWakeup,
  companionPolicies,
  compileAgentConfig,
  createPersistedProjectSquad,
  createProject,
  createProjectAsset,
  createProjectAutopilotRule,
  createProjectKnowledgeCard,
  createProjectScmBinding,
  createProjectSquad,
  createWorkItemWakeup,
  defaultBaseUrlForScmProvider,
  knowledgeCardsByProjectId,
  lastCompiledConfigPlan,
  loadIssueTrackerConnectors,
  loadProjectAssistantDigest,
  loadWorkItemContextPack,
  persistedSquadsByProjectId,
  postProjectAssistantDigest,
  projects,
  projectSquadsByProjectId,
  resetProjectsStateForTest,
  scmBindingsByProjectId,
  scmProviderLabel,
  submitWorkItemAcceptance,
  toggleProjectAutopilotRule,
  triggerProjectSquadDispatch,
  upsertCompanionPolicy,
  wakeupsByWorkItemId,
} from './projects'
import { workItems } from './work'
import {
  activeThreadsForConversation,
  activeWorkThreadId,
  archiveConversationWorkThread,
  archivedThreadsForConversation,
  catalogExternalAgents,
  catalogModes,
  createConversationWorkThread,
  decideInteractionGate,
  formatExecutorBadge,
  gatesForConversation,
  handleNodeBusRealtimeEvent,
  interactionGates,
  resetWorkThreadsStateForTest,
  threadRuntimeById,
  unarchiveConversationWorkThread,
} from './workThreads'
import {
  applyOrgDelegation,
  assignDepartmentMember,
  compileOrgDelegation,
  createDelegatedRole,
  createOrgDepartment,
  delegatedRoles,
  departmentTreeRows,
  departments,
  loadPermissionSchemes,
  permissionSchemes,
  resetOrgStateForTest,
} from './org'
import { useWorkspaceStore } from '../stores/workspace'

describe('Track E2 — Denv Unified UI Refactor (Work Threads, 5-View Projects, 7 Gates, Network Wizard)', () => {
  const originalFetch = globalThis.fetch

  beforeEach(() => {
    setActivePinia(createPinia())
    session.clear()
    resetWorkThreadsStateForTest()
    resetProjectsStateForTest()
    resetOrgStateForTest()
    resetNetworkWizardForTest()
  })

  afterEach(() => {
    globalThis.fetch = originalFetch
    session.clear()
    vi.restoreAllMocks()
  })

  it('creates, streams progress/artifacts, archives, and unarchives collapsible Work Threads under group conversations', async () => {
    const createdMode = await createConversationWorkThread('cnv_eng', {
      title: 'Fix payment race condition',
      node_id: 'node_office_1',
      project_id: 'prj_pay',
      executor_kind: 'tinadec_mode',
      mode_slug: 'team',
      text: 'Investigate payment mutex deadlock',
    })
    const createdCli = await createConversationWorkThread('cnv_eng', {
      title: 'Claude Code PR audit',
      node_id: 'node_hand_1',
      project_id: 'prj_pay',
      executor_kind: 'external_cli',
      external_agent_id: 'claude_code',
      text: 'Audit PR #142',
    })

    expect(activeThreadsForConversation('cnv_eng')).toHaveLength(2)
    expect(archivedThreadsForConversation('cnv_eng')).toHaveLength(0)
    expect(formatExecutorBadge(createdMode.thread)).toBe('Team')
    expect(formatExecutorBadge(createdCli.thread)).toBe('claude code')

    // Stream live progress tree, delta, and artifact over node bus
    handleNodeBusRealtimeEvent(NodeBusFrame.SessionProgress, {
      dispatch_id: createdMode.dispatch_id,
      thread_id: createdMode.thread.thread_id,
      kind: 'task_graph',
      payload: {
        tasks: [
          { id: 't1', title: 'Inspect mutex lock order', status: 'completed', workerName: 'Scout' },
          { id: 't2', title: 'Write race unit test', status: 'running', workerName: 'Coder' },
        ],
      },
    })
    handleNodeBusRealtimeEvent(NodeBusFrame.SessionDelta, {
      dispatch_id: createdMode.dispatch_id,
      thread_id: createdMode.thread.thread_id,
      delta: 'Found lock inversion in checkout.go',
    })
    handleNodeBusRealtimeEvent(NodeBusFrame.SessionArtifact, {
      dispatch_id: createdMode.dispatch_id,
      thread_id: createdMode.thread.thread_id,
      artifact_id: 'art_pr_1',
      kind: 'pr',
      title: 'PR #201 fix lock order',
      uri_or_blob_id: 'https://cnb.cool/org/pay/-/pulls/201',
    })

    const rt = threadRuntimeById.value[createdMode.thread.thread_id]
    expect(rt?.subTasks).toHaveLength(2)
    expect(rt?.streamText).toContain('checkout.go')
    expect(rt?.artifacts).toHaveLength(1)

    handleNodeBusRealtimeEvent('office.session_complete', {
      thread_id: createdMode.thread.thread_id, dispatch_id: createdMode.dispatch_id, summary: 'Merged fix',
      artifacts: [{ artifact_id: 'pr2', title: 'Final PR' }],
    })
    expect(threadRuntimeById.value[createdMode.thread.thread_id]?.streamText).toBe('Merged fix')
    expect(threadRuntimeById.value[createdMode.thread.thread_id]?.artifacts[0]?.title).toBe('Final PR')
    handleNodeBusRealtimeEvent('office.session_cancelled', { thread_id: createdCli.thread.thread_id })
    expect(threadRuntimeById.value[createdCli.thread.thread_id]?.cancelled).toBe(true)
    expect(activeThreadsForConversation('cnv_eng').find(t => t.thread_id === createdCli.thread.thread_id)?.status).not.toBe('running')

    // 1-click Archive moves thread out of active list into archived list
    const archived = await archiveConversationWorkThread('cnv_eng', createdMode.thread.thread_id)
    expect(archived?.archived).toBe(true)
    expect(activeThreadsForConversation('cnv_eng')).toHaveLength(1)
    expect(archivedThreadsForConversation('cnv_eng')).toHaveLength(1)

    // 1-click Unarchive restores it to active list
    const restored = await unarchiveConversationWorkThread('cnv_eng', createdMode.thread.thread_id)
    expect(restored?.archived).toBe(false)
    expect(activeThreadsForConversation('cnv_eng')).toHaveLength(2)
    expect(archivedThreadsForConversation('cnv_eng')).toHaveLength(0)

    // Live node.manifest_sync populates modes & external CLIs
    handleNodeBusRealtimeEvent(NodeBusFrame.NodeManifestSync, {
      node_id: 'node_hand_1',
      modes: [
        {
          node_id: 'node_hand_1',
          mode_version_id: 'mv_team',
          space_id: 'spc_1',
          slug: 'team',
          display_name: 'Team Mode',
          runtime_policy: 'default',
          capabilities: ['code'],
          updated_at: 1000,
        },
      ],
      external_agents: [
        {
          node_id: 'node_hand_1',
          agent_id: 'codex',
          space_id: 'spc_1',
          adapter_kind: 'cli_stdio',
          display_name: 'Codex CLI',
          version: '0.9',
          capabilities: ['edit'],
          available: true,
          updated_at: 1000,
        },
      ],
    })
    expect(catalogModes.value).toHaveLength(1)
    expect(catalogExternalAgents.value[0]?.agent_id).toBe('codex')
  })

  it('handles all 7 Unified Interaction Gate kinds with anti-TOCTOU nonce & idempotency_key', async () => {
    expect(InteractionGateKindValues).toEqual([
      'tool_approval',
      'diff_approval',
      'plan_confirm',
      'spec_confirm',
      'supervision_review',
      'browser_handoff',
      'agent_question',
    ])

    session.saveAuth('tok_gate', 'ref_gate', 'usr_me')
    for (const [idx, kind] of InteractionGateKindValues.entries()) {
      handleNodeBusRealtimeEvent(NodeBusFrame.InteractionGateRequested, {
        gate_id: `gat_${kind}`,
        space_id: 'spc_1',
        conversation_id: 'cnv_eng',
        thread_id: 'wth_1',
        dispatch_id: 'dsp_1',
        node_id: 'node_1',
        gate_kind: kind,
        title: `Gate ${idx + 1}: ${kind}`,
        nonce: `nonce_${kind}`,
        expires_at: Date.now() + 120_000,
        payload: kind === 'agent_question' ? { question: 'Which DB?', choices: ['SQLite', 'Postgres'] } : {},
      })
    }

    expect(gatesForConversation('cnv_eng', 'wth_1')).toHaveLength(7)

    // Verify authenticated REST POST sends nonce + idempotency_key to /api/v1/office-bridge/gates/{gateId}/decide
    let capturedBody: { nonce?: string; idempotency_key?: string } = {}
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      expect(url).toContain('/api/v1/office-bridge/gates/gat_agent_question/decide')
      expect(init?.method).toBe('POST')
      capturedBody = JSON.parse(String(init?.body ?? '{}')) as { nonce?: string; idempotency_key?: string }
      const decidedGate: InteractionGateDto = {
        ...interactionGates.value.find((g) => g.gate_id === 'gat_agent_question')!,
        decision: 'answered',
        decision_payload_json: { answer: 'Postgres' },
        decided_at: Date.now(),
      }
      return new Response(
        JSON.stringify({ ok: true, already_decided: false, notified_node: true, gate: decidedGate }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    }) as unknown as typeof fetch

    const res = await decideInteractionGate('gat_agent_question', {
      decision: 'answered',
      nonce: 'nonce_agent_question',
      decisionPayload: { answer: 'Postgres' },
    })
    expect(res.ok).toBe(true)
    expect(capturedBody.nonce).toBe('nonce_agent_question')
    expect(typeof capturedBody.idempotency_key).toBe('string')
    expect(interactionGates.value.find((g) => g.gate_id === 'gat_agent_question')?.decision).toBe('answered')
  })

  it('does not reopen a gate after a conflicting decision or expiry, even on event replay', async () => {
    session.saveAuth('tok_gate', 'ref_gate', 'usr_me')
    for (const [code, status] of [['interaction_gate_expired', 410], ['interaction_gate_already_decided', 409]] as const) {
      const gate = { gate_id: code, space_id: 'spc_1', conversation_id: 'cnv_eng', nonce: 'nonce', decision: 'pending' }
      handleNodeBusRealtimeEvent(NodeBusFrame.InteractionGateRequested, gate)
      globalThis.fetch = vi.fn(async () => Response.json({ code }, { status })) as unknown as typeof fetch
      await expect(decideInteractionGate(code, { decision: 'approved', nonce: gate.nonce })).rejects.toMatchObject({ code })
      handleNodeBusRealtimeEvent(NodeBusFrame.InteractionGateRequested, gate)
      const current = interactionGates.value.find((item) => item.gate_id === code)
      if (status === 410) expect(current?.decision).toBe('expired')
      else expect(current).toBeUndefined()
    }
  })

  it('manages first-class Projects, CNB (cnb.cool) & GitHub SCM bindings, Autopilot rules and Squads', async () => {
    const project = await createProject({
      space_id: 'spc_1',
      slug: 'tinadec-core',
      name: 'Tinadec Core',
      default_mode_slug: 'team',
    })
    expect(projects.value).toHaveLength(1)
    expect(activeProjectId.value).toBe(project.id)

    expect(scmProviderLabel('cnb')).toBe('CNB')
    expect(defaultBaseUrlForScmProvider('cnb')).toBe('https://cnb.cool')

    const cnbBind = await createProjectScmBinding(project.id, {
      provider: 'cnb',
      base_url: 'https://cnb.cool',
      repo_full_name: 'tinadec/platform/denv-server',
      access_token: 'secret_cnb_tok',
    })
    expect(cnbBind.binding.provider).toBe('cnb')
    expect(cnbBind.binding.repo_full_name).toBe('tinadec/platform/denv-server')
    expect(cnbBind.webhook_url).toContain('/api/v1/webhooks/scm/cnb/')
    expect(scmBindingsByProjectId.value[project.id]).toHaveLength(1)

    const rule = await createProjectAutopilotRule(project.id, {
      name: 'Auto-fix CI failures',
      trigger_kind: 'scm_ci_failed',
      trigger_config_json: { branch: 'main' },
      target_mode_slug: 'correction',
    })
    expect(allAutopilotRules.value).toHaveLength(1)
    expect(rule.enabled).toBe(true)

    const toggled = await toggleProjectAutopilotRule(project.id, rule.id, false)
    expect(toggled?.enabled).toBe(false)

    const squad = createProjectSquad(project.id, {
      name: 'Release Squad',
      members: [
        { id: 'usr_me', name: 'Lead', role: 'human' },
        { id: 'cli_codex', name: 'Codex CLI', role: 'external_cli' },
      ],
    })
    expect(projectSquadsByProjectId.value[project.id]?.[0]?.id).toBe(squad.id)
  })

  it('configures goal-oriented Network Setup Wizard (Tailscale / Cloudflare / Dual) & workspace 4-anchor navigation', async () => {
    const workspace = useWorkspaceStore()
    workspace.openCanvasView('brd_team_1')
    expect(workspace.mainView).toBe('canvas')
    expect(workspace.activeCanvasBoardId).toBe('brd_team_1')

    workspace.openAutomationView()
    expect(workspace.mainView).toBe('automation')

    workspace.openWorkThreadInChat('cnv_eng', 'wth_42')
    expect(workspace.mainView).toBe('chat')
    expect(activeWorkThreadId.value).toBe('wth_42')

    setNetworkWizardMode('tailscale')
    expect(networkWizardConfig.value.mode).toBe('tailscale')
    expect(recommendedTransportOrder('tailscale')).toEqual(['lan', 'tailscale', 'ice', 'relay'])

    setNetworkWizardMode('cloudflare')
    expect(networkWizardConfig.value.mode).toBe('cloudflare')

    setNetworkWizardMode('dual')
    expect(networkWizardConfig.value.transportPriority).toEqual(['lan', 'tailscale', 'ice', 'relay'])

    const applied = await applyNetworkWizardConfig()
    expect(applied.ok).toBe(true)
  })

  it('verifies all refactored components satisfy UI contracts, 4-anchor nav, 5-view workbench, and zero native <select>', () => {
    const componentsDir = path.resolve(import.meta.dirname, '../components')
    const files = [
      'ConvList.vue',
      'MainStage.vue',
      'WorkCenterView.vue',
      'WorkItemDetailPanel.vue',
      'InteractionGateCard.vue',
      'WorkThreadLivePanel.vue',
      'ComposerDispatchCapsule.vue',
      'ProjectSidebarPanel.vue',
      'ProjectPrCiFlowView.vue',
      'ProjectKnowledgeAssetsView.vue',
      'CompanionPolicyConfigPanel.vue',
      'OrgGovernanceView.vue',
      'CanvasWorkspaceView.vue',
      'AutomationNodesView.vue',
      'NetworkSetupWizard.vue',
    ]

    for (const file of files) {
      const src = readFileSync(path.join(componentsDir, file), 'utf8')
      expect(src, `${file} must have zero native <select>`).not.toMatch(/<select[\s>]/i)
      expect(src, `${file} must not use undefined --text-success`).not.toContain('--text-success')
      expect(src, `${file} must not leak ?token=`).not.toContain('?token=')
      expect(src, `${file} must not use legacy teal`).not.toMatch(/#1f6f68|#2ec4b6/i)
    }

    const convSrc = readFileSync(path.join(componentsDir, 'ConvList.vue'), 'utf8')
    expect(convSrc).toContain('subnav-4-anchors')
    expect(convSrc).toContain('subnav-anchor-chat')
    expect(convSrc).toContain('work-center-entry')
    expect(convSrc).toContain('subnav-anchor-canvas')
    expect(convSrc).toContain('subnav-anchor-automation')
    expect(convSrc).toContain('conv-work-threads-')
    expect(convSrc).toContain('work-thread-archive-')
    expect(convSrc).toContain('work-thread-unarchive-')

    const workSrc = readFileSync(path.join(componentsDir, 'WorkCenterView.vue'), 'utf8')
    expect(workSrc).toContain('work-tab-kanban')
    expect(workSrc).toContain('work-tab-table')
    expect(workSrc).toContain('work-tab-gantt')
    expect(workSrc).toContain('work-tab-pr-ci')
    expect(workSrc).toContain('work-tab-canvas')
    expect(workSrc).toContain('SpatialCanvasBoard')

    const detailSrc = readFileSync(path.join(componentsDir, 'WorkItemDetailPanel.vue'), 'utf8')
    expect(detailSrc).toContain('work-detail-delivery-bar')
    expect(detailSrc).toContain('work-detail-linked-thread')
    expect(detailSrc).toContain('work-detail-acceptance-gate')
    expect(detailSrc).toContain('work-detail-comment-stream')
    expect(detailSrc).toContain('work-detail-preview-link')
    expect(detailSrc).toContain('work-detail-wakeups')
    expect(detailSrc).toContain('work-detail-context-pack')
  })

  it('supports Doc 07 Knowledge Cards, Project Assets, Persisted Squads, Issue Wakeups, Context Pack, Digest, and Acceptance Loop', async () => {
    const project = await createProject({
      space_id: 'spc_doc07',
      slug: 'doc07-ui',
      name: 'Doc07 UI',
      governance_mode: 'structured',
      require_spec_review: true,
    })
    expect(project.governance_mode).toBe('structured')
    expect(project.require_spec_review).toBe(true)

    const card = await createProjectKnowledgeCard(project.id, {
      kind: 'repo_wiki',
      title: 'Frontend UI Contract',
      content_md: 'Use UiSelectField instead of native select.',
      auto_inject: true,
    })
    expect(knowledgeCardsByProjectId.value[project.id]?.[0]?.id).toBe(card.id)

    const asset = await createProjectAsset(project.id, {
      kind: 'preview',
      title: 'Staging Preview',
      uri_or_blob_id: 'https://preview.tinadec.dev/pr-7',
    })
    expect(assetsByProjectId.value[project.id]?.[0]?.id).toBe(asset.id)

    const squad = await createPersistedProjectSquad(project.id, {
      name: 'PM Assistant Squad',
      role_kind: 'project_assistant',
      leader_id: 'agt_pm',
      member_refs: ['usr_me'],
      invoke_scope: 'authorized_teammates',
    })
    expect(persistedSquadsByProjectId.value[project.id]?.[0]?.id).toBe(squad.id)

    workItems.value = [
      {
        id: 'wrk_doc07_1',
        channel_id: 'chn_local',
        project_id: project.id,
        title: 'Ship Doc 07 UI',
        description_md: 'Verify acceptance loop and context pack',
        status: 'in_review',
        priority: 'high',
        progress_pct: 90,
        labels: [],
        board_order: 0,
        issue_kind: 'story',
        linked_thread_id: 'wth_doc07_ui',
        preview_url: 'https://preview.tinadec.dev/pr-7',
        acceptance_status: 'pending',
        created_by: 'usr_me',
        created_at: Date.now(),
        updated_at: Date.now(),
      },
    ]

    const wakeup = await createWorkItemWakeup('wrk_doc07_1', {
      trigger_kind: 'ci_finished',
      prompt_md: 'Report CI outcome in thread',
    })
    expect(wakeupsByWorkItemId.value['wrk_doc07_1']?.[0]?.id).toBe(wakeup.id)
    await cancelWorkItemWakeup('wrk_doc07_1', wakeup.id)
    expect(wakeupsByWorkItemId.value['wrk_doc07_1']?.[0]?.status).toBe('cancelled')

    const pack = await loadWorkItemContextPack('wrk_doc07_1')
    expect(pack?.require_spec_review).toBe(true)
    expect(pack?.knowledge_cards).toHaveLength(1)

    const digest = await loadProjectAssistantDigest(project.id)
    expect(digest?.pending_acceptance_count).toBe(1)
    expect(assistantDigestByProjectId.value[project.id]?.total_items).toBe(1)

    const trackers = await loadIssueTrackerConnectors()
    expect(trackers.map((t) => t.id)).toContain('jira')
    expect(trackers.map((t) => t.id)).toContain('linear')

    const rej = await submitWorkItemAcceptance('wrk_doc07_1', {
      decision: 'changes_requested',
      comment_md: 'Adjust spacing',
    })
    expect(rej.item.status).toBe('in_progress')
    expect(rej.rerun_dispatch_id).toBeTruthy()

    const app = await submitWorkItemAcceptance('wrk_doc07_1', {
      decision: 'approved',
      auto_archive_thread: true,
    })
    expect(app.item.status).toBe('done')
    expect(app.archived_thread_id).toBe('wth_doc07_ui')
  })

  it('supports Doc 08 3-Tier Companion Config (Presets + NL Diff Compile/Apply), Repo Wiki Bootstrap, Squad Dispatch & Digest Post', async () => {
    const project = await createProject({
      space_id: 'spc_doc08',
      slug: 'doc08-ui',
      name: 'Doc08 UI',
    })

    // Tier 1 Preset: Project Shared Assistant
    const pol = await upsertCompanionPolicy('cmp_shared_1', {
      project_id: project.id,
      display_name: 'Project Steward',
      preset_kind: 'project_shared_assistant',
    })
    expect(pol.ownership_kind).toBe('project_shared')
    expect(pol.memory_policy).toBe('bidirectional_project_sync')
    expect(companionPolicies.value[0]?.companion_id).toBe('cmp_shared_1')

    // Tier 2 NL Agent Config Compile -> Diff -> Confirm Apply
    const plan = await compileAgentConfig({
      project_id: project.id,
      companion_id: 'cmp_shared_1',
      instruction_text: 'Enable ArtEx autonomous mode, structured governance, and CI failure alerts',
    })
    expect(plan.diffs.length).toBeGreaterThanOrEqual(2)
    expect(lastCompiledConfigPlan.value?.plan_id).toBe(plan.plan_id)

    const applied = await applyAgentConfig({
      plan_id: plan.plan_id,
      companion_id: plan.companion_id,
      project_id: plan.project_id,
      compiled_companion_policy: plan.compiled_companion_policy,
      compiled_project_patch: plan.compiled_project_patch,
      compiled_assistant_config: plan.compiled_assistant_config,
    })
    expect(applied.ok).toBe(true)
    expect(lastCompiledConfigPlan.value).toBeNull()

    // Live Repo Wiki Bootstrap + Squad Dispatch + Digest Post
    const wiki = await bootstrapProjectRepoWiki(project.id)
    expect(wiki.dispatched_live).toBe(true)

    const sq = await createPersistedProjectSquad(project.id, {
      name: 'ArtEx Squad',
      leader_id: 'cmp_shared_1',
      member_refs: ['cli_codex'],
    })
    const sqDisp = await triggerProjectSquadDispatch(project.id, sq.id, {
      prompt_md: 'Explore and fix build flake',
    })
    expect(sqDisp.dispatched_live).toBe(true)
    expect(sqDisp.leader_id).toBe('cmp_shared_1')

    const posted = await postProjectAssistantDigest(project.id)
    expect(posted.posted).toBe(true)
  })

  it('supports Doc 09 Department Hierarchy Tree, Multi-Dept Membership, Delegated Admin Roles, Permission Schemes & NL Org Delegation', async () => {
    const eng = await createOrgDepartment({ name: '研发中心', slug: 'engineering' })
    const backend = await createOrgDepartment({ parent_id: eng.id, name: '后端组', slug: 'backend' })
    expect(departments.value).toHaveLength(2)
    expect(departmentTreeRows.value.map((r) => [r.dept.name, r.depth])).toEqual([
      ['研发中心', 0],
      ['后端组', 1],
    ])

    const updatedEng = await assignDepartmentMember(eng.id, {
      user_id: 'usr_alice',
      role: 'head',
      is_primary: true,
      title: 'VP Engineering',
    })
    expect(updatedEng?.head_user_ids).toEqual(['usr_alice'])

    const role = await createDelegatedRole({
      name: '研发中心分级管理员',
      capabilities: ['dept.manage_members', 'dept.manage_projects', 'dept.delegate_permissions'],
      scope_department_ids: [eng.id],
      include_sub_departments: true,
      member_user_ids: ['usr_alice'],
    })
    expect(delegatedRoles.value[0]?.id).toBe(role.id)

    const schemes = await loadPermissionSchemes()
    expect(schemes.length).toBeGreaterThanOrEqual(3)
    expect(permissionSchemes.value.some((s) => s.key === 'confidential_dept')).toBe(true)

    const nlPlan = await compileOrgDelegation({
      instruction: '把后端组设为机密部门，并下放成员管理和项目管理权限',
    })
    expect(nlPlan.proposed_role?.scope_department_ids).toContain(backend.id)
    expect(nlPlan.confidential_department_ids).toContain(backend.id)

    const applied = await applyOrgDelegation({
      plan_id: nlPlan.plan_id,
      proposed_role: nlPlan.proposed_role,
      confidential_department_ids: nlPlan.confidential_department_ids,
    })
    expect(applied.ok).toBe(true)
    expect(departments.value.find((d) => d.id === backend.id)?.visibility_mode).toBe('confidential')
  })
})
