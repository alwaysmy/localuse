#Requires -Version 7
<#
Probe the running server: health, initialize, tools/list and one read call.

Usage:
  .\scripts\smoke.ps1
  .\scripts\smoke.ps1 -BaseUrl "https://machine.tailnet.ts.net"   # test the public path too
#>
[CmdletBinding()]
param(
    [string]$BaseUrl = "http://127.0.0.1:8787",
    [int]$Port = 8787
)

$ErrorActionPreference = "Stop"
$projectDir = Split-Path -Parent $PSScriptRoot
$key = (Get-Content (Join-Path $projectDir ".runtime\secret.key") -Raw).Trim()
$mcp = "$BaseUrl/mcp/$key"

function Invoke-Rpc([string]$Method, $Params, [int]$Id = 1) {
    $body = @{ jsonrpc = "2.0"; id = $Id; method = $Method } | ConvertTo-Json -Depth 12 -Compress
    if ($null -ne $Params) {
        $body = @{ jsonrpc = "2.0"; id = $Id; method = $Method; params = $Params } | ConvertTo-Json -Depth 12 -Compress
    }
    return Invoke-RestMethod -Uri $mcp -Method Post -Body $body -ContentType "application/json" `
        -Headers @{ "Mcp-Protocol-Version" = "2025-11-25" } -TimeoutSec 30 -NoProxy
}

Write-Host "== initialize"
$init = Invoke-Rpc "initialize" @{ protocolVersion = "2025-11-25"; capabilities = @{}; clientInfo = @{ name = "smoke"; version = "1.0" } }
Write-Host "protocol=$($init.result.protocolVersion) server=$($init.result.serverInfo.name) $($init.result.serverInfo.version)"

Write-Host "== tools/list"
$list = Invoke-Rpc "tools/list" $null 2
foreach ($t in $list.result.tools) {
    $ro = $t.annotations.readOnlyHint
    Write-Host ("  {0,-14} readOnly={1}" -f $t.name, $ro)
}

Write-Host "== tools/call workspace_info"
$call = Invoke-Rpc "tools/call" @{ name = "workspace_info"; arguments = @{ depth = 2; max_entries = 40 } } 3
$text = $call.result.content[0].text
Write-Host ($text.Split("`n") | Select-Object -First 12 | Out-String).Trim()

if ($call.result.isError) { throw "workspace_info returned an error" }
Write-Host "== OK"
