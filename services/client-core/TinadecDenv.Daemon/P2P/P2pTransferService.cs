using System.Buffers.Binary;
using System.Collections.Concurrent;
using System.Net;
using System.Net.Quic;
using System.Net.NetworkInformation;
using System.Net.Sockets;
using System.Runtime.Versioning;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Daemon.Network;
using TinadecDenv.Daemon.Storage;
using TinadecDenv.Protocol;
using TinadecDenv.Protocol.P2P;

namespace TinadecDenv.Daemon.P2P;

internal sealed class P2pTransferService : IAsyncDisposable
{
    private static ReadOnlySpan<byte> WireMagic => "DP2P"u8;
    private const byte OpGetChunk = 0x01;
    private const byte OpDone = 0x02;
    private const byte StatusOk = 0x00;
    private const byte StatusError = 0x01;

    private readonly SqliteClientCacheStore _cacheStore;
    private readonly FileSystemP2pPartStore _partStore;
    private readonly LocalWsHub _wsHub;
    private readonly DaemonOptions _options;
    private readonly Func<string, RtcSignalPayload, CancellationToken, Task>? _signalEmitter;
    private readonly P2pDirectDataPlane _directDataPlane;

    private readonly ConcurrentDictionary<string, OutgoingTransferEntry> _outgoing = new(StringComparer.Ordinal);
    private readonly ConcurrentDictionary<string, IncomingTransferEntry> _incoming = new(StringComparer.Ordinal);

    private readonly TcpListener _tcpListener;
    private readonly CancellationTokenSource _cts = new();
    private readonly Task _acceptLoopTask;
    private readonly int _listenPort;
    private readonly int? _quicPort;

    private sealed class OutgoingTransferEntry
    {
        public required P2pChunkManifest Manifest { get; init; }
        public required string SourceFilePath { get; init; }
        public required string SessionToken { get; init; }
        public required P2pSendFileRequest Request { get; init; }
    }

    private sealed class IncomingTransferEntry
    {
        public required P2pFileOfferDto Offer { get; init; }
        public required P2pSignalMetadata Metadata { get; init; }
        public required string? ChannelId { get; init; }
        public required string? FromUserId { get; init; }
        public required string? FromDeviceId { get; init; }
        public required string? ConversationId { get; init; }
    }

    public P2pTransferService(
        SqliteClientCacheStore cacheStore,
        FileSystemP2pPartStore partStore,
        LocalWsHub wsHub,
        DaemonOptions options,
        Func<string, RtcSignalPayload, CancellationToken, Task>? signalEmitter = null,
        Func<string, P2pOfferPayload, CancellationToken, Task>? p2pOfferEmitter = null,
        Func<string, P2pAnswerPayload, CancellationToken, Task>? p2pAnswerEmitter = null,
        Func<string, P2pIcePayload, CancellationToken, Task>? p2pIceEmitter = null,
        byte[]? ticketSigningKey = null,
        TimeProvider? timeProvider = null)
    {
        _cacheStore = cacheStore ?? throw new ArgumentNullException(nameof(cacheStore));
        _partStore = partStore ?? throw new ArgumentNullException(nameof(partStore));
        _wsHub = wsHub ?? throw new ArgumentNullException(nameof(wsHub));
        _options = options ?? throw new ArgumentNullException(nameof(options));
        _signalEmitter = signalEmitter;
        _directDataPlane = new P2pDirectDataPlane(
            options,
            partStore,
            p2pOfferEmitter,
            p2pAnswerEmitter,
            p2pIceEmitter,
            ticketSigningKey,
            timeProvider);

        _tcpListener = new TcpListener(options.P2pBindLoopbackOnly ? IPAddress.Loopback : IPAddress.Any, 0);
        _tcpListener.Start();
        _listenPort = ((IPEndPoint)_tcpListener.LocalEndpoint).Port;
        _quicPort = TryDetectQuicPort();
        _acceptLoopTask = Task.Run(() => AcceptTcpLoopAsync(_cts.Token));
    }

