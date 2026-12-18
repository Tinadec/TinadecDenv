namespace TinadecDenv.Protocol.P2P;

/// <summary>
/// Strict P2P received filename validator/sanitizer preventing path traversal,
/// rooted paths, control characters, and Windows reserved device names.
/// </summary>
public static class P2pFileNameSanitizer
{
    private static readonly char[] ForbiddenFileNameChars = ['<', '>', ':', '"', '/', '\\', '|', '?', '*'];

    private static readonly HashSet<string> WindowsReservedNames = new(StringComparer.OrdinalIgnoreCase)
    {
        "CON", "PRN", "AUX", "NUL",
        "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
        "LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9",
    };

    public static string SanitizeReceiveFileName(string fileName)
    {
        if (!TrySanitizeReceiveFileName(fileName, out var sanitized, out var error))
        {
            throw new ArgumentException(error, nameof(fileName));
        }

        return sanitized!;
    }

    public static bool TrySanitizeReceiveFileName(
        string? fileName,
        out string? sanitized,
        out string error)
    {
        sanitized = null;
        if (string.IsNullOrWhiteSpace(fileName))
        {
            error = "Filename cannot be empty or whitespace.";
            return false;
        }

        if (fileName.Length > 255)
        {
            error = "Filename exceeds 255 characters.";
            return false;
        }

        foreach (var ch in fileName)
        {
            if (ch < 0x20 || ch == 0x7F)
            {
                error = "Filename contains forbidden control characters.";
                return false;
            }
        }

        if (fileName.IndexOfAny(ForbiddenFileNameChars) >= 0)
        {
            error = "Filename contains path separators or forbidden characters.";
            return false;
        }

        if (fileName is "." or ".." || fileName.Contains("..", StringComparison.Ordinal))
        {
            error = "Filename contains path traversal sequence.";
            return false;
        }

        var trimmed = fileName.TrimEnd(' ', '.');
        if (string.IsNullOrEmpty(trimmed) || !string.Equals(trimmed, fileName, StringComparison.Ordinal))
        {
            error = "Filename cannot end with spaces or dots.";
            return false;
        }

        var stem = Path.GetFileNameWithoutExtension(trimmed);
        if (WindowsReservedNames.Contains(trimmed) || WindowsReservedNames.Contains(stem))
        {
            error = $"Filename '{fileName}' uses a reserved OS device name.";
            return false;
        }

        sanitized = trimmed;
        error = string.Empty;
        return true;
    }
}
