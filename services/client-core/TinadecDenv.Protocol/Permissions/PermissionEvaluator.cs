using System.Text.Json;
using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Protocol.Permissions;

public static class RolePermissionBranches
{
    public const string SpaceAdmin = "space_admin";
    public const string ChatAccess = "chat_access";
    public const string WorkScm = "work_scm";
    public const string AgentDevice = "agent_device";

    public static readonly IReadOnlyList<string> AllBranches =
    [
        SpaceAdmin,
        ChatAccess,
        WorkScm,
        AgentDevice,
    ];
}

public static class PermissionActions
{
    // Wildcard
    public const string Wildcard = "*";

    // space_admin
    public const string ManageChannel = "manage_channel";
    public const string TransferOwnership = "transfer_ownership";
    public const string DeleteChannel = "delete_channel";
    public const string ManageRoles = "manage_roles";
    public const string InviteMembers = "invite_members";
    public const string ManageGuests = "manage_guests";
    public const string ManageConnectors = "manage_connectors";
    public const string ManageBilling = "manage_billing";

    // chat_access
    public const string ViewConversation = "view_conversation";
    public const string SendMessage = "send_message";
    public const string ManageThreads = "manage_threads";
    public const string UploadAttachment = "upload_attachment";
    public const string RecallAnyMessage = "recall_any_message";

    // work_scm
    public const string ViewWork = "view_work";
    public const string CreateWorkItem = "create_work_item";
    public const string EditWorkItem = "edit_work_item";
    public const string DeleteWorkItem = "delete_work_item";
    public const string ManageMilestones = "manage_milestones";
    public const string ManageScm = "manage_scm";
    public const string ApproveTask = "approve_task";

    // agent_device
    public const string ViewAgents = "view_agents";
    public const string InvokeAgent = "invoke_agent";
    public const string ManageAgents = "manage_agents";
    public const string ManageDevices = "manage_devices";
    public const string RunTest = "run_test";
    public const string EditCode = "edit_code";
    public const string GitPush = "git_push";
    public const string DeleteFiles = "delete_files";
}

public sealed record PermissionContext
{
    public required string UserId { get; init; }
    public required string BaseRole { get; init; }
    public IReadOnlyList<RoleTagDto> AssignedRoleTags { get; init; } = Array.Empty<RoleTagDto>();
    public GuestVisibilityDto? GuestVisibility { get; init; }
    public IReadOnlyList<AgentProfileDto> AgentProfiles { get; init; } = Array.Empty<AgentProfileDto>();
    public IReadOnlyList<PermissionGrantDto> PermissionGrants { get; init; } = Array.Empty<PermissionGrantDto>();
    public string? CallerAgentId { get; init; }
}

public sealed record PermissionEvalResult(
    bool Allowed,
    bool RequiresApproval,
    string? ApprovalTarget,
    string Reason)
{
    public static PermissionEvalResult Allow(string reason = "allowed") =>
        new(true, false, null, reason);

    public static PermissionEvalResult AllowWithApproval(string approvalTarget, string reason) =>
        new(true, true, approvalTarget, reason);

    public static PermissionEvalResult Deny(string reason) =>
        new(false, false, null, reason);
}

/// <summary>
/// Deterministic, zero-reflection RBAC + 4-branch RoleTag + Guest zero-visibility +
/// AgentProfile/PermissionGrant evaluator.
/// </summary>
public static class PermissionEvaluator
{
    public static PermissionEvalResult EvaluateConversationAccess(
        PermissionContext ctx,
        string conversationId,
        string visibility,
        string action)
    {
        ArgumentNullException.ThrowIfNull(ctx);
        ArgumentException.ThrowIfNullOrEmpty(conversationId);
        ArgumentException.ThrowIfNullOrEmpty(action);

        return EvaluateResource(
            ctx,
            RolePermissionBranches.ChatAccess,
            PermissionResourceKindValues.Conversation,
            conversationId,
            action,
            conversationVisibility: visibility);
    }

    public static PermissionEvalResult EvaluateWorkItemAccess(
        PermissionContext ctx,
        string workItemId,
        string? milestoneId,
        string action)
    {
        ArgumentNullException.ThrowIfNull(ctx);
        ArgumentException.ThrowIfNullOrEmpty(workItemId);
        ArgumentException.ThrowIfNullOrEmpty(action);

        return EvaluateResource(
            ctx,
            RolePermissionBranches.WorkScm,
            PermissionResourceKindValues.WorkItem,
            workItemId,
            action,
            milestoneId: milestoneId);
    }

