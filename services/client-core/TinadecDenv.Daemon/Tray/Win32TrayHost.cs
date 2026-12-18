using System.Collections.Concurrent;
using System.Runtime.CompilerServices;
using System.Runtime.InteropServices;
using System.Runtime.Versioning;

namespace TinadecDenv.Daemon.Tray;

[SupportedOSPlatform("windows")]
internal sealed unsafe partial class Win32TrayHost : ITrayHost
{
    private const uint WmUser = 0x0400;
    private const uint WmTrayCallback = WmUser + 1;
    private const uint WmCommand = 0x0111;
    private const uint WmDestroy = 0x0002;
    private const uint WmRButtonUp = 0x0205;
    private const uint WmLButtonDblClk = 0x0203;
    private const uint WmClose = 0x0010;
    private const uint WmNull = 0x0000;

    private const uint NimAdd = 0x00000000;
    private const uint NimModify = 0x00000001;
    private const uint NimDelete = 0x00000002;
    private const uint NifMessage = 0x00000001;
    private const uint NifIcon = 0x00000002;
    private const uint NifTip = 0x00000004;

    private const uint IdiApplication = 32512;
    private const uint MfString = 0x00000000;
    private const uint MfGrayed = 0x00000001;
    private const uint MfSeparator = 0x00000800;
    private const uint TpmReturnCmd = 0x0100;
    private const uint TpmRightButton = 0x0002;

    private const nuint CmdOpen = 1001;
    private const nuint CmdStatus = 1002;
    private const nuint CmdExit = 1003;

    private static readonly nint HwndMessage = new(-3);
    private static readonly ConcurrentDictionary<nint, Win32TrayHost> Instances = new();

    private readonly TaskCompletionSource _readyTcs = new(TaskCreationOptions.RunContinuationsAsynchronously);
    private Thread? _uiThread;
    private nint _hwnd;
    private ushort _classAtom;
    private string _className = string.Empty;
    private string _statusText = "TinadecDenv Daemon Running";
    private bool _disposed;

    public event Action? OpenRequested;
    public event Action? ExitRequested;

    public Task StartAsync(CancellationToken cancellationToken = default)
    {
        if (_uiThread is not null)
        {
            return _readyTcs.Task;
        }

        _uiThread = new Thread(RunMessageLoop)
        {
            IsBackground = true,
            Name = "Win32TrayHost",
        };
        _uiThread.SetApartmentState(ApartmentState.STA);
        _uiThread.Start();

        return _readyTcs.Task.WaitAsync(cancellationToken);
    }

    public void UpdateStatus(string statusText)
    {
        _statusText = string.IsNullOrWhiteSpace(statusText) ? "TinadecDenv" : statusText;
        if (_hwnd == 0)
        {
            return;
        }

        var nid = CreateNotifyIconData(_hwnd, _statusText);
        Shell_NotifyIconW(NimModify, &nid);
    }

    private void RunMessageLoop()
    {
        try
        {
            var hInstance = GetModuleHandleW(null);
            _className = $"TinadecDenvTray_{Environment.ProcessId}_{Guid.NewGuid():N}";

            fixed (char* pClassName = _className)
            {
                var wc = new WndClassExW
                {
                    CbSize = (uint)sizeof(WndClassExW),
                    LpfnWndProc = &WndProc,
                    HInstance = hInstance,
                    LpszClassName = pClassName,
                };

                _classAtom = RegisterClassExW(&wc);
                if (_classAtom == 0)
                {
                    _readyTcs.TrySetException(new InvalidOperationException($"RegisterClassExW failed: {Marshal.GetLastWin32Error()}"));
                    return;
                }

                _hwnd = CreateWindowExW(
                    0,
                    pClassName,
                    pClassName,
                    0,
                    0,
                    0,
                    0,
                    0,
                    HwndMessage,
                    0,
                    hInstance,
                    0);
            }

            if (_hwnd == 0)
            {
                _readyTcs.TrySetException(new InvalidOperationException($"CreateWindowExW failed: {Marshal.GetLastWin32Error()}"));
                return;
            }

            Instances[_hwnd] = this;
            var nid = CreateNotifyIconData(_hwnd, _statusText);
            Shell_NotifyIconW(NimAdd, &nid);
            _readyTcs.TrySetResult();

            Msg msg;
            while (GetMessageW(&msg, 0, 0, 0) > 0)
            {
                TranslateMessage(&msg);
                DispatchMessageW(&msg);
            }
        }
        catch (Exception ex)
        {
            _readyTcs.TrySetException(ex);
        }
        finally
        {
            if (_hwnd != 0)
            {
                var nid = CreateNotifyIconData(_hwnd, _statusText);
                Shell_NotifyIconW(NimDelete, &nid);
                Instances.TryRemove(_hwnd, out _);
                _hwnd = 0;
            }

            if (_classAtom != 0 && !string.IsNullOrEmpty(_className))
            {
                fixed (char* pClassName = _className)
                {
                    UnregisterClassW(pClassName, GetModuleHandleW(null));
                }

                _classAtom = 0;
            }
        }
    }

