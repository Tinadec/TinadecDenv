# dotnet environment setup wrapper for TinadecDenv
# Clears Version/Ice-Version (case-insensitive) from the environment (they break
# child dotnet processes on developer machines), prints diagnostics, then runs `dotnet <args>`.
# Intentionally omits `param(...)` so flags like `--info`, `-v`, `-o`, `-r`, `-c`
# are passed verbatim in `$args` without PowerShell parameter-binding ambiguity.
# Usage: pwsh -NoProfile -ExecutionPolicy Bypass -File scripts/setup-dotnet-env.ps1 <dotnet args...>

$ErrorActionPreference = 'Stop'
[string[]]$DotnetArgs = @($args)

Write-Host "[setup-dotnet-env] Preparing environment for dotnet (net11.0)..." -ForegroundColor Cyan

# Clear environment variables known to confuse child dotnet processes (case-insensitive)
$targets = @('version', 'ice-version')
$clearedAny = $false
foreach ($entry in @(Get-ChildItem Env:)) {
    if ($targets -contains $entry.Name.ToLowerInvariant()) {
        $val = $entry.Value
        Remove-Item -LiteralPath "Env:$($entry.Name)"
        Write-Host "[setup-dotnet-env] Cleared $($entry.Name) (was: '$val')" -ForegroundColor Yellow
        $clearedAny = $true
    }
}
if (-not $clearedAny) {
    Write-Host "[setup-dotnet-env] Version / Ice-Version not set, nothing to clear" -ForegroundColor Gray
}

# Auto-detect user-local .NET 11.0.100 SDK root in priority order:
#   1. $env:TINADEC_DOTNET_ROOT
#   2. %LOCALAPPDATA%\TinadecDenv\dotnet
#   3. %LOCALAPPDATA%\Microsoft\dotnet
$sdkVersion = '11.0.100'
$isWin = ($PSVersionTable.PSVersion.Major -lt 6) -or $IsWindows
$exeName = if ($isWin) { 'dotnet.exe' } else { 'dotnet' }
$candidates = @()
if (-not [string]::IsNullOrWhiteSpace($env:TINADEC_DOTNET_ROOT)) {
    $candidates += @{ Source = 'TINADEC_DOTNET_ROOT'; Path = $env:TINADEC_DOTNET_ROOT }
}
if (-not [string]::IsNullOrWhiteSpace($env:LOCALAPPDATA)) {
    $candidates += @{ Source = 'LOCALAPPDATA\TinadecDenv\dotnet'; Path = (Join-Path $env:LOCALAPPDATA 'TinadecDenv\dotnet') }
    $candidates += @{ Source = 'LOCALAPPDATA\Microsoft\dotnet'; Path = (Join-Path $env:LOCALAPPDATA 'Microsoft\dotnet') }
}

$resolvedRoot = $null
foreach ($candidate in $candidates) {
    $fullDir = $null
    try {
        $fullDir = [System.IO.Path]::GetFullPath($candidate.Path.Trim())
    } catch {
        $fullDir = $null
    }
    if ($fullDir -and
        (Test-Path -LiteralPath (Join-Path $fullDir $exeName) -PathType Leaf) -and
        (Test-Path -LiteralPath (Join-Path $fullDir "sdk\$sdkVersion") -PathType Container)) {
        $resolvedRoot = $fullDir
        break
    }
    if ($candidate.Source -eq 'TINADEC_DOTNET_ROOT') {
        Write-Host "[setup-dotnet-env] WARNING: TINADEC_DOTNET_ROOT='$($candidate.Path)' missing $exeName or sdk/$sdkVersion; checking fallback locations." -ForegroundColor Yellow
    }
}

if ($resolvedRoot) {
    $env:DOTNET_ROOT = $resolvedRoot
    $env:DOTNET_MULTILEVEL_LOOKUP = '0'

    $pathSep = [System.IO.Path]::PathSeparator
    $normalizePathEntry = {
        param([string]$Entry)
        $trimmed = $Entry.Trim()
        if ($trimmed.Length -gt 1 -and $trimmed -notmatch '^[A-Za-z]:[/\\]$') {
            $trimmed = $trimmed.TrimEnd('\', '/')
        }
        if ($isWin) { return $trimmed.ToLowerInvariant() }
        return $trimmed
    }

    $existingEntries = @()
    if (-not [string]::IsNullOrEmpty($env:PATH)) {
        $existingEntries = @($env:PATH -split [regex]::Escape($pathSep) | Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
    }
    $targetNorm = & $normalizePathEntry $resolvedRoot
    $alreadyFirst = ($existingEntries.Count -gt 0) -and ((& $normalizePathEntry $existingEntries[0]) -eq $targetNorm)
    if (-not $alreadyFirst) {
        $filtered = @($existingEntries | Where-Object { (& $normalizePathEntry $_) -ne $targetNorm })
        $env:PATH = (@($resolvedRoot) + $filtered) -join $pathSep
    }

    $dotnetExe = Join-Path $resolvedRoot $exeName
    Write-Host "[setup-dotnet-env] Using user-local .NET $sdkVersion SDK: $resolvedRoot" -ForegroundColor Gray
} else {
    # Verify dotnet is available on PATH before invoking it
    $dotnetCmd = Get-Command dotnet -ErrorAction SilentlyContinue
    if (-not $dotnetCmd) {
        Write-Host "[setup-dotnet-env] ERROR: 'dotnet' not found on PATH. Install the .NET 11 SDK (net11.0) or fix PATH." -ForegroundColor Red
        exit 1
    }
    $dotnetExe = $dotnetCmd.Source
}
Write-Host "[setup-dotnet-env] dotnet: $dotnetExe" -ForegroundColor Gray

if (-not $DotnetArgs -or $DotnetArgs.Count -eq 0) {
    Write-Host "[setup-dotnet-env] ERROR: No dotnet arguments provided. Usage: setup-dotnet-env.ps1 <dotnet args...>" -ForegroundColor Red
    exit 1
}

Write-Host "[setup-dotnet-env] Running: dotnet $($DotnetArgs -join ' ')" -ForegroundColor Cyan
& $dotnetExe @DotnetArgs
$exitCode = $LASTEXITCODE

if ($exitCode -ne 0) {
    Write-Host "[setup-dotnet-env] ERROR: 'dotnet $($DotnetArgs -join ' ')' exited with code $exitCode (cwd: $(Get-Location))" -ForegroundColor Red
}

exit $exitCode
