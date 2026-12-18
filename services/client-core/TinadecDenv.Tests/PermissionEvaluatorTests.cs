using System.Text.Json;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Protocol.Permissions;

namespace TinadecDenv.Tests;

public sealed class PermissionEvaluatorTests
{
    [Fact]
    public void BaseRoles_OwnerAdminMember_FollowPrecedenceRules()
    {
        var ownerCtx = new PermissionContext { UserId = "usr_owner", BaseRole = BaseRoleValues.Owner };
        Assert.True(PermissionEvaluator.EvaluateResource(
            ownerCtx, RolePermissionBranches.SpaceAdmin, PermissionResourceKindValues.Conversation, "cnv_1", PermissionActions.TransferOwnership).Allowed);

        var adminCtx = new PermissionContext { UserId = "usr_admin", BaseRole = BaseRoleValues.Admin };
        Assert.True(PermissionEvaluator.EvaluateResource(
            adminCtx, RolePermissionBranches.SpaceAdmin, PermissionResourceKindValues.Conversation, "cnv_1", PermissionActions.ManageRoles).Allowed);
        Assert.False(PermissionEvaluator.EvaluateResource(
            adminCtx, RolePermissionBranches.SpaceAdmin, PermissionResourceKindValues.Conversation, "cnv_1", PermissionActions.TransferOwnership).Allowed);

        var memberCtx = new PermissionContext { UserId = "usr_member", BaseRole = BaseRoleValues.Member };
        Assert.True(PermissionEvaluator.EvaluateConversationAccess(
            memberCtx, "cnv_1", ConversationVisibilityValues.Members, PermissionActions.ViewConversation).Allowed);
        Assert.False(PermissionEvaluator.EvaluateConversationAccess(
            memberCtx, "cnv_private", ConversationVisibilityValues.Private, PermissionActions.ViewConversation).Allowed);
        Assert.False(PermissionEvaluator.EvaluateResource(
            memberCtx, RolePermissionBranches.SpaceAdmin, PermissionResourceKindValues.Conversation, "cnv_1", PermissionActions.ManageRoles).Allowed);
    }

    [Fact]
    public void RoleTags_FourBranches_GrantSpecificOrWildcardActions()
    {
        var tag = new RoleTagDto
        {
            Id = "rol_ops",
            ChannelId = "chn_1",
            Name = "Release Ops",
            ColorHex = "#10B981",
            Permissions = new RolePermissions
            {
                SpaceAdmin = [PermissionActions.ManageConnectors],
                ChatAccess = [PermissionActions.RecallAnyMessage],
                WorkScm = [PermissionActions.ManageScm],
                AgentDevice = [PermissionActions.Wildcard],
            },
            SortOrder = 1,
            CreatedAt = 1000,
        };

        var ctx = new PermissionContext
        {
            UserId = "usr_m",
            BaseRole = BaseRoleValues.Member,
            AssignedRoleTags = [tag],
            AgentProfiles = [CreateAgent("agt_1", "usr_owner", AgentStateValues.Active)],
        };

        Assert.True(PermissionEvaluator.EvaluateResource(
            ctx, RolePermissionBranches.SpaceAdmin, PermissionResourceKindValues.Conversation, "cnv_1", PermissionActions.ManageConnectors).Allowed);
        Assert.True(PermissionEvaluator.EvaluateResource(
            ctx, RolePermissionBranches.ChatAccess, PermissionResourceKindValues.Conversation, "cnv_1", PermissionActions.RecallAnyMessage).Allowed);
        Assert.True(PermissionEvaluator.EvaluateResource(
            ctx, RolePermissionBranches.WorkScm, PermissionResourceKindValues.WorkItem, "wrk_1", PermissionActions.ManageScm).Allowed);
        Assert.True(PermissionEvaluator.EvaluateAgentExecution(ctx, "agt_1", PermissionActions.RunTest).Allowed);
        Assert.False(PermissionEvaluator.EvaluateResource(
            ctx, RolePermissionBranches.SpaceAdmin, PermissionResourceKindValues.Conversation, "cnv_1", PermissionActions.ManageRoles).Allowed);
    }

