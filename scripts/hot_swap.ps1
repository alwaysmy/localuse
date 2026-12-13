<#
.SYNOPSIS
  Hot-swap localuse.exe without disconnecting an active MCP session triggered from inside localuse.

.DESCRIPTION
  Because localuse runs child jobs inside a Windows Job Object with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
  a child process cannot directly stop and restart localuse.exe. Instead, schedule this script via a
  one-shot interactive Windows Scheduled Task so it runs outside the Job Object:

    # 1. Build the replacement binary next to localuse.exe (GUI subsystem: no console window)
    go build -ldflags "-H=windowsgui" -o D:\AI\Gemini_plusplus_mcp\localuse-next.exe .

    # 2. Register and trigger the one-shot interactive scheduled task
    schtasks /CREATE /TN Web2LocalHotSwap /SC ONCE /ST 23:59 /IT /F /TR "pwsh -NoProfile -ExecutionPolicy Bypass -File D:\AI\Gemini_plusplus_mcp\scripts\hot_swap.ps1"
    schtasks /RUN /TN Web2LocalHotSwap
#>
[CmdletBinding()]
param(
    [string]$Root = 'D:\AI\Gemini_plusplus_mcp',
    [string]$BinaryName = 'localuse.exe',
    [string]$NextBinaryName = 'localuse-next.exe',
    [string]$Listen = '127.0.0.1:8787',
    [string]$TaskName = 'Web2LocalHotSwap',
    [int]$WaitSeconds = 2,
    [switch]$NoTray,
    [switch]$KeepScheduledTask
)

$ErrorActionPreference = 'Stop'

$currentExe = Join-Path $Root $BinaryName
$nextExe = Join-Path $Root $NextBinaryName
$backupExe = "$currentExe.bak"
$processName = [System.IO.Path]::GetFileNameWithoutExtension($BinaryName)

if (-not (Test-Path -LiteralPath $nextExe)) {
    throw "Replacement binary not found: $nextExe"
}

if ($WaitSeconds -gt 0) {
    Start-Sleep -Seconds $WaitSeconds
}

# Target only processes running the exact executable path to avoid killing unrelated instances.
$targets = Get-Process -Name $processName -ErrorAction SilentlyContinue | Where-Object {
    try { $_.Path -eq $currentExe } catch { $true }
}
foreach ($proc in $targets) {
    Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue
}

# Wait until target processes have actually exited (up to 10s) instead of guessing with a fixed sleep.
$deadline = (Get-Date).AddSeconds(10)
while ((Get-Date) -lt $deadline) {
    $stillRunning = Get-Process -Name $processName -ErrorAction SilentlyContinue | Where-Object {
        try { $_.Path -eq $currentExe } catch { $false }
    }
    if (-not $stillRunning) { break }
    Start-Sleep -Milliseconds 100
}

Set-Location -LiteralPath $Root
$backedUp = $false
if (Test-Path -LiteralPath $currentExe) {
    Copy-Item -Force -LiteralPath $currentExe -Destination $backupExe
    $backedUp = $true
}

$launchArgs = @('--listen', $Listen, '--root', $Root)
if (-not $NoTray) {
    $launchArgs += '--tray'
}

try {
    Move-Item -Force -LiteralPath $nextExe -Destination $currentExe
    Start-Process -FilePath $currentExe -WorkingDirectory $Root -ArgumentList $launchArgs -WindowStyle Hidden
} catch {
    if ($backedUp -and (Test-Path -LiteralPath $backupExe)) {
        Copy-Item -Force -LiteralPath $backupExe -Destination $currentExe -ErrorAction SilentlyContinue
        Start-Process -FilePath $currentExe -WorkingDirectory $Root -ArgumentList $launchArgs -WindowStyle Hidden -ErrorAction SilentlyContinue
    }
    throw
} finally {
    if (-not $KeepScheduledTask -and $TaskName) {
        schtasks /DELETE /TN $TaskName /F 2>$null | Out-Null
    }
}
