using Microsoft.Data.Sqlite;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.Sync;

namespace TinadecDenv.Daemon.Storage;

internal sealed class SqliteOutboxStore : IOutboxStore, IDisposable
{
    private readonly SqliteDbInitializer _db;
    private readonly SemaphoreSlim _writeLock = new(1, 1);

    public SqliteOutboxStore(SqliteDbInitializer db)
    {
        _db = db ?? throw new ArgumentNullException(nameof(db));
    }

    public async ValueTask EnqueueAsync(OutboxEntry entry, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(entry);
        await _writeLock.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
            await using var cmd = conn.CreateCommand();
            cmd.CommandText = """
                INSERT INTO outbox_queue (
                    local_id, channel_id, conversation_id, scope, client_msg_id,
                    payload_json, state, retry_count, last_request_id, ack_timeout_at_ms,
                    created_at_ms, updated_at_ms, server_message_id, server_seq, error_code, error_message
                ) VALUES (
                    $local_id, $channel_id, $conversation_id, $scope, $client_msg_id,
                    $payload_json, $state, $retry_count, $last_request_id, $ack_timeout_at_ms,
                    $created_at_ms, $updated_at_ms, $server_message_id, $server_seq, $error_code, $error_message
                )
                ON CONFLICT(conversation_id, client_msg_id) DO UPDATE SET
                    payload_json = excluded.payload_json,
                    state = excluded.state,
                    retry_count = excluded.retry_count,
                    last_request_id = excluded.last_request_id,
                    ack_timeout_at_ms = excluded.ack_timeout_at_ms,
                    updated_at_ms = excluded.updated_at_ms,
                    server_message_id = excluded.server_message_id,
                    server_seq = excluded.server_seq,
                    error_code = excluded.error_code,
                    error_message = excluded.error_message
                WHERE outbox_queue.payload_json IS NOT excluded.payload_json
                   OR outbox_queue.state IS NOT excluded.state
                   OR outbox_queue.retry_count IS NOT excluded.retry_count
                   OR outbox_queue.last_request_id IS NOT excluded.last_request_id
                   OR outbox_queue.ack_timeout_at_ms IS NOT excluded.ack_timeout_at_ms
                   OR outbox_queue.updated_at_ms IS NOT excluded.updated_at_ms
                   OR outbox_queue.server_message_id IS NOT excluded.server_message_id
                   OR outbox_queue.server_seq IS NOT excluded.server_seq
                   OR outbox_queue.error_code IS NOT excluded.error_code
                   OR outbox_queue.error_message IS NOT excluded.error_message;
                """;
            BindParameters(cmd, entry);
            await cmd.ExecuteNonQueryAsync(cancellationToken).ConfigureAwait(false);
        }
        finally
        {
            _writeLock.Release();
        }
    }

    public async ValueTask<OutboxEntry?> GetByLocalIdAsync(string localId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(localId);
        await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
        await using var cmd = conn.CreateCommand();
        cmd.CommandText = $"{SelectColumns} WHERE local_id = $local_id;";
        cmd.Parameters.AddWithValue("$local_id", localId);

        await using var reader = await cmd.ExecuteReaderAsync(cancellationToken).ConfigureAwait(false);
        return await reader.ReadAsync(cancellationToken).ConfigureAwait(false) ? ReadEntry(reader) : null;
    }

    public async ValueTask<OutboxEntry?> GetByClientMsgIdAsync(string conversationId, string clientMsgId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(conversationId);
        ArgumentException.ThrowIfNullOrEmpty(clientMsgId);
        await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
        await using var cmd = conn.CreateCommand();
        cmd.CommandText = $"{SelectColumns} WHERE conversation_id = $conversation_id AND client_msg_id = $client_msg_id;";
        cmd.Parameters.AddWithValue("$conversation_id", conversationId);
        cmd.Parameters.AddWithValue("$client_msg_id", clientMsgId);

        await using var reader = await cmd.ExecuteReaderAsync(cancellationToken).ConfigureAwait(false);
        return await reader.ReadAsync(cancellationToken).ConfigureAwait(false) ? ReadEntry(reader) : null;
    }

    public async ValueTask<IReadOnlyList<OutboxEntry>> GetPendingAsync(string? channelId = null, CancellationToken cancellationToken = default)
    {
        await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
        await using var cmd = conn.CreateCommand();
        if (string.IsNullOrEmpty(channelId))
        {
            cmd.CommandText = $"""
                {SelectColumns}
                WHERE state IN (0, 1)
                ORDER BY created_at_ms ASC, local_id ASC;
                """;
        }
        else
        {
            cmd.CommandText = $"""
                {SelectColumns}
                WHERE channel_id = $channel_id AND state IN (0, 1)
                ORDER BY created_at_ms ASC, local_id ASC;
                """;
            cmd.Parameters.AddWithValue("$channel_id", channelId);
        }

        var items = new List<OutboxEntry>();
        await using var reader = await cmd.ExecuteReaderAsync(cancellationToken).ConfigureAwait(false);
        while (await reader.ReadAsync(cancellationToken).ConfigureAwait(false))
        {
            items.Add(ReadEntry(reader));
        }

        return items;
    }

    public async ValueTask UpdateAsync(OutboxEntry entry, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(entry);
        await _writeLock.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
            await using var cmd = conn.CreateCommand();
            cmd.CommandText = """
                UPDATE outbox_queue SET
                    channel_id = $channel_id,
                    conversation_id = $conversation_id,
                    scope = $scope,
                    client_msg_id = $client_msg_id,
                    payload_json = $payload_json,
                    state = $state,
                    retry_count = $retry_count,
                    last_request_id = $last_request_id,
                    ack_timeout_at_ms = $ack_timeout_at_ms,
                    updated_at_ms = $updated_at_ms,
                    server_message_id = $server_message_id,
                    server_seq = $server_seq,
                    error_code = $error_code,
                    error_message = $error_message
                WHERE local_id = $local_id;
                """;
            BindParameters(cmd, entry);
            await cmd.ExecuteNonQueryAsync(cancellationToken).ConfigureAwait(false);
        }
        finally
        {
            _writeLock.Release();
        }
    }

    public async ValueTask DeleteAsync(string localId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(localId);
        await _writeLock.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            await using var conn = await _db.OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
            await using var cmd = conn.CreateCommand();
            cmd.CommandText = "DELETE FROM outbox_queue WHERE local_id = $local_id;";
            cmd.Parameters.AddWithValue("$local_id", localId);
            await cmd.ExecuteNonQueryAsync(cancellationToken).ConfigureAwait(false);
        }
        finally
        {
            _writeLock.Release();
        }
    }

    private const string SelectColumns = """
        SELECT local_id, channel_id, conversation_id, scope, client_msg_id,
               payload_json, state, retry_count, last_request_id, ack_timeout_at_ms,
               created_at_ms, updated_at_ms, server_message_id, server_seq, error_code, error_message
        FROM outbox_queue
        """;

    private static void BindParameters(SqliteCommand cmd, OutboxEntry entry)
    {
        cmd.Parameters.AddWithValue("$local_id", entry.LocalId);
        cmd.Parameters.AddWithValue("$channel_id", entry.ChannelId);
        cmd.Parameters.AddWithValue("$conversation_id", entry.ConversationId);
        cmd.Parameters.AddWithValue("$scope", entry.Scope);
        cmd.Parameters.AddWithValue("$client_msg_id", entry.ClientMsgId);
        cmd.Parameters.AddWithValue("$payload_json", entry.PayloadJson);
        cmd.Parameters.AddWithValue("$state", (int)entry.State);
        cmd.Parameters.AddWithValue("$retry_count", entry.RetryCount);
        cmd.Parameters.AddWithValue("$last_request_id", (long)entry.LastRequestId);
        cmd.Parameters.AddWithValue("$ack_timeout_at_ms", entry.AckTimeoutAtMs);
        cmd.Parameters.AddWithValue("$created_at_ms", entry.CreatedAtMs);
        cmd.Parameters.AddWithValue("$updated_at_ms", entry.UpdatedAtMs);
        cmd.Parameters.AddWithValue("$server_message_id", (object?)entry.ServerMessageId ?? DBNull.Value);
        cmd.Parameters.AddWithValue("$server_seq", (object?)entry.ServerSeq ?? DBNull.Value);
        cmd.Parameters.AddWithValue("$error_code", (object?)entry.ErrorCode ?? DBNull.Value);
        cmd.Parameters.AddWithValue("$error_message", (object?)entry.ErrorMessage ?? DBNull.Value);
    }

    private static OutboxEntry ReadEntry(SqliteDataReader reader)
    {
        return new OutboxEntry
        {
            LocalId = reader.GetString(0),
            ChannelId = reader.GetString(1),
            ConversationId = reader.GetString(2),
            Scope = reader.GetString(3),
            ClientMsgId = reader.GetString(4),
            PayloadJson = reader.GetString(5),
            State = (OutboxState)reader.GetInt32(6),
            RetryCount = reader.GetInt32(7),
            LastRequestId = (uint)reader.GetInt64(8),
            AckTimeoutAtMs = reader.GetInt64(9),
            CreatedAtMs = reader.GetInt64(10),
            UpdatedAtMs = reader.GetInt64(11),
            ServerMessageId = reader.IsDBNull(12) ? null : reader.GetString(12),
            ServerSeq = reader.IsDBNull(13) ? null : reader.GetInt64(13),
            ErrorCode = reader.IsDBNull(14) ? null : reader.GetString(14),
            ErrorMessage = reader.IsDBNull(15) ? null : reader.GetString(15),
        };
    }

    public void Dispose()
    {
        _writeLock.Dispose();
    }
}
