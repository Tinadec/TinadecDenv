# Use a disposable hosted runner: NSIS writes per-user shortcuts and registry entries.
$ErrorActionPreference = 'Stop'
if (!$IsWindows -or $env:GITHUB_ACTIONS -ne 'true' -or $env:MYGO_RUNNER -ne 'github-hosted') {
    throw 'Installer verification requires a disposable GitHub-hosted Windows runner.'
}
$config = Get-Content -Raw mygo.json | ConvertFrom-Json
$dist = Resolve-Path 'dist/windows-amd64'
$setup = (Get-Item "$dist/$($config.slug)-setup-$($config.version)-amd64.exe").FullName
$root = Join-Path $env:LOCALAPPDATA "Programs/$($config.name)"
$exe = Join-Path $root "$($config.name).exe"
$uninstall = Join-Path $root 'Uninstall.exe'
$key = "HKCU:/Software/Microsoft/Windows/CurrentVersion/Uninstall/$($config.identifier)"
$link = Join-Path ([Environment]::GetFolderPath('Programs')) "$($config.name).lnk"
if ((Test-Path $root) -or (Test-Path $key) -or (Test-Path $link)) { throw 'Existing installation' }

function Invoke-Setup($path) {
    $result = Start-Process -FilePath $path -ArgumentList '/S' -PassThru -Wait
    if ($result.ExitCode -ne 0) { throw "$path exited $($result.ExitCode)" }
}

function Wait-ClientWindow($app) {
    $timer = [Diagnostics.Stopwatch]::StartNew()
    while (!$app.HasExited -and $timer.Elapsed.TotalSeconds -lt 30) {
        $app.Refresh()
        if ($app.MainWindowHandle -ne 0 -and $app.MainWindowTitle -eq $config.name -and $app.Responding) { return $true }
        Start-Sleep -Milliseconds 150
    }
    return $false
}

foreach ($phase in 'install', 'reinstall') {
    Invoke-Setup $setup
    $entry = Get-ItemProperty $key
    if ($entry.DisplayVersion -ne $config.version -or $entry.InstallLocation -ne [IO.Path]::GetFullPath($root) -or
        $entry.Publisher -ne $config.publisher -or !(Test-Path $uninstall) -or !(Test-Path $link)) {
        throw "Incomplete $phase"
    }
    $target = (New-Object -ComObject WScript.Shell).CreateShortcut($link).TargetPath
    if ($target -ne [IO.Path]::GetFullPath($exe)) { throw 'Incorrect Start menu target' }
    foreach ($file in "$($config.name).exe", 'LICENSE', 'NOTICE') {
        if ((Get-FileHash "$root/$file").Hash -ne (Get-FileHash "$dist/$file").Hash) { throw "Incorrect $file" }
    }
    $app = Start-Process $exe -PassThru
    try {
        $ready = Wait-ClientWindow $app
        if (!$ready) { throw "Client window did not open after $phase" }
        Write-Host "Verified $phase, metadata, files, Start menu target and client startup"
    } finally {
        if (!$app.HasExited) {
            if (!$app.CloseMainWindow() -or !$app.WaitForExit(10000)) { throw 'Client did not close normally' }
        }
        if ($app.ExitCode -ne 0) { throw "Client exited $($app.ExitCode)" }
    }
}
Invoke-Setup $uninstall
if ((Test-Path $root) -or (Test-Path $key) -or (Test-Path $link)) { throw 'Incomplete uninstall' }
Write-Host 'Verified uninstall'