    public int ListenPort => _listenPort;
    public int MtlsListenPort => _directDataPlane.MtlsListenPort;
    public string LocalCertFingerprint => _directDataPlane.LocalCertFingerprint;
    public P2pDirectDataPlane DirectDataPlane => _directDataPlane;
    public int? QuicPort => _quicPort;
    public bool IsQuicRuntimeSupported => IsQuicAvailableOnHost();

    public Task<(P2pAnswerPayload Answer, P2pDirectSession Session)> HandleP2pOfferAsync(
        string? channelId,
        P2pOfferPayload offer,
        CancellationToken cancellationToken = default,
        Func<P2pAnswerPayload, CancellationToken, Task>? directAnswerSender = null)
        => _directDataPlane.HandleOfferAsync(channelId, offer, cancellationToken, directAnswerSender);

    public Task<P2pDirectSession> HandleP2pAnswerAsync(
        string? channelId,
        P2pAnswerPayload answer,
        CancellationToken cancellationToken = default)
        => _directDataPlane.HandleAnswerAsync(channelId, answer, cancellationToken);

    public Task<P2pDirectSession> HandleP2pIceAsync(
        string? channelId,
        P2pIcePayload ice,
        CancellationToken cancellationToken = default)
        => _directDataPlane.HandleIceAsync(channelId, ice, cancellationToken);

    public async Task<P2pSendFileResponse> SendFileAsync(
        P2pSendFileRequest request,
        CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(request);
        if (string.IsNullOrWhiteSpace(request.FilePath) || !File.Exists(request.FilePath))
        {
            throw new FileNotFoundException($"Source file not found: '{request.FilePath}'.");
        }

        var transferId = UuidV7.NewId("xfr_");
        var leafName = Path.GetFileName(request.FilePath);
        var sanitizedName = P2pFileNameSanitizer.SanitizeReceiveFileName(leafName);
        var mimeType = GuessMimeType(sanitizedName);

        await using var sourceStream = new FileStream(
            request.FilePath,
            FileMode.Open,
            FileAccess.Read,
            FileShare.Read,
            65536,
            useAsync: true);

        var manifest = await P2pChunker.BuildManifestAsync(
            sourceStream,
            transferId,
            sanitizedName,
            mimeType,
            LocalApiDefaults.P2pChunkSizeBytes,
            cancellationToken).ConfigureAwait(false);

        var sessionToken = Convert.ToHexStringLower(RandomNumberGenerator.GetBytes(32));
        var entry = new OutgoingTransferEntry
        {
            Manifest = manifest,
            SourceFilePath = Path.GetFullPath(request.FilePath),
            SessionToken = sessionToken,
            Request = request,
        };
        _outgoing[transferId] = entry;
        _directDataPlane.RegisterOutboundArtifact(transferId, entry.SourceFilePath, manifest);

        var nowMs = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
        await _cacheStore.UpsertP2pTransferAsync(new P2pTransferRecord
        {
            TransferId = transferId,
            Direction = "outbound",
            Status = P2pTransferStatusValues.Offering,
            FileName = manifest.Offer.FileName,
            MimeType = manifest.Offer.MimeType,
            SizeBytes = manifest.Offer.SizeBytes,
            Sha256Hex = manifest.Offer.Sha256Hex,
            ChunkSizeBytes = manifest.Offer.ChunkSizeBytes,
            ChunkCount = manifest.Offer.ChunkCount,
            PeerUserId = request.TargetUserId,
            PeerDeviceId = request.TargetDeviceId,
            ConversationId = request.ConversationId,
            ChannelId = request.ChannelId,
            CreatedAt = nowMs,
            UpdatedAt = nowMs,
        }, cancellationToken).ConfigureAwait(false);

        var signalMeta = new P2pSignalMetadata
        {
            TransferId = transferId,
            Host = (_options.P2pBindLoopbackOnly ? IPAddress.Loopback : GetAdvertisedAddress()).ToString(),
            TcpPort = _listenPort,
            QuicPort = _quicPort,
            SessionToken = sessionToken,
            ChunkSha256Hexes = manifest.ChunkSha256Hexes,
        };

        var signalPayload = new RtcSignalPayload
        {
            Kind = RtcSignalKindValues.P2pFileOffer,
            SessionRef = transferId,
            ConversationId = request.ConversationId,
            FromDeviceId = _options.DeviceId,
            ToUserId = request.TargetUserId,
            ToDeviceId = request.TargetDeviceId,
            Sdp = JsonSerializer.Serialize(signalMeta, DaemonJsonContext.Default.P2pSignalMetadata),
            FileOffer = manifest.Offer,
        };

        if (!string.IsNullOrEmpty(request.ChannelId) && _signalEmitter is not null)
        {
            await _signalEmitter(request.ChannelId, signalPayload, cancellationToken).ConfigureAwait(false);
        }

        await PublishProgressAsync(
            request.ChannelId,
            transferId,
            P2pTransferStatusValues.Offering,
            manifest.Offer.FileName,
            0,
            manifest.Offer.ChunkCount,
            manifest.Offer.SizeBytes).ConfigureAwait(false);

        return new P2pSendFileResponse
        {
            TransferId = transferId,
            Sha256Hex = manifest.Offer.Sha256Hex,
            SizeBytes = manifest.Offer.SizeBytes,
            ChunkCount = manifest.Offer.ChunkCount,
            Status = P2pTransferStatusValues.Offering,
        };
    }

