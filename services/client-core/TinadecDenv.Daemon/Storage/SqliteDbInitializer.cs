using Microsoft.Data.Sqlite;

namespace TinadecDenv.Daemon.Storage;

internal sealed class SqliteDbInitializer
{
    private static int _batteriesInitialized;
    private readonly string _dbPath;
    private readonly string _connectionString;

    public SqliteDbInitializer(string dataDir)
    {
        ArgumentException.ThrowIfNullOrWhiteSpace(dataDir);
        EnsureBatteriesInitialized();

        UserFilePermissions.EnsurePrivateDirectory(dataDir);
        _dbPath = Path.Combine(dataDir, "client_cache.db");
        var builder = new SqliteConnectionStringBuilder
        {
            DataSource = _dbPath,
            Mode = SqliteOpenMode.ReadWriteCreate,
            Pooling = true,
        };
        _connectionString = builder.ToString();
    }

    public string DatabasePath => _dbPath;
    public string ConnectionString => _connectionString;

    public static void EnsureBatteriesInitialized()
    {
        if (Interlocked.CompareExchange(ref _batteriesInitialized, 1, 0) == 0)
        {
            SQLitePCL.Batteries_V2.Init();
        }
    }

    public async Task<SqliteConnection> OpenConnectionAsync(CancellationToken cancellationToken = default)
    {
        var conn = new SqliteConnection(_connectionString);
        await conn.OpenAsync(cancellationToken).ConfigureAwait(false);
        await ApplyPragmasAsync(conn, cancellationToken).ConfigureAwait(false);
        return conn;
    }

    public async Task InitializeSchemaAsync(CancellationToken cancellationToken = default)
    {
        await using var conn = await OpenConnectionAsync(cancellationToken).ConfigureAwait(false);
        await using var cmd = conn.CreateCommand();
        cmd.CommandText = """
            CREATE TABLE IF NOT EXISTS joined_endpoints (
                channel_id TEXT PRIMARY KEY,
                kind TEXT NOT NULL,
                endpoint_url TEXT NOT NULL,
                channel_ticket_jwt TEXT,
                ticket_expires_at_ms INTEGER,
                local_chat_style_override TEXT,
                exec_cursor INTEGER NOT NULL DEFAULT 0,
                updated_at_ms INTEGER NOT NULL DEFAULT 0
            );

            CREATE TABLE IF NOT EXISTS cached_conversations (
                channel_id TEXT NOT NULL,
                conversation_id TEXT NOT NULL,
                last_seq INTEGER NOT NULL DEFAULT 0,
                read_seq INTEGER NOT NULL DEFAULT 0,
                updated_at INTEGER NOT NULL,
                payload_json TEXT NOT NULL,
                PRIMARY KEY (channel_id, conversation_id)
            );

            CREATE TABLE IF NOT EXISTS cached_messages (
                channel_id TEXT NOT NULL,
                conversation_id TEXT NOT NULL,
                message_id TEXT NOT NULL,
                seq INTEGER NOT NULL,
                created_at INTEGER NOT NULL,
                payload_json TEXT NOT NULL,
                PRIMARY KEY (channel_id, message_id)
            );

            CREATE INDEX IF NOT EXISTS idx_cached_messages_seq
                ON cached_messages(channel_id, conversation_id, seq);

            CREATE TABLE IF NOT EXISTS conversation_cursors (
                channel_id TEXT NOT NULL,
                conversation_id TEXT NOT NULL,
                local_seq INTEGER NOT NULL DEFAULT 0,
                updated_at INTEGER NOT NULL,
                PRIMARY KEY (channel_id, conversation_id)
            );

            CREATE TABLE IF NOT EXISTS core_execution_bindings (
                execution_id TEXT PRIMARY KEY, channel_id TEXT NOT NULL, conversation_id TEXT NOT NULL,
                work_item_id TEXT, session_id TEXT, finished_frame BLOB
            );

            CREATE TABLE IF NOT EXISTS outbox_queue (
                local_id TEXT PRIMARY KEY,
                channel_id TEXT NOT NULL,
                conversation_id TEXT NOT NULL,
                scope TEXT NOT NULL,
                client_msg_id TEXT NOT NULL,
                payload_json TEXT NOT NULL,
                state INTEGER NOT NULL,
                retry_count INTEGER NOT NULL,
                last_request_id INTEGER NOT NULL,
                ack_timeout_at_ms INTEGER NOT NULL,
                created_at_ms INTEGER NOT NULL,
                updated_at_ms INTEGER NOT NULL,
                server_message_id TEXT,
                server_seq INTEGER,
                error_code TEXT,
                error_message TEXT
            );

            CREATE UNIQUE INDEX IF NOT EXISTS idx_outbox_client_msg
                ON outbox_queue(conversation_id, client_msg_id);

            CREATE INDEX IF NOT EXISTS idx_outbox_pending
                ON outbox_queue(channel_id, state, created_at_ms);

            CREATE TABLE IF NOT EXISTS cross_channel_inbox (
                id TEXT PRIMARY KEY,
                channel_id TEXT NOT NULL,
                channel_name TEXT NOT NULL,
                kind TEXT NOT NULL,
                title TEXT NOT NULL,
                preview_text TEXT NOT NULL,
                due_at INTEGER,
                created_at INTEGER NOT NULL,
                payload_json TEXT NOT NULL
            );

            CREATE INDEX IF NOT EXISTS idx_inbox_kind_created
                ON cross_channel_inbox(kind, created_at);

            CREATE TABLE IF NOT EXISTS p2p_transfers (
                transfer_id TEXT PRIMARY KEY,
                direction TEXT NOT NULL,
                status TEXT NOT NULL,
                file_name TEXT NOT NULL,
                mime_type TEXT NOT NULL,
                size_bytes INTEGER NOT NULL,
                sha256_hex TEXT NOT NULL,
                chunk_size_bytes INTEGER NOT NULL,
                chunk_count INTEGER NOT NULL,
                saved_path TEXT,
                peer_user_id TEXT,
                peer_device_id TEXT,
                conversation_id TEXT,
                channel_id TEXT,
                created_at INTEGER NOT NULL,
                updated_at INTEGER NOT NULL
            );
            """;
        await cmd.ExecuteNonQueryAsync(cancellationToken).ConfigureAwait(false);
    }

    public static void ClearPoolForConnection(string connectionString)
    {
        using var conn = new SqliteConnection(connectionString);
        SqliteConnection.ClearPool(conn);
    }

    private static async Task ApplyPragmasAsync(SqliteConnection conn, CancellationToken cancellationToken)
    {
        await using var cmd = conn.CreateCommand();
        cmd.CommandText = """
            PRAGMA busy_timeout=5000;
            PRAGMA journal_mode=WAL;
            PRAGMA synchronous=NORMAL;
            PRAGMA foreign_keys=ON;
            """;
        await cmd.ExecuteNonQueryAsync(cancellationToken).ConfigureAwait(false);
    }
}
