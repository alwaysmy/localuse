#Requires -Version 7
<#
Stop the local server and (optionally) unpublish the Tailscale Funnel.

Usage:
  .\scripts\stop.ps1
  .\scripts\stop.ps1 -KeepFunnel
#>
[CmdletBinding()]
param(
    [int]$Port = 8787,
    [switch]$KeepFunnel
)

$ErrorActionPreference = "Continue"

$proc = Get-Process -Name "web2local-mcp" -ErrorAction SilentlyContinue
if ($proc) {
    $proc | Stop-Process -Force
    Write-Host "stopped server (PID $($proc.Id -join ', '))"
} else {
    Write-Host "server is not running"
}

if (-not $KeepFunnel) {
    $ts = Get-Command tailscale -ErrorAction SilentlyContinue
    if ($ts) {
        & $ts.Source funnel --https=443 off 2>&1 | Out-String | Write-Host
        Write-Host "funnel for :443 turned off"
    }
}