    public async Task HandleIncomingSignalAsync(
        string? channelId,
        RtcSignalPayload signal,
        CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(signal);

        if (string.Equals(signal.Kind, RtcSignalKindValues.P2pFileOffer, StringComparison.Ordinal))
        {
            if (signal.FileOffer is null)
            {
                throw new InvalidDataException("p2p_file_offer missing file_offer payload.");
            }

            if (signal.FileOffer.ChunkSizeBytes <= 0 || signal.FileOffer.ChunkSizeBytes > WireProtocol.MaxPayloadBytes)
            {
                throw new ArgumentException(
                    $"Invalid P2P chunk_size_bytes {signal.FileOffer.ChunkSizeBytes}: must be between 1 and {WireProtocol.MaxPayloadBytes} bytes.");
            }

            if (signal.FileOffer.SizeBytes < 0 || signal.FileOffer.ChunkCount < 0)
            {
                throw new InvalidDataException("P2P file_offer size_bytes and chunk_count must be non-negative.");
            }

            if (signal.FileOffer.SizeBytes > 0 &&
                (((signal.FileOffer.SizeBytes - 1) / signal.FileOffer.ChunkSizeBytes) + 1) > int.MaxValue)
            {
                throw new InvalidDataException("P2P file_offer exceeds maximum addressable chunk count.");
            }

            if (!P2pFileNameSanitizer.TrySanitizeReceiveFileName(signal.FileOffer.FileName, out var safeName, out var error))
            {
                throw new ArgumentException($"Rejected unsafe P2P filename: {error}");
            }

            if (string.IsNullOrEmpty(signal.Sdp))
            {
                throw new InvalidDataException("p2p_file_offer missing SDP transport metadata.");
            }

            var meta = JsonSerializer.Deserialize(signal.Sdp, DaemonJsonContext.Default.P2pSignalMetadata)
                ?? throw new InvalidDataException("Invalid P2P signal metadata JSON.");

            if (string.IsNullOrWhiteSpace(meta.Host) ||
                meta.TcpPort is < 1 or > 65535 ||
                string.IsNullOrWhiteSpace(meta.SessionToken))
            {
                throw new InvalidDataException("Invalid P2P signal metadata transport fields (host, tcp_port, or session_token).");
            }

            var sanitizedOffer = signal.FileOffer with { FileName = safeName! };
            var existingState = await _partStore.LoadStateAsync(sanitizedOffer.TransferId, cancellationToken).ConfigureAwait(false);
            if (existingState is null)
            {
                var state = P2pPartTransferState.FromOffer(sanitizedOffer, meta.ChunkSha256Hexes);
                await _partStore.InitializePartAsync(state, cancellationToken).ConfigureAwait(false);
            }

            _incoming[sanitizedOffer.TransferId] = new IncomingTransferEntry
            {
                Offer = sanitizedOffer,
                Metadata = meta,
                ChannelId = channelId,
                FromUserId = signal.FromUserId,
                FromDeviceId = signal.FromDeviceId,
                ConversationId = signal.ConversationId,
            };

            var nowMs = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
            await _cacheStore.UpsertP2pTransferAsync(new P2pTransferRecord
            {
                TransferId = sanitizedOffer.TransferId,
                Direction = "inbound",
                Status = P2pTransferStatusValues.Offering,
                FileName = sanitizedOffer.FileName,
                MimeType = sanitizedOffer.MimeType,
                SizeBytes = sanitizedOffer.SizeBytes,
                Sha256Hex = sanitizedOffer.Sha256Hex,
                ChunkSizeBytes = sanitizedOffer.ChunkSizeBytes,
                ChunkCount = sanitizedOffer.ChunkCount,
                PeerUserId = signal.FromUserId,
                PeerDeviceId = signal.FromDeviceId,
                ConversationId = signal.ConversationId,
                ChannelId = channelId,
                CreatedAt = nowMs,
                UpdatedAt = nowMs,
            }, cancellationToken).ConfigureAwait(false);

            await PublishProgressAsync(
                channelId,
                sanitizedOffer.TransferId,
                P2pTransferStatusValues.Offering,
                sanitizedOffer.FileName,
                existingState?.Bitmap.CompletedCount ?? 0,
                sanitizedOffer.ChunkCount,
                sanitizedOffer.SizeBytes).ConfigureAwait(false);
        }
        else if (string.Equals(signal.Kind, RtcSignalKindValues.P2pFileReject, StringComparison.Ordinal))
        {
            var transferId = signal.SessionRef;
            var existing = await _cacheStore.GetP2pTransferAsync(transferId, cancellationToken).ConfigureAwait(false);
            if (existing is not null)
            {
                await _cacheStore.UpsertP2pTransferAsync(existing with
                {
                    Status = P2pTransferStatusValues.Rejected,
                    UpdatedAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
                }, cancellationToken).ConfigureAwait(false);

                await PublishProgressAsync(
                    channelId,
                    transferId,
                    P2pTransferStatusValues.Rejected,
                    existing.FileName,
                    0,
                    existing.ChunkCount,
                    existing.SizeBytes).ConfigureAwait(false);
            }
        }
    }

