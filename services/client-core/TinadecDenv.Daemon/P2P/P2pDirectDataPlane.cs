using System.Buffers.Binary;
using System.Collections.Concurrent;
using System.Net;
using System.Net.NetworkInformation;
using System.Net.Security;
using System.Net.Sockets;
using System.Security.Authentication;
using System.Security.Cryptography;
using System.Security.Cryptography.X509Certificates;
using System.Text;
using System.Text.Json;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Protocol;
using TinadecDenv.Protocol.P2P;

namespace TinadecDenv.Daemon.P2P;

internal sealed record P2pDirectSession
{
    public required string SessionId { get; init; }
    public string? ChannelId { get; init; }
    public required string LocalNodeId { get; init; }
    public required string PeerNodeId { get; init; }
    public required string SelectedTransport { get; init; }
    public required string Ticket { get; init; }
    public required long TicketExpiresAtMs { get; init; }
    public required string LocalCertFingerprint { get; init; }
    public string? RemoteCertFingerprint { get; init; }
    public string? RemoteHost { get; init; }
    public int? RemotePort { get; init; }
    public string Purpose { get; init; } = "artifact_transfer";
    public string? TransferId { get; init; }
    public string State { get; init; } = "offered"; // offered | answered | established
    public bool BypassedRelay => P2pTransportNegotiator.IsDirectTransport(SelectedTransport);
    public IReadOnlyList<P2pDirectEndpointCandidate> RankedCandidates { get; init; } = [];
    public IReadOnlyList<string> IceCandidates { get; init; } = [];
}

/// <summary>
/// Direct encrypted mTLS P2P data-plane supporting:
/// - Control-plane signaling negotiation (`p2p.offer` / `p2p.answer` / `p2p.ice`)
/// - Strict transport priority (`lan > tailscale > ice > relay`)
/// - Short-lived ticket validation (expiry, scope, replay protection) + mTLS SHA-256 cert fingerprint pinning
/// - Direct artifact chunk transfer (into isolated FileSystemP2pPartStore staging, never executing received files)
/// - Direct high-frequency remote tool invoke/result payload transport bypassing cloud relay
/// </summary>
internal sealed class P2pDirectDataPlane : IAsyncDisposable
{
    private static ReadOnlySpan<byte> DirectMagic => "DP2D"u8;
    private const byte ChannelArtifactTransfer = 0x01;
    private const byte ChannelRemoteToolPayload = 0x02;
    private const byte OpGetChunk = 0x01;
    private const byte OpDone = 0x02;
    private const byte StatusOk = 0x00;
    private const byte StatusError = 0x01;
    private const int MaxToolFrameBytes = (int)WireProtocol.MaxPayloadBytes;

    private readonly DaemonOptions _options;
    private readonly FileSystemP2pPartStore _partStore;
    private readonly P2pMtlsIdentity _identity;
    private readonly TimeProvider _timeProvider;
    private readonly byte[] _ticketSigningKey;
    private readonly bool _enforceHmacVerification;
    private readonly Func<string, P2pOfferPayload, CancellationToken, Task>? _offerEmitter;
    private readonly Func<string, P2pAnswerPayload, CancellationToken, Task>? _answerEmitter;
    private readonly Func<string, P2pIcePayload, CancellationToken, Task>? _iceEmitter;

    private readonly ConcurrentDictionary<string, P2pDirectSession> _sessions = new(StringComparer.Ordinal);
    private readonly ConcurrentDictionary<string, long> _consumedTicketIds = new(StringComparer.Ordinal);
    private readonly ConcurrentDictionary<string, RegisteredArtifact> _outboundArtifacts = new(StringComparer.Ordinal);

    private readonly TcpListener _mtlsListener;
    private readonly CancellationTokenSource _cts = new();
    private readonly Task _acceptLoopTask;
    private readonly int _mtlsListenPort;

    private Func<ToolRemoteInvokePayload, CancellationToken, Task<ToolRemoteResultPayload>>? _remoteToolHandler;

    private sealed record RegisteredArtifact(string SourceFilePath, P2pChunkManifest Manifest);

    public P2pDirectDataPlane(
        DaemonOptions options,
        FileSystemP2pPartStore partStore,
        Func<string, P2pOfferPayload, CancellationToken, Task>? offerEmitter = null,
        Func<string, P2pAnswerPayload, CancellationToken, Task>? answerEmitter = null,
        Func<string, P2pIcePayload, CancellationToken, Task>? iceEmitter = null,
        byte[]? ticketSigningKey = null,
        TimeProvider? timeProvider = null)
    {
        _options = options ?? throw new ArgumentNullException(nameof(options));
        _partStore = partStore ?? throw new ArgumentNullException(nameof(partStore));
        _offerEmitter = offerEmitter;
        _answerEmitter = answerEmitter;
        _iceEmitter = iceEmitter;
        _timeProvider = timeProvider ?? TimeProvider.System;
        _enforceHmacVerification = ticketSigningKey is { Length: > 0 };
        _ticketSigningKey = ticketSigningKey is { Length: > 0 }
            ? (byte[])ticketSigningKey.Clone()
            : RandomNumberGenerator.GetBytes(32);

        _identity = P2pMtlsIdentity.CreateEphemeral(options.DeviceId);
        _mtlsListener = new TcpListener(options.P2pBindLoopbackOnly ? IPAddress.Loopback : IPAddress.Any, 0);
        _mtlsListener.Start();
        _mtlsListenPort = ((IPEndPoint)_mtlsListener.LocalEndpoint).Port;
        _acceptLoopTask = Task.Run(() => AcceptMtlsLoopAsync(_cts.Token));
    }

    public int MtlsListenPort => _mtlsListenPort;
    public string LocalCertFingerprint => _identity.FingerprintSha256Hex;

    public void SetRemoteToolHandler(
        Func<ToolRemoteInvokePayload, CancellationToken, Task<ToolRemoteResultPayload>> handler)
    {
        _remoteToolHandler = handler ?? throw new ArgumentNullException(nameof(handler));
    }

    public void RegisterOutboundArtifact(string transferId, string sourceFilePath, P2pChunkManifest manifest)
    {
        ArgumentException.ThrowIfNullOrEmpty(transferId);
        ArgumentException.ThrowIfNullOrEmpty(sourceFilePath);
        ArgumentNullException.ThrowIfNull(manifest);
        _outboundArtifacts[transferId] = new RegisteredArtifact(Path.GetFullPath(sourceFilePath), manifest);
    }

    public bool TryGetSession(string sessionId, out P2pDirectSession? session)
        => _sessions.TryGetValue(sessionId, out session);