    public static PermissionEvalResult EvaluateMilestoneAccess(
        PermissionContext ctx,
        string milestoneId,
        string action)
    {
        ArgumentNullException.ThrowIfNull(ctx);
        ArgumentException.ThrowIfNullOrEmpty(milestoneId);
        ArgumentException.ThrowIfNullOrEmpty(action);

        return EvaluateResource(
            ctx,
            RolePermissionBranches.WorkScm,
            PermissionResourceKindValues.Milestone,
            milestoneId,
            action);
    }

    public static PermissionEvalResult EvaluateResource(
        PermissionContext ctx,
        string branch,
        string resourceKind,
        string resourceId,
        string action,
        string? conversationVisibility = null,
        string? milestoneId = null)
    {
        ArgumentNullException.ThrowIfNull(ctx);
        ArgumentException.ThrowIfNullOrEmpty(branch);
        ArgumentException.ThrowIfNullOrEmpty(resourceKind);
        ArgumentException.ThrowIfNullOrEmpty(resourceId);
        ArgumentException.ThrowIfNullOrEmpty(action);

        if (!BaseRoleValues.IsValid(ctx.BaseRole))
        {
            return PermissionEvalResult.Deny($"invalid_base_role:{ctx.BaseRole}");
        }

        if (string.Equals(resourceKind, PermissionResourceKindValues.Agent, StringComparison.Ordinal))
        {
            return EvaluateAgentExecution(ctx, resourceId, action);
        }

        // 1. Owner: full permission
        if (string.Equals(ctx.BaseRole, BaseRoleValues.Owner, StringComparison.Ordinal))
        {
            return PermissionEvalResult.Allow("base_role:owner");
        }

        // 2. Admin: full except owner-only transfer/delete
        if (string.Equals(ctx.BaseRole, BaseRoleValues.Admin, StringComparison.Ordinal))
        {
            if (string.Equals(action, PermissionActions.TransferOwnership, StringComparison.Ordinal) ||
                string.Equals(action, PermissionActions.DeleteChannel, StringComparison.Ordinal))
            {
                return PermissionEvalResult.Deny("admin_cannot_perform_owner_only_action");
            }

            return PermissionEvalResult.Allow("base_role:admin");
        }

        // 3. Guest: strict zero-visibility whitelist (RoleTags cannot bypass guest isolation!)
        if (string.Equals(ctx.BaseRole, BaseRoleValues.Guest, StringComparison.Ordinal))
        {
            return EvaluateGuestResource(ctx, branch, resourceKind, resourceId, action, milestoneId);
        }

        // 4. Member: explicit grant deny check first, then grants, RoleTags, and baseline member rules
        var grantResult = EvaluateGrants(ctx, resourceKind, resourceId, action, defaultApprovalTarget: ApprovalTargetValues.Owner);
        if (grantResult is not null)
        {
            return grantResult;
        }

        if (HasRoleTagAction(ctx.AssignedRoleTags, branch, action))
        {
            return PermissionEvalResult.Allow($"role_tag:{branch}:{action}");
        }

        if (IsBaselineMemberAllowed(branch, resourceKind, action, conversationVisibility))
        {
            return PermissionEvalResult.Allow($"base_role:member:{action}");
        }

        return PermissionEvalResult.Deny($"member_missing_permission:{branch}:{action}");
    }