    public async Task<P2pAcceptFileResponse> AcceptFileAsync(
        P2pAcceptFileRequest request,
        CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(request);
        if (!_incoming.TryGetValue(request.TransferId, out var incoming))
        {
            throw new KeyNotFoundException($"No incoming P2P offer found for transfer '{request.TransferId}'.");
        }

        if (!request.Accept)
        {
            await _partStore.DeletePartAsync(request.TransferId, cancellationToken).ConfigureAwait(false);
            var existingRecord = await _cacheStore.GetP2pTransferAsync(request.TransferId, cancellationToken).ConfigureAwait(false);
            if (existingRecord is not null)
            {
                await _cacheStore.UpsertP2pTransferAsync(existingRecord with
                {
                    Status = P2pTransferStatusValues.Rejected,
                    UpdatedAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
                }, cancellationToken).ConfigureAwait(false);
            }

            if (!string.IsNullOrEmpty(incoming.ChannelId) && _signalEmitter is not null)
            {
                await _signalEmitter(incoming.ChannelId, new RtcSignalPayload
                {
                    Kind = RtcSignalKindValues.P2pFileReject,
                    SessionRef = request.TransferId,
                    ConversationId = incoming.ConversationId,
                    FromDeviceId = _options.DeviceId,
                    ToUserId = incoming.FromUserId,
                    ToDeviceId = incoming.FromDeviceId,
                }, cancellationToken).ConfigureAwait(false);
            }

            await PublishProgressAsync(
                incoming.ChannelId,
                request.TransferId,
                P2pTransferStatusValues.Rejected,
                incoming.Offer.FileName,
                0,
                incoming.Offer.ChunkCount,
                incoming.Offer.SizeBytes).ConfigureAwait(false);

            return new P2pAcceptFileResponse
            {
                TransferId = request.TransferId,
                Status = P2pTransferStatusValues.Rejected,
            };
        }

        var targetInboxDir = ResolveSafeSaveDir(request.SaveDir);
        var state = await _partStore.LoadStateAsync(request.TransferId, cancellationToken).ConfigureAwait(false)
            ?? P2pPartTransferState.FromOffer(incoming.Offer, incoming.Metadata.ChunkSha256Hexes);
        await _partStore.InitializePartAsync(state, cancellationToken).ConfigureAwait(false);

        await UpdateTransferStatusAsync(request.TransferId, P2pTransferStatusValues.Transferring, null, cancellationToken).ConfigureAwait(false);

        try
        {
            var missingChunks = state.GetMissingChunks();
            if (missingChunks.Count > 0)
            {
                await ReceiveMissingChunksOverTcpAsync(incoming, state, missingChunks, cancellationToken).ConfigureAwait(false);
            }

            var savedPath = await _partStore.FinalizeToDirectoryAsync(
                request.TransferId,
                incoming.Offer.FileName,
                targetInboxDir,
                cancellationToken).ConfigureAwait(false);

            await UpdateTransferStatusAsync(request.TransferId, P2pTransferStatusValues.Completed, savedPath, cancellationToken).ConfigureAwait(false);
            await PublishProgressAsync(
                incoming.ChannelId,
                request.TransferId,
                P2pTransferStatusValues.Completed,
                incoming.Offer.FileName,
                incoming.Offer.ChunkCount,
                incoming.Offer.ChunkCount,
                incoming.Offer.SizeBytes,
                savedPath).ConfigureAwait(false);

            return new P2pAcceptFileResponse
            {
                TransferId = request.TransferId,
                Status = P2pTransferStatusValues.Completed,
                SavedPath = savedPath,
            };
        }
        catch (Exception ex) when (ex is not OperationCanceledException)
        {
            await UpdateTransferStatusAsync(request.TransferId, P2pTransferStatusValues.Failed, null, cancellationToken).ConfigureAwait(false);
            await PublishProgressAsync(
                incoming.ChannelId,
                request.TransferId,
                P2pTransferStatusValues.Failed,
                incoming.Offer.FileName,
                state.Bitmap.CompletedCount,
                incoming.Offer.ChunkCount,
                incoming.Offer.SizeBytes,
                error: ex.Message).ConfigureAwait(false);
            throw;
        }
    }