    public IReadOnlyList<P2pDirectEndpointCandidate> DiscoverLocalCandidates(
        IEnumerable<P2pDirectEndpointCandidate>? additionalCandidates = null)
    {
        var list = new List<P2pDirectEndpointCandidate>();
        if (_options.P2pBindLoopbackOnly)
        {
            list.Add(new P2pDirectEndpointCandidate
            {
                TransportHint = P2pTransportHintValues.Lan,
                Endpoint = $"127.0.0.1:{_mtlsListenPort}",
                MtlsCertFingerprint = _identity.FingerprintSha256Hex,
                EstimatedRttMs = 1,
                Healthy = true,
            });
        }
        else
        {
            var (lanIp, tailscaleIp) = DetectLocalInterfaces();
            list.Add(new P2pDirectEndpointCandidate
            {
                TransportHint = P2pTransportHintValues.Lan,
                Endpoint = $"{lanIp}:{_mtlsListenPort}",
                MtlsCertFingerprint = _identity.FingerprintSha256Hex,
                EstimatedRttMs = 2,
                Healthy = true,
            });

            if (tailscaleIp is not null)
            {
                list.Add(new P2pDirectEndpointCandidate
                {
                    TransportHint = P2pTransportHintValues.Tailscale,
                    Endpoint = $"{tailscaleIp}:{_mtlsListenPort}",
                    MtlsCertFingerprint = _identity.FingerprintSha256Hex,
                    EstimatedRttMs = 15,
                    Healthy = true,
                });
            }
        }

        if (additionalCandidates is not null)
        {
            list.AddRange(additionalCandidates);
        }

        return P2pTransportNegotiator.RankCandidates(list);
    }

    public async Task<(P2pOfferPayload Offer, P2pDirectSession Session)> CreateOfferAsync(
        string? channelId,
        string targetNodeId,
        string purpose = "artifact_transfer",
        IEnumerable<P2pDirectEndpointCandidate>? extraCandidates = null,
        string? transferId = null,
        string? expectedRemoteCertFingerprint = null,
        TimeSpan? ticketTtl = null,
        CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrWhiteSpace(targetNodeId);

        var ranked = DiscoverLocalCandidates(extraCandidates);
        if (ranked.Count == 0)
        {
            throw new InvalidOperationException("No healthy P2P data-plane endpoint candidates available.");
        }

        var selected = ranked[0];
        if (!P2pDirectSignalingCodec.TryParseHostPort(selected.Endpoint, out var host, out var port))
        {
            throw new InvalidOperationException($"Selected endpoint '{selected.Endpoint}' is not a valid host:port.");
        }

        var ttl = ticketTtl ?? P2pDirectTicketVerifier.DefaultTicketTtl;
        if (ttl <= TimeSpan.Zero || ttl > P2pDirectTicketVerifier.MaxTicketTtl)
        {
            throw new ArgumentOutOfRangeException(
                nameof(ticketTtl),
                $"Ticket TTL must be > 0 and <= {P2pDirectTicketVerifier.MaxTicketTtl.TotalSeconds}s.");
        }

        var sessionId = UuidV7.NewId("p2p_");
        var nowMs = _timeProvider.GetUtcNow().ToUnixTimeMilliseconds();
        var expiresAtMs = nowMs + (long)ttl.TotalMilliseconds;

        var claims = new P2pTicketClaims
        {
            TicketId = UuidV7.NewId("tkt_"),
            SessionId = sessionId,
            SpaceId = channelId ?? string.Empty,
            SourceNodeId = _options.DeviceId,
            TargetNodeId = targetNodeId.Trim(),
            TransportHint = selected.TransportHint,
            Purpose = purpose,
            ClientCertFingerprint = _identity.FingerprintSha256Hex,
            ServerCertFingerprint = string.IsNullOrWhiteSpace(expectedRemoteCertFingerprint)
                ? null
                : P2pDirectTicketVerifier.NormalizeCertFingerprint(expectedRemoteCertFingerprint),
            IssuedAtMs = nowMs,
            ExpiresAtMs = expiresAtMs,
        };

        var ticket = P2pDirectTicketVerifier.IssueSignedTicket(claims, _ticketSigningKey);
        var descriptor = new P2pDirectEndpointDescriptor
        {
            Host = host,
            Port = port,
            MtlsCertFingerprint = _identity.FingerprintSha256Hex,
            Purpose = purpose,
            TransferId = transferId,
            TicketExpiresAtMs = expiresAtMs,
            Candidates = ranked,
        };

        var offer = new P2pOfferPayload
        {
            SessionId = sessionId,
            TargetNodeId = targetNodeId.Trim(),
            TransportHint = selected.TransportHint,
            Ticket = ticket,
            SdpOrEndpoint = P2pDirectSignalingCodec.SerializeDescriptor(descriptor),
        };

        var session = new P2pDirectSession
        {
            SessionId = sessionId,
            ChannelId = channelId,
            LocalNodeId = _options.DeviceId,
            PeerNodeId = targetNodeId.Trim(),
            SelectedTransport = selected.TransportHint,
            Ticket = ticket,
            TicketExpiresAtMs = expiresAtMs,
            LocalCertFingerprint = _identity.FingerprintSha256Hex,
            RemoteCertFingerprint = claims.ServerCertFingerprint,
            Purpose = purpose,
            TransferId = transferId,
            State = "offered",
            RankedCandidates = ranked,
        };
        _sessions[sessionId] = session;

        if (!string.IsNullOrEmpty(channelId) && _offerEmitter is not null)
        {
            await _offerEmitter(channelId, offer, cancellationToken).ConfigureAwait(false);
        }

        return (offer, session);
    }