    private void ShowContextMenu()
    {
        if (_hwnd == 0)
        {
            return;
        }

        var hMenu = CreatePopupMenu();
        if (hMenu == 0)
        {
            return;
        }

        try
        {
            AppendStringMenuItem(hMenu, MfString | MfGrayed, CmdStatus, _statusText);
            AppendMenuW(hMenu, MfSeparator, 0, null);
            AppendStringMenuItem(hMenu, MfString, CmdOpen, "Open TinadecDenv");
            AppendStringMenuItem(hMenu, MfString, CmdExit, "Exit");

            GetCursorPos(out var pt);
            SetForegroundWindow(_hwnd);
            var selected = TrackPopupMenuEx(hMenu, TpmReturnCmd | TpmRightButton, pt.X, pt.Y, _hwnd, 0);
            PostMessageW(_hwnd, WmNull, 0, 0);

            if (selected == CmdOpen)
            {
                OpenRequested?.Invoke();
            }
            else if (selected == CmdExit)
            {
                ExitRequested?.Invoke();
            }
        }
        finally
        {
            DestroyMenu(hMenu);
        }
    }

    private static void AppendStringMenuItem(nint hMenu, uint flags, nuint id, string text)
    {
        fixed (char* pText = text)
        {
            AppendMenuW(hMenu, flags, id, pText);
        }
    }

    private static NotifyIconDataW CreateNotifyIconData(nint hwnd, string tip)
    {
        var nid = new NotifyIconDataW
        {
            CbSize = (uint)sizeof(NotifyIconDataW),
            HWnd = hwnd,
            UId = 1,
            UFlags = NifMessage | NifIcon | NifTip,
            UCallbackMessage = WmTrayCallback,
            HIcon = LoadIconW(0, (nint)IdiApplication),
        };

        var span = new Span<char>(nid.SzTip, 128);
        var copyLen = Math.Min(tip.Length, 127);
        tip.AsSpan(0, copyLen).CopyTo(span);
        span[copyLen] = '\0';
        return nid;
    }

    [UnmanagedCallersOnly(CallConvs = [typeof(CallConvStdcall)])]
    private static nint WndProc(nint hwnd, uint msg, nuint wParam, nint lParam)
    {
        if (msg == WmTrayCallback)
        {
            var mouseMsg = (uint)((long)lParam & 0xFFFF);
            if (mouseMsg == WmRButtonUp && Instances.TryGetValue(hwnd, out var host))
            {
                host.ShowContextMenu();
                return 0;
            }

            if (mouseMsg == WmLButtonDblClk && Instances.TryGetValue(hwnd, out var dblHost))
            {
                dblHost.OpenRequested?.Invoke();
                return 0;
            }
        }
        else if (msg == WmCommand && Instances.TryGetValue(hwnd, out var cmdHost))
        {
            var id = wParam & 0xFFFF;
            if (id == CmdOpen)
            {
                cmdHost.OpenRequested?.Invoke();
                return 0;
            }
            if (id == CmdExit)
            {
                cmdHost.ExitRequested?.Invoke();
                return 0;
            }
        }
        else if (msg == WmDestroy)
        {
            PostQuitMessage(0);
            return 0;
        }

        return DefWindowProcW(hwnd, msg, wParam, lParam);
    }