    [Fact]
    public void Guest_StrictZeroVisibility_BlocksUnlistedAndIgnoresRoleTags()
    {
        var overlyBroadTag = new RoleTagDto
        {
            Id = "rol_all",
            ChannelId = "chn_1",
            Name = "All",
            ColorHex = "#000000",
            Permissions = new RolePermissions
            {
                SpaceAdmin = [PermissionActions.Wildcard],
                ChatAccess = [PermissionActions.Wildcard],
                WorkScm = [PermissionActions.Wildcard],
                AgentDevice = [PermissionActions.Wildcard],
            },
            SortOrder = 0,
            CreatedAt = 1000,
        };

        var guestCtx = new PermissionContext
        {
            UserId = "usr_guest",
            BaseRole = BaseRoleValues.Guest,
            AssignedRoleTags = [overlyBroadTag],
            GuestVisibility = new GuestVisibilityDto
            {
                UserId = "usr_guest",
                ConversationIds = ["cnv_allowed"],
                WorkItemIds = ["wrk_allowed"],
                MilestoneIds = ["mls_allowed"],
            },
            AgentProfiles = [CreateAgent("agt_1", "usr_owner", AgentStateValues.Active)],
        };

        // Whitelisted conversation/work/milestone allowed
        Assert.True(PermissionEvaluator.EvaluateConversationAccess(
            guestCtx, "cnv_allowed", ConversationVisibilityValues.Members, PermissionActions.ViewConversation).Allowed);
        Assert.True(PermissionEvaluator.EvaluateConversationAccess(
            guestCtx, "cnv_allowed", ConversationVisibilityValues.Members, PermissionActions.SendMessage).Allowed);
        Assert.True(PermissionEvaluator.EvaluateWorkItemAccess(
            guestCtx, "wrk_allowed", null, PermissionActions.ViewWork).Allowed);
        Assert.True(PermissionEvaluator.EvaluateWorkItemAccess(
            guestCtx, "wrk_under_milestone", "mls_allowed", PermissionActions.ViewWork).Allowed);
        Assert.True(PermissionEvaluator.EvaluateMilestoneAccess(
            guestCtx, "mls_allowed", PermissionActions.ViewWork).Allowed);

        // Unlisted conversation (even visibility=="members"), unlisted work item, admin actions, and ungranted agents MUST be denied
        Assert.False(PermissionEvaluator.EvaluateConversationAccess(
            guestCtx, "cnv_hidden", ConversationVisibilityValues.Members, PermissionActions.ViewConversation).Allowed);
        Assert.False(PermissionEvaluator.EvaluateWorkItemAccess(
            guestCtx, "wrk_hidden", null, PermissionActions.ViewWork).Allowed);
        Assert.False(PermissionEvaluator.EvaluateWorkItemAccess(
            guestCtx, "wrk_allowed", null, PermissionActions.EditWorkItem).Allowed);
        Assert.False(PermissionEvaluator.EvaluateResource(
            guestCtx, RolePermissionBranches.SpaceAdmin, PermissionResourceKindValues.Conversation, "cnv_allowed", PermissionActions.ManageChannel).Allowed);
        Assert.False(PermissionEvaluator.EvaluateAgentExecution(
            guestCtx, "agt_1", PermissionActions.InvokeAgent).Allowed);
    }

