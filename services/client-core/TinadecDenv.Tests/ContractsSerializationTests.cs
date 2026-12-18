using System.Text.Json;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Protocol;

namespace TinadecDenv.Tests;

public sealed class ContractsSerializationTests
{
    [Fact]
    public void GeneratedConstants_MatchProtocolSpec()
    {
        Assert.Equal(0x44u, WireProtocol.Magic);
        Assert.Equal(1u, WireProtocol.Version);
        Assert.Equal(16u, WireProtocol.HeaderSize);
        Assert.Equal(4_194_304u, WireProtocol.MaxPayloadBytes);
        Assert.Equal(25_000u, WireProtocol.PingIntervalMs);
        Assert.Equal(10_000u, WireProtocol.PongTimeoutMs);
        Assert.Equal(5_000u, WireProtocol.AuthTimeoutMs);
        Assert.Equal(48740, LocalApiDefaults.DefaultPort);
        Assert.Equal(262_144, LocalApiDefaults.P2pChunkSizeBytes);
        Assert.Equal("cnv_", IdPrefix.Conversation);
        Assert.Equal("/api/v1/governance/permission-requests/{id}/decision", ApiRoute.CorePermissionRequestDecision);
    }

    [Fact]
    public void DenvJsonContext_RoundTripsWorkItemWithSnakeCaseLower()
    {
        var item = new WorkItemDto
        {
            Id = "wrk_01J00000000000000000000001",
            ChannelId = "chn_01J00000000000000000000001",
            Title = "Implement M4.1 Protocol",
            DescriptionMd = "Zero-reflection AOT framing & sync",
            Status = WorkItemStatusValues.InProgress,
            Priority = WorkItemPriorityValues.High,
            AssigneeKind = PrincipalKindValues.Agent,
            AssigneeId = "agt_01J00000000000000000000001",
            StartAt = 1_795_762_800_000L,
            DueAt = 1_795_849_200_000L,
            ProgressPct = 60,
            BoardOrder = 2,
            Labels = ["aot", "protocol"],
            CreatedBy = "usr_01J00000000000000000000001",
            CreatedAt = 1_795_760_000_000L,
            UpdatedAt = 1_795_762_800_000L,
        };

        var json = JsonSerializer.Serialize(item, DenvJsonContext.Default.WorkItemDto);
        Assert.Contains("\"start_at\":1795762800000", json, StringComparison.Ordinal);
        Assert.Contains("\"due_at\":1795849200000", json, StringComparison.Ordinal);
        Assert.DoesNotContain("\"reviewer_user_id\"", json, StringComparison.Ordinal);

        var decoded = JsonSerializer.Deserialize(json, DenvJsonContext.Default.WorkItemDto);
        Assert.NotNull(decoded);
        Assert.Equal(item.Id, decoded.Id);
        Assert.Equal(item.StartAt, decoded.StartAt);
        Assert.Equal(item.DueAt, decoded.DueAt);
        Assert.Equal(item.Labels, decoded.Labels);
    }

    [Fact]
    public void DenvJsonContext_RoundTripsRoleTagAndPermissionGrantWithConstraints()
    {
        var roleTag = new RoleTagDto
        {
            Id = "rol_01J00000000000000000000001",
            ChannelId = "chn_01J00000000000000000000001",
            Name = "Backend Maintainer",
            ColorHex = "#3B82F6",
            Permissions = new RolePermissions
            {
                SpaceAdmin = [],
                ChatAccess = ["view_conversation", "send_message"],
                WorkScm = ["view_work", "edit_work_item"],
                AgentDevice = ["run_test"],
            },
            SortOrder = 1,
            CreatedAt = 1_795_760_000_000L,
        };

        var roleJson = JsonSerializer.Serialize(roleTag, DenvJsonContext.Default.RoleTagDto);
        var roleDecoded = JsonSerializer.Deserialize(roleJson, DenvJsonContext.Default.RoleTagDto);
        Assert.NotNull(roleDecoded);
        Assert.Equal(["run_test"], roleDecoded.Permissions.AgentDevice);

        using var doc = JsonDocument.Parse("""{"require_owner_approval_on":["git_push","delete_files"]}""");
        var grant = new PermissionGrantDto
        {
            Id = "grt_01J00000000000000000000001",
            SubjectKind = PermissionSubjectKindValues.RoleTag,
            SubjectId = roleTag.Id,
            ResourceKind = PermissionResourceKindValues.Agent,
            ResourceId = "agt_01J00000000000000000000001",
            Actions = ["run_test", "git_push"],
            Constraints = new Dictionary<string, JsonElement>
            {
                ["require_owner_approval_on"] = doc.RootElement.GetProperty("require_owner_approval_on").Clone(),
            },
        };

        var grantJson = JsonSerializer.Serialize(grant, DenvJsonContext.Default.PermissionGrantDto);
        var grantDecoded = JsonSerializer.Deserialize(grantJson, DenvJsonContext.Default.PermissionGrantDto);
        Assert.NotNull(grantDecoded);
        Assert.True(grantDecoded.Constraints.ContainsKey("require_owner_approval_on"));
        Assert.Equal(2, grantDecoded.Constraints["require_owner_approval_on"].GetArrayLength());
    }

    [Fact]
    public void UuidV7_ProducesRfc9562Version7AndPrefix()
    {
        var guid = UuidV7.NewGuid();
        Span<byte> bytes = stackalloc byte[16];
        Assert.True(guid.TryWriteBytes(bytes, bigEndian: true, out _));
        Assert.Equal(0x70, bytes[6] & 0xF0);
        Assert.Equal(0x80, bytes[8] & 0xC0);

        var prefixed = UuidV7.NewId(IdPrefix.Message);
        Assert.StartsWith("msg_", prefixed, StringComparison.Ordinal);
        Assert.Equal(4 + 36, prefixed.Length);
    }
}
