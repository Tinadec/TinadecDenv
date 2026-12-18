using System.Security.Cryptography;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.P2P;

namespace TinadecDenv.Daemon.P2P;

internal sealed class FileSystemP2pPartStore : IP2PPartStore
{
    private readonly string _stagingRoot;
    private readonly string _inboxRoot;

    public FileSystemP2pPartStore(string dataDir, string inboxDir)
    {
        ArgumentException.ThrowIfNullOrWhiteSpace(dataDir);
        ArgumentException.ThrowIfNullOrWhiteSpace(inboxDir);

        _stagingRoot = Path.GetFullPath(Path.Combine(dataDir, "p2p-staging"));
        _inboxRoot = Path.GetFullPath(inboxDir);
        Directory.CreateDirectory(_stagingRoot);
        Directory.CreateDirectory(_inboxRoot);
    }

    public string StagingRoot => _stagingRoot;
    public string InboxRoot => _inboxRoot;

    public async ValueTask InitializePartAsync(P2pPartTransferState state, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(state);
        var transferDir = GetTransferDir(state.TransferId);
        Directory.CreateDirectory(transferDir);

        var partPath = GetPartFilePath(transferDir, state.TransferId);
        if (!File.Exists(partPath))
        {
            await using var fs = new FileStream(partPath, FileMode.CreateNew, FileAccess.Write, FileShare.ReadWrite);
            if (state.SizeBytes > 0)
            {
                fs.SetLength(state.SizeBytes);
            }
        }

        await SaveMetaAsync(state, cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask<P2pPartTransferState?> LoadStateAsync(string transferId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(transferId);
        var transferDir = GetTransferDir(transferId);
        var metaPath = GetMetaFilePath(transferDir, transferId);
        if (!File.Exists(metaPath))
        {
            return null;
        }

        var bytes = await File.ReadAllBytesAsync(metaPath, cancellationToken).ConfigureAwait(false);
        return P2pPartTransferState.DeserializeBinaryMeta(bytes);
    }

    public async ValueTask WriteChunkAsync(
        string transferId,
        int chunkIndex,
        ReadOnlyMemory<byte> chunkData,
        CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(transferId);
        var state = await LoadStateAsync(transferId, cancellationToken).ConfigureAwait(false)
            ?? throw new FileNotFoundException($"P2P transfer '{transferId}' is not initialized.");

        var expectedLen = P2pChunker.GetExpectedChunkLength(state.SizeBytes, state.ChunkCount, chunkIndex, state.ChunkSizeBytes);
        if (chunkData.Length != expectedLen)
        {
            throw new InvalidDataException($"Chunk {chunkIndex} length {chunkData.Length} does not match expected {expectedLen}.");
        }

        if (state.ChunkSha256Hexes.Count > 0 &&
            !P2pChunker.VerifyChunkSha256Hex(chunkData.Span, state.ChunkSha256Hexes[chunkIndex]))
        {
            throw new InvalidDataException($"Chunk {chunkIndex} failed SHA-256 verification.");
        }

        var transferDir = GetTransferDir(transferId);
        var partPath = GetPartFilePath(transferDir, transferId);
        var offset = (long)chunkIndex * state.ChunkSizeBytes;

        await using var fs = new FileStream(partPath, FileMode.OpenOrCreate, FileAccess.Write, FileShare.ReadWrite, 65536, useAsync: true);
        fs.Seek(offset, SeekOrigin.Begin);
        await fs.WriteAsync(chunkData, cancellationToken).ConfigureAwait(false);
        await fs.FlushAsync(cancellationToken).ConfigureAwait(false);

        state.Bitmap.MarkChunk(chunkIndex);
        await SaveMetaAsync(state, cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask<byte[]?> ReadChunkAsync(string transferId, int chunkIndex, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(transferId);
        var state = await LoadStateAsync(transferId, cancellationToken).ConfigureAwait(false);
        if (state is null || !state.Bitmap.HasChunk(chunkIndex))
        {
            return null;
        }

        var transferDir = GetTransferDir(transferId);
        var partPath = GetPartFilePath(transferDir, transferId);
        if (!File.Exists(partPath))
        {
            return null;
        }

        var expectedLen = P2pChunker.GetExpectedChunkLength(state.SizeBytes, state.ChunkCount, chunkIndex, state.ChunkSizeBytes);
        var offset = (long)chunkIndex * state.ChunkSizeBytes;
        var buffer = new byte[expectedLen];

        await using var fs = new FileStream(partPath, FileMode.Open, FileAccess.Read, FileShare.ReadWrite, 65536, useAsync: true);
        fs.Seek(offset, SeekOrigin.Begin);
        var readTotal = 0;
        while (readTotal < expectedLen)
        {
            var read = await fs.ReadAsync(buffer.AsMemory(readTotal, expectedLen - readTotal), cancellationToken).ConfigureAwait(false);
            if (read == 0)
            {
                return null;
            }

            readTotal += read;
        }

        return buffer;
    }

    public async ValueTask SaveMetaAsync(P2pPartTransferState state, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(state);
        var transferDir = GetTransferDir(state.TransferId);
        Directory.CreateDirectory(transferDir);

        var metaPath = GetMetaFilePath(transferDir, state.TransferId);
        var tmpPath = $"{metaPath}.{Guid.NewGuid():N}.tmp";
        var bytes = state.SerializeBinaryMeta();
        await File.WriteAllBytesAsync(tmpPath, bytes, cancellationToken).ConfigureAwait(false);
        File.Move(tmpPath, metaPath, overwrite: true);
    }

    public async ValueTask<string> FinalizeAsync(
        string transferId,
        string sanitizedFileName,
        CancellationToken cancellationToken = default)
    {
        return await FinalizeToDirectoryAsync(transferId, sanitizedFileName, _inboxRoot, cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask<string> FinalizeToDirectoryAsync(
        string transferId,
        string fileName,
        string targetDirectory,
        CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(transferId);
        var safeName = P2pFileNameSanitizer.SanitizeReceiveFileName(fileName);
        var state = await LoadStateAsync(transferId, cancellationToken).ConfigureAwait(false)
            ?? throw new FileNotFoundException($"P2P transfer '{transferId}' metadata not found.");

        if (!state.IsComplete)
        {
            throw new InvalidOperationException($"P2P transfer '{transferId}' is incomplete ({state.Bitmap.CompletedCount}/{state.ChunkCount} chunks).");
        }

        var transferDir = GetTransferDir(transferId);
        var partPath = GetPartFilePath(transferDir, transferId);
        if (!File.Exists(partPath))
        {
            throw new FileNotFoundException($"P2P part file for '{transferId}' not found.");
        }

        // Verify full-file length and SHA-256 before moving into isolated inbox.
        await using (var fs = new FileStream(partPath, FileMode.Open, FileAccess.Read, FileShare.Read, 65536, useAsync: true))
        {
            if (fs.Length != state.SizeBytes)
            {
                throw new InvalidDataException($"P2P part file length {fs.Length} does not match expected {state.SizeBytes}.");
            }

            var actualSha256 = await P2pChunker.ComputeFileSha256HexAsync(fs, cancellationToken).ConfigureAwait(false);
            if (!string.Equals(actualSha256, state.FileSha256Hex, StringComparison.OrdinalIgnoreCase))
            {
                throw new InvalidDataException($"P2P file SHA-256 mismatch: expected {state.FileSha256Hex}, actual {actualSha256}.");
            }
        }

        var resolvedTargetDir = Path.GetFullPath(targetDirectory);
        Directory.CreateDirectory(resolvedTargetDir);

        var targetPath = Path.GetFullPath(Path.Combine(resolvedTargetDir, safeName));
        if (!IsChildPath(resolvedTargetDir, targetPath))
        {
            throw new UnauthorizedAccessException("Resolved target path escaped inbox directory.");
        }

        if (File.Exists(targetPath))
        {
            var stem = Path.GetFileNameWithoutExtension(safeName);
            var ext = Path.GetExtension(safeName);
            var uniqueName = P2pFileNameSanitizer.SanitizeReceiveFileName($"{stem}_{SanitizeId(transferId)}{ext}");
            targetPath = Path.GetFullPath(Path.Combine(resolvedTargetDir, uniqueName));
            if (!IsChildPath(resolvedTargetDir, targetPath))
            {
                throw new UnauthorizedAccessException("Resolved unique target path escaped inbox directory.");
            }
        }

        File.Move(partPath, targetPath, overwrite: false);
        TryDeleteDirectory(transferDir);
        return targetPath;
    }

    public ValueTask DeletePartAsync(string transferId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(transferId);
        cancellationToken.ThrowIfCancellationRequested();

        var transferDir = GetTransferDir(transferId);
        TryDeleteDirectory(transferDir);
        return ValueTask.CompletedTask;
    }

    private string GetTransferDir(string transferId)
    {
        var safeId = SanitizeId(transferId);
        var path = Path.GetFullPath(Path.Combine(_stagingRoot, safeId));
        if (!IsChildPath(_stagingRoot, path))
        {
            throw new ArgumentException($"Invalid transfer ID '{transferId}'.", nameof(transferId));
        }

        return path;
    }

    private static string GetPartFilePath(string transferDir, string transferId)
        => Path.Combine(transferDir, $"{SanitizeId(transferId)}.part");

    private static string GetMetaFilePath(string transferDir, string transferId)
        => Path.Combine(transferDir, $"{SanitizeId(transferId)}.part.meta");

    private static string SanitizeId(string transferId)
    {
        Span<char> buffer = stackalloc char[Math.Min(transferId.Length, 96)];
        var len = 0;
        foreach (var ch in transferId)
        {
            if (len >= buffer.Length)
            {
                break;
            }

            buffer[len++] = char.IsAsciiLetterOrDigit(ch) || ch is '_' or '-' ? ch : '_';
        }

        if (len == 0)
        {
            throw new ArgumentException("TransferId cannot be empty.", nameof(transferId));
        }

        return new string(buffer[..len]);
    }

    private static bool IsChildPath(string rootDir, string candidatePath)
    {
        var rootWithSep = rootDir.EndsWith(Path.DirectorySeparatorChar)
            ? rootDir
            : rootDir + Path.DirectorySeparatorChar;
        var comparison = OperatingSystem.IsWindows()
            ? StringComparison.OrdinalIgnoreCase
            : StringComparison.Ordinal;
        return candidatePath.StartsWith(rootWithSep, comparison);
    }

    private static void TryDeleteDirectory(string path)
    {
        try
        {
            if (Directory.Exists(path))
            {
                Directory.Delete(path, recursive: true);
            }
        }
        catch (IOException)
        {
        }
        catch (UnauthorizedAccessException)
        {
        }
    }
}