    public static PermissionEvalResult EvaluateAgentExecution(
        PermissionContext ctx,
        string agentId,
        string action,
        string? secondaryResourceKind = null,
        string? secondaryResourceId = null)
    {
        ArgumentNullException.ThrowIfNull(ctx);
        ArgumentException.ThrowIfNullOrEmpty(agentId);
        ArgumentException.ThrowIfNullOrEmpty(action);

        if (!BaseRoleValues.IsValid(ctx.BaseRole))
        {
            return PermissionEvalResult.Deny($"invalid_base_role:{ctx.BaseRole}");
        }

        var agent = ctx.AgentProfiles.FirstOrDefault(a => string.Equals(a.Id, agentId, StringComparison.Ordinal));
        if (agent is null)
        {
            return PermissionEvalResult.Deny($"agent_not_found:{agentId}");
        }

        if (!string.Equals(agent.State, AgentStateValues.Active, StringComparison.Ordinal))
        {
            return PermissionEvalResult.Deny($"agent_disabled:{agentId}");
        }

        // Agent owner always has full access to their active agent
        if (string.Equals(ctx.UserId, agent.OwnerUserId, StringComparison.Ordinal))
        {
            return PermissionEvalResult.Allow("agent_owner");
        }

        // Channel owner/admin also have control (subject to active state checked above)
        if (string.Equals(ctx.BaseRole, BaseRoleValues.Owner, StringComparison.Ordinal) ||
            string.Equals(ctx.BaseRole, BaseRoleValues.Admin, StringComparison.Ordinal))
        {
            return PermissionEvalResult.Allow($"base_role:{ctx.BaseRole}");
        }

        // Guest: zero-visibility unless explicitly granted via PermissionSubjectKind.User
        if (string.Equals(ctx.BaseRole, BaseRoleValues.Guest, StringComparison.Ordinal))
        {
            var guestGrant = EvaluateGrants(
                ctx,
                PermissionResourceKindValues.Agent,
                agentId,
                action,
                defaultApprovalTarget: agent.ApprovalTarget,
                guestUserOnly: true);

            return guestGrant ?? PermissionEvalResult.Deny("guest_zero_visibility:agent");
        }

        // Evaluate explicit grants on agent (and optional secondary resource such as repo_workspace)
        var agentGrant = EvaluateGrants(
            ctx,
            PermissionResourceKindValues.Agent,
            agentId,
            action,
            defaultApprovalTarget: agent.ApprovalTarget);

        PermissionEvalResult? secondaryGrant = null;
        if (secondaryResourceKind is not null && secondaryResourceId is not null)
        {
            secondaryGrant = EvaluateGrants(
                ctx,
                secondaryResourceKind,
                secondaryResourceId,
                action,
                defaultApprovalTarget: agent.ApprovalTarget);
        }

        // Explicit deny on either resource blocks immediately
        if (agentGrant is { Allowed: false })
        {
            return agentGrant;
        }

        if (secondaryGrant is { Allowed: false })
        {
            return secondaryGrant;
        }

        // If either grant requires approval, preserve approval gate
        if (agentGrant is { Allowed: true, RequiresApproval: true })
        {
            return agentGrant;
        }

        if (secondaryGrant is { Allowed: true, RequiresApproval: true })
        {
            return secondaryGrant;
        }

        if (agentGrant is { Allowed: true } || secondaryGrant is { Allowed: true })
        {
            return agentGrant ?? secondaryGrant!;
        }

        // Trusted peer check (human user or calling A2A agent)
        var isTrustedPeer = agent.TrustedPeerIds is not null &&
            (agent.TrustedPeerIds.Contains(ctx.UserId, StringComparer.Ordinal) ||
             (ctx.CallerAgentId is not null && agent.TrustedPeerIds.Contains(ctx.CallerAgentId, StringComparer.Ordinal)));

        if (isTrustedPeer &&
            (string.Equals(action, PermissionActions.ViewAgents, StringComparison.Ordinal) ||
             string.Equals(action, PermissionActions.InvokeAgent, StringComparison.Ordinal)))
        {
            return PermissionEvalResult.Allow("agent_trusted_peer");
        }

        // RoleTag agent_device branch
        if (HasRoleTagAction(ctx.AssignedRoleTags, RolePermissionBranches.AgentDevice, action))
        {
            return PermissionEvalResult.Allow($"role_tag:{RolePermissionBranches.AgentDevice}:{action}");
        }

        // Baseline member: view_agents only
        if (string.Equals(action, PermissionActions.ViewAgents, StringComparison.Ordinal))
        {
            return PermissionEvalResult.Allow("base_role:member:view_agents");
        }

        return PermissionEvalResult.Deny($"agent_permission_denied:{agentId}:{action}");
    }

