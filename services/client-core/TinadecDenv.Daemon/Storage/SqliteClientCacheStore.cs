using System.Text.Json;
using Microsoft.Data.Sqlite;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Protocol.Abstractions;

namespace TinadecDenv.Daemon.Storage;

internal sealed class SqliteClientCacheStore : IClientCacheStore, IDisposable, IAsyncDisposable
{
    private readonly SqliteDbInitializer _db;
    private readonly SemaphoreSlim _writeLock = new(1, 1);

    public SqliteClientCacheStore(SqliteDbInitializer db)
    {
        _db = db ?? throw new ArgumentNullException(nameof(db));
    }

    public SqliteDbInitializer Initializer => _db;

    public async ValueTask UpsertEndpointAsync(CachedEndpointRecord endpoint, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(endpoint);
        var nowMs = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();

        await _writeLock.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
            await using var cmd = conn.CreateCommand();
            cmd.CommandText = """
                INSERT INTO joined_endpoints (
                    channel_id, kind, endpoint_url, channel_ticket_jwt,
                    ticket_expires_at_ms, local_chat_style_override, exec_cursor, updated_at_ms
                ) VALUES (
                    $channel_id, $kind, $endpoint_url, $ticket,
                    $expires_at, $style_override, $exec_cursor, $updated_at_ms
                )
                ON CONFLICT(channel_id) DO UPDATE SET
                    kind = excluded.kind,
                    endpoint_url = excluded.endpoint_url,
                    channel_ticket_jwt = excluded.channel_ticket_jwt,
                    ticket_expires_at_ms = excluded.ticket_expires_at_ms,
                    local_chat_style_override = excluded.local_chat_style_override,
                    exec_cursor = MAX(joined_endpoints.exec_cursor, excluded.exec_cursor),
                    updated_at_ms = excluded.updated_at_ms;
                """;
            cmd.Parameters.AddWithValue("$channel_id", endpoint.ChannelId);
            cmd.Parameters.AddWithValue("$kind", endpoint.Kind);
            cmd.Parameters.AddWithValue("$endpoint_url", endpoint.EndpointUrl);
            cmd.Parameters.AddWithValue("$ticket", (object?)endpoint.ChannelTicketJwt ?? DBNull.Value);
            cmd.Parameters.AddWithValue("$expires_at", (object?)endpoint.TicketExpiresAtMs ?? DBNull.Value);
            cmd.Parameters.AddWithValue("$style_override", (object?)endpoint.LocalChatStyleOverride ?? DBNull.Value);
            cmd.Parameters.AddWithValue("$exec_cursor", endpoint.ExecCursor);
            cmd.Parameters.AddWithValue("$updated_at_ms", nowMs);
            await cmd.ExecuteNonQueryAsync(cancellationToken).ConfigureAwait(false);
        }
        finally
        {
            _writeLock.Release();
        }
    }

    public async ValueTask<CachedEndpointRecord?> GetEndpointAsync(string channelId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
        await using var cmd = conn.CreateCommand();
        cmd.CommandText = """
            SELECT channel_id, kind, endpoint_url, channel_ticket_jwt,
                   ticket_expires_at_ms, local_chat_style_override, exec_cursor
            FROM joined_endpoints
            WHERE channel_id = $channel_id;
            """;
        cmd.Parameters.AddWithValue("$channel_id", channelId);

        await using var reader = await cmd.ExecuteReaderAsync(cancellationToken).ConfigureAwait(false);
        if (!await reader.ReadAsync(cancellationToken).ConfigureAwait(false))
        {
            return null;
        }

        return ReadEndpoint(reader);
    }

    public async ValueTask<IReadOnlyList<CachedEndpointRecord>> ListEndpointsAsync(CancellationToken cancellationToken = default)
    {
        await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
        await using var cmd = conn.CreateCommand();
        cmd.CommandText = """
            SELECT channel_id, kind, endpoint_url, channel_ticket_jwt,
                   ticket_expires_at_ms, local_chat_style_override, exec_cursor
            FROM joined_endpoints
            ORDER BY updated_at_ms DESC, channel_id ASC;
            """;

        var list = new List<CachedEndpointRecord>();
        await using var reader = await cmd.ExecuteReaderAsync(cancellationToken).ConfigureAwait(false);
        while (await reader.ReadAsync(cancellationToken).ConfigureAwait(false))
        {
            list.Add(ReadEndpoint(reader));
        }

        return list;
    }

    public async ValueTask UpsertConversationAsync(ConversationDto conversation, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(conversation);
        var json = JsonSerializer.Serialize(conversation, DenvJsonContext.Default.ConversationDto);

        await _writeLock.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
            await using var cmd = conn.CreateCommand();
            cmd.CommandText = """
                INSERT INTO cached_conversations (
                    channel_id, conversation_id, last_seq, read_seq, updated_at, payload_json
                ) VALUES (
                    $channel_id, $conversation_id, $last_seq, $read_seq, $updated_at, $payload_json
                )
                ON CONFLICT(channel_id, conversation_id) DO UPDATE SET
                    last_seq = MAX(cached_conversations.last_seq, excluded.last_seq),
                    read_seq = MAX(cached_conversations.read_seq, excluded.read_seq),
                    updated_at = excluded.updated_at,
                    payload_json = excluded.payload_json;
                """;
            cmd.Parameters.AddWithValue("$channel_id", conversation.ChannelId);
            cmd.Parameters.AddWithValue("$conversation_id", conversation.Id);
            cmd.Parameters.AddWithValue("$last_seq", conversation.LastSeq);
            cmd.Parameters.AddWithValue("$read_seq", conversation.ReadSeq);
            cmd.Parameters.AddWithValue("$updated_at", conversation.UpdatedAt);
            cmd.Parameters.AddWithValue("$payload_json", json);
            await cmd.ExecuteNonQueryAsync(cancellationToken).ConfigureAwait(false);
        }
        finally
        {
            _writeLock.Release();
        }
    }

    public async ValueTask<IReadOnlyList<ConversationDto>> ListConversationsAsync(string channelId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
        await using var cmd = conn.CreateCommand();
        cmd.CommandText = """
            SELECT payload_json
            FROM cached_conversations
            WHERE channel_id = $channel_id
            ORDER BY updated_at DESC, conversation_id ASC;
            """;
        cmd.Parameters.AddWithValue("$channel_id", channelId);

        var items = new List<ConversationDto>();
        await using var reader = await cmd.ExecuteReaderAsync(cancellationToken).ConfigureAwait(false);
        while (await reader.ReadAsync(cancellationToken).ConfigureAwait(false))
        {
            var json = reader.GetString(0);
            var dto = JsonSerializer.Deserialize(json, DenvJsonContext.Default.ConversationDto);
            if (dto is not null)
            {
                items.Add(dto);
            }
        }

        return items;
    }

    public async ValueTask UpsertMessageAsync(MessageDto message, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(message);
        var json = JsonSerializer.Serialize(message, DenvJsonContext.Default.MessageDto);

        await _writeLock.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
            await using var cmd = conn.CreateCommand();
            cmd.CommandText = """
                INSERT INTO cached_messages (
                    channel_id, conversation_id, message_id, seq, created_at, payload_json
                ) VALUES (
                    $channel_id, $conversation_id, $message_id, $seq, $created_at, $payload_json
                )
                ON CONFLICT(channel_id, message_id) DO UPDATE SET
                    seq = excluded.seq,
                    payload_json = excluded.payload_json;
                """;
            cmd.Parameters.AddWithValue("$channel_id", message.ChannelId);
            cmd.Parameters.AddWithValue("$conversation_id", message.ConversationId);
            cmd.Parameters.AddWithValue("$message_id", message.Id);
            cmd.Parameters.AddWithValue("$seq", message.Seq);
            cmd.Parameters.AddWithValue("$created_at", message.CreatedAt);
            cmd.Parameters.AddWithValue("$payload_json", json);
            await cmd.ExecuteNonQueryAsync(cancellationToken).ConfigureAwait(false);
        }
        finally
        {
            _writeLock.Release();
        }
    }

    public async ValueTask<IReadOnlyList<MessageDto>> ListMessagesAsync(
        string channelId,
        string conversationId,
        long afterSeq = 0,
        int limit = 100,
        CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        ArgumentException.ThrowIfNullOrEmpty(conversationId);
        if (limit <= 0)
        {
            return Array.Empty<MessageDto>();
        }

        await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
        await using var cmd = conn.CreateCommand();
        cmd.CommandText = """
            SELECT payload_json
            FROM cached_messages
            WHERE channel_id = $channel_id
              AND conversation_id = $conversation_id
              AND seq > $after_seq
            ORDER BY seq ASC
            LIMIT $limit;
            """;
        cmd.Parameters.AddWithValue("$channel_id", channelId);
        cmd.Parameters.AddWithValue("$conversation_id", conversationId);
        cmd.Parameters.AddWithValue("$after_seq", afterSeq);
        cmd.Parameters.AddWithValue("$limit", limit);

        var list = new List<MessageDto>();
        await using var reader = await cmd.ExecuteReaderAsync(cancellationToken).ConfigureAwait(false);
        while (await reader.ReadAsync(cancellationToken).ConfigureAwait(false))
        {
            var json = reader.GetString(0);
            var msg = JsonSerializer.Deserialize(json, DenvJsonContext.Default.MessageDto);
            if (msg is not null)
            {
                list.Add(msg);
            }
        }

        return list;
    }

    public async ValueTask<long> GetConversationSeqAsync(string channelId, string conversationId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        ArgumentException.ThrowIfNullOrEmpty(conversationId);

        await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
        await using var cmd = conn.CreateCommand();
        cmd.CommandText = """
                SELECT COALESCE((
                    SELECT local_seq FROM conversation_cursors
                    WHERE channel_id = $channel_id AND conversation_id = $conversation_id
                ), 0);
            """;
        cmd.Parameters.AddWithValue("$channel_id", channelId);
        cmd.Parameters.AddWithValue("$conversation_id", conversationId);
        var result = await cmd.ExecuteScalarAsync(cancellationToken).ConfigureAwait(false);
        return result is long v ? v : Convert.ToInt64(result ?? 0L, System.Globalization.CultureInfo.InvariantCulture);
    }

    public async ValueTask SetConversationSeqAsync(string channelId, string conversationId, long seq, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        ArgumentException.ThrowIfNullOrEmpty(conversationId);
        var nowMs = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();

        await _writeLock.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
            await using var cmd = conn.CreateCommand();
            cmd.CommandText = """
                INSERT INTO conversation_cursors (channel_id, conversation_id, local_seq, updated_at)
                VALUES ($channel_id, $conversation_id, $seq, $updated_at)
                ON CONFLICT(channel_id, conversation_id) DO UPDATE SET
                    local_seq = MAX(conversation_cursors.local_seq, excluded.local_seq),
                    updated_at = excluded.updated_at;

                UPDATE cached_conversations
                SET last_seq = MAX(last_seq, $seq)
                WHERE channel_id = $channel_id AND conversation_id = $conversation_id;
                """;
            cmd.Parameters.AddWithValue("$channel_id", channelId);
            cmd.Parameters.AddWithValue("$conversation_id", conversationId);
            cmd.Parameters.AddWithValue("$seq", seq);
            cmd.Parameters.AddWithValue("$updated_at", nowMs);
            await cmd.ExecuteNonQueryAsync(cancellationToken).ConfigureAwait(false);
        }
        finally
        {
            _writeLock.Release();
        }
    }

    public async ValueTask<IReadOnlyList<ConversationSyncCursor>> GetSyncCursorsAsync(string channelId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
        await using var cmd = conn.CreateCommand();
        cmd.CommandText = """
            SELECT conversation_id, MAX(seq_val) AS after_seq
            FROM (
                SELECT conversation_id, local_seq AS seq_val
                FROM conversation_cursors
                WHERE channel_id = $channel_id
                UNION ALL
                SELECT conversation_id, 0 AS seq_val
                FROM cached_conversations
                WHERE channel_id = $channel_id
            )
            GROUP BY conversation_id
            ORDER BY conversation_id ASC;
            """;
        cmd.Parameters.AddWithValue("$channel_id", channelId);

        var cursors = new List<ConversationSyncCursor>();
        await using var reader = await cmd.ExecuteReaderAsync(cancellationToken).ConfigureAwait(false);
        while (await reader.ReadAsync(cancellationToken).ConfigureAwait(false))
        {
            cursors.Add(new ConversationSyncCursor
            {
                ConversationId = reader.GetString(0),
                AfterSeq = reader.GetInt64(1),
            });
        }

        return cursors;
    }

    public async ValueTask<long> GetExecCursorAsync(string channelId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
        await using var cmd = conn.CreateCommand();
        cmd.CommandText = """
            SELECT exec_cursor FROM joined_endpoints WHERE channel_id = $channel_id;
            """;
        cmd.Parameters.AddWithValue("$channel_id", channelId);
        var result = await cmd.ExecuteScalarAsync(cancellationToken).ConfigureAwait(false);
        return result is null or DBNull
            ? 0L
            : Convert.ToInt64(result, System.Globalization.CultureInfo.InvariantCulture);
    }

    public async ValueTask SetExecCursorAsync(string channelId, long execCursor, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        var nowMs = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();

        await _writeLock.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
            await using var cmd = conn.CreateCommand();
            cmd.CommandText = """
                UPDATE joined_endpoints
                SET exec_cursor = MAX(exec_cursor, $exec_cursor),
                    updated_at_ms = $updated_at_ms
                WHERE channel_id = $channel_id;
                """;
            cmd.Parameters.AddWithValue("$channel_id", channelId);
            cmd.Parameters.AddWithValue("$exec_cursor", execCursor);
            cmd.Parameters.AddWithValue("$updated_at_ms", nowMs);
            await cmd.ExecuteNonQueryAsync(cancellationToken).ConfigureAwait(false);
        }
        finally
        {
            _writeLock.Release();
        }
    }

    public async ValueTask UpsertTodayInboxItemAsync(TodayInboxItemDto item, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(item);
        var json = JsonSerializer.Serialize(item, DenvJsonContext.Default.TodayInboxItemDto);

        await _writeLock.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
            await using var cmd = conn.CreateCommand();
            cmd.CommandText = """
                INSERT INTO cross_channel_inbox (
                    id, channel_id, channel_name, kind, title, preview_text, due_at, created_at, payload_json
                ) VALUES (
                    $id, $channel_id, $channel_name, $kind, $title, $preview_text, $due_at, $created_at, $payload_json
                )
                ON CONFLICT(id) DO UPDATE SET
                    channel_id = excluded.channel_id,
                    channel_name = excluded.channel_name,
                    kind = excluded.kind,
                    title = excluded.title,
                    preview_text = excluded.preview_text,
                    due_at = excluded.due_at,
                    created_at = excluded.created_at,
                    payload_json = excluded.payload_json;
                """;
            cmd.Parameters.AddWithValue("$id", item.Id);
            cmd.Parameters.AddWithValue("$channel_id", item.ChannelId);
            cmd.Parameters.AddWithValue("$channel_name", item.ChannelName);
            cmd.Parameters.AddWithValue("$kind", item.Kind);
            cmd.Parameters.AddWithValue("$title", item.Title);
            cmd.Parameters.AddWithValue("$preview_text", item.PreviewText);
            cmd.Parameters.AddWithValue("$due_at", (object?)item.DueAt ?? DBNull.Value);
            cmd.Parameters.AddWithValue("$created_at", item.CreatedAt);
            cmd.Parameters.AddWithValue("$payload_json", json);
            await cmd.ExecuteNonQueryAsync(cancellationToken).ConfigureAwait(false);
        }
        finally
        {
            _writeLock.Release();
        }
    }

    public async ValueTask RemoveTodayInboxItemAsync(string itemId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(itemId);
        await _writeLock.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
            await using var cmd = conn.CreateCommand();
            cmd.CommandText = "DELETE FROM cross_channel_inbox WHERE id = $id;";
            cmd.Parameters.AddWithValue("$id", itemId);
            await cmd.ExecuteNonQueryAsync(cancellationToken).ConfigureAwait(false);
        }
        finally
        {
            _writeLock.Release();
        }
    }

    public async ValueTask<TodayInboxResponse> GetTodayInboxAsync(CancellationToken cancellationToken = default)
    {
        await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
        await using var cmd = conn.CreateCommand();
        cmd.CommandText = """
            SELECT payload_json
            FROM cross_channel_inbox
            ORDER BY created_at DESC, id ASC;
            """;

        var mentions = new List<TodayInboxItemDto>();
        var approvals = new List<TodayInboxItemDto>();
        var workItems = new List<TodayInboxItemDto>();

        await using var reader = await cmd.ExecuteReaderAsync(cancellationToken).ConfigureAwait(false);
        while (await reader.ReadAsync(cancellationToken).ConfigureAwait(false))
        {
            var json = reader.GetString(0);
            var item = JsonSerializer.Deserialize(json, DenvJsonContext.Default.TodayInboxItemDto);
            if (item is null)
            {
                continue;
            }

            switch (item.Kind)
            {
                case TodayInboxItemKindValues.Mention:
                    mentions.Add(item);
                    break;
                case TodayInboxItemKindValues.Approval:
                    approvals.Add(item);
                    break;
                case TodayInboxItemKindValues.WorkItem:
                    workItems.Add(item);
                    break;
            }
        }

        return new TodayInboxResponse
        {
            Mentions = mentions,
            PendingApprovals = approvals,
            DueTodayTasks = workItems,
            UpdatedAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
        };
    }

    public async ValueTask UpsertP2pTransferAsync(P2pTransferRecord record, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(record);
        await _writeLock.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
            await using var cmd = conn.CreateCommand();
            cmd.CommandText = """
                INSERT INTO p2p_transfers (
                    transfer_id, direction, status, file_name, mime_type, size_bytes,
                    sha256_hex, chunk_size_bytes, chunk_count, saved_path,
                    peer_user_id, peer_device_id, conversation_id, channel_id,
                    created_at, updated_at
                ) VALUES (
                    $transfer_id, $direction, $status, $file_name, $mime_type, $size_bytes,
                    $sha256_hex, $chunk_size_bytes, $chunk_count, $saved_path,
                    $peer_user_id, $peer_device_id, $conversation_id, $channel_id,
                    $created_at, $updated_at
                )
                ON CONFLICT(transfer_id) DO UPDATE SET
                    status = excluded.status,
                    saved_path = COALESCE(excluded.saved_path, p2p_transfers.saved_path),
                    updated_at = excluded.updated_at;
                """;
            cmd.Parameters.AddWithValue("$transfer_id", record.TransferId);
            cmd.Parameters.AddWithValue("$direction", record.Direction);
            cmd.Parameters.AddWithValue("$status", record.Status);
            cmd.Parameters.AddWithValue("$file_name", record.FileName);
            cmd.Parameters.AddWithValue("$mime_type", record.MimeType);
            cmd.Parameters.AddWithValue("$size_bytes", record.SizeBytes);
            cmd.Parameters.AddWithValue("$sha256_hex", record.Sha256Hex);
            cmd.Parameters.AddWithValue("$chunk_size_bytes", record.ChunkSizeBytes);
            cmd.Parameters.AddWithValue("$chunk_count", record.ChunkCount);
            cmd.Parameters.AddWithValue("$saved_path", (object?)record.SavedPath ?? DBNull.Value);
            cmd.Parameters.AddWithValue("$peer_user_id", (object?)record.PeerUserId ?? DBNull.Value);
            cmd.Parameters.AddWithValue("$peer_device_id", (object?)record.PeerDeviceId ?? DBNull.Value);
            cmd.Parameters.AddWithValue("$conversation_id", (object?)record.ConversationId ?? DBNull.Value);
            cmd.Parameters.AddWithValue("$channel_id", (object?)record.ChannelId ?? DBNull.Value);
            cmd.Parameters.AddWithValue("$created_at", record.CreatedAt);
            cmd.Parameters.AddWithValue("$updated_at", record.UpdatedAt);
            await cmd.ExecuteNonQueryAsync(cancellationToken).ConfigureAwait(false);
        }
        finally
        {
            _writeLock.Release();
        }
    }

    public async ValueTask<P2pTransferRecord?> GetP2pTransferAsync(string transferId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(transferId);
        await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
        await using var cmd = conn.CreateCommand();
        cmd.CommandText = """
            SELECT transfer_id, direction, status, file_name, mime_type, size_bytes,
                   sha256_hex, chunk_size_bytes, chunk_count, saved_path,
                   peer_user_id, peer_device_id, conversation_id, channel_id,
                   created_at, updated_at
            FROM p2p_transfers
            WHERE transfer_id = $transfer_id;
            """;
        cmd.Parameters.AddWithValue("$transfer_id", transferId);

        await using var reader = await cmd.ExecuteReaderAsync(cancellationToken).ConfigureAwait(false);
        if (!await reader.ReadAsync(cancellationToken).ConfigureAwait(false))
        {
            return null;
        }

        return new P2pTransferRecord
        {
            TransferId = reader.GetString(0),
            Direction = reader.GetString(1),
            Status = reader.GetString(2),
            FileName = reader.GetString(3),
            MimeType = reader.GetString(4),
            SizeBytes = reader.GetInt64(5),
            Sha256Hex = reader.GetString(6),
            ChunkSizeBytes = reader.GetInt32(7),
            ChunkCount = reader.GetInt32(8),
            SavedPath = reader.IsDBNull(9) ? null : reader.GetString(9),
            PeerUserId = reader.IsDBNull(10) ? null : reader.GetString(10),
            PeerDeviceId = reader.IsDBNull(11) ? null : reader.GetString(11),
            ConversationId = reader.IsDBNull(12) ? null : reader.GetString(12),
            ChannelId = reader.IsDBNull(13) ? null : reader.GetString(13),
            CreatedAt = reader.GetInt64(14),
            UpdatedAt = reader.GetInt64(15),
        };
    }

    private static CachedEndpointRecord ReadEndpoint(SqliteDataReader reader)
    {
        return new CachedEndpointRecord
        {
            ChannelId = reader.GetString(0),
            Kind = reader.GetString(1),
            EndpointUrl = reader.GetString(2),
            ChannelTicketJwt = reader.IsDBNull(3) ? null : reader.GetString(3),
            TicketExpiresAtMs = reader.IsDBNull(4) ? null : reader.GetInt64(4),
            LocalChatStyleOverride = reader.IsDBNull(5) ? null : reader.GetString(5),
            ExecCursor = reader.GetInt64(6),
        };
    }

    public void Dispose()
    {
        SqliteDbInitializer.ClearPoolForConnection(_db.ConnectionString);
        _writeLock.Dispose();
    }

    public ValueTask DisposeAsync()
    {
        Dispose();
        return ValueTask.CompletedTask;
    }
}