    [Fact]
    public void AgentGrantsAndConstraints_EnforceRequireOwnerApprovalAndDisabledState()
    {
        using var constraintsDoc = JsonDocument.Parse("""
        {
          "require_owner_approval_on": ["git_push", "delete_files"],
          "denied_actions": ["manage_billing"]
        }
        """);

        var grant = new PermissionGrantDto
        {
            Id = "grt_1",
            SubjectKind = PermissionSubjectKindValues.RoleTag,
            SubjectId = "rol_backend",
            ResourceKind = PermissionResourceKindValues.Agent,
            ResourceId = "agt_dev",
            Actions = [PermissionActions.RunTest, PermissionActions.EditCode, PermissionActions.GitPush, PermissionActions.ManageBilling],
            Constraints = new Dictionary<string, JsonElement>
            {
                ["require_owner_approval_on"] = constraintsDoc.RootElement.GetProperty("require_owner_approval_on").Clone(),
                ["denied_actions"] = constraintsDoc.RootElement.GetProperty("denied_actions").Clone(),
            },
        };

        var backendTag = new RoleTagDto
        {
            Id = "rol_backend",
            ChannelId = "chn_1",
            Name = "Backend",
            ColorHex = "#6366F1",
            Permissions = new RolePermissions { SpaceAdmin = [], ChatAccess = [], WorkScm = [], AgentDevice = [] },
            SortOrder = 1,
            CreatedAt = 1000,
        };

        var activeAgent = CreateAgent("agt_dev", "usr_owner", AgentStateValues.Active, trustedPeers: ["usr_peer"]);
        var memberCtx = new PermissionContext
        {
            UserId = "usr_backend_1",
            BaseRole = BaseRoleValues.Member,
            AssignedRoleTags = [backendTag],
            AgentProfiles = [activeAgent],
            PermissionGrants = [grant],
        };

        // run_test allowed without approval
        var runTest = PermissionEvaluator.EvaluateAgentExecution(memberCtx, "agt_dev", PermissionActions.RunTest);
        Assert.True(runTest.Allowed);
        Assert.False(runTest.RequiresApproval);

        // git_push allowed BUT requires owner approval
        var gitPush = PermissionEvaluator.EvaluateAgentExecution(memberCtx, "agt_dev", PermissionActions.GitPush);
        Assert.True(gitPush.Allowed);
        Assert.True(gitPush.RequiresApproval);
        Assert.Equal(ApprovalTargetValues.Owner, gitPush.ApprovalTarget);

        // denied_actions blocks even if listed in actions
        var denied = PermissionEvaluator.EvaluateAgentExecution(memberCtx, "agt_dev", PermissionActions.ManageBilling);
        Assert.False(denied.Allowed);

        // Trusted peer allowed for invoke_agent
        var peerCtx = new PermissionContext
        {
            UserId = "usr_peer",
            BaseRole = BaseRoleValues.Member,
            AgentProfiles = [activeAgent],
        };
        Assert.True(PermissionEvaluator.EvaluateAgentExecution(peerCtx, "agt_dev", PermissionActions.InvokeAgent).Allowed);

        // Disabled agent blocks everyone including owner
        var disabledOwnerCtx = new PermissionContext
        {
            UserId = "usr_owner",
            BaseRole = BaseRoleValues.Owner,
            AgentProfiles = [CreateAgent("agt_dev", "usr_owner", AgentStateValues.Disabled)],
        };
        Assert.False(PermissionEvaluator.EvaluateAgentExecution(disabledOwnerCtx, "agt_dev", PermissionActions.InvokeAgent).Allowed);
    }

    [Fact]
    public void EvaluateGrants_DeniedActionsOverridesApprovalRegardlessOfOrder()
    {
        using var approvalDoc = JsonDocument.Parse("""{ "require_owner_approval_on": ["git_push"] }""");
        using var denyDoc = JsonDocument.Parse("""{ "denied_actions": ["git_push"] }""");

        var approvalGrant = new PermissionGrantDto
        {
            Id = "grt_approval",
            SubjectKind = PermissionSubjectKindValues.EveryoneMember,
            SubjectId = "everyone_member",
            ResourceKind = PermissionResourceKindValues.Agent,
            ResourceId = "agt_dev",
            Actions = [PermissionActions.Wildcard],
            Constraints = new Dictionary<string, JsonElement>
            {
                ["require_owner_approval_on"] = approvalDoc.RootElement.GetProperty("require_owner_approval_on").Clone(),
            },
        };

        var denyGrant = new PermissionGrantDto
        {
            Id = "grt_deny",
            SubjectKind = PermissionSubjectKindValues.User,
            SubjectId = "usr_member_1",
            ResourceKind = PermissionResourceKindValues.Agent,
            ResourceId = "agt_dev",
            Actions = [PermissionActions.Wildcard],
            Constraints = new Dictionary<string, JsonElement>
            {
                ["denied_actions"] = denyDoc.RootElement.GetProperty("denied_actions").Clone(),
            },
        };

        var agent = CreateAgent("agt_dev", "usr_owner", AgentStateValues.Active);

        var approvalFirst = new PermissionContext
        {
            UserId = "usr_member_1",
            BaseRole = BaseRoleValues.Member,
            AgentProfiles = [agent],
            PermissionGrants = [approvalGrant, denyGrant],
        };
        var denyFirst = approvalFirst with { PermissionGrants = [denyGrant, approvalGrant] };

        var res1 = PermissionEvaluator.EvaluateAgentExecution(approvalFirst, "agt_dev", PermissionActions.GitPush);
        var res2 = PermissionEvaluator.EvaluateAgentExecution(denyFirst, "agt_dev", PermissionActions.GitPush);

        Assert.False(res1.Allowed);
        Assert.False(res2.Allowed);
        Assert.Equal("grant_denied_action:git_push", res1.Reason);
        Assert.Equal("grant_denied_action:git_push", res2.Reason);
    }

