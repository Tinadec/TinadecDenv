/**
 * Centralized UI label formatters for domain enums (roles, work items,
 * semantic cards, approvals, invites, and permission groups).
 *
 * Keeps Chinese and English copy consistent across components and eliminates
 * raw snake_case / English enum leaks in Chinese UI.
 */

export function formatRoleLabel(
  role: string | null | undefined,
  isZh: boolean,
  options: { hideMemberDefault?: boolean } = {},
): string {
  const normalized = (role ?? 'member').trim().toLowerCase()
  if (normalized === 'owner') return isZh ? '拥有者' : 'Owner'
  if (normalized === 'admin') return isZh ? '管理员' : 'Admin'
  if (normalized === 'guest') return isZh ? '访客' : 'Guest'
  if (options.hideMemberDefault) return ''
  return isZh ? '成员' : 'Member'
}

export function formatWorkStatusLabel(status: string | null | undefined, isZh: boolean): string {
  const normalized = (status ?? '').trim().toLowerCase()
  switch (normalized) {
    case 'backlog':
      return isZh ? '待规划' : 'Backlog'
    case 'todo':
    case 'open':
      return isZh ? '待办' : 'To do'
    case 'in_progress':
    case 'doing':
      return isZh ? '进行中' : 'In progress'
    case 'in_review':
    case 'review':
      return isZh ? '评审中' : 'In review'
    case 'blocked':
      return isZh ? '受阻' : 'Blocked'
    case 'done':
    case 'completed':
    case 'closed':
      return isZh ? '已完成' : 'Done'
    case 'cancelled':
    case 'canceled':
      return isZh ? '已取消' : 'Cancelled'
    default:
      return normalized ? normalized.replace(/_/g, ' ') : ''
  }
}

export function formatWorkPriorityLabel(priority: string | null | undefined, isZh: boolean): string {
  const normalized = (priority ?? '').trim().toLowerCase()
  switch (normalized) {
    case 'urgent':
    case 'critical':
    case 'p0':
      return isZh ? '紧急' : 'Urgent'
    case 'high':
    case 'p1':
      return isZh ? '高' : 'High'
    case 'medium':
    case 'normal':
    case 'p2':
      return isZh ? '中' : 'Medium'
    case 'low':
    case 'p3':
      return isZh ? '低' : 'Low'
    default:
      return normalized
  }
}

export function formatCardKindLabel(kind: string | null | undefined, isZh: boolean): string {
  const normalized = (kind ?? '').trim().toLowerCase()
  switch (normalized) {
    case 'approval_card':
      return isZh ? '工具审批' : 'Approval'
    case 'work_card':
      return isZh ? '工作项' : 'Work item'
    case 'work_session_card':
    case 'work_session':
      return isZh ? '工作会话' : 'Work session'
    case 'recruitment_card':
    case 'companion_recruitment':
      return isZh ? '伙伴招募' : 'Recruitment'
    case 'ai_meeting_notes':
    case 'meeting_notes':
      return isZh ? 'AI 会议纪要' : 'AI Meeting Notes'
    case 'call_card':
      return isZh ? '通话' : 'Call'
    default:
      return normalized ? normalized.replace(/_/g, ' ') : ''
  }
}

export function formatRiskLevelLabel(risk: string | null | undefined, isZh: boolean): string {
  const normalized = (risk ?? '').trim().toLowerCase()
  switch (normalized) {
    case 'critical':
      return isZh ? '极高风险' : 'Critical'
    case 'high':
      return isZh ? '高风险' : 'High'
    case 'medium':
      return isZh ? '中风险' : 'Medium'
    case 'low':
      return isZh ? '低风险' : 'Low'
    default:
      return normalized
  }
}

export function formatApprovalDecisionLabel(decision: string | null | undefined, isZh: boolean): string {
  const normalized = (decision ?? '').trim().toLowerCase()
  switch (normalized) {
    case 'approved':
      return isZh ? '已批准' : 'Approved'
    case 'rejected':
      return isZh ? '已拒绝' : 'Rejected'
    case 'expired':
      return isZh ? '已过期' : 'Expired'
    case 'pending':
      return isZh ? '待处理' : 'Pending'
    default:
      return normalized
  }
}

export function formatRecruitmentStatusLabel(status: string | null | undefined, isZh: boolean): string {
  const normalized = (status ?? '').trim().toLowerCase()
  switch (normalized) {
    case 'pending_approval':
    case 'pending':
      return isZh ? '待确认' : 'Pending'
    case 'applied':
      return isZh ? '已生效' : 'Applied'
    case 'approved':
      return isZh ? '已同意' : 'Approved'
    case 'rejected':
      return isZh ? '已拒绝' : 'Rejected'
    case 'undone':
      return isZh ? '已撤销' : 'Undone'
    case 'running':
      return isZh ? '进行中' : 'Running'
    case 'completed':
      return isZh ? '已完成' : 'Completed'
    case 'failed':
    case 'error':
      return isZh ? '已失败' : 'Failed'
    default:
      return normalized ? normalized.replace(/_/g, ' ') : ''
  }
}

export function formatInviteStatusLabel(status: string | null | undefined, isZh: boolean): string {
  const normalized = (status ?? '').trim().toLowerCase()
  switch (normalized) {
    case 'active':
      return isZh ? '有效' : 'Active'
    case 'revoked':
      return isZh ? '已作废' : 'Revoked'
    case 'expired':
      return isZh ? '已过期' : 'Expired'
    case 'exhausted':
      return isZh ? '已用完' : 'Exhausted'
    default:
      return normalized
  }
}

export function formatPermGroupLabel(group: string, isZh: boolean): string {
  switch (group) {
    case 'space_admin':
      return isZh ? '空间管理' : 'Space admin'
    case 'chat_access':
      return isZh ? '消息权限' : 'Chat access'
    case 'work_scm':
      return isZh ? '工作与代码' : 'Work & SCM'
    case 'agent_device':
      return isZh ? '智能体设备' : 'Agent & device'
    default:
      return group.replace(/_/g, ' ')
  }
}

export function formatAgentStateLabel(state: string | null | undefined, isZh: boolean): string {
  const normalized = (state ?? '').trim().toLowerCase()
  switch (normalized) {
    case 'online':
    case 'active':
    case 'ready':
      return isZh ? '在线' : 'Online'
    case 'offline':
    case 'disconnected':
      return isZh ? '离线' : 'Offline'
    case 'paused':
      return isZh ? '已暂停' : 'Paused'
    case 'busy':
    case 'running':
      return isZh ? '运行中' : 'Running'
    default:
      return normalized
  }
}