    private async Task ReceiveMissingChunksOverTcpAsync(
        IncomingTransferEntry incoming,
        P2pPartTransferState state,
        IReadOnlyList<int> missingChunks,
        CancellationToken cancellationToken)
    {
        using var client = new TcpClient();
        await client.ConnectAsync(incoming.Metadata.Host, incoming.Metadata.TcpPort, cancellationToken).ConfigureAwait(false);
        await using var stream = client.GetStream();

        // Send authenticated handshake: Magic(4) + TransferIdLen(2) + TransferId + TokenLen(2) + Token
        var transferBytes = Encoding.UTF8.GetBytes(incoming.Offer.TransferId);
        var tokenBytes = Encoding.UTF8.GetBytes(incoming.Metadata.SessionToken);
        var hello = new byte[4 + 2 + transferBytes.Length + 2 + tokenBytes.Length];
        WireMagic.CopyTo(hello);
        BinaryPrimitives.WriteUInt16BigEndian(hello.AsSpan(4, 2), (ushort)transferBytes.Length);
        transferBytes.CopyTo(hello.AsSpan(6));
        BinaryPrimitives.WriteUInt16BigEndian(hello.AsSpan(6 + transferBytes.Length, 2), (ushort)tokenBytes.Length);
        tokenBytes.CopyTo(hello.AsSpan(8 + transferBytes.Length));
        await stream.WriteAsync(hello, cancellationToken).ConfigureAwait(false);

        var statusBuf = new byte[1];
        await ReadExactAsync(stream, statusBuf, cancellationToken).ConfigureAwait(false);
        if (statusBuf[0] != StatusOk)
        {
            throw new UnauthorizedAccessException($"P2P sender rejected session authentication for '{incoming.Offer.TransferId}'.");
        }

        var requestBuf = new byte[5];
        var headerBuf = new byte[5];

        foreach (var chunkIndex in missingChunks)
        {
            requestBuf[0] = OpGetChunk;
            BinaryPrimitives.WriteInt32BigEndian(requestBuf.AsSpan(1, 4), chunkIndex);
            await stream.WriteAsync(requestBuf, cancellationToken).ConfigureAwait(false);

            await ReadExactAsync(stream, headerBuf, cancellationToken).ConfigureAwait(false);
            if (headerBuf[0] != StatusOk)
            {
                throw new IOException($"Sender failed serving chunk {chunkIndex} for transfer '{incoming.Offer.TransferId}'.");
            }

            var len = BinaryPrimitives.ReadInt32BigEndian(headerBuf.AsSpan(1, 4));
            var expectedLen = P2pChunker.GetExpectedChunkLength(state.SizeBytes, state.ChunkCount, chunkIndex, state.ChunkSizeBytes);
            if (len < 0 || len > WireProtocol.MaxPayloadBytes || len != expectedLen)
            {
                throw new InvalidDataException($"Chunk {chunkIndex} length mismatch: expected {expectedLen}, got {len}.");
            }

            var chunkData = new byte[len];
            await ReadExactAsync(stream, chunkData, cancellationToken).ConfigureAwait(false);

            await _partStore.WriteChunkAsync(incoming.Offer.TransferId, chunkIndex, chunkData, cancellationToken).ConfigureAwait(false);
            state.Bitmap.MarkChunk(chunkIndex);

            await PublishProgressAsync(
                incoming.ChannelId,
                incoming.Offer.TransferId,
                P2pTransferStatusValues.Transferring,
                incoming.Offer.FileName,
                state.Bitmap.CompletedCount,
                state.ChunkCount,
                state.SizeBytes).ConfigureAwait(false);
        }

        requestBuf[0] = OpDone;
        BinaryPrimitives.WriteInt32BigEndian(requestBuf.AsSpan(1, 4), 0);
        await stream.WriteAsync(requestBuf, cancellationToken).ConfigureAwait(false);
    }

