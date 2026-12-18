using System.Text.Json;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Daemon.Storage;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.Sync;

namespace TinadecDenv.Tests;

public sealed class SqliteStoresAndVaultTests
{
    private static string CreateTempDir()
    {
        var dir = Path.Combine(Path.GetTempPath(), $"denv_sqlite_test_{Guid.NewGuid():N}");
        Directory.CreateDirectory(dir);
        return dir;
    }

    private static void TryDeleteDir(string dir)
    {
        try
        {
            if (Directory.Exists(dir))
            {
                Directory.Delete(dir, recursive: true);
            }
        }
        catch
        {
        }
    }

    [Theory]
    [InlineData(OutboxState.Sent)]
    [InlineData(OutboxState.Rejected)]
    public async Task Outbox_UnchangedEntriesDoNotRewrite_TerminalQueriesSurviveReopen(OutboxState terminalState)
    {
        var dir = CreateTempDir();
        try
        {
            var db = new SqliteDbInitializer(dir);
            await db.InitializeSchemaAsync();
            await using var connection = await db.OpenConnectionAsync();
            await using var audit = connection.CreateCommand();
            audit.CommandText = """
                CREATE TABLE outbox_write_audit (writes INTEGER NOT NULL);
                INSERT INTO outbox_write_audit VALUES (0);
                CREATE TRIGGER outbox_insert_audit AFTER INSERT ON outbox_queue
                BEGIN UPDATE outbox_write_audit SET writes = writes + 1; END;
                CREATE TRIGGER outbox_update_audit AFTER UPDATE ON outbox_queue
                BEGIN UPDATE outbox_write_audit SET writes = writes + 1; END;
                """;
            await audit.ExecuteNonQueryAsync();
            using var store = new SqliteOutboxStore(db);
            var entry = new OutboxStateMachine().Enqueue("chn_terminal", new ImSendPayload
            {
                ClientMsgId = "cmsg_terminal", ConversationId = "cnv_terminal", Kind = MessageKindValues.Text, Body = "durable",
            }, 1_000).Entry;
            await store.EnqueueAsync(entry);
            await store.EnqueueAsync(entry);
            var terminal = entry with { State = terminalState, UpdatedAtMs = 2_000 };
            await store.EnqueueAsync(terminal);
            await store.EnqueueAsync(terminal);
            audit.CommandText = "SELECT writes FROM outbox_write_audit;";
            Assert.Equal(2L, (long)(await audit.ExecuteScalarAsync())!);

            using var reopened = new SqliteOutboxStore(new SqliteDbInitializer(dir));
            Assert.Equal(terminal, await reopened.GetByLocalIdAsync(entry.LocalId));
            Assert.Equal(terminal, await reopened.GetByClientMsgIdAsync(entry.ConversationId, entry.ClientMsgId));
            Assert.Empty(await reopened.GetPendingAsync("chn_terminal"));
        }
        finally
        {
            TryDeleteDir(dir);
        }
    }