    public ValueTask DisposeAsync()
    {
        if (_disposed)
        {
            return ValueTask.CompletedTask;
        }

        _disposed = true;
        if (_hwnd != 0)
        {
            PostMessageW(_hwnd, WmClose, 0, 0);
        }

        if (_uiThread is not null && _uiThread.IsAlive && Thread.CurrentThread != _uiThread)
        {
            _uiThread.Join(TimeSpan.FromSeconds(2));
        }

        return ValueTask.CompletedTask;
    }

    [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
    private struct WndClassExW
    {
        public uint CbSize;
        public uint Style;
        public delegate* unmanaged[Stdcall]<nint, uint, nuint, nint, nint> LpfnWndProc;
        public int CbClsExtra;
        public int CbWndExtra;
        public nint HInstance;
        public nint HIcon;
        public nint HCursor;
        public nint HbrBackground;
        public char* LpszMenuName;
        public char* LpszClassName;
        public nint HIconSm;
    }

    [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
    private struct NotifyIconDataW
    {
        public uint CbSize;
        public nint HWnd;
        public uint UId;
        public uint UFlags;
        public uint UCallbackMessage;
        public nint HIcon;
        public fixed char SzTip[128];
        public uint DwState;
        public uint DwStateMask;
        public fixed char SzInfo[256];
        public uint UTimeoutOrVersion;
        public fixed char SzInfoTitle[64];
        public uint DwInfoFlags;
        public Guid GuidItem;
        public nint HBalloonIcon;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct PointStruct
    {
        public int X;
        public int Y;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct Msg
    {
        public nint HWnd;
        public uint Message;
        public nuint WParam;
        public nint LParam;
        public uint Time;
        public PointStruct Pt;
        public uint LPrivate;
    }

    [LibraryImport("kernel32.dll", SetLastError = true)]
    private static partial nint GetModuleHandleW(char* lpModuleName);

    [LibraryImport("user32.dll", SetLastError = true)]
    private static partial ushort RegisterClassExW(WndClassExW* lpwcx);

    [LibraryImport("user32.dll", SetLastError = true)]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static partial bool UnregisterClassW(char* lpClassName, nint hInstance);

    [LibraryImport("user32.dll", SetLastError = true)]
    private static partial nint CreateWindowExW(
        uint dwExStyle,
        char* lpClassName,
        char* lpWindowName,
        uint dwStyle,
        int x,
        int y,
        int nWidth,
        int nHeight,
        nint hWndParent,
        nint hMenu,
        nint hInstance,
        nint lpParam);

    [LibraryImport("user32.dll")]
    private static partial nint DefWindowProcW(nint hWnd, uint msg, nuint wParam, nint lParam);

    [LibraryImport("user32.dll")]
    private static partial int GetMessageW(Msg* lpMsg, nint hWnd, uint wMsgFilterMin, uint wMsgFilterMax);

    [LibraryImport("user32.dll")]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static partial bool TranslateMessage(Msg* lpMsg);

    [LibraryImport("user32.dll")]
    private static partial nint DispatchMessageW(Msg* lpMsg);

    [LibraryImport("user32.dll")]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static partial bool PostMessageW(nint hWnd, uint msg, nuint wParam, nint lParam);

    [LibraryImport("user32.dll")]
    private static partial void PostQuitMessage(int nExitCode);

    [LibraryImport("user32.dll", SetLastError = true)]
    private static partial nint LoadIconW(nint hInstance, nint lpIconName);

    [LibraryImport("user32.dll", SetLastError = true)]
    private static partial nint CreatePopupMenu();

    [LibraryImport("user32.dll", SetLastError = true)]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static partial bool AppendMenuW(nint hMenu, uint uFlags, nuint uIDNewItem, char* lpNewItem);

    [LibraryImport("user32.dll", SetLastError = true)]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static partial bool DestroyMenu(nint hMenu);

    [LibraryImport("user32.dll")]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static partial bool GetCursorPos(out PointStruct lpPoint);

    [LibraryImport("user32.dll")]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static partial bool SetForegroundWindow(nint hWnd);

    [LibraryImport("user32.dll")]
    private static partial uint TrackPopupMenuEx(nint hMenu, uint uFlags, int x, int y, nint hwnd, nint lptpm);

    [LibraryImport("shell32.dll", SetLastError = true)]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static partial bool Shell_NotifyIconW(uint dwMessage, NotifyIconDataW* lpData);
}