    public async Task<(P2pAnswerPayload Answer, P2pDirectSession Session)> HandleOfferAsync(
        string? channelId,
        P2pOfferPayload offer,
        CancellationToken cancellationToken = default,
        Func<P2pAnswerPayload, CancellationToken, Task>? directAnswerSender = null)
    {
        ArgumentNullException.ThrowIfNull(offer);

        if (string.IsNullOrWhiteSpace(offer.SessionId) ||
            string.IsNullOrWhiteSpace(offer.TargetNodeId) ||
            string.IsNullOrWhiteSpace(offer.Ticket) ||
            string.IsNullOrWhiteSpace(offer.SdpOrEndpoint))
        {
            throw new InvalidDataException("p2p.offer missing required fields (session_id, target_node_id, ticket, or sdp_or_endpoint).");
        }

        var normalizedHint = P2pTransportNegotiator.NormalizeTransportHint(offer.TransportHint);
        if (!P2pTransportHintValues.IsValid(normalizedHint))
        {
            throw new ArgumentException($"Unsupported P2P transport_hint '{offer.TransportHint}'.");
        }

        var hasDescriptor = P2pDirectSignalingCodec.TryParseEndpointDescriptor(offer.SdpOrEndpoint, out var descriptor) &&
                            descriptor is not null;
        var descriptorCertFp = hasDescriptor ? descriptor!.MtlsCertFingerprint : null;

        var nowMs = _timeProvider.GetUtcNow().ToUnixTimeMilliseconds();
        long expiresAtMs;
        string? ticketClientFp = null;
        string? ticketServerFp = null;
        string? peerNodeId = null;
        string purpose = "artifact_transfer";

        if (_enforceHmacVerification)
        {
            var scope = new P2pTicketVerifyScope
            {
                SessionId = offer.SessionId,
                SpaceId = channelId,
                TargetNodeId = _options.DeviceId,
                ClientCertFingerprint = descriptorCertFp,
                ServerCertFingerprint = _identity.FingerprintSha256Hex,
            };
            if (!P2pDirectTicketVerifier.VerifySignedTicket(offer.Ticket, _ticketSigningKey, scope, nowMs, out var verifiedClaims, out var err) ||
                verifiedClaims is null)
            {
                throw new UnauthorizedAccessException($"Rejected p2p.offer ticket: {err}");
            }

            expiresAtMs = verifiedClaims.ExpiresAtMs;
            ticketClientFp = verifiedClaims.ClientCertFingerprint;
            ticketServerFp = verifiedClaims.ServerCertFingerprint;
            peerNodeId = verifiedClaims.SourceNodeId;
            if (!string.IsNullOrWhiteSpace(verifiedClaims.Purpose))
            {
                purpose = verifiedClaims.Purpose;
            }
        }
        else if (P2pDirectTicketVerifier.TryParseClaims(offer.Ticket, out var parsedClaims, out _) && parsedClaims is not null)
        {
            var scope = new P2pTicketVerifyScope
            {
                SessionId = offer.SessionId,
                ClientCertFingerprint = descriptorCertFp ?? parsedClaims.ClientCertFingerprint,
                ServerCertFingerprint = _identity.FingerprintSha256Hex,
            };
            if (!P2pDirectTicketVerifier.ValidateClaimsScopeAndLifetime(parsedClaims, scope, nowMs, out var err))
            {
                throw new UnauthorizedAccessException($"Rejected p2p.offer ticket: {err}");
            }

            expiresAtMs = parsedClaims.ExpiresAtMs;
            ticketClientFp = parsedClaims.ClientCertFingerprint;
            ticketServerFp = parsedClaims.ServerCertFingerprint;
            peerNodeId = parsedClaims.SourceNodeId;
            if (!string.IsNullOrWhiteSpace(parsedClaims.Purpose))
            {
                purpose = parsedClaims.Purpose;
            }
        }
        else
        {
            expiresAtMs = nowMs + (long)P2pDirectTicketVerifier.DefaultTicketTtl.TotalMilliseconds;
        }

        // Collect all offered candidate routes from descriptor or raw host:port.
        var offeredCandidates = new List<P2pDirectEndpointCandidate>();
        string? remoteCertFp = ticketClientFp;
        string? transferId = null;

        if (hasDescriptor && descriptor is not null)
        {
            if (descriptor.TicketExpiresAtMs is { } descExp && descExp <= nowMs)
            {
                throw new UnauthorizedAccessException("Rejected expired p2p.offer descriptor.");
            }

            if (ticketClientFp is not null &&
                !P2pDirectTicketVerifier.VerifyCertFingerprint(descriptor.MtlsCertFingerprint, ticketClientFp))
            {
                throw new UnauthorizedAccessException("p2p.offer mTLS certificate fingerprint does not match ticket claim.");
            }

            remoteCertFp = descriptor.MtlsCertFingerprint;
            transferId = descriptor.TransferId;
            if (!string.IsNullOrWhiteSpace(descriptor.Purpose))
            {
                purpose = descriptor.Purpose;
            }

            offeredCandidates.Add(new P2pDirectEndpointCandidate
            {
                TransportHint = normalizedHint,
                Endpoint = $"{descriptor.Host}:{descriptor.Port}",
                MtlsCertFingerprint = descriptor.MtlsCertFingerprint,
                Healthy = true,
            });

            if (descriptor.Candidates is { Count: > 0 })
            {
                offeredCandidates.AddRange(descriptor.Candidates);
            }
        }
        else if (P2pDirectSignalingCodec.TryParseHostPort(offer.SdpOrEndpoint, out var rawHost, out var rawPort))
        {
            offeredCandidates.Add(new P2pDirectEndpointCandidate
            {
                TransportHint = normalizedHint,
                Endpoint = $"{rawHost}:{rawPort}",
                MtlsCertFingerprint = remoteCertFp,
                Healthy = true,
            });
        }
        else
        {
            throw new InvalidDataException("p2p.offer sdp_or_endpoint is neither a valid endpoint descriptor nor host:port.");
        }

        var rankedOffered = P2pTransportNegotiator.RankCandidates(offeredCandidates);
        if (rankedOffered.Count == 0)
        {
            throw new InvalidDataException("p2p.offer contains no valid healthy endpoint candidates.");
        }

        var bestOffered = rankedOffered[0];
        if (!P2pDirectSignalingCodec.TryParseHostPort(bestOffered.Endpoint, out var bestHost, out var bestPort))
        {
            throw new InvalidDataException($"Best offered endpoint '{bestOffered.Endpoint}' is invalid.");
        }

        remoteCertFp ??= bestOffered.MtlsCertFingerprint;
        if (P2pTransportNegotiator.IsDirectTransport(bestOffered.TransportHint) &&
            string.IsNullOrWhiteSpace(remoteCertFp))
        {
            throw new UnauthorizedAccessException("Direct P2P offer requires a valid mTLS SHA-256 certificate fingerprint.");
        }

        if (ticketServerFp is not null &&
            !P2pDirectTicketVerifier.VerifyCertFingerprint(_identity.FingerprintSha256Hex, ticketServerFp))
        {
            throw new UnauthorizedAccessException("Local mTLS certificate fingerprint does not match ticket server pin.");
        }

        var localCandidates = DiscoverLocalCandidates();
        var localSelected = localCandidates[0];
        P2pDirectSignalingCodec.TryParseHostPort(localSelected.Endpoint, out var localHost, out var localPort);

        var session = new P2pDirectSession
        {
            SessionId = offer.SessionId,
            ChannelId = channelId,
            LocalNodeId = _options.DeviceId,
            PeerNodeId = peerNodeId ?? offer.TargetNodeId,
            SelectedTransport = bestOffered.TransportHint,
            Ticket = offer.Ticket,
            TicketExpiresAtMs = expiresAtMs,
            LocalCertFingerprint = _identity.FingerprintSha256Hex,
            RemoteCertFingerprint = remoteCertFp,
            RemoteHost = bestHost,
            RemotePort = bestPort,
            Purpose = purpose,
            TransferId = transferId,
            State = "answered",
            RankedCandidates = rankedOffered,
        };
        _sessions[offer.SessionId] = session;

        var answerDescriptor = new P2pDirectEndpointDescriptor
        {
            Host = localHost,
            Port = localPort,
            MtlsCertFingerprint = _identity.FingerprintSha256Hex,
            Purpose = purpose,
            TransferId = transferId,
            TicketExpiresAtMs = expiresAtMs,
            Candidates = localCandidates,
        };

        var answer = new P2pAnswerPayload
        {
            SessionId = offer.SessionId,
            TargetNodeId = session.PeerNodeId,
            TransportHint = bestOffered.TransportHint,
            Ticket = offer.Ticket,
            SdpOrEndpoint = P2pDirectSignalingCodec.SerializeDescriptor(answerDescriptor),
        };

        if (directAnswerSender is not null)
        {
            await directAnswerSender(answer, cancellationToken).ConfigureAwait(false);
        }
        else if (!string.IsNullOrEmpty(channelId) && _answerEmitter is not null)
        {
            await _answerEmitter(channelId, answer, cancellationToken).ConfigureAwait(false);
        }

        return (answer, session);
    }

