#Requires -Version 7
<#
Start localuse, publish it with Tailscale Funnel, and print the MCP URL.

Usage:
  .\scripts\start.ps1 -Root "D:\path\to\project"
  .\scripts\start.ps1 -Root "D:\proj-a" -Root "D:\proj-b" -Port 8787
  .\scripts\start.ps1 -Root "D:\proj" -NoFunnel
#>
[CmdletBinding()]
param(
    [string[]]$Root = @((Get-Location).Path),
    [int]$Port = 8787,
    [string]$Listen = "127.0.0.1",
    [switch]$NoFunnel,
    [switch]$ResetFunnel
)

$ErrorActionPreference = "Stop"
$projectDir = Split-Path -Parent $PSScriptRoot
$exe = Join-Path $projectDir "localuse.exe"

if (-not (Test-Path $exe)) {
    Write-Host "building..."
    Push-Location $projectDir
    try { go build -ldflags "-H=windowsgui" -o $exe . } finally { Pop-Location }
    if (-not (Test-Path $exe)) { throw "build failed" }
}

$rootArgs = @()
foreach ($r in $Root) {
    $resolved = (Resolve-Path -LiteralPath $r).Path
    $rootArgs += @("--root", $resolved)
}

$existing = Get-Process -Name "localuse" -ErrorAction SilentlyContinue
if ($existing) {
    Write-Host "stopping previous instance (PID $($existing.Id -join ', '))"
    $existing | Stop-Process -Force
    Start-Sleep -Milliseconds 500
}

$logDir = Join-Path $projectDir ".runtime"
New-Item -ItemType Directory -Force -Path $logDir | Out-Null
$logPath = Join-Path $logDir "server.log"

$args = @("--listen", "$Listen`:$Port") + $rootArgs
$proc = Start-Process -FilePath $exe -ArgumentList $args -WorkingDirectory $projectDir `
    -RedirectStandardOutput $logPath -RedirectStandardError "$logPath.err" `
    -WindowStyle Hidden -PassThru

Start-Sleep -Seconds 1
if ($proc.HasExited) {
    Get-Content "$logPath.err" -ErrorAction SilentlyContinue | Write-Host
    throw "server exited immediately"
}

$health = Invoke-RestMethod -Uri "http://127.0.0.1:$Port/health" -TimeoutSec 5 -NoProxy
Write-Host "server: pid=$($proc.Id) tools=$($health.tools) roots=$($health.roots -join ', ')"

$keyFile = Join-Path $projectDir ".runtime\secret.key"
$key = (Get-Content $keyFile -Raw).Trim()
$localUrl = "http://127.0.0.1:$Port/mcp/$key"
Write-Host "local:  $localUrl"

if ($NoFunnel) { return }

$ts = Get-Command tailscale -ErrorAction SilentlyContinue
if (-not $ts) {
    Write-Warning "tailscale not found; skipping Funnel. Publish manually or install Tailscale."
    return
}

if ($ResetFunnel) {
    & $ts.Source funnel reset | Out-Null
}

$funnelOut = & $ts.Source funnel --bg $Port 2>&1 | Out-String
Write-Host $funnelOut.Trim()

if ($funnelOut -match "not enabled on your tailnet") {
    $link = [regex]::Match($funnelOut, 'https://login\.tailscale\.com/\S+').Value
    Write-Warning "Funnel is disabled for this tailnet."
    if ($link) { Write-Host "Open this once as the tailnet owner, approve Funnel, then re-run: $link" }
    return
}

$dnsName = (& $ts.Source status --json | ConvertFrom-Json).Self.DNSName.TrimEnd('.')
if ($dnsName) {
    $publicUrl = "https://$dnsName/mcp/$key"
    Write-Host ""
    Write-Host "public: $publicUrl"
    Set-Clipboard -Value $publicUrl
    Write-Host "(copied to clipboard; paste it into gemini.google.com/devmode)"
}
