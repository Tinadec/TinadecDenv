using System.Runtime.Versioning;
using System.Security.AccessControl;
using System.Security.Principal;

namespace TinadecDenv.Daemon.Storage;

internal static class UserFilePermissions
{
    public static void EnsurePrivateDirectory(string directoryPath)
    {
        Directory.CreateDirectory(directoryPath);
        if (OperatingSystem.IsWindows())
        {
            ApplyWindowsDirectoryAcl(directoryPath);
        }
        else
        {
            File.SetUnixFileMode(
                directoryPath,
                UnixFileMode.UserRead | UnixFileMode.UserWrite | UnixFileMode.UserExecute);
        }
    }

    public static void WritePrivateTextFile(string path, string content)
    {
        var dir = Path.GetDirectoryName(path);
        if (!string.IsNullOrEmpty(dir))
        {
            EnsurePrivateDirectory(dir);
        }

        var tmpPath = $"{path}.{Guid.NewGuid():N}.tmp";
        File.WriteAllText(tmpPath, content);
        ApplyPrivateFileAcl(tmpPath);
        File.Move(tmpPath, path, overwrite: true);
        ApplyPrivateFileAcl(path);
    }

    public static void WritePrivateBytesFile(string path, byte[] data)
    {
        var dir = Path.GetDirectoryName(path);
        if (!string.IsNullOrEmpty(dir))
        {
            EnsurePrivateDirectory(dir);
        }

        var tmpPath = $"{path}.{Guid.NewGuid():N}.tmp";
        File.WriteAllBytes(tmpPath, data);
        ApplyPrivateFileAcl(tmpPath);
        File.Move(tmpPath, path, overwrite: true);
        ApplyPrivateFileAcl(path);
    }

    public static void ApplyPrivateFileAcl(string filePath)
    {
        if (OperatingSystem.IsWindows())
        {
            ApplyWindowsFileAcl(filePath);
        }
        else
        {
            File.SetUnixFileMode(filePath, UnixFileMode.UserRead | UnixFileMode.UserWrite);
        }
    }

    [SupportedOSPlatform("windows")]
    private static void ApplyWindowsFileAcl(string filePath)
    {
        try
        {
            using var identity = WindowsIdentity.GetCurrent();
            if (identity.User is null)
            {
                return;
            }

            var info = new FileInfo(filePath);
            var security = new FileSecurity();
            security.SetAccessRuleProtection(isProtected: true, preserveInheritance: false);
            security.AddAccessRule(new FileSystemAccessRule(
                identity.User,
                FileSystemRights.FullControl,
                AccessControlType.Allow));
            info.SetAccessControl(security);
        }
        catch (UnauthorizedAccessException)
        {
            // Ignore if current filesystem/handle does not permit ACL rewrite.
        }
        catch (PlatformNotSupportedException)
        {
        }
    }

    [SupportedOSPlatform("windows")]
    private static void ApplyWindowsDirectoryAcl(string directoryPath)
    {
        try
        {
            using var identity = WindowsIdentity.GetCurrent();
            if (identity.User is null)
            {
                return;
            }

            var info = new DirectoryInfo(directoryPath);
            var security = new DirectorySecurity();
            security.SetAccessRuleProtection(isProtected: true, preserveInheritance: false);
            security.AddAccessRule(new FileSystemAccessRule(
                identity.User,
                FileSystemRights.FullControl,
                InheritanceFlags.ContainerInherit | InheritanceFlags.ObjectInherit,
                PropagationFlags.None,
                AccessControlType.Allow));
            info.SetAccessControl(security);
        }
        catch (UnauthorizedAccessException)
        {
        }
        catch (PlatformNotSupportedException)
        {
        }
    }
}