    public Task<P2pDirectSession> HandleAnswerAsync(
        string? channelId,
        P2pAnswerPayload answer,
        CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(answer);
        cancellationToken.ThrowIfCancellationRequested();

        if (!_sessions.TryGetValue(answer.SessionId, out var existing))
        {
            throw new KeyNotFoundException($"No pending P2P session '{answer.SessionId}' found for p2p.answer.");
        }

        var nowMs = _timeProvider.GetUtcNow().ToUnixTimeMilliseconds();
        if (existing.TicketExpiresAtMs <= nowMs)
        {
            _sessions.TryRemove(answer.SessionId, out _);
            throw new UnauthorizedAccessException($"P2P session '{answer.SessionId}' ticket has expired.");
        }

        if (!FixedTimeStringEquals(existing.Ticket, answer.Ticket))
        {
            throw new UnauthorizedAccessException($"P2P answer ticket mismatch for session '{answer.SessionId}'.");
        }

        var normalizedHint = P2pTransportNegotiator.NormalizeTransportHint(answer.TransportHint);
        if (!P2pTransportHintValues.IsValid(normalizedHint))
        {
            throw new ArgumentException($"Unsupported P2P answer transport_hint '{answer.TransportHint}'.");
        }

        string remoteHost;
        int remotePort;
        string? remoteFp = existing.RemoteCertFingerprint;
        IReadOnlyList<P2pDirectEndpointCandidate> rankedCandidates = existing.RankedCandidates;

        if (P2pDirectSignalingCodec.TryParseEndpointDescriptor(answer.SdpOrEndpoint, out var descriptor) &&
            descriptor is not null)
        {
            if (existing.RemoteCertFingerprint is not null &&
                !P2pDirectTicketVerifier.VerifyCertFingerprint(descriptor.MtlsCertFingerprint, existing.RemoteCertFingerprint))
            {
                throw new UnauthorizedAccessException("p2p.answer mTLS certificate fingerprint does not match pinned server fingerprint.");
            }

            remoteFp = descriptor.MtlsCertFingerprint;

            var answerCandidates = new List<P2pDirectEndpointCandidate>
            {
                new()
                {
                    TransportHint = normalizedHint,
                    Endpoint = $"{descriptor.Host}:{descriptor.Port}",
                    MtlsCertFingerprint = descriptor.MtlsCertFingerprint,
                    Healthy = true,
                },
            };
            if (descriptor.Candidates is { Count: > 0 })
            {
                answerCandidates.AddRange(descriptor.Candidates);
            }

            rankedCandidates = P2pTransportNegotiator.RankCandidates(answerCandidates);
            var best = rankedCandidates[0];
            P2pDirectSignalingCodec.TryParseHostPort(best.Endpoint, out remoteHost, out remotePort);
            normalizedHint = best.TransportHint;
        }
        else if (P2pDirectSignalingCodec.TryParseHostPort(answer.SdpOrEndpoint, out remoteHost, out remotePort))
        {
        }
        else
        {
            throw new InvalidDataException("p2p.answer sdp_or_endpoint is invalid.");
        }

        if (P2pTransportNegotiator.IsDirectTransport(normalizedHint) && string.IsNullOrWhiteSpace(remoteFp))
        {
            throw new UnauthorizedAccessException("Direct P2P answer requires a valid mTLS SHA-256 certificate fingerprint.");
        }

        var updated = existing with
        {
            ChannelId = channelId ?? existing.ChannelId,
            SelectedTransport = normalizedHint,
            RemoteHost = remoteHost,
            RemotePort = remotePort,
            RemoteCertFingerprint = remoteFp,
            RankedCandidates = rankedCandidates,
            State = "established",
        };
        _sessions[answer.SessionId] = updated;
        return Task.FromResult(updated);
    }

    public Task<P2pDirectSession> HandleIceAsync(
        string? channelId,
        P2pIcePayload ice,
        CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(ice);
        cancellationToken.ThrowIfCancellationRequested();

        if (!_sessions.TryGetValue(ice.SessionId, out var existing))
        {
            throw new KeyNotFoundException($"No P2P session '{ice.SessionId}' found for p2p.ice.");
        }

        var nowMs = _timeProvider.GetUtcNow().ToUnixTimeMilliseconds();
        if (existing.TicketExpiresAtMs <= nowMs)
        {
            _sessions.TryRemove(ice.SessionId, out _);
            throw new UnauthorizedAccessException($"P2P session '{ice.SessionId}' ticket has expired.");
        }

        if (!FixedTimeStringEquals(existing.Ticket, ice.Ticket))
        {
            throw new UnauthorizedAccessException($"P2P ICE ticket mismatch for session '{ice.SessionId}'.");
        }

        var normalizedHint = P2pTransportNegotiator.NormalizeTransportHint(ice.TransportHint);
        if (!P2pTransportHintValues.IsValid(normalizedHint))
        {
            throw new ArgumentException($"Unsupported P2P ICE transport_hint '{ice.TransportHint}'.");
        }

        if (string.IsNullOrWhiteSpace(ice.SdpOrEndpoint))
        {
            throw new InvalidDataException("p2p.ice sdp_or_endpoint cannot be empty.");
        }

        var candidates = new List<string>(existing.IceCandidates) { ice.SdpOrEndpoint.Trim() };
        var selectedTransport = existing.SelectedTransport;
        var remoteHost = existing.RemoteHost;
        var remotePort = existing.RemotePort;
        var remoteFp = existing.RemoteCertFingerprint;

        // Upgrade transport strictly if this ICE candidate offers a higher-priority route (lan > tailscale > ice > relay).
        if (P2pTransportNegotiator.ShouldUpgradeTransport(existing.SelectedTransport, normalizedHint))
        {
            if (P2pDirectSignalingCodec.TryParseEndpointDescriptor(ice.SdpOrEndpoint, out var desc) && desc is not null)
            {
                if (existing.RemoteCertFingerprint is null ||
                    P2pDirectTicketVerifier.VerifyCertFingerprint(desc.MtlsCertFingerprint, existing.RemoteCertFingerprint))
                {
                    selectedTransport = normalizedHint;
                    remoteHost = desc.Host;
                    remotePort = desc.Port;
                    remoteFp = desc.MtlsCertFingerprint;
                }
            }
            else if (P2pDirectSignalingCodec.TryParseHostPort(ice.SdpOrEndpoint, out var host, out var port))
            {
                selectedTransport = normalizedHint;
                remoteHost = host;
                remotePort = port;
            }
        }

        var updated = existing with
        {
            ChannelId = channelId ?? existing.ChannelId,
            SelectedTransport = selectedTransport,
            RemoteHost = remoteHost,
            RemotePort = remotePort,
            RemoteCertFingerprint = remoteFp,
            IceCandidates = candidates,
        };
        _sessions[ice.SessionId] = updated;
        return Task.FromResult(updated);
    }