    private static PermissionEvalResult EvaluateGuestResource(
        PermissionContext ctx,
        string branch,
        string resourceKind,
        string resourceId,
        string action,
        string? milestoneId)
    {
        // Guests may never perform space_admin or manage_* actions
        if (string.Equals(branch, RolePermissionBranches.SpaceAdmin, StringComparison.Ordinal) ||
            string.Equals(action, PermissionActions.DeleteWorkItem, StringComparison.Ordinal) ||
            string.Equals(action, PermissionActions.ManageMilestones, StringComparison.Ordinal) ||
            string.Equals(action, PermissionActions.ManageScm, StringComparison.Ordinal))
        {
            return PermissionEvalResult.Deny("guest_admin_action_forbidden");
        }

        // Explicit user-level grant on the resource
        var userGrant = EvaluateGrants(
            ctx,
            resourceKind,
            resourceId,
            action,
            defaultApprovalTarget: ApprovalTargetValues.Owner,
            guestUserOnly: true);

        if (userGrant is not null)
        {
            return userGrant;
        }

        var vis = ctx.GuestVisibility;
        if (vis is null)
        {
            return PermissionEvalResult.Deny("guest_zero_visibility:no_whitelist");
        }

        if (string.Equals(resourceKind, PermissionResourceKindValues.Conversation, StringComparison.Ordinal))
        {
            if (vis.ConversationIds.Contains(resourceId, StringComparer.Ordinal) &&
                (string.Equals(action, PermissionActions.ViewConversation, StringComparison.Ordinal) ||
                 string.Equals(action, PermissionActions.SendMessage, StringComparison.Ordinal)))
            {
                return PermissionEvalResult.Allow("guest_whitelisted_conversation");
            }

            return PermissionEvalResult.Deny($"guest_zero_visibility:conversation:{resourceId}");
        }

        if (string.Equals(resourceKind, PermissionResourceKindValues.WorkItem, StringComparison.Ordinal))
        {
            var isWhitelisted = vis.WorkItemIds.Contains(resourceId, StringComparer.Ordinal) ||
                                (milestoneId is not null && vis.MilestoneIds.Contains(milestoneId, StringComparer.Ordinal));
            if (isWhitelisted && string.Equals(action, PermissionActions.ViewWork, StringComparison.Ordinal))
            {
                return PermissionEvalResult.Allow("guest_whitelisted_work_item");
            }

            return PermissionEvalResult.Deny($"guest_zero_visibility:work_item:{resourceId}");
        }

        if (string.Equals(resourceKind, PermissionResourceKindValues.Milestone, StringComparison.Ordinal))
        {
            if (vis.MilestoneIds.Contains(resourceId, StringComparer.Ordinal) &&
                string.Equals(action, PermissionActions.ViewWork, StringComparison.Ordinal))
            {
                return PermissionEvalResult.Allow("guest_whitelisted_milestone");
            }

            return PermissionEvalResult.Deny($"guest_zero_visibility:milestone:{resourceId}");
        }

        return PermissionEvalResult.Deny($"guest_zero_visibility:{resourceKind}:{resourceId}");
    }

    private static bool IsBaselineMemberAllowed(
        string branch,
        string resourceKind,
        string action,
        string? conversationVisibility)
    {
        if (string.Equals(branch, RolePermissionBranches.ChatAccess, StringComparison.Ordinal))
        {
            if (string.Equals(action, PermissionActions.ViewConversation, StringComparison.Ordinal))
            {
                return string.Equals(conversationVisibility, ConversationVisibilityValues.Members, StringComparison.Ordinal) ||
                       conversationVisibility is null;
            }

            return action is PermissionActions.SendMessage
                or PermissionActions.ManageThreads
                or PermissionActions.UploadAttachment;
        }

        if (string.Equals(branch, RolePermissionBranches.WorkScm, StringComparison.Ordinal))
        {
            return action is PermissionActions.ViewWork
                or PermissionActions.CreateWorkItem
                or PermissionActions.EditWorkItem;
        }

        if (string.Equals(branch, RolePermissionBranches.AgentDevice, StringComparison.Ordinal) &&
            string.Equals(resourceKind, PermissionResourceKindValues.Agent, StringComparison.Ordinal))
        {
            return string.Equals(action, PermissionActions.ViewAgents, StringComparison.Ordinal);
        }

        return false;
    }

    private static bool HasRoleTagAction(IReadOnlyList<RoleTagDto> roleTags, string branch, string action)
    {
        foreach (var tag in roleTags)
        {
            var branchActions = branch switch
            {
                RolePermissionBranches.SpaceAdmin => tag.Permissions.SpaceAdmin,
                RolePermissionBranches.ChatAccess => tag.Permissions.ChatAccess,
                RolePermissionBranches.WorkScm => tag.Permissions.WorkScm,
                RolePermissionBranches.AgentDevice => tag.Permissions.AgentDevice,
                _ => Array.Empty<string>(),
            };

            if (MatchesActionList(branchActions, action))
            {
                return true;
            }
        }

        return false;
    }