    private async Task AcceptTcpLoopAsync(CancellationToken cancellationToken)
    {
        while (!cancellationToken.IsCancellationRequested)
        {
            TcpClient? client = null;
            try
            {
                client = await _tcpListener.AcceptTcpClientAsync(cancellationToken).ConfigureAwait(false);
                _ = Task.Run(() => ServeTcpClientAsync(client, cancellationToken), cancellationToken);
            }
            catch (OperationCanceledException)
            {
                client?.Dispose();
                break;
            }
            catch (SocketException)
            {
                client?.Dispose();
                if (cancellationToken.IsCancellationRequested)
                {
                    break;
                }
            }
        }
    }

    private async Task ServeTcpClientAsync(TcpClient client, CancellationToken cancellationToken)
    {
        using var owned = client;
        try
        {
            await using var stream = owned.GetStream();
            var magicAndLen = new byte[6];
            await ReadExactAsync(stream, magicAndLen, cancellationToken).ConfigureAwait(false);
            if (!magicAndLen.AsSpan(0, 4).SequenceEqual(WireMagic))
            {
                return;
            }

            var transferIdLen = BinaryPrimitives.ReadUInt16BigEndian(magicAndLen.AsSpan(4, 2));
            if (transferIdLen == 0 || transferIdLen > 256)
            {
                return;
            }

            var transferBytes = new byte[transferIdLen];
            await ReadExactAsync(stream, transferBytes, cancellationToken).ConfigureAwait(false);
            var transferId = Encoding.UTF8.GetString(transferBytes);

            var tokenLenBuf = new byte[2];
            await ReadExactAsync(stream, tokenLenBuf, cancellationToken).ConfigureAwait(false);
            var tokenLen = BinaryPrimitives.ReadUInt16BigEndian(tokenLenBuf);
            if (tokenLen == 0 || tokenLen > 512)
            {
                return;
            }

            var tokenBytes = new byte[tokenLen];
            await ReadExactAsync(stream, tokenBytes, cancellationToken).ConfigureAwait(false);

            if (!_outgoing.TryGetValue(transferId, out var outgoing) ||
                !CryptographicOperations.FixedTimeEquals(tokenBytes, Encoding.UTF8.GetBytes(outgoing.SessionToken)))
            {
                await stream.WriteAsync(new[] { StatusError }, cancellationToken).ConfigureAwait(false);
                return;
            }

            await stream.WriteAsync(new[] { StatusOk }, cancellationToken).ConfigureAwait(false);

            await using var fs = new FileStream(
                outgoing.SourceFilePath,
                FileMode.Open,
                FileAccess.Read,
                FileShare.Read,
                65536,
                useAsync: true);

            var reqBuf = new byte[5];
            var chunkHeader = new byte[5];
            var offer = outgoing.Manifest.Offer;
            var chunkBuffer = new byte[offer.ChunkSizeBytes];

            while (!cancellationToken.IsCancellationRequested)
            {
                var readHeader = await TryReadExactAsync(stream, reqBuf, cancellationToken).ConfigureAwait(false);
                if (!readHeader || reqBuf[0] == OpDone)
                {
                    break;
                }

                if (reqBuf[0] != OpGetChunk)
                {
                    await stream.WriteAsync(new byte[] { StatusError, 0, 0, 0, 0 }, cancellationToken).ConfigureAwait(false);
                    break;
                }

                var chunkIndex = BinaryPrimitives.ReadInt32BigEndian(reqBuf.AsSpan(1, 4));
                if (chunkIndex < 0 || chunkIndex >= offer.ChunkCount)
                {
                    await stream.WriteAsync(new byte[] { StatusError, 0, 0, 0, 0 }, cancellationToken).ConfigureAwait(false);
                    continue;
                }

                var expectedLen = P2pChunker.GetExpectedChunkLength(offer.SizeBytes, offer.ChunkCount, chunkIndex, offer.ChunkSizeBytes);
                fs.Seek((long)chunkIndex * offer.ChunkSizeBytes, SeekOrigin.Begin);
                await ReadExactAsync(fs, chunkBuffer.AsMemory(0, expectedLen), cancellationToken).ConfigureAwait(false);

                chunkHeader[0] = StatusOk;
                BinaryPrimitives.WriteInt32BigEndian(chunkHeader.AsSpan(1, 4), expectedLen);
                await stream.WriteAsync(chunkHeader, cancellationToken).ConfigureAwait(false);
                await stream.WriteAsync(chunkBuffer.AsMemory(0, expectedLen), cancellationToken).ConfigureAwait(false);
            }
        }
        catch (Exception ex) when (ex is IOException or OperationCanceledException or ObjectDisposedException)
        {
        }
    }