    public async Task SendIceCandidateAsync(
        string channelId,
        string sessionId,
        string transportHint,
        string candidateEndpoint,
        string? sdpMid = null,
        int? sdpMlineIndex = null,
        CancellationToken cancellationToken = default)
    {
        if (!_sessions.TryGetValue(sessionId, out var session))
        {
            throw new KeyNotFoundException($"No P2P session '{sessionId}' found.");
        }

        var normalizedHint = P2pTransportNegotiator.NormalizeTransportHint(transportHint);
        if (!P2pTransportHintValues.IsValid(normalizedHint))
        {
            throw new ArgumentException($"Unsupported transport hint '{transportHint}'.", nameof(transportHint));
        }

        var ice = new P2pIcePayload
        {
            SessionId = sessionId,
            TargetNodeId = session.PeerNodeId,
            TransportHint = normalizedHint,
            Ticket = session.Ticket,
            SdpOrEndpoint = candidateEndpoint,
            SdpMid = sdpMid,
            SdpMlineIndex = sdpMlineIndex,
        };

        if (_iceEmitter is not null)
        {
            await _iceEmitter(channelId, ice, cancellationToken).ConfigureAwait(false);
        }
    }

    /// <summary>
    /// Invokes a remote tool directly over the negotiated mTLS data-plane channel,
    /// bypassing the cloud relay completely.
    /// </summary>
    public async Task<ToolRemoteResultPayload> InvokeRemoteToolDirectAsync(
        string sessionId,
        ToolRemoteInvokePayload invoke,
        CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(sessionId);
        ArgumentNullException.ThrowIfNull(invoke);

        var session = RequireEstablishedDirectSession(sessionId);
        using var client = new TcpClient();
        await client.ConnectAsync(session.RemoteHost!, session.RemotePort!.Value, cancellationToken).ConfigureAwait(false);
        await using var ssl = await AuthenticateClientMtlsAsync(client.GetStream(), session.RemoteCertFingerprint!, cancellationToken).ConfigureAwait(false);

        await WriteClientHandshakeAsync(ssl, ChannelRemoteToolPayload, session.SessionId, session.Ticket, cancellationToken).ConfigureAwait(false);

        var invokeBytes = JsonSerializer.SerializeToUtf8Bytes(invoke, DenvJsonContext.Default.ToolRemoteInvokePayload);
        await WriteLengthPrefixedAsync(ssl, invokeBytes, cancellationToken).ConfigureAwait(false);

        var resultBytes = await ReadLengthPrefixedAsync(ssl, MaxToolFrameBytes, cancellationToken).ConfigureAwait(false);
        return JsonSerializer.Deserialize(resultBytes, DenvJsonContext.Default.ToolRemoteResultPayload)
            ?? throw new InvalidDataException("Peer returned null ToolRemoteResultPayload.");
    }

    /// <summary>
    /// Downloads a build artifact / large file directly over mTLS into the isolated FileSystemP2pPartStore staging folder,
    /// verifies every 256 KiB chunk SHA-256 and full-file SHA-256, and finalizes strictly inside the isolated inbox folder.
    /// Security invariant: NEVER executes or shells out to any received file/script.
    /// </summary>
    public async Task<string> ReceiveArtifactDirectAsync(
        string sessionId,
        P2pFileOfferDto offer,
        IReadOnlyList<string> chunkSha256Hexes,
        string? requestedSaveDir = null,
        CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(sessionId);
        ArgumentNullException.ThrowIfNull(offer);
        ArgumentNullException.ThrowIfNull(chunkSha256Hexes);

        // Non-overridable security invariant: sanitize filename & constrain destination inside isolated InboxRoot.
        var safeFileName = P2pFileNameSanitizer.SanitizeReceiveFileName(offer.FileName);
        var safeTargetDir = ResolveSafeSaveDir(requestedSaveDir);

        var session = RequireEstablishedDirectSession(sessionId);
        var sanitizedOffer = offer with { FileName = safeFileName };

        var state = await _partStore.LoadStateAsync(sanitizedOffer.TransferId, cancellationToken).ConfigureAwait(false)
            ?? P2pPartTransferState.FromOffer(sanitizedOffer, chunkSha256Hexes);
        await _partStore.InitializePartAsync(state, cancellationToken).ConfigureAwait(false);

        var missingChunks = state.GetMissingChunks();
        if (missingChunks.Count > 0)
        {
            using var client = new TcpClient();
            await client.ConnectAsync(session.RemoteHost!, session.RemotePort!.Value, cancellationToken).ConfigureAwait(false);
            await using var ssl = await AuthenticateClientMtlsAsync(client.GetStream(), session.RemoteCertFingerprint!, cancellationToken).ConfigureAwait(false);

            await WriteClientHandshakeAsync(ssl, ChannelArtifactTransfer, session.SessionId, session.Ticket, cancellationToken).ConfigureAwait(false);

            var transferIdBytes = Encoding.UTF8.GetBytes(sanitizedOffer.TransferId);
            var idLenBuf = new byte[2];
            BinaryPrimitives.WriteUInt16BigEndian(idLenBuf, (ushort)transferIdBytes.Length);
            await ssl.WriteAsync(idLenBuf, cancellationToken).ConfigureAwait(false);
            await ssl.WriteAsync(transferIdBytes, cancellationToken).ConfigureAwait(false);

            var artifactStatus = new byte[1];
            await ReadExactAsync(ssl, artifactStatus, cancellationToken).ConfigureAwait(false);
            if (artifactStatus[0] != StatusOk)
            {
                throw new FileNotFoundException($"Peer rejected artifact transfer '{sanitizedOffer.TransferId}'.");
            }

            var reqBuf = new byte[5];
            var hdrBuf = new byte[5];

            foreach (var chunkIndex in missingChunks)
            {
                reqBuf[0] = OpGetChunk;
                BinaryPrimitives.WriteInt32BigEndian(reqBuf.AsSpan(1, 4), chunkIndex);
                await ssl.WriteAsync(reqBuf, cancellationToken).ConfigureAwait(false);

                await ReadExactAsync(ssl, hdrBuf, cancellationToken).ConfigureAwait(false);
                if (hdrBuf[0] != StatusOk)
                {
                    throw new IOException($"Peer failed serving artifact chunk {chunkIndex}.");
                }

                var len = BinaryPrimitives.ReadInt32BigEndian(hdrBuf.AsSpan(1, 4));
                var expectedLen = P2pChunker.GetExpectedChunkLength(state.SizeBytes, state.ChunkCount, chunkIndex, state.ChunkSizeBytes);
                if (len < 0 || len > WireProtocol.MaxPayloadBytes || len != expectedLen)
                {
                    throw new InvalidDataException($"Artifact chunk {chunkIndex} length mismatch: expected {expectedLen}, got {len}.");
                }

                var chunkData = new byte[len];
                await ReadExactAsync(ssl, chunkData, cancellationToken).ConfigureAwait(false);
                await _partStore.WriteChunkAsync(sanitizedOffer.TransferId, chunkIndex, chunkData, cancellationToken).ConfigureAwait(false);
                state.Bitmap.MarkChunk(chunkIndex);
            }

            reqBuf[0] = OpDone;
            BinaryPrimitives.WriteInt32BigEndian(reqBuf.AsSpan(1, 4), 0);
            await ssl.WriteAsync(reqBuf, cancellationToken).ConfigureAwait(false);
        }

        // Atomic verified move from isolated staging to isolated inbox — NEVER triggers script execution!
        return await _partStore.FinalizeToDirectoryAsync(
            sanitizedOffer.TransferId,
            safeFileName,
            safeTargetDir,
            cancellationToken).ConfigureAwait(false);
    }