    private static PermissionEvalResult? EvaluateGrants(
        PermissionContext ctx,
        string resourceKind,
        string resourceId,
        string action,
        string defaultApprovalTarget,
        bool guestUserOnly = false)
    {
        PermissionEvalResult? allowedMatch = null;
        PermissionEvalResult? bestApproval = null;

        foreach (var grant in ctx.PermissionGrants)
        {
            if (!string.Equals(grant.ResourceKind, resourceKind, StringComparison.Ordinal))
            {
                continue;
            }

            if (!string.Equals(grant.ResourceId, resourceId, StringComparison.Ordinal) &&
                !string.Equals(grant.ResourceId, PermissionActions.Wildcard, StringComparison.Ordinal))
            {
                continue;
            }

            if (!SubjectMatches(ctx, grant, guestUserOnly))
            {
                continue;
            }

            // Explicit denied_actions constraint overrides everything
            if (ConstraintContainsAction(grant.Constraints, "denied_actions", action))
            {
                return PermissionEvalResult.Deny($"grant_denied_action:{action}");
            }

            if (!MatchesActionList(grant.Actions, action))
            {
                continue;
            }

            if (ConstraintContainsAction(grant.Constraints, "require_owner_approval_on", action))
            {
                bestApproval = PermissionEvalResult.AllowWithApproval(
                    ApprovalTargetValues.Owner,
                    $"grant_requires_owner_approval:{action}");
                continue;
            }

            if (ConstraintContainsAction(grant.Constraints, "require_approval_on", action))
            {
                if (bestApproval is null ||
                    !string.Equals(bestApproval.ApprovalTarget, ApprovalTargetValues.Owner, StringComparison.Ordinal))
                {
                    bestApproval = PermissionEvalResult.AllowWithApproval(
                        defaultApprovalTarget,
                        $"grant_requires_approval:{action}");
                }

                continue;
            }

            allowedMatch ??= PermissionEvalResult.Allow($"grant:{grant.SubjectKind}:{action}");
        }

        return bestApproval ?? allowedMatch;
    }

    private static bool SubjectMatches(PermissionContext ctx, PermissionGrantDto grant, bool guestUserOnly)
    {
        if (string.Equals(grant.SubjectKind, PermissionSubjectKindValues.User, StringComparison.Ordinal))
        {
            return string.Equals(grant.SubjectId, ctx.UserId, StringComparison.Ordinal);
        }

        if (guestUserOnly)
        {
            return false;
        }

        if (string.Equals(grant.SubjectKind, PermissionSubjectKindValues.EveryoneMember, StringComparison.Ordinal))
        {
            return !string.Equals(ctx.BaseRole, BaseRoleValues.Guest, StringComparison.Ordinal);
        }

        if (string.Equals(grant.SubjectKind, PermissionSubjectKindValues.RoleTag, StringComparison.Ordinal))
        {
            return ctx.AssignedRoleTags.Any(t => string.Equals(t.Id, grant.SubjectId, StringComparison.Ordinal));
        }

        if (string.Equals(grant.SubjectKind, PermissionSubjectKindValues.Agent, StringComparison.Ordinal))
        {
            return ctx.CallerAgentId is not null &&
                   string.Equals(grant.SubjectId, ctx.CallerAgentId, StringComparison.Ordinal);
        }

        return false;
    }

    private static bool MatchesActionList(IReadOnlyList<string> actions, string requestedAction)
    {
        for (var i = 0; i < actions.Count; i++)
        {
            var entry = actions[i];
            if (string.Equals(entry, PermissionActions.Wildcard, StringComparison.Ordinal) ||
                string.Equals(entry, requestedAction, StringComparison.Ordinal))
            {
                return true;
            }
        }

        return false;
    }

    private static bool ConstraintContainsAction(
        IReadOnlyDictionary<string, JsonElement> constraints,
        string constraintKey,
        string action)
    {
        if (!constraints.TryGetValue(constraintKey, out var element) ||
            element.ValueKind != JsonValueKind.Array)
        {
            return false;
        }

        foreach (var item in element.EnumerateArray())
        {
            if (item.ValueKind == JsonValueKind.String)
            {
                var str = item.GetString();
                if (string.Equals(str, PermissionActions.Wildcard, StringComparison.Ordinal) ||
                    string.Equals(str, action, StringComparison.Ordinal))
                {
                    return true;
                }
            }
        }

        return false;
    }
}