    [Fact]
    public void EvaluateGrants_OwnerApprovalTakesPrecedenceOverRequesterApprovalAndPlainAllowRegardlessOfOrder()
    {
        using var reqDoc = JsonDocument.Parse("""{ "require_approval_on": ["git_push"] }""");
        using var ownerDoc = JsonDocument.Parse("""{ "require_owner_approval_on": ["git_push"] }""");

        var requesterGrant = new PermissionGrantDto
        {
            Id = "grt_req",
            SubjectKind = PermissionSubjectKindValues.EveryoneMember,
            SubjectId = "everyone_member",
            ResourceKind = PermissionResourceKindValues.Agent,
            ResourceId = "agt_dev",
            Actions = [PermissionActions.GitPush],
            Constraints = new Dictionary<string, JsonElement>
            {
                ["require_approval_on"] = reqDoc.RootElement.GetProperty("require_approval_on").Clone(),
            },
        };

        var ownerGrant = new PermissionGrantDto
        {
            Id = "grt_owner",
            SubjectKind = PermissionSubjectKindValues.User,
            SubjectId = "usr_member_1",
            ResourceKind = PermissionResourceKindValues.Agent,
            ResourceId = "agt_dev",
            Actions = [PermissionActions.GitPush],
            Constraints = new Dictionary<string, JsonElement>
            {
                ["require_owner_approval_on"] = ownerDoc.RootElement.GetProperty("require_owner_approval_on").Clone(),
            },
        };

        var plainAllowGrant = new PermissionGrantDto
        {
            Id = "grt_plain",
            SubjectKind = PermissionSubjectKindValues.EveryoneMember,
            SubjectId = "everyone_member",
            ResourceKind = PermissionResourceKindValues.Agent,
            ResourceId = "agt_dev",
            Actions = [PermissionActions.GitPush],
            Constraints = new Dictionary<string, JsonElement>(),
        };

        var agent = CreateAgent("agt_dev", "usr_owner", AgentStateValues.Active) with
        {
            ApprovalTarget = ApprovalTargetValues.Requester,
        };

        var reqFirstCtx = new PermissionContext
        {
            UserId = "usr_member_1",
            BaseRole = BaseRoleValues.Member,
            AgentProfiles = [agent],
            PermissionGrants = [requesterGrant, ownerGrant],
        };
        var ownerFirstCtx = reqFirstCtx with { PermissionGrants = [ownerGrant, requesterGrant] };

        var res1 = PermissionEvaluator.EvaluateAgentExecution(reqFirstCtx, "agt_dev", PermissionActions.GitPush);
        var res2 = PermissionEvaluator.EvaluateAgentExecution(ownerFirstCtx, "agt_dev", PermissionActions.GitPush);

        Assert.True(res1.Allowed);
        Assert.True(res1.RequiresApproval);
        Assert.Equal(ApprovalTargetValues.Owner, res1.ApprovalTarget);

        Assert.True(res2.Allowed);
        Assert.True(res2.RequiresApproval);
        Assert.Equal(ApprovalTargetValues.Owner, res2.ApprovalTarget);

        var plainFirstCtx = reqFirstCtx with { PermissionGrants = [plainAllowGrant, requesterGrant] };
        var res3 = PermissionEvaluator.EvaluateAgentExecution(plainFirstCtx, "agt_dev", PermissionActions.GitPush);
        Assert.True(res3.Allowed);
        Assert.True(res3.RequiresApproval);
        Assert.Equal(ApprovalTargetValues.Requester, res3.ApprovalTarget);
    }

    private static AgentProfileDto CreateAgent(
        string id,
        string ownerUserId,
        string state,
        IReadOnlyList<string>? trustedPeers = null)
    {
        return new AgentProfileDto
        {
            Id = id,
            ChannelId = "chn_1",
            OwnerUserId = ownerUserId,
            WorkerDeviceId = "dev_1",
            CoreAgentSlug = "coder",
            Handle = "coder",
            DisplayName = "Coder",
            AvatarPetKey = "fox",
            BioCard = new Dictionary<string, JsonElement>(),
            DefaultReplyMode = AgentReplyModeValues.MentionOnly,
            ApprovalTarget = ApprovalTargetValues.Owner,
            State = state,
            TrustedPeerIds = trustedPeers,
            CreatedAt = 1000,
            UpdatedAt = 1000,
        };
    }
}