    private P2pDirectSession RequireEstablishedDirectSession(string sessionId)
    {
        if (!_sessions.TryGetValue(sessionId, out var session))
        {
            throw new KeyNotFoundException($"No negotiated P2P direct session '{sessionId}'.");
        }

        var nowMs = _timeProvider.GetUtcNow().ToUnixTimeMilliseconds();
        if (session.TicketExpiresAtMs <= nowMs)
        {
            throw new UnauthorizedAccessException($"P2P direct session '{sessionId}' ticket has expired.");
        }

        if (!session.BypassedRelay)
        {
            throw new InvalidOperationException($"P2P session '{sessionId}' is using '{session.SelectedTransport}', not a direct data-plane path.");
        }

        if (string.IsNullOrWhiteSpace(session.RemoteHost) || session.RemotePort is null or <= 0)
        {
            throw new InvalidOperationException($"P2P direct session '{sessionId}' does not have a resolved remote endpoint.");
        }

        if (string.IsNullOrWhiteSpace(session.RemoteCertFingerprint))
        {
            throw new UnauthorizedAccessException($"P2P direct session '{sessionId}' lacks a pinned remote mTLS certificate fingerprint.");
        }

        return session;
    }

    private async Task<SslStream> AuthenticateClientMtlsAsync(
        NetworkStream networkStream,
        string expectedServerFingerprintHex,
        CancellationToken cancellationToken)
    {
        var ssl = new SslStream(
            networkStream,
            leaveInnerStreamOpen: false,
            userCertificateValidationCallback: (_, cert, _, _) =>
                P2pMtlsIdentity.VerifyRemoteCertificate(cert, expectedServerFingerprintHex));

        try
        {
            var clientAuth = new SslClientAuthenticationOptions
            {
                TargetHost = "localhost",
                ClientCertificates = new X509CertificateCollection { _identity.Certificate },
                EnabledSslProtocols = SslProtocols.Tls12 | SslProtocols.Tls13,
                CertificateRevocationCheckMode = X509RevocationMode.NoCheck,
            };
            await ssl.AuthenticateAsClientAsync(clientAuth, cancellationToken).ConfigureAwait(false);
            return ssl;
        }
        catch
        {
            await ssl.DisposeAsync().ConfigureAwait(false);
            throw;
        }
    }