    private string ResolveSafeSaveDir(string? requestedSaveDir)
    {
        if (string.IsNullOrWhiteSpace(requestedSaveDir))
        {
            return _partStore.InboxRoot;
        }

        if (requestedSaveDir.Contains("..", StringComparison.Ordinal))
        {
            throw new ArgumentException("save_dir cannot contain path traversal segments.", nameof(requestedSaveDir));
        }

        var comparison = OperatingSystem.IsWindows() ? StringComparison.OrdinalIgnoreCase : StringComparison.Ordinal;
        var normalizedRoot = Path.TrimEndingDirectorySeparator(Path.GetFullPath(_partStore.InboxRoot));
        var resolved = Path.TrimEndingDirectorySeparator(Path.GetFullPath(requestedSaveDir));

        if (string.Equals(resolved, normalizedRoot, comparison))
        {
            return resolved;
        }

        var rootWithSep = normalizedRoot + Path.DirectorySeparatorChar;
        if (resolved.StartsWith(rootWithSep, comparison))
        {
            return resolved;
        }

        throw new ArgumentException($"save_dir '{requestedSaveDir}' must reside within '{normalizedRoot}'.", nameof(requestedSaveDir));
    }

    private async Task UpdateTransferStatusAsync(
        string transferId,
        string status,
        string? savedPath,
        CancellationToken cancellationToken)
    {
        var existing = await _cacheStore.GetP2pTransferAsync(transferId, cancellationToken).ConfigureAwait(false);
        if (existing is not null)
        {
            await _cacheStore.UpsertP2pTransferAsync(existing with
            {
                Status = status,
                SavedPath = savedPath ?? existing.SavedPath,
                UpdatedAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
            }, cancellationToken).ConfigureAwait(false);
        }
    }