    [Fact]
    public async Task ClientCacheAndOutbox_PersistAcrossDatabaseReopen()
    {
        var dir = CreateTempDir();
        try
        {
            const string channelId = "chn_01J00000000000000000000001";
            const string convId = "cnv_01J00000000000000000000001";
            const string msgId = "msg_01J00000000000000000000001";
            const string inboxId = "ibx_01J00000000000000000000001";

            var init1 = new SqliteDbInitializer(dir);
            await init1.InitializeSchemaAsync();

            var outboxEntry = new OutboxEntry
            {
                LocalId = "out_01J00000000000000000000001",
                ChannelId = channelId,
                ConversationId = convId,
                Scope = WireMessageScopeValues.Channel,
                ClientMsgId = "cmsg_001",
                PayloadJson = "{\"conversation_id\":\"cnv_01J00000000000000000000001\",\"client_msg_id\":\"cmsg_001\",\"kind\":\"text\",\"body\":\"hello offline\"}",
                State = OutboxState.Uncertain,
                RetryCount = 1,
                LastRequestId = 42,
                AckTimeoutAtMs = 2_000_000L,
                CreatedAtMs = 1_000_000L,
                UpdatedAtMs = 1_000_500L,
            };

            await using (var cache1 = new SqliteClientCacheStore(init1))
            using (var outbox1 = new SqliteOutboxStore(init1))
            {
                await cache1.UpsertEndpointAsync(new CachedEndpointRecord
                {
                    ChannelId = channelId,
                    Kind = HostModeValues.Selfhost,
                    EndpointUrl = "http://127.0.0.1:8080",
                    ChannelTicketJwt = "jwt.ticket.abc",
                    TicketExpiresAtMs = 9_999_999_999L,
                    LocalChatStyleOverride = ChatStyleValues.Compact,
                    ExecCursor = 77,
                });

                await cache1.UpsertConversationAsync(new ConversationDto
                {
                    Id = convId,
                    ChannelId = channelId,
                    Kind = ConversationKindValues.Group,
                    Title = "general",
                    Visibility = ConversationVisibilityValues.Members,
                    LastSeq = 12,
                    ReadSeq = 10,
                    MentionUnread = 1,
                    Pinned = false,
                    Muted = false,
                    CreatedAt = 1_000_000L,
                    UpdatedAt = 1_000_100L,
                });

                await cache1.UpsertMessageAsync(new MessageDto
                {
                    Id = msgId,
                    ChannelId = channelId,
                    ConversationId = convId,
                    Seq = 12,
                    SenderKind = MessageSenderKindValues.User,
                    SenderId = "usr_01",
                    ClientMsgId = "cmsg_000",
                    Kind = MessageKindValues.Text,
                    BodyText = "persisted msg",
                    PayloadJson = new Dictionary<string, JsonElement>(),
                    CreatedAt = 1_000_100L,
                });

                await cache1.SetConversationSeqAsync(channelId, convId, 15);
                await cache1.SetExecCursorAsync(channelId, 88);

                await cache1.UpsertTodayInboxItemAsync(new TodayInboxItemDto
                {
                    Id = inboxId,
                    ChannelId = channelId,
                    ChannelName = "Dev Channel",
                    Kind = TodayInboxItemKindValues.Approval,
                    Title = "Approve file write",
                    PreviewText = "Agent wants to write README.md",
                    ApprovalId = "apr_01",
                    CreatedAt = 1_000_200L,
                });

                await outbox1.EnqueueAsync(outboxEntry);
                await outbox1.UpdateAsync(outboxEntry with { RetryCount = 2, State = OutboxState.Sending });
            }

            // Re-open DB from disk and verify everything survived.
            var init2 = new SqliteDbInitializer(dir);
            await init2.InitializeSchemaAsync();

            await using var cache2 = new SqliteClientCacheStore(init2);
            using var outbox2 = new SqliteOutboxStore(init2);

            var endpoint = await cache2.GetEndpointAsync(channelId);
            Assert.NotNull(endpoint);
            Assert.Equal("http://127.0.0.1:8080", endpoint.EndpointUrl);
            Assert.Equal("jwt.ticket.abc", endpoint.ChannelTicketJwt);
            Assert.Equal(88, endpoint.ExecCursor);

            var convs = await cache2.ListConversationsAsync(channelId);
            Assert.Single(convs);
            Assert.Equal("general", convs[0].Title);

            var msgs = await cache2.ListMessagesAsync(channelId, convId, afterSeq: 10);
            Assert.Single(msgs);
            Assert.Equal("persisted msg", msgs[0].BodyText);

            Assert.Equal(15, await cache2.GetConversationSeqAsync(channelId, convId));
            Assert.Equal(88, await cache2.GetExecCursorAsync(channelId));
            var cursors = await cache2.GetSyncCursorsAsync(channelId);
            Assert.Single(cursors);
            Assert.Equal(15, cursors[0].AfterSeq);

            var inbox = await cache2.GetTodayInboxAsync();
            Assert.Single(inbox.PendingApprovals);
            Assert.Equal("Approve file write", inbox.PendingApprovals[0].Title);

            var pending = await outbox2.GetPendingAsync(channelId);
            Assert.Single(pending);
            Assert.Equal(2, pending[0].RetryCount);
            Assert.Equal(OutboxState.Sending, pending[0].State);

            var byClientMsgId = await outbox2.GetByClientMsgIdAsync(convId, "cmsg_001");
            Assert.NotNull(byClientMsgId);
            Assert.Equal(outboxEntry.LocalId, byClientMsgId.LocalId);

            await outbox2.DeleteAsync(outboxEntry.LocalId);
            Assert.Null(await outbox2.GetByLocalIdAsync(outboxEntry.LocalId));
        }
        finally
        {
            TryDeleteDir(dir);
        }
    }

    [Fact]
    public async Task LocalSecretVault_RoundTripsAndDeletesSecrets()
    {
        var dir = CreateTempDir();
        try
        {
            var vault = new LocalSecretVault(dir);
            Assert.Null(await vault.GetSecretAsync("refresh_token"));

            await vault.SetSecretAsync("refresh_token", "super-secret-refresh-value-123");
            var loaded = await vault.GetSecretAsync("refresh_token");
            Assert.Equal("super-secret-refresh-value-123", loaded);

            await vault.DeleteSecretAsync("refresh_token");
            Assert.Null(await vault.GetSecretAsync("refresh_token"));
        }
        finally
        {
            TryDeleteDir(dir);
        }
    }
}