    private async Task AcceptMtlsLoopAsync(CancellationToken cancellationToken)
    {
        while (!cancellationToken.IsCancellationRequested)
        {
            TcpClient? client = null;
            try
            {
                client = await _mtlsListener.AcceptTcpClientAsync(cancellationToken).ConfigureAwait(false);
                _ = Task.Run(() => ServeMtlsClientAsync(client, cancellationToken), cancellationToken);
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

    private async Task ServeMtlsClientAsync(TcpClient client, CancellationToken cancellationToken)
    {
        using var owned = client;
        try
        {
            string? presentedClientFingerprint = null;
            await using var ssl = new SslStream(
                owned.GetStream(),
                leaveInnerStreamOpen: false,
                userCertificateValidationCallback: (_, cert, _, _) =>
                {
                    if (cert is null)
                    {
                        return false;
                    }

                    presentedClientFingerprint = P2pMtlsIdentity.ComputeSha256FingerprintHex(cert);
                    return true;
                });

            var serverAuth = new SslServerAuthenticationOptions
            {
                ServerCertificate = _identity.Certificate,
                ClientCertificateRequired = true,
                EnabledSslProtocols = SslProtocols.Tls12 | SslProtocols.Tls13,
                CertificateRevocationCheckMode = X509RevocationMode.NoCheck,
            };
            await ssl.AuthenticateAsServerAsync(serverAuth, cancellationToken).ConfigureAwait(false);

            if (string.IsNullOrWhiteSpace(presentedClientFingerprint))
            {
                return;
            }

            // Read framed direct handshake: Magic(4) + Channel(1) + SessionIdLen(2) + SessionId + TicketLen(2) + Ticket
            var prefix = new byte[7];
            await ReadExactAsync(ssl, prefix, cancellationToken).ConfigureAwait(false);
            if (!prefix.AsSpan(0, 4).SequenceEqual(DirectMagic))
            {
                return;
            }

            var channelKind = prefix[4];
            var sessionIdLen = BinaryPrimitives.ReadUInt16BigEndian(prefix.AsSpan(5, 2));
            if (sessionIdLen == 0 || sessionIdLen > 256)
            {
                return;
            }

            var sessionIdBytes = new byte[sessionIdLen];
            await ReadExactAsync(ssl, sessionIdBytes, cancellationToken).ConfigureAwait(false);
            var sessionId = Encoding.UTF8.GetString(sessionIdBytes);

            var ticketLenBuf = new byte[2];
            await ReadExactAsync(ssl, ticketLenBuf, cancellationToken).ConfigureAwait(false);
            var ticketLen = BinaryPrimitives.ReadUInt16BigEndian(ticketLenBuf);
            if (ticketLen == 0 || ticketLen > 4096)
            {
                return;
            }

            var ticketBytes = new byte[ticketLen];
            await ReadExactAsync(ssl, ticketBytes, cancellationToken).ConfigureAwait(false);
            var ticket = Encoding.UTF8.GetString(ticketBytes);

            if (!ValidateDirectConnectionAuthorization(sessionId, ticket, presentedClientFingerprint))
            {
                await ssl.WriteAsync(new[] { StatusError }, cancellationToken).ConfigureAwait(false);
                return;
            }

            await ssl.WriteAsync(new[] { StatusOk }, cancellationToken).ConfigureAwait(false);

            if (channelKind == ChannelRemoteToolPayload)
            {
                await ServeRemoteToolPayloadAsync(ssl, cancellationToken).ConfigureAwait(false);
            }
            else if (channelKind == ChannelArtifactTransfer)
            {
                await ServeArtifactTransferAsync(ssl, cancellationToken).ConfigureAwait(false);
            }
        }
        catch (Exception ex) when (ex is IOException or AuthenticationException or OperationCanceledException or ObjectDisposedException or JsonException or InvalidDataException)
        {
        }
    }

    private bool ValidateDirectConnectionAuthorization(
        string sessionId,
        string ticket,
        string presentedClientFingerprint)
    {
        if (!_sessions.TryGetValue(sessionId, out var session))
        {
            return false;
        }

        var nowMs = _timeProvider.GetUtcNow().ToUnixTimeMilliseconds();
        if (session.TicketExpiresAtMs <= nowMs)
        {
            return false;
        }

        if (!FixedTimeStringEquals(session.Ticket, ticket))
        {
            return false;
        }

        if (string.IsNullOrWhiteSpace(session.RemoteCertFingerprint) ||
            !P2pDirectTicketVerifier.VerifyCertFingerprint(presentedClientFingerprint, session.RemoteCertFingerprint))
        {
            return false;
        }

        // If the ticket is structured with HMAC claims, also enforce claims scope & lifetime.
        if (P2pDirectTicketVerifier.TryParseClaims(ticket, out var claims, out _) && claims is not null)
        {
            if (claims.ExpiresAtMs <= nowMs)
            {
                return false;
            }

            if (!string.Equals(claims.SessionId, sessionId, StringComparison.Ordinal))
            {
                return false;
            }

            if (!string.IsNullOrWhiteSpace(claims.ClientCertFingerprint) &&
                !P2pDirectTicketVerifier.VerifyCertFingerprint(presentedClientFingerprint, claims.ClientCertFingerprint) &&
                !P2pDirectTicketVerifier.VerifyCertFingerprint(_identity.FingerprintSha256Hex, claims.ClientCertFingerprint))
            {
                return false;
            }
        }

        return true;
    }

    /// <summary>
    /// Verifies and consumes a one-time HMAC-signed ticket with replay protection.
    /// </summary>
    public bool TryConsumeOneTimeTicket(
        string ticket,
        P2pTicketVerifyScope scope,
        out P2pTicketClaims? claims,
        out string error)
    {
        var nowMs = _timeProvider.GetUtcNow().ToUnixTimeMilliseconds();
        PruneExpiredConsumedTickets(nowMs);

        if (!P2pDirectTicketVerifier.VerifySignedTicket(ticket, _ticketSigningKey, scope, nowMs, out claims, out error) ||
            claims is null)
        {
            return false;
        }

        if (!_consumedTicketIds.TryAdd(claims.TicketId, claims.ExpiresAtMs))
        {
            claims = null;
            error = "Ticket has already been consumed (replay rejected).";
            return false;
        }

        return true;
    }

    private void PruneExpiredConsumedTickets(long nowMs)
    {
        foreach (var (tid, exp) in _consumedTicketIds)
        {
            if (exp <= nowMs)
            {
                _consumedTicketIds.TryRemove(tid, out _);
            }
        }
    }

    private async Task ServeRemoteToolPayloadAsync(SslStream ssl, CancellationToken cancellationToken)
    {
        var invokeBytes = await ReadLengthPrefixedAsync(ssl, MaxToolFrameBytes, cancellationToken).ConfigureAwait(false);
        var invoke = JsonSerializer.Deserialize(invokeBytes, DenvJsonContext.Default.ToolRemoteInvokePayload);
        if (invoke is null)
        {
            return;
        }

        ToolRemoteResultPayload result;
        if (_remoteToolHandler is not null)
        {
            result = await _remoteToolHandler(invoke, cancellationToken).ConfigureAwait(false);
        }
        else
        {
            result = new ToolRemoteResultPayload
            {
                CallId = invoke.CallId,
                Ok = false,
                ErrorCode = "no_remote_tool_handler",
            };
        }

        var respBytes = JsonSerializer.SerializeToUtf8Bytes(result, DenvJsonContext.Default.ToolRemoteResultPayload);
        await WriteLengthPrefixedAsync(ssl, respBytes, cancellationToken).ConfigureAwait(false);
    }

    private async Task ServeArtifactTransferAsync(SslStream ssl, CancellationToken cancellationToken)
    {
        var idLenBuf = new byte[2];
        await ReadExactAsync(ssl, idLenBuf, cancellationToken).ConfigureAwait(false);
        var idLen = BinaryPrimitives.ReadUInt16BigEndian(idLenBuf);
        if (idLen == 0 || idLen > 256)
        {
            await ssl.WriteAsync(new[] { StatusError }, cancellationToken).ConfigureAwait(false);
            return;
        }

        var idBytes = new byte[idLen];
        await ReadExactAsync(ssl, idBytes, cancellationToken).ConfigureAwait(false);
        var transferId = Encoding.UTF8.GetString(idBytes);

        if (!_outboundArtifacts.TryGetValue(transferId, out var artifact) || !File.Exists(artifact.SourceFilePath))
        {
            await ssl.WriteAsync(new[] { StatusError }, cancellationToken).ConfigureAwait(false);
            return;
        }

        await ssl.WriteAsync(new[] { StatusOk }, cancellationToken).ConfigureAwait(false);

        await using var fs = new FileStream(
            artifact.SourceFilePath,
            FileMode.Open,
            FileAccess.Read,
            FileShare.Read,
            65536,
            useAsync: true);

        var offer = artifact.Manifest.Offer;
        var reqBuf = new byte[5];
        var hdrBuf = new byte[5];
        var chunkBuf = new byte[offer.ChunkSizeBytes];

        while (!cancellationToken.IsCancellationRequested)
        {
            var got = await TryReadExactAsync(ssl, reqBuf, cancellationToken).ConfigureAwait(false);
            if (!got || reqBuf[0] == OpDone)
            {
                break;
            }

            if (reqBuf[0] != OpGetChunk)
            {
                await ssl.WriteAsync(new byte[] { StatusError, 0, 0, 0, 0 }, cancellationToken).ConfigureAwait(false);
                break;
            }

            var chunkIndex = BinaryPrimitives.ReadInt32BigEndian(reqBuf.AsSpan(1, 4));
            if (chunkIndex < 0 || chunkIndex >= offer.ChunkCount)
            {
                await ssl.WriteAsync(new byte[] { StatusError, 0, 0, 0, 0 }, cancellationToken).ConfigureAwait(false);
                continue;
            }

            var expectedLen = P2pChunker.GetExpectedChunkLength(offer.SizeBytes, offer.ChunkCount, chunkIndex, offer.ChunkSizeBytes);
            fs.Seek((long)chunkIndex * offer.ChunkSizeBytes, SeekOrigin.Begin);
            await ReadExactAsync(fs, chunkBuf.AsMemory(0, expectedLen), cancellationToken).ConfigureAwait(false);

            hdrBuf[0] = StatusOk;
            BinaryPrimitives.WriteInt32BigEndian(hdrBuf.AsSpan(1, 4), expectedLen);
            await ssl.WriteAsync(hdrBuf, cancellationToken).ConfigureAwait(false);
            await ssl.WriteAsync(chunkBuf.AsMemory(0, expectedLen), cancellationToken).ConfigureAwait(false);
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

    private static async Task WriteClientHandshakeAsync(
        SslStream ssl,
        byte channelKind,
        string sessionId,
        string ticket,
        CancellationToken cancellationToken)
    {
        var sessionBytes = Encoding.UTF8.GetBytes(sessionId);
        var ticketBytes = Encoding.UTF8.GetBytes(ticket);
        var buf = new byte[4 + 1 + 2 + sessionBytes.Length + 2 + ticketBytes.Length];
        DirectMagic.CopyTo(buf);
        buf[4] = channelKind;
        BinaryPrimitives.WriteUInt16BigEndian(buf.AsSpan(5, 2), (ushort)sessionBytes.Length);
        sessionBytes.CopyTo(buf.AsSpan(7));
        BinaryPrimitives.WriteUInt16BigEndian(buf.AsSpan(7 + sessionBytes.Length, 2), (ushort)ticketBytes.Length);
        ticketBytes.CopyTo(buf.AsSpan(9 + sessionBytes.Length));
        await ssl.WriteAsync(buf, cancellationToken).ConfigureAwait(false);

        var status = new byte[1];
        await ReadExactAsync(ssl, status, cancellationToken).ConfigureAwait(false);
        if (status[0] != StatusOk)
        {
            throw new UnauthorizedAccessException($"Peer rejected direct mTLS data-plane handshake for session '{sessionId}'.");
        }
    }

    private static async Task WriteLengthPrefixedAsync(Stream stream, byte[] payload, CancellationToken ct)
    {
        var lenBuf = new byte[4];
        BinaryPrimitives.WriteInt32BigEndian(lenBuf, payload.Length);
        await stream.WriteAsync(lenBuf, ct).ConfigureAwait(false);
        await stream.WriteAsync(payload, ct).ConfigureAwait(false);
    }

    private static async Task<byte[]> ReadLengthPrefixedAsync(Stream stream, int maxBytes, CancellationToken ct)
    {
        var lenBuf = new byte[4];
        await ReadExactAsync(stream, lenBuf, ct).ConfigureAwait(false);
        var len = BinaryPrimitives.ReadInt32BigEndian(lenBuf);
        if (len <= 0 || len > maxBytes)
        {
            throw new InvalidDataException($"Direct data-plane payload length {len} out of bounds [1, {maxBytes}].");
        }

        var data = new byte[len];
        await ReadExactAsync(stream, data, ct).ConfigureAwait(false);
        return data;
    }

    private static async Task ReadExactAsync(Stream stream, Memory<byte> buffer, CancellationToken ct)
    {
        var offset = 0;
        while (offset < buffer.Length)
        {
            var read = await stream.ReadAsync(buffer[offset..], ct).ConfigureAwait(false);
            if (read == 0)
            {
                throw new EndOfStreamException("Unexpected EOF on direct mTLS P2P stream.");
            }

            offset += read;
        }
    }

    private static async Task<bool> TryReadExactAsync(Stream stream, Memory<byte> buffer, CancellationToken ct)
    {
        var offset = 0;
        while (offset < buffer.Length)
        {
            var read = await stream.ReadAsync(buffer[offset..], ct).ConfigureAwait(false);
            if (read == 0)
            {
                return false;
            }

            offset += read;
        }

        return true;
    }

    private static bool FixedTimeStringEquals(string? a, string? b)
    {
        if (string.IsNullOrEmpty(a) || string.IsNullOrEmpty(b))
        {
            return false;
        }

        var bytesA = Encoding.UTF8.GetBytes(a);
        var bytesB = Encoding.UTF8.GetBytes(b);
        return bytesA.Length == bytesB.Length && CryptographicOperations.FixedTimeEquals(bytesA, bytesB);
    }

    private static (IPAddress LanIp, IPAddress? TailscaleIp) DetectLocalInterfaces()
    {
        IPAddress? lanIp = null;
        IPAddress? tailscaleIp = null;

        try
        {
            foreach (var nic in NetworkInterface.GetAllNetworkInterfaces())
            {
                if (nic.OperationalStatus != OperationalStatus.Up ||
                    nic.NetworkInterfaceType == NetworkInterfaceType.Loopback)
                {
                    continue;
                }

                var props = nic.GetIPProperties();
                foreach (var uni in props.UnicastAddresses)
                {
                    var addr = uni.Address;
                    if (addr.AddressFamily != AddressFamily.InterNetwork || IPAddress.IsLoopback(addr))
                    {
                        continue;
                    }

                    if (IsTailscaleCgnatAddress(addr))
                    {
                        tailscaleIp ??= addr;
                    }
                    else
                    {
                        lanIp ??= addr;
                    }
                }
            }
        }
        catch (NetworkInformationException)
        {
        }

        return (lanIp ?? IPAddress.Loopback, tailscaleIp);
    }

    internal static bool IsTailscaleCgnatAddress(IPAddress address)
    {
        if (address.AddressFamily != AddressFamily.InterNetwork)
        {
            return false;
        }

        Span<byte> bytes = stackalloc byte[4];
        if (!address.TryWriteBytes(bytes, out var written) || written != 4)
        {
            return false;
        }

        // Tailscale uses CGNAT 100.64.0.0/10 (100.64.0.0 - 100.127.255.255)
        return bytes[0] == 100 && bytes[1] >= 64 && bytes[1] <= 127;
    }

    public async ValueTask DisposeAsync()
    {
        await _cts.CancelAsync().ConfigureAwait(false);
        _mtlsListener.Stop();
        try
        {
            await _acceptLoopTask.ConfigureAwait(false);
        }
        catch (OperationCanceledException)
        {
        }

        _cts.Dispose();
        _identity.Dispose();
    }
}