    private Task PublishProgressAsync(
        string? channelId,
        string transferId,
        string status,
        string fileName,
        int completedChunks,
        int chunkCount,
        long sizeBytes,
        string? savedPath = null,
        string? error = null)
    {
        var payload = new P2pProgressEventPayload
        {
            TransferId = transferId,
            Status = status,
            FileName = fileName,
            CompletedChunks = completedChunks,
            ChunkCount = chunkCount,
            SizeBytes = sizeBytes,
            SavedPath = savedPath,
            Error = error,
        };
        var elem = JsonSerializer.SerializeToElement(payload, DaemonJsonContext.Default.P2pProgressEventPayload);
        return _wsHub.PublishAsync(LocalWsEventTypeValues.P2pProgress, channelId, elem);
    }

    private static async Task ReadExactAsync(Stream stream, Memory<byte> buffer, CancellationToken cancellationToken)
    {
        var offset = 0;
        while (offset < buffer.Length)
        {
            var read = await stream.ReadAsync(buffer[offset..], cancellationToken).ConfigureAwait(false);
            if (read == 0)
            {
                throw new EndOfStreamException("Unexpected EOF on P2P stream.");
            }

            offset += read;
        }
    }

    private static async Task<bool> TryReadExactAsync(Stream stream, Memory<byte> buffer, CancellationToken cancellationToken)
    {
        var offset = 0;
        while (offset < buffer.Length)
        {
            var read = await stream.ReadAsync(buffer[offset..], cancellationToken).ConfigureAwait(false);
            if (read == 0)
            {
                return false;
            }

            offset += read;
        }

        return true;
    }

    private static string GuessMimeType(string fileName)
    {
        var ext = Path.GetExtension(fileName).ToLowerInvariant();
        return ext switch
        {
            ".txt" or ".md" or ".log" => "text/plain",
            ".json" => "application/json",
            ".pdf" => "application/pdf",
            ".png" => "image/png",
            ".jpg" or ".jpeg" => "image/jpeg",
            ".zip" => "application/zip",
            ".gz" or ".tgz" => "application/gzip",
            _ => "application/octet-stream",
        };
    }

    private static IPAddress GetAdvertisedAddress() => NetworkInterface.GetAllNetworkInterfaces()
        .Where(adapter => adapter.OperationalStatus == OperationalStatus.Up && adapter.NetworkInterfaceType != NetworkInterfaceType.Loopback)
        .Select(adapter => adapter.GetIPProperties())
        .OrderByDescending(properties => properties.GatewayAddresses.Count != 0)
        .SelectMany(properties => properties.UnicastAddresses)
        .Select(address => address.Address)
        .FirstOrDefault(address => address.AddressFamily == AddressFamily.InterNetwork && !IPAddress.IsLoopback(address)) ?? IPAddress.Loopback;

    private static bool IsQuicAvailableOnHost()
    {
        if (OperatingSystem.IsWindows() || OperatingSystem.IsLinux() || OperatingSystem.IsMacOS())
        {
            return CheckQuicSupportedPlatform();
        }

        return false;
    }

    [SupportedOSPlatform("windows")]
    [SupportedOSPlatform("linux")]
    [SupportedOSPlatform("macos")]
    private static bool CheckQuicSupportedPlatform()
        => QuicListener.IsSupported && QuicConnection.IsSupported;

    private static int? TryDetectQuicPort()
    {
        // Runtime-gated QUIC availability check; when msquic is available, a QuicListener can bind
        // alongside the TCP fallback with a self-signed ephemeral cert.
        return null;
    }

    public async ValueTask DisposeAsync()
    {
        await _cts.CancelAsync().ConfigureAwait(false);
        _tcpListener.Stop();
        try
        {
            await _acceptLoopTask.ConfigureAwait(false);
        }
        catch (OperationCanceledException)
        {
        }
        _cts.Dispose();
        await _directDataPlane.DisposeAsync().ConfigureAwait(false);
    }
}
