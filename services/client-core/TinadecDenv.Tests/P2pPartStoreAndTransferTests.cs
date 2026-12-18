using System.Security.Cryptography;
using System.Text.Json;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Daemon;
using TinadecDenv.Daemon.Network;
using TinadecDenv.Daemon.P2P;
using TinadecDenv.Daemon.Storage;
using TinadecDenv.Protocol.P2P;

namespace TinadecDenv.Tests;

public sealed class P2pPartStoreAndTransferTests
{
    private static string CreateTempDir()
    {
        var dir = Path.Combine(Path.GetTempPath(), $"denv_p2p_test_{Guid.NewGuid():N}");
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
    public async Task PartStore_RejectsCorruptChunkAndTraversal_AndFinalizesIntoIsolatedInbox()
    {
        var dataDir = CreateTempDir();
        var inboxDir = Path.Combine(dataDir, "inbox");
        try
        {
            var store = new FileSystemP2pPartStore(dataDir, inboxDir);

            // 2 chunks: 256 KiB + 5000 bytes
            var data = RandomNumberGenerator.GetBytes(P2pChunker.ChunkSizeBytes + 5000);
            await using var ms = new MemoryStream(data, writable: false);
            var manifest = await P2pChunker.BuildManifestAsync(ms, "xfr_store_1", "artifact.bin", "application/octet-stream");
            var state = P2pPartTransferState.FromOffer(manifest.Offer, manifest.ChunkSha256Hexes);
            await store.InitializePartAsync(state);

            // Tampered chunk must be rejected
            var badChunk0 = data.AsSpan(0, P2pChunker.ChunkSizeBytes).ToArray();
            badChunk0[0] ^= 0xFF;
            await Assert.ThrowsAsync<InvalidDataException>(() =>
                store.WriteChunkAsync("xfr_store_1", 0, badChunk0).AsTask());

            // Write chunk 1 first, reload state from .part.meta, confirm chunk 0 still missing
            await store.WriteChunkAsync("xfr_store_1", 1, data.AsMemory(P2pChunker.ChunkSizeBytes, 5000));
            var reloaded = await store.LoadStateAsync("xfr_store_1");
            Assert.NotNull(reloaded);
            Assert.Equal([0], reloaded.GetMissingChunks());

            // Unsafe filename rejected on FinalizeAsync
            await store.WriteChunkAsync("xfr_store_1", 0, data.AsMemory(0, P2pChunker.ChunkSizeBytes));
            await Assert.ThrowsAsync<ArgumentException>(() =>
                store.FinalizeAsync("xfr_store_1", "../evil.exe").AsTask());

            var finalPath = await store.FinalizeAsync("xfr_store_1", "artifact.bin");
            Assert.True(File.Exists(finalPath));
            Assert.Equal(Path.GetFullPath(inboxDir), Path.GetDirectoryName(finalPath));
            Assert.Equal(data, await File.ReadAllBytesAsync(finalPath));
        }
        finally
        {
            TryDeleteDir(dataDir);
        }
    }

    [Fact]
    public async Task P2pTransferService_LoopbackSendInterruptResumeAndReject()
    {
        var senderDir = CreateTempDir();
        var receiverDir = CreateTempDir();
        try
        {
            var senderInit = new SqliteDbInitializer(senderDir);
            var receiverInit = new SqliteDbInitializer(receiverDir);
            await senderInit.InitializeSchemaAsync();
            await receiverInit.InitializeSchemaAsync();

            await using var senderCache = new SqliteClientCacheStore(senderInit);
            await using var receiverCache = new SqliteClientCacheStore(receiverInit);

            var senderHub = new LocalWsHub();
            var receiverHub = new LocalWsHub();

            var senderOpts = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", senderDir]) with { P2pBindLoopbackOnly = true };
            var receiverOpts = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", receiverDir]) with { P2pBindLoopbackOnly = true };

            var senderPartStore = new FileSystemP2pPartStore(senderDir, senderOpts.InboxDir);
            var receiverPartStore = new FileSystemP2pPartStore(receiverDir, receiverOpts.InboxDir);

            var capturedSignals = new List<RtcSignalPayload>();

            await using var senderSvc = new P2pTransferService(
                senderCache,
                senderPartStore,
                senderHub,
                senderOpts,
                (_, sig, _) =>
                {
                    capturedSignals.Add(sig);
                    return Task.CompletedTask;
                });

            await using var receiverSvc = new P2pTransferService(
                receiverCache,
                receiverPartStore,
                receiverHub,
                receiverOpts);

            // Create a 600 KiB source file (3 chunks: 256K + 256K + 88K)
            const int fileSize = (P2pChunker.ChunkSizeBytes * 2) + 88_000;
            var sourceBytes = RandomNumberGenerator.GetBytes(fileSize);
            var sourceFile = Path.Combine(senderDir, "large-report.bin");
            await File.WriteAllBytesAsync(sourceFile, sourceBytes);

            var sendResp = await senderSvc.SendFileAsync(new P2pSendFileRequest
            {
                ChannelId = "chn_1",
                TargetUserId = "usr_2",
                ConversationId = "cnv_1",
                Scope = WireMessageScopeValues.Dm,
                FilePath = sourceFile,
            });

            Assert.Equal(3, sendResp.ChunkCount);
            Assert.Equal(fileSize, sendResp.SizeBytes);
            Assert.Single(capturedSignals);
            var offerSignal = capturedSignals[0];
            Assert.Equal(RtcSignalKindValues.P2pFileOffer, offerSignal.Kind);

            // Deliver offer to receiver
            await receiverSvc.HandleIncomingSignalAsync("chn_1", offerSignal);

            // Simulate partial prior download (chunk 0 already written before interruption)
            await receiverPartStore.WriteChunkAsync(sendResp.TransferId, 0, sourceBytes.AsMemory(0, P2pChunker.ChunkSizeBytes));
            var partialState = await receiverPartStore.LoadStateAsync(sendResp.TransferId);
            Assert.NotNull(partialState);
            Assert.Equal([1, 2], partialState.GetMissingChunks());

            var (_, rxReader) = receiverHub.Subscribe();

            // Accept & resume remaining chunks over authenticated loopback TCP
            var acceptResp = await receiverSvc.AcceptFileAsync(new P2pAcceptFileRequest
            {
                TransferId = sendResp.TransferId,
                Accept = true,
            });

            Assert.Equal(P2pTransferStatusValues.Completed, acceptResp.Status);
            Assert.NotNull(acceptResp.SavedPath);
            Assert.True(File.Exists(acceptResp.SavedPath));
            Assert.StartsWith(Path.GetFullPath(receiverOpts.InboxDir), Path.GetFullPath(acceptResp.SavedPath), StringComparison.OrdinalIgnoreCase);
            Assert.Equal(sourceBytes, await File.ReadAllBytesAsync(acceptResp.SavedPath));

            // Verify p2p.progress events were emitted
            var events = new List<LocalWsEvent>();
            while (rxReader.TryRead(out var ev))
            {
                events.Add(ev);
            }
            Assert.Contains(events, e => e.EventType == LocalWsEventTypeValues.P2pProgress);

            // Test reject path with unsafe filename rejection too
            var badOffer = offerSignal with
            {
                SessionRef = "xfr_bad",
                FileOffer = offerSignal.FileOffer! with { TransferId = "xfr_bad", FileName = "../../bad.bat" },
            };
            await Assert.ThrowsAsync<ArgumentException>(() => receiverSvc.HandleIncomingSignalAsync("chn_1", badOffer));

            // Reject a second valid offer
            var sendResp2 = await senderSvc.SendFileAsync(new P2pSendFileRequest
            {
                ChannelId = "chn_1",
                TargetUserId = "usr_2",
                ConversationId = "cnv_1",
                Scope = WireMessageScopeValues.Dm,
                FilePath = sourceFile,
            });
            await receiverSvc.HandleIncomingSignalAsync("chn_1", capturedSignals[1]);
            var rejectResp = await receiverSvc.AcceptFileAsync(new P2pAcceptFileRequest
            {
                TransferId = sendResp2.TransferId,
                Accept = false,
            });
            Assert.Equal(P2pTransferStatusValues.Rejected, rejectResp.Status);
            Assert.Null(rejectResp.SavedPath);
        }
        finally
        {
            TryDeleteDir(senderDir);
            TryDeleteDir(receiverDir);
        }
    }

    [Fact]
    public async Task P2pTransferService_RejectsExternalAbsoluteSaveDir_AndOversizedChunkSizeBytes()
    {
        var senderDir = CreateTempDir();
        var receiverDir = CreateTempDir();
        var outsideDir = CreateTempDir();
        try
        {
            var senderInit = new SqliteDbInitializer(senderDir);
            var receiverInit = new SqliteDbInitializer(receiverDir);
            await senderInit.InitializeSchemaAsync();
            await receiverInit.InitializeSchemaAsync();

            await using var senderCache = new SqliteClientCacheStore(senderInit);
            await using var receiverCache = new SqliteClientCacheStore(receiverInit);

            var senderHub = new LocalWsHub();
            var receiverHub = new LocalWsHub();

            var senderOpts = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", senderDir]) with { P2pBindLoopbackOnly = true };
            var receiverOpts = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", receiverDir]) with { P2pBindLoopbackOnly = true };

            var senderPartStore = new FileSystemP2pPartStore(senderDir, senderOpts.InboxDir);
            var receiverPartStore = new FileSystemP2pPartStore(receiverDir, receiverOpts.InboxDir);

            var capturedSignals = new List<RtcSignalPayload>();
            await using var senderSvc = new P2pTransferService(
                senderCache,
                senderPartStore,
                senderHub,
                senderOpts,
                (_, sig, _) =>
                {
                    capturedSignals.Add(sig);
                    return Task.CompletedTask;
                });

            await using var receiverSvc = new P2pTransferService(
                receiverCache,
                receiverPartStore,
                receiverHub,
                receiverOpts);

            var sourceBytes = RandomNumberGenerator.GetBytes(4096);
            var sourceFile = Path.Combine(senderDir, "safe.txt");
            await File.WriteAllBytesAsync(sourceFile, sourceBytes);

            var sendResp = await senderSvc.SendFileAsync(new P2pSendFileRequest
            {
                ChannelId = "chn_1",
                TargetUserId = "usr_2",
                ConversationId = "cnv_1",
                Scope = WireMessageScopeValues.Dm,
                FilePath = sourceFile,
            });

            var offer = capturedSignals[0];

            // 1. Oversized ChunkSizeBytes (> WireProtocol.MaxPayloadBytes) and non-positive ChunkSizeBytes must be rejected.
            var oversizedOffer = offer with
            {
                SessionRef = "xfr_oversized",
                FileOffer = offer.FileOffer! with
                {
                    TransferId = "xfr_oversized",
                    ChunkSizeBytes = (int)WireProtocol.MaxPayloadBytes + 1,
                },
            };
            await Assert.ThrowsAsync<ArgumentException>(() => receiverSvc.HandleIncomingSignalAsync("chn_1", oversizedOffer));
            Assert.Null(await receiverPartStore.LoadStateAsync("xfr_oversized"));

            var zeroChunkOffer = offer with
            {
                SessionRef = "xfr_zero",
                FileOffer = offer.FileOffer! with
                {
                    TransferId = "xfr_zero",
                    ChunkSizeBytes = 0,
                },
            };
            await Assert.ThrowsAsync<ArgumentException>(() => receiverSvc.HandleIncomingSignalAsync("chn_1", zeroChunkOffer));

            // 2. Deliver valid offer, then reject external absolute save_dir (even without "..").
            await receiverSvc.HandleIncomingSignalAsync("chn_1", offer);
            await Assert.ThrowsAsync<ArgumentException>(() => receiverSvc.AcceptFileAsync(new P2pAcceptFileRequest
            {
                TransferId = sendResp.TransferId,
                Accept = true,
                SaveDir = outsideDir,
            }));
            Assert.Empty(Directory.GetFiles(outsideDir));

            // Also reject sibling prefix escape (e.g., <InboxRoot>_evil)
            var siblingPrefixDir = Path.TrimEndingDirectorySeparator(Path.GetFullPath(receiverOpts.InboxDir)) + "_evil";
            await Assert.ThrowsAsync<ArgumentException>(() => receiverSvc.AcceptFileAsync(new P2pAcceptFileRequest
            {
                TransferId = sendResp.TransferId,
                Accept = true,
                SaveDir = siblingPrefixDir,
            }));

            // Subdirectory inside InboxRoot is allowed.
            var nestedInboxDir = Path.Combine(receiverOpts.InboxDir, "project_a");
            var accepted = await receiverSvc.AcceptFileAsync(new P2pAcceptFileRequest
            {
                TransferId = sendResp.TransferId,
                Accept = true,
                SaveDir = nestedInboxDir,
            });
            Assert.Equal(P2pTransferStatusValues.Completed, accepted.Status);
            Assert.NotNull(accepted.SavedPath);
            Assert.StartsWith(Path.GetFullPath(nestedInboxDir), Path.GetFullPath(accepted.SavedPath), StringComparison.OrdinalIgnoreCase);
            Assert.Equal(sourceBytes, await File.ReadAllBytesAsync(accepted.SavedPath));
        }
        finally
        {
            TryDeleteDir(senderDir);
            TryDeleteDir(receiverDir);
            TryDeleteDir(outsideDir);
        }
    }
}
