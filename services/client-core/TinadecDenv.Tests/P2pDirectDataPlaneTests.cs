using System.Net;
using System.Net.WebSockets;
using System.Security.Authentication;
using System.Security.Cryptography;
using System.Text.Json;
using Microsoft.AspNetCore.Builder;
using Microsoft.AspNetCore.Hosting;
using Microsoft.AspNetCore.Hosting.Server;
using Microsoft.AspNetCore.Hosting.Server.Features;
using Microsoft.Extensions.DependencyInjection;
using Microsoft.Extensions.Logging;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Daemon;
using TinadecDenv.Daemon.CoreBridge;
using TinadecDenv.Daemon.Network;
using TinadecDenv.Daemon.P2P;
using TinadecDenv.Daemon.Storage;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.Framing;
using TinadecDenv.Protocol.P2P;
using TinadecDenv.Protocol.Sync;

namespace TinadecDenv.Tests;

public sealed class P2pDirectDataPlaneTests
{
    private sealed class ManualTimeProvider(DateTimeOffset initialUtc) : TimeProvider
    {
        private DateTimeOffset _now = initialUtc;
        public override DateTimeOffset GetUtcNow() => _now;
        public void Advance(TimeSpan delta) => _now += delta;
    }

    private static string CreateTempDir()
    {
        var dir = Path.Combine(Path.GetTempPath(), $"denv_p2p_direct_{Guid.NewGuid():N}");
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

    [Fact]
    public void TransportNegotiator_EnforcesStrictPriority_LanOverTailscaleOverIceOverRelay()
    {
        var validFp = new string('a', 64);
        var candidates = new[]
        {
            new P2pDirectEndpointCandidate
            {
                TransportHint = P2pTransportHintValues.Relay,
                Endpoint = "relay.denv.cloud:443",
                MtlsCertFingerprint = validFp,
                EstimatedRttMs = 5,
                Healthy = true,
            },
            new P2pDirectEndpointCandidate
            {
                TransportHint = P2pTransportHintValues.Ice,
                Endpoint = "203.0.113.10:51234",
                MtlsCertFingerprint = validFp,
                EstimatedRttMs = 40,
                Healthy = true,
            },
            new P2pDirectEndpointCandidate
            {
                TransportHint = P2pTransportHintValues.Tailscale,
                Endpoint = "100.64.0.12:51234",
                MtlsCertFingerprint = validFp,
                EstimatedRttMs = 20,
                Healthy = true,
            },
            new P2pDirectEndpointCandidate
            {
                TransportHint = P2pTransportHintValues.Lan,
                Endpoint = "192.168.1.50:51234",
                MtlsCertFingerprint = validFp,
                EstimatedRttMs = 3,
                Healthy = true,
            },
            new P2pDirectEndpointCandidate
            {
                TransportHint = P2pTransportHintValues.Lan,
                Endpoint = "192.168.1.99:51234",
                MtlsCertFingerprint = validFp,
                EstimatedRttMs = 1,
                Healthy = false, // Unhealthy must be filtered out
            },
            new P2pDirectEndpointCandidate
            {
                TransportHint = "unknown_transport",
                Endpoint = "10.0.0.1:1234",
                Healthy = true,
            },
        };

        var ranked = P2pTransportNegotiator.RankCandidates(candidates);
        Assert.Equal(4, ranked.Count);
        Assert.Equal(P2pTransportHintValues.Lan, ranked[0].TransportHint);
        Assert.Equal("192.168.1.50:51234", ranked[0].Endpoint);
        Assert.Equal(P2pTransportHintValues.Tailscale, ranked[1].TransportHint);
        Assert.Equal(P2pTransportHintValues.Ice, ranked[2].TransportHint);
        Assert.Equal(P2pTransportHintValues.Relay, ranked[3].TransportHint);

        Assert.True(P2pTransportNegotiator.IsDirectTransport(P2pTransportHintValues.Lan));
        Assert.True(P2pTransportNegotiator.IsDirectTransport(P2pTransportHintValues.Tailscale));
        Assert.True(P2pTransportNegotiator.IsDirectTransport(P2pTransportHintValues.Ice));
        Assert.False(P2pTransportNegotiator.IsDirectTransport(P2pTransportHintValues.Relay));

        Assert.True(P2pTransportNegotiator.ShouldUpgradeTransport(P2pTransportHintValues.Relay, P2pTransportHintValues.Ice));
        Assert.True(P2pTransportNegotiator.ShouldUpgradeTransport(P2pTransportHintValues.Ice, P2pTransportHintValues.Tailscale));
        Assert.True(P2pTransportNegotiator.ShouldUpgradeTransport(P2pTransportHintValues.Tailscale, P2pTransportHintValues.Lan));
        Assert.False(P2pTransportNegotiator.ShouldUpgradeTransport(P2pTransportHintValues.Lan, P2pTransportHintValues.Tailscale));
        Assert.False(P2pTransportNegotiator.ShouldUpgradeTransport(P2pTransportHintValues.Tailscale, P2pTransportHintValues.Relay));
    }

    [Fact]
    public void ShortLivedTicket_VerifiesSignatureExpiryScopeMtlsFingerprintAndReplayProtection()
    {
        var key = RandomNumberGenerator.GetBytes(32);
        var clientFp = new string('c', 64);
        var serverFp = new string('d', 64);
        var now = new DateTimeOffset(2026, 12, 17, 2, 0, 0, TimeSpan.Zero);
        var nowMs = now.ToUnixTimeMilliseconds();

        var claims = new P2pTicketClaims
        {
            TicketId = "tkt_01",
            SessionId = "p2p_01",
            SpaceId = "spc_01",
            SourceNodeId = "node_a",
            TargetNodeId = "node_b",
            TransportHint = P2pTransportHintValues.Lan,
            Purpose = "tool_payload",
            ClientCertFingerprint = $"SHA256:{string.Join(':', Enumerable.Repeat("CC", 32))}",
            ServerCertFingerprint = serverFp,
            IssuedAtMs = nowMs,
            ExpiresAtMs = nowMs + 60_000,
        };

        var ticket = P2pDirectTicketVerifier.IssueSignedTicket(claims, key);

        // 1. Valid verification succeeds (including normalized colon/prefix mTLS cert fingerprint)
        var validScope = new P2pTicketVerifyScope
        {
            SessionId = "p2p_01",
            SpaceId = "spc_01",
            SourceNodeId = "node_a",
            TargetNodeId = "node_b",
            ClientCertFingerprint = clientFp,
            ServerCertFingerprint = serverFp,
        };
        Assert.True(P2pDirectTicketVerifier.VerifySignedTicket(ticket, key, validScope, nowMs + 10_000, out var parsed, out var err), err);
        Assert.NotNull(parsed);
        Assert.Equal(clientFp, parsed.ClientCertFingerprint);

        // 2. Wrong mTLS cert fingerprint is rejected
        Assert.False(P2pDirectTicketVerifier.VerifySignedTicket(
            ticket,
            key,
            validScope with { ClientCertFingerprint = new string('f', 64) },
            nowMs + 10_000,
            out _,
            out var fpErr));
        Assert.Contains("fingerprint", fpErr, StringComparison.OrdinalIgnoreCase);

        // 3. Expired ticket is rejected
        Assert.False(P2pDirectTicketVerifier.VerifySignedTicket(
            ticket,
            key,
            validScope,
            nowMs + 60_000,
            out _,
            out var expErr));
        Assert.Contains("expired", expErr, StringComparison.OrdinalIgnoreCase);

        // 4. Tampered signature is rejected
        Assert.False(P2pDirectTicketVerifier.VerifySignedTicket(
            ticket + "x",
            key,
            validScope,
            nowMs + 1_000,
            out _,
            out var sigErr));
        Assert.Contains("signature", sigErr, StringComparison.OrdinalIgnoreCase);

        // 5. Issuing a ticket with TTL > 5 minutes is rejected
        Assert.Throws<ArgumentOutOfRangeException>(() => P2pDirectTicketVerifier.IssueSignedTicket(
            claims with { ExpiresAtMs = nowMs + (long)TimeSpan.FromMinutes(10).TotalMilliseconds },
            key));

        // 6. Single-use replay protection in P2pDirectDataPlane
        var dir = CreateTempDir();
        try
        {
            var opts = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dir]) with { P2pBindLoopbackOnly = true };
            var partStore = new FileSystemP2pPartStore(dir, opts.InboxDir);
            var clock = new ManualTimeProvider(now);
            using var dp = new P2pDirectDataPlane(opts, partStore, ticketSigningKey: key, timeProvider: clock).AsDisposable();

            Assert.True(dp.Value.TryConsumeOneTimeTicket(ticket, validScope, out _, out var err1), err1);
            Assert.False(dp.Value.TryConsumeOneTimeTicket(ticket, validScope, out _, out var err2));
            Assert.Contains("replay", err2, StringComparison.OrdinalIgnoreCase);
        }
        finally
        {
            TryDeleteDir(dir);
        }
    }

    [Fact]
    public async Task DirectDataPlane_MtlsNegotiation_BypassesRelayForToolPayloadsAndArtifacts_AndEnforcesStagingSecurity()
    {
        var dirA = CreateTempDir();
        var dirB = CreateTempDir();
        var outsideDir = CreateTempDir();
        try
        {
            var sharedKey = RandomNumberGenerator.GetBytes(32);
            var clock = new ManualTimeProvider(new DateTimeOffset(2026, 12, 17, 3, 0, 0, TimeSpan.Zero));

            var optsA = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dirA]) with
            {
                P2pBindLoopbackOnly = true,
                DeviceId = "dev_node_a",
            };
            var optsB = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dirB]) with
            {
                P2pBindLoopbackOnly = true,
                DeviceId = "dev_node_b",
            };

            var partStoreA = new FileSystemP2pPartStore(dirA, optsA.InboxDir);
            var partStoreB = new FileSystemP2pPartStore(dirB, optsB.InboxDir);

            await using var nodeA = new P2pDirectDataPlane(optsA, partStoreA, ticketSigningKey: sharedKey, timeProvider: clock);
            await using var nodeB = new P2pDirectDataPlane(optsB, partStoreB, ticketSigningKey: sharedKey, timeProvider: clock);

            // Register high-frequency remote tool handler on Node B
            var invokedCalls = new List<string>();
            nodeB.SetRemoteToolHandler((invoke, _) =>
            {
                invokedCalls.Add($"{invoke.ToolId}:{invoke.CallId}");
                return Task.FromResult(new ToolRemoteResultPayload
                {
                    CallId = invoke.CallId,
                    Ok = true,
                    Preview = $"direct-result:{invoke.ToolId}",
                });
            });

            // 1. Node A creates p2p.offer advertising LAN + Tailscale + Relay candidates -> must rank LAN first
            var (offer, offeredSession) = await nodeA.CreateOfferAsync(
                channelId: "chn_direct",
                targetNodeId: optsB.DeviceId,
                purpose: "tool_payload",
                extraCandidates:
                [
                    new P2pDirectEndpointCandidate
                    {
                        TransportHint = P2pTransportHintValues.Relay,
                        Endpoint = "relay.denv.cloud:443",
                        MtlsCertFingerprint = nodeA.LocalCertFingerprint,
                        EstimatedRttMs = 50,
                        Healthy = true,
                    },
                    new P2pDirectEndpointCandidate
                    {
                        TransportHint = P2pTransportHintValues.Tailscale,
                        Endpoint = $"100.64.0.9:{nodeA.MtlsListenPort}",
                        MtlsCertFingerprint = nodeA.LocalCertFingerprint,
                        EstimatedRttMs = 12,
                        Healthy = true,
                    },
                ],
                expectedRemoteCertFingerprint: nodeB.LocalCertFingerprint);

            Assert.Equal(P2pTransportHintValues.Lan, offer.TransportHint);
            Assert.True(offeredSession.BypassedRelay);
            Assert.Equal(P2pTransportHintValues.Lan, offeredSession.RankedCandidates[0].TransportHint);
            Assert.Equal(P2pTransportHintValues.Tailscale, offeredSession.RankedCandidates[1].TransportHint);
            Assert.Equal(P2pTransportHintValues.Relay, offeredSession.RankedCandidates[2].TransportHint);

            // 2. Node B verifies short-lived ticket + mTLS fingerprint and responds with p2p.answer
            var (answer, sessionOnB) = await nodeB.HandleOfferAsync("chn_direct", offer);
            Assert.Equal(P2pTransportHintValues.Lan, answer.TransportHint);
            Assert.Equal(nodeA.LocalCertFingerprint, sessionOnB.RemoteCertFingerprint);

            // 3. Node A processes p2p.answer -> direct mTLS session is established
            var sessionOnA = await nodeA.HandleAnswerAsync("chn_direct", answer);
            Assert.Equal("established", sessionOnA.State);
            Assert.True(sessionOnA.BypassedRelay);
            Assert.Equal(nodeB.LocalCertFingerprint, sessionOnA.RemoteCertFingerprint);

            // 4. Exchange high-frequency remote tool payloads directly over mTLS (bypassing cloud relay!)
            for (var i = 0; i < 5; i++)
            {
                var result = await nodeA.InvokeRemoteToolDirectAsync(offer.SessionId, new ToolRemoteInvokePayload
                {
                    CallId = $"call_{i}",
                    LeaseToken = "lse_direct",
                    TargetWorkspaceId = "ws_1",
                    ToolId = "fs.read_range",
                    Args = new Dictionary<string, JsonElement>(),
                });
                Assert.True(result.Ok);
                Assert.Equal($"call_{i}", result.CallId);
                Assert.Equal("direct-result:fs.read_range", result.Preview);
            }
            Assert.Equal(5, invokedCalls.Count);

            // 5. Transfer a multi-chunk build artifact (600 KiB) directly over mTLS into isolated staging -> inbox
            const int artifactSize = (P2pChunker.ChunkSizeBytes * 2) + 64_000;
            var artifactBytes = RandomNumberGenerator.GetBytes(artifactSize);
            var sourceArtifact = Path.Combine(dirB, "build-output.tar.gz");
            await File.WriteAllBytesAsync(sourceArtifact, artifactBytes);

            await using var srcStream = File.OpenRead(sourceArtifact);
            var manifest = await P2pChunker.BuildManifestAsync(
                srcStream,
                transferId: "xfr_build_01",
                fileName: "build-output.tar.gz",
                mimeType: "application/gzip");
            nodeB.RegisterOutboundArtifact("xfr_build_01", sourceArtifact, manifest);

            // Non-overridable security invariants: path-traversal filename and outside save_dir must be rejected!
            var traversalOffer = manifest.Offer with { FileName = "../../autostart.sh" };
            await Assert.ThrowsAsync<ArgumentException>(() =>
                nodeA.ReceiveArtifactDirectAsync(offer.SessionId, traversalOffer, manifest.ChunkSha256Hexes));

            await Assert.ThrowsAsync<ArgumentException>(() =>
                nodeA.ReceiveArtifactDirectAsync(offer.SessionId, manifest.Offer, manifest.ChunkSha256Hexes, requestedSaveDir: outsideDir));
            Assert.Empty(Directory.GetFiles(outsideDir));

            // Valid artifact lands strictly in isolated inbox folder (never executed)
            var savedPath = await nodeA.ReceiveArtifactDirectAsync(
                offer.SessionId,
                manifest.Offer,
                manifest.ChunkSha256Hexes);
            Assert.True(File.Exists(savedPath));
            Assert.StartsWith(Path.GetFullPath(optsA.InboxDir), Path.GetFullPath(savedPath), StringComparison.OrdinalIgnoreCase);
            Assert.Equal(artifactBytes, await File.ReadAllBytesAsync(savedPath));

            // 6. Advancing clock past short-lived ticket expiry blocks further direct calls
            clock.Advance(TimeSpan.FromSeconds(61));
            await Assert.ThrowsAsync<UnauthorizedAccessException>(() =>
                nodeA.InvokeRemoteToolDirectAsync(offer.SessionId, new ToolRemoteInvokePayload
                {
                    CallId = "call_expired",
                    LeaseToken = "lse_direct",
                    TargetWorkspaceId = "ws_1",
                    ToolId = "fs.read_range",
                    Args = new Dictionary<string, JsonElement>(),
                }));
        }
        finally
        {
            TryDeleteDir(dirA);
            TryDeleteDir(dirB);
            TryDeleteDir(outsideDir);
        }
    }

    [Fact]
    public async Task DirectDataPlane_RejectsWrongMtlsCertFingerprintAndUpgradesViaIce()
    {
        var dirA = CreateTempDir();
        var dirB = CreateTempDir();
        try
        {
            var optsA = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dirA]) with
            {
                P2pBindLoopbackOnly = true,
                DeviceId = "dev_a",
            };
            var optsB = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dirB]) with
            {
                P2pBindLoopbackOnly = true,
                DeviceId = "dev_b",
            };

            await using var nodeA = new P2pDirectDataPlane(optsA, new FileSystemP2pPartStore(dirA, optsA.InboxDir));
            await using var nodeB = new P2pDirectDataPlane(optsB, new FileSystemP2pPartStore(dirB, optsB.InboxDir));

            // 1. Start with a relay offer, then upgrade via p2p.ice to ICE, then to LAN
            var relayOffer = new P2pOfferPayload
            {
                SessionId = "p2p_upgrade_1",
                TargetNodeId = optsB.DeviceId,
                TransportHint = P2pTransportHintValues.Relay,
                Ticket = "short-lived-opaque-ticket-1",
                SdpOrEndpoint = P2pDirectSignalingCodec.SerializeDescriptor(new P2pDirectEndpointDescriptor
                {
                    Host = "127.0.0.1",
                    Port = nodeA.MtlsListenPort,
                    MtlsCertFingerprint = nodeA.LocalCertFingerprint,
                }),
            };

            var (_, sessionB) = await nodeB.HandleOfferAsync("chn_1", relayOffer);
            Assert.Equal(P2pTransportHintValues.Relay, sessionB.SelectedTransport);
            Assert.False(sessionB.BypassedRelay);

            // Upgrade relay -> ice
            var upgradedIce = await nodeB.HandleIceAsync("chn_1", new P2pIcePayload
            {
                SessionId = "p2p_upgrade_1",
                TargetNodeId = optsB.DeviceId,
                TransportHint = P2pTransportHintValues.Ice,
                Ticket = relayOffer.Ticket,
                SdpOrEndpoint = $"127.0.0.1:{nodeA.MtlsListenPort}",
                SdpMid = "0",
                SdpMlineIndex = 0,
            });
            Assert.Equal(P2pTransportHintValues.Ice, upgradedIce.SelectedTransport);
            Assert.True(upgradedIce.BypassedRelay);

            // Upgrade ice -> lan
            var upgradedLan = await nodeB.HandleIceAsync("chn_1", new P2pIcePayload
            {
                SessionId = "p2p_upgrade_1",
                TargetNodeId = optsB.DeviceId,
                TransportHint = P2pTransportHintValues.Lan,
                Ticket = relayOffer.Ticket,
                SdpOrEndpoint = $"127.0.0.1:{nodeA.MtlsListenPort}",
            });
            Assert.Equal(P2pTransportHintValues.Lan, upgradedLan.SelectedTransport);
            Assert.Equal(2, upgradedLan.IceCandidates.Count);

            // Attempting to downgrade lan -> relay via ICE is ignored (keeps LAN!)
            var stayLan = await nodeB.HandleIceAsync("chn_1", new P2pIcePayload
            {
                SessionId = "p2p_upgrade_1",
                TargetNodeId = optsB.DeviceId,
                TransportHint = P2pTransportHintValues.Relay,
                Ticket = relayOffer.Ticket,
                SdpOrEndpoint = "relay.example:443",
            });
            Assert.Equal(P2pTransportHintValues.Lan, stayLan.SelectedTransport);

            // 2. Wrong mTLS cert fingerprint fails TLS handshake immediately!
            var wrongFpOffer = new P2pOfferPayload
            {
                SessionId = "p2p_bad_fp",
                TargetNodeId = optsB.DeviceId,
                TransportHint = P2pTransportHintValues.Lan,
                Ticket = "short-lived-opaque-ticket-2",
                SdpOrEndpoint = P2pDirectSignalingCodec.SerializeDescriptor(new P2pDirectEndpointDescriptor
                {
                    Host = "127.0.0.1",
                    Port = nodeA.MtlsListenPort,
                    MtlsCertFingerprint = new string('e', 64), // does NOT match nodeA's real cert!
                }),
            };
            await nodeB.HandleOfferAsync("chn_1", wrongFpOffer);

            await Assert.ThrowsAnyAsync<AuthenticationException>(() =>
                nodeB.InvokeRemoteToolDirectAsync("p2p_bad_fp", new ToolRemoteInvokePayload
                {
                    CallId = "call_bad_fp",
                    LeaseToken = "lse_1",
                    TargetWorkspaceId = "ws_1",
                    ToolId = "fs.stat",
                    Args = new Dictionary<string, JsonElement>(),
                }));
        }
        finally
        {
            TryDeleteDir(dirA);
            TryDeleteDir(dirB);
        }
    }

    [Fact]
    public async Task ChannelConnectionManager_HandlesP2pOfferAndIsolatesMaliciousDirectSignalingWithoutDroppingWs()
    {
        var dataDir = CreateTempDir();
        try
        {
            var answerReceivedTcs = new TaskCompletionSource<P2pAnswerPayload>(TaskCreationOptions.RunContinuationsAsynchronously);
            var postBadOfferMsgDelivered = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);

            var builder = WebApplication.CreateSlimBuilder();
            builder.Logging.ClearProviders();
            builder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            var app = builder.Build();
            app.UseWebSockets();

            app.MapMethods(ApiRoute.WireWs, ["GET"], async ctx =>
            {
                using var ws = await ctx.WebSockets.AcceptWebSocketAsync();
                var buf = new byte[32768];
                var r1 = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                var hello = WireFrameCodec.Default.DecodeSingleFrame(buf.AsSpan(0, r1.Count));

                var helloOk = new CtrlHelloOkPayload
                {
                    User = new UserSummaryDto
                    {
                        Id = "usr_1",
                        Handle = "alice",
                        DisplayName = "Alice",
                        AvatarUrl = "https://example.test/a.png",
                    },
                    ChannelId = "chn_p2p_ws",
                    EffectiveRole = BaseRoleValues.Owner,
                    EffectiveDeviceRole = DeviceRoleValues.Worker,
                    QuotaState = new EffectivePolicy
                    {
                        ChannelId = "chn_p2p_ws",
                        State = LicenseStateValues.Active,
                        Source = LicenseSourceValues.FreeDefault,
                        PlanTier = PlanTierValues.Free,
                        SingletonLock = true,
                        MaxMembers = 10,
                        MaxWorkerDevices = 3,
                        CurrentMembers = 1,
                        CurrentWorkers = 1,
                        RelayEnabled = false,
                        AllowLocalAuth = true,
                    },
                    ServerTime = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
                    Gaps = [],
                    PendingExecEvents = 0,
                };
                var helloAck = WireJsonCodec.EncodeAckEnvelopeFrame(
                    WireFrameCodec.Default,
                    WireChannel.Ctrl,
                    hello.RequestOrStreamId,
                    WireOp.CtrlHelloOk,
                    helloOk,
                    DenvJsonContext.Default.CtrlHelloOkPayload);
                await ws.SendAsync(helloAck, WebSocketMessageType.Binary, true, ctx.RequestAborted);

                // 1. Send a malformed/invalid p2p.offer (missing mTLS fingerprint on direct LAN path) -> must NOT drop WS
                var badOfferFrame = P2pDirectSignalingCodec.EncodeOfferFrame(WireFrameCodec.Default, new P2pOfferPayload
                {
                    SessionId = "p2p_bad_ws",
                    TargetNodeId = "dev_local",
                    TransportHint = P2pTransportHintValues.Lan,
                    Ticket = "tok_bad",
                    SdpOrEndpoint = "127.0.0.1:45555", // missing mTLS fingerprint!
                });
                await ws.SendAsync(badOfferFrame, WebSocketMessageType.Binary, true, ctx.RequestAborted);

                // 2. Send a valid p2p.offer -> daemon must auto-emit p2p.answer over WS
                var validOfferFrame = P2pDirectSignalingCodec.EncodeOfferFrame(WireFrameCodec.Default, new P2pOfferPayload
                {
                    SessionId = "p2p_good_ws",
                    TargetNodeId = "dev_local",
                    TransportHint = P2pTransportHintValues.Lan,
                    Ticket = "tok_good",
                    SdpOrEndpoint = P2pDirectSignalingCodec.SerializeDescriptor(new P2pDirectEndpointDescriptor
                    {
                        Host = "127.0.0.1",
                        Port = 45556,
                        MtlsCertFingerprint = new string('a', 64),
                    }),
                });
                await ws.SendAsync(validOfferFrame, WebSocketMessageType.Binary, true, ctx.RequestAborted);
                postBadOfferMsgDelivered.TrySetResult();

                while (ws.State == WebSocketState.Open && !ctx.RequestAborted.IsCancellationRequested)
                {
                    var res = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                    if (res.MessageType == WebSocketMessageType.Close) break;
                    var frame = WireFrameCodec.Default.DecodeSingleFrame(buf.AsSpan(0, res.Count));
                    if (frame.ChannelId == WireChannel.Signal && frame.FrameType == WireFrameKind.JsonEvent)
                    {
                        var env = WireJsonCodec.DecodeEnvelope(frame);
                        if (env.Op == WireOp.P2pAnswer)
                        {
                            answerReceivedTcs.TrySetResult(WireJsonCodec.DecodeEnvelopeData(env, DenvJsonContext.Default.P2pAnswerPayload));
                        }
                    }
                }
            });

            await app.StartAsync();
            var addr = app.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir]) with
            {
                P2pBindLoopbackOnly = true,
                DeviceId = "dev_local",
            };

            await using var manager = new ChannelConnectionManager(cacheStore, outboxStore, wsHub, options);
            var partStore = new FileSystemP2pPartStore(dataDir, options.InboxDir);
            await using var p2p = new P2pTransferService(
                cacheStore,
                partStore,
                wsHub,
                options,
                (ch, sig, ct) => manager.SendSignalAsync(ch, sig, ct),
                (ch, offer, ct) => manager.SendP2pOfferAsync(ch, offer, ct),
                (ch, answer, ct) => manager.SendP2pAnswerAsync(ch, answer, ct),
                (ch, ice, ct) => manager.SendP2pIceAsync(ch, ice, ct));
            await using var coreBridge = new CoreBridgeService(
                new DiscoveryManifestManager(options),
                new CoreHttpClient(new HttpClient()),
                wsHub);
            manager.AttachServices(coreBridge, p2p);

            await manager.EnsureChannelStartedAsync(new CachedEndpointRecord
            {
                ChannelId = "chn_p2p_ws",
                Kind = HostModeValues.Selfhost,
                EndpointUrl = addr,
                ChannelTicketJwt = "jwt_p2p_ws",
            });

            await postBadOfferMsgDelivered.Task.WaitAsync(TimeSpan.FromSeconds(5));
            var answer = await answerReceivedTcs.Task.WaitAsync(TimeSpan.FromSeconds(5));
            Assert.Equal("p2p_good_ws", answer.SessionId);
            Assert.Equal(P2pTransportHintValues.Lan, answer.TransportHint);
            Assert.True(P2pDirectSignalingCodec.TryParseEndpointDescriptor(answer.SdpOrEndpoint, out var ansDesc));
            Assert.NotNull(ansDesc);
            Assert.Equal(p2p.MtlsListenPort, ansDesc.Port);
            Assert.Equal(p2p.LocalCertFingerprint, ansDesc.MtlsCertFingerprint);
            Assert.True(manager.TryGetChannelState("chn_p2p_ws", out var state) && state == WsConnectionState.Connected);

            using var stopCts = new CancellationTokenSource(TimeSpan.FromMilliseconds(50));
            await app.StopAsync(stopCts.Token);
            await app.DisposeAsync();
        }
        finally
        {
            TryDeleteDir(dataDir);
        }
    }

    private sealed class AsyncDisposableWrapper<T>(T value) : IDisposable where T : IAsyncDisposable
    {
        public T Value => value;
        public void Dispose() => value.DisposeAsync().AsTask().GetAwaiter().GetResult();
    }
}

file static class AsyncDisposableExtensions
{
    public static IDisposableBox<T> AsDisposable<T>(this T value) where T : IAsyncDisposable => new(value);

    public sealed class IDisposableBox<T>(T value) : IDisposable where T : IAsyncDisposable
    {
        public T Value => value;
        public void Dispose() => value.DisposeAsync().AsTask().GetAwaiter().GetResult();
    }
}
