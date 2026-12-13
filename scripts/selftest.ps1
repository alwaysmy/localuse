#Requires -Version 7
<#
Closed-loop self test. Starts its own server instance on an unused port with a
throwaway workspace, then drives the full MCP surface without any AI client.

    pwsh -File scripts/selftest.ps1
    pwsh -File scripts/selftest.ps1 -KeepArtifacts      # leave the temp dir behind

Exits non-zero if any check fails.
#>
[CmdletBinding()]
param(
    [int]$Port = 0,
    [switch]$KeepArtifacts,
    [string]$Exe = ""
)

$ErrorActionPreference = "Stop"
$projectDir = Split-Path -Parent $PSScriptRoot
if ($Exe) {
    $exe = $Exe
} else {
    $exe = Join-Path $projectDir "workbench-mcp.exe"
    if (-not (Test-Path $exe)) {
        $exe = Join-Path $projectDir "localuse.exe"
    }
}
if (-not (Test-Path $exe)) {
    Write-Host "building..."
    Push-Location $projectDir
    try { go build -o $exe . } finally { Pop-Location }
}

if ($Port -eq 0) {
    $listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
    $listener.Start()
    $Port = ([System.Net.IPEndPoint]$listener.LocalEndpoint).Port
    $listener.Stop()
}

$work = Join-Path ([System.IO.Path]::GetTempPath()) ("wb-selftest-" + [guid]::NewGuid().ToString("N").Substring(0, 8))
$ws = Join-Path $work "workspace"
New-Item -ItemType Directory -Force -Path $ws | Out-Null
Set-Content -Path (Join-Path $ws "hello.txt") -Value "alpha`nbeta`n" -NoNewline
$runtime = Join-Path $work "runtime"
New-Item -ItemType Directory -Force -Path $runtime | Out-Null

$results = [System.Collections.Generic.List[object]]::new()
function Check([string]$name, [scriptblock]$body) {
    try {
        & $body | Out-Null
        $results.Add([pscustomobject]@{ Name = $name; Ok = $true; Detail = "" })
        Write-Host ("  PASS  " + $name) -ForegroundColor Green
    } catch {
        $results.Add([pscustomobject]@{ Name = $name; Ok = $false; Detail = $_.Exception.Message })
        Write-Host ("  FAIL  " + $name + "  -> " + $_.Exception.Message) -ForegroundColor Red
    }
}
function Assert($cond, [string]$msg) { if (-not [bool]$cond) { throw $msg } }

$proc = $null
try {
    # Every persisted file goes under $runtime so a selftest run cannot touch
    # the operator's real workspaces.json / secret.key.
    $argList = @("--listen", "127.0.0.1:$Port", "--root", $ws,
                 "--key-file", (Join-Path $runtime "secret.key"),
                 "--audit", (Join-Path $runtime "audit.jsonl"),
                 "--workspaces", (Join-Path $runtime "workspaces.json"),
                 "--profiles", (Join-Path $runtime "profiles.json"),
                 "--settings", (Join-Path $runtime "settings.json"))
    $proc = Start-Process -FilePath $exe -ArgumentList $argList -WorkingDirectory $projectDir `
        -RedirectStandardOutput (Join-Path $runtime "server.out") `
        -RedirectStandardError (Join-Path $runtime "server.err") `
        -WindowStyle Hidden -PassThru
    Start-Sleep -Milliseconds 1200
    if ($proc.HasExited) {
        throw ("server exited: " + (Get-Content (Join-Path $runtime "server.err") -Raw -ErrorAction SilentlyContinue))
    }

    $key = (Get-Content (Join-Path $runtime "secret.key") -Raw).Trim()
    $base = "http://127.0.0.1:$Port"
    $mcp = "$base/mcp/$key"

    function Rpc([string]$method, $rpcParams, [int]$id = 1) {
        $payload = [ordered]@{ jsonrpc = "2.0"; id = $id; method = $method }
        if ($null -ne $rpcParams) { $payload["params"] = $rpcParams }
        $body = $payload | ConvertTo-Json -Depth 20 -Compress
        $bytes = [System.Text.Encoding]::UTF8.GetBytes($body)
        Invoke-RestMethod -Uri $mcp -Method Post -Body $bytes -ContentType "application/json; charset=utf-8" `
            -Headers @{ "Mcp-Protocol-Version" = "2025-11-25" } -TimeoutSec 300 -NoProxy
    }
    function Call([string]$name, $toolArgs, [int]$id = 10) {
        $r = Rpc "tools/call" @{ name = $name; arguments = $toolArgs } $id
        return [string]($r.result.content[0].text)
    }
    function ToolNames { (Rpc "tools/list" $null 2).result.tools.name }

    Write-Host ""
    Write-Host "workspace: $ws"
    Write-Host "endpoint:  $mcp"
    Write-Host ""

    $init = Rpc "initialize" @{ protocolVersion = "2025-11-25"; capabilities = @{}; clientInfo = @{ name = "selftest"; version = "1.0" } } 1
    Check "initialize returns 2025-11-25" {
        Assert ($init.result.protocolVersion -eq "2025-11-25") "got $($init.result.protocolVersion)"
    }
    Check "server reports a non-empty instructions block" {
        Assert ($init.result.instructions.Length -gt 100) "instructions too short"
    }
    Check "the configured shell is advertised to the model" {
        $listJson = (Rpc "tools/list" $null 21) | ConvertTo-Json -Depth 20
        $haystack = $init.result.instructions + $listJson
        Assert ($haystack -match "pwsh|bash|cmd") "shell never mentioned in instructions or tool schemas"
    }

    $tools = ToolNames
    Check "tools/list is non-empty and <= 16" {
        Assert ($tools.Count -ge 1) "empty"
        Assert ($tools.Count -le 16) "too many tools: $($tools.Count)"
    }
    Check "annotations serialize all three hints" {
        foreach ($t in (Rpc "tools/list" $null 3).result.tools) {
            foreach ($k in "readOnlyHint", "destructiveHint", "openWorldHint") {
                Assert ($t.annotations.PSObject.Properties.Name -contains $k) "$($t.name) missing $k"
            }
        }
    }
    Check "read tools are readOnlyHint=true" {
        foreach ($t in (Rpc "tools/list" $null 4).result.tools) {
            if ($t.name -in @("workspace_info", "read", "search_code", "find_files", "job_query", "list_models")) {
                Assert ($t.annotations.readOnlyHint -eq $true) "$($t.name) not read-only"
            }
        }
    }

    Check "workspace_info lists the file" {
        $t = Call "workspace_info" @{}
        Assert ($t -match "hello\.txt") "hello.txt missing"
    }
    Check "read returns content and sha256" {
        $t = Call "read" @{ files = @(@{ path = "hello.txt" }) }
        Assert ($t -match "alpha") "no content"
        Assert ($t -match "sha256:[0-9a-f]{16}") "no sha256"
    }
    Check "search_code finds a match" {
        $t = Call "search_code" @{ pattern = "beta" }
        Assert ($t -match "hello\.txt") "no match"
    }
    Check "apply_patch edits then rollback restores" {
        $r = Call "apply_patch" @{ edits = @(@{ path = "hello.txt"; old_text = "beta"; new_text = "gamma" }) }
        Assert ($r -match "edited") "patch failed: $r"
        $snapId = [regex]::Match($r, "snapshot:\s*(\S+)").Groups[1].Value
        Assert ($snapId) "no snapshot id in: $r"
        $after = Call "read" @{ files = @(@{ path = "hello.txt" }) }
        Assert ($after -match "gamma") "edit not applied"
        $null = Call "rollback" @{ snapshot_id = $snapId }
        $back = Call "read" @{ files = @(@{ path = "hello.txt" }) }
        Assert ($back -match "beta") "rollback did not restore"
    }
    Check "apply_patch rejects stale sha" {
        $r = Rpc "tools/call" @{ name = "apply_patch"; arguments = @{ edits = @(@{ path = "hello.txt"; old_text = "beta"; new_text = "x"; expected_sha256 = "0000000000000000" }) } } 11
        $text = $r.result.content[0].text
        Assert ($text -match "sha_mismatch") "expected sha_mismatch, got $text"
    }
    Check "path escape outside root is rejected" {
        $r = Rpc "tools/call" @{ name = "read"; arguments = @{ files = @(@{ path = "C:/Windows/win.ini" }) } } 12
        Assert ($r.result.content[0].text -match "path_outside_root") "escape not rejected"
    }
    Check "control key file is not readable" {
        $r = Rpc "tools/call" @{ name = "read"; arguments = @{ files = @(@{ path = "..\runtime\secret.key" }) } } 13
        Assert ($r.result.content[0].text -match "protected_path|path_outside_root") "key file readable"
    }
    Check "dangerous command is denied" {
        $r = Rpc "tools/call" @{ name = "shell"; arguments = @{ command = "format D: /y" } } 14
        Assert ($r.result.content[0].text -match "command_denied") "not denied"
    }

    Check "shell runs and captures stdout" {
        $t = Call "shell" @{ command = 'Write-Output "selftest-ok"'; wait_ms = 15000 } 15
        Assert ($t -match "selftest-ok") "no output: $t"
    }
    Check "shell returns a job id instead of blocking" {
        $t = Call "shell" @{ command = 'Start-Sleep -Seconds 6; Write-Output "late-ok"'; wait_ms = 1500 } 16
        Assert ($t -match "job-[0-9-]+") "no job id"
        Assert ($t -match "still running") "expected still-running notice"
    }
    Check "background job finishes and can be polled by offset" {
        $start = Call "shell" @{ command = 'Write-Output "bg-ok"'; background = $true } 17
        $jobId = [regex]::Match($start, "job-\d{8}-\d{6}-\d+").Value
        Assert ($jobId) "no job id in: $start"
        $state = $null
        for ($i = 0; $i -lt 40; $i++) {
            Start-Sleep -Milliseconds 500
            $state = Call "job_query" @{ job_id = $jobId; offset = 0 } 18
            if ($state -match '"done": true') { break }
        }
        Assert ($state -match '"done": true') "job never finished"
        Assert ($state -match "bg-ok") "output missing"
        Assert ($state -match "next_offset") "offset missing"
    }
    Check "job_control cancel kills the process tree" {
        # Track this job's own child PIDs: unrelated node.exe processes (editors,
        # other agents) are always running on this machine and must not be counted.
        $baseline = @(Get-Process node -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Id)
        $start = Call "shell" @{ command = 'node -e "setInterval(()=>{},1000)"'; background = $true } 19
        $jobId = [regex]::Match($start, "job-\d{8}-\d{6}-\d+").Value
        Assert ($jobId) "no job id in: $start"
        $child = @()
        for ($i = 0; $i -lt 25; $i++) {
            Start-Sleep -Milliseconds 300
            $child = @(Get-Process node -ErrorAction SilentlyContinue |
                Select-Object -ExpandProperty Id | Where-Object { $baseline -notcontains $_ })
            if ($child.Count -gt 0) { break }
        }
        if ($child.Count -eq 0) { throw "node child never started" }
        $null = Call "job_control" @{ job_id = $jobId; action = "cancel" } 20
        $alive = @()
        for ($i = 0; $i -lt 30; $i++) {
            Start-Sleep -Milliseconds 300
            $alive = @(Get-Process -Id $child -ErrorAction SilentlyContinue)
            if ($alive.Count -eq 0) { break }
        }
        Assert ($alive.Count -eq 0) ("child pids still alive: " + ($alive.Id -join ","))
    }
    Check "native tool output is decoded to UTF-8" {
        # cmd.exe emits CP936 on a Chinese Windows; the server must return UTF-8.
        $t = Call "shell" @{ command = 'cmd /d /s /c "echo 编码测试"'; wait_ms = 20000 } 23
        Assert ($t -match "编码测试") "GBK output was not decoded: $t"
    }
    Check "non-interactive stdin is already at EOF (adb-style hang)" {
        $t = Call "shell" @{ command = '$l=[Console]::In.ReadLine(); Write-Output "eof=$($null -eq $l)"'; wait_ms = 15000 } 24
        Assert ($t -match "eof=True") "stdin was not at EOF: $t"
    }
    Check "exited child does not block on inherited handles" {
        # Start-Process leaves a detached process behind; the call must still end.
        $t = Call "shell" @{ command = "Start-Process -FilePath node -ArgumentList '-e','setInterval(()=>{},1000)' -WindowStyle Hidden; Write-Output spawned"; wait_ms = 20000 } 25
        Assert ($t -match "spawned") "call did not return after child exit: $t"
        Start-Sleep -Milliseconds 500
        & taskkill /F /IM node.exe 2>$null | Out-Null
    }
    Check "protocol 2025-06-18 is accepted" {
        $r = Invoke-RestMethod -Uri $mcp -Method Post -Body ([System.Text.Encoding]::UTF8.GetBytes(
            '{"jsonrpc":"2.0","id":30,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"selftest","version":"1"}}}')) `
            -ContentType "application/json; charset=utf-8" `
            -Headers @{ "Mcp-Protocol-Version" = "2025-06-18" } -TimeoutSec 30 -NoProxy
        Assert ($r.result.protocolVersion -eq "2025-06-18") "got $($r.result.protocolVersion)"
    }
    Check "batch with a notification returns no error for it" {
        $body = '[{"jsonrpc":"2.0","method":"notifications/initialized"},{"jsonrpc":"2.0","id":31,"method":"ping"}]'
        $r = Invoke-RestMethod -Uri $mcp -Method Post -Body ([System.Text.Encoding]::UTF8.GetBytes($body)) `
            -ContentType "application/json; charset=utf-8" -TimeoutSec 30 -NoProxy
        Assert ($r.Count -eq 1) "expected exactly one response, got $($r.Count)"
        Assert ($r[0].id -eq 31) "wrong response id: $($r[0].id)"
        Assert ($null -eq $r[0].error) "notification produced an error: $($r[0].error.message)"
    }
    Check "job_control input defaults append_newline to true" {
        $start = Call "shell" @{ command = '$l=[Console]::In.ReadLine(); Write-Output "got=$l"'; background = $true; interactive = $true } 32
        $jobId = [regex]::Match($start, "job-\d{8}-\d{6}-\d+").Value
        Start-Sleep -Milliseconds 800
        $null = Call "job_control" @{ job_id = $jobId; action = "input"; input = "abc" } 33
        $state = $null
        for ($i = 0; $i -lt 30; $i++) {
            Start-Sleep -Milliseconds 300
            $state = Call "job_query" @{ job_id = $jobId; offset = 0; err_offset = 0 } 34
            if ($state -match "got=abc") { break }
        }
        Assert ($state -match "got=abc") "input without a trailing newline did not reach the child: $state"
    }
    Check "job_query keeps stderr independent of stdout" {
        $start = Call "shell" @{ command = 'Write-Output "o"; [Console]::Error.WriteLine("e"); Start-Sleep -Milliseconds 300'; background = $true } 35
        $jobId = [regex]::Match($start, "job-\d{8}-\d{6}-\d+").Value
        for ($i = 0; $i -lt 30; $i++) {
            Start-Sleep -Milliseconds 300
            $state = Call "job_query" @{ job_id = $jobId; offset = 0; err_offset = 0 } 36
            if ($state -match '"done": true') { break }
        }
        Assert ($state -match '"stdout"') "no stdout section"
        $stderrBlock = [regex]::Match($state, '"stderr":\s*\{[^}]*"data":\s*"([^"]*)"').Groups[1].Value
        Assert ($stderrBlock -match "e") "stderr was lost when stdout was longer: $state"
    }
    Check "dangling symlink cannot be used to write outside the workspace" {
        $linkPath = Join-Path $ws "dangling"
        $outside = Join-Path ([System.IO.Path]::GetTempPath()) ("wb-out-" + [guid]::NewGuid().ToString("N").Substring(0, 6))
        if ($IsWindows) {
            cmd /c mklink /D "$linkPath" "$outside" 2>$null | Out-Null
        } else {
            New-Item -ItemType SymbolicLink -Path $linkPath -Target $outside -ErrorAction SilentlyContinue | Out-Null
        }
        if (-not (Test-Path $linkPath)) { throw "could not create a test symlink" }
        $r = Rpc "tools/call" @{ name = "apply_patch"; arguments = @{ edits = @(@{ path = "dangling/pwn.txt"; new_text = "x"; create = $true }) } } 37
        $text = $r.result.content[0].text
        Assert ($text -match '"error"') "dangling symlink was followed: $text"
        Remove-Item $linkPath -Force -Recurse -ErrorAction SilentlyContinue
    }
    Check "console rejects cross-site POST" {
        $code = 0
        try {
            Invoke-RestMethod -Uri "$base/ui/api/tunnel/disable" -Method Post -Headers @{ "Sec-Fetch-Site" = "cross-site" } -TimeoutSec 10 -NoProxy | Out-Null
        } catch {
            $code = [int]$_.Exception.Response.StatusCode
        }
        Assert ($code -eq 403) "expected 403 for a cross-site console POST, got $code"
    }
    Check "find_files queries Everything and is read-only" {
        $tools = (Rpc "tools/list" $null 40).result.tools
        $ff = $tools | Where-Object { $_.name -eq "find_files" }
        if (-not $ff) { throw "find_files not exposed (is Everything running on 23333?)" }
        Assert ($ff.annotations.readOnlyHint -eq $true) "find_files is not read-only"
        $t = Call "find_files" @{ query = "filename:localuse*"; max_results = 3 } 41
        Assert ($t -match "localuse") "no result for a file that certainly exists: $t"
    }
    Check "find_files reports an unreachable Everything server" {
        # Point a second instance at a dead port and confirm it fails fast.
        $deadPort = $Port + 1
        $proc2 = Start-Process -FilePath $exe -ArgumentList @("--listen", "127.0.0.1:$deadPort",
            "--root", $ws, "--everything-url", "http://127.0.0.1:1",
            "--key-file", (Join-Path $runtime "secret2.key"),
            "--audit", (Join-Path $runtime "audit2.jsonl"),
            "--workspaces", (Join-Path $runtime "workspaces2.json"),
            "--settings", (Join-Path $runtime "settings2.json")) -WorkingDirectory $projectDir `
            -WindowStyle Hidden -PassThru
        try {
            Start-Sleep -Milliseconds 1200
            $key2 = (Get-Content (Join-Path $runtime "secret2.key") -Raw).Trim()
            $body = '{"jsonrpc":"2.0","id":50,"method":"tools/call","params":{"name":"find_files","arguments":{"query":"x","max_results":1}}}'
            $begin = Get-Date
            $r = Invoke-RestMethod -Uri "http://127.0.0.1:$deadPort/mcp/$key2" -Method Post `
                -Body ([System.Text.Encoding]::UTF8.GetBytes($body)) -ContentType "application/json" `
                -TimeoutSec 30 -NoProxy
            $elapsed = ((Get-Date) - $begin).TotalSeconds
            Assert ($r.result.content[0].text -match "not reachable") "expected an unreachable error, got $($r.result.content[0].text)"
            Assert ($elapsed -lt 8) "unreachable Everything blocked for $elapsed s"
        } finally {
            if ($proc2 -and -not $proc2.HasExited) { $proc2 | Stop-Process -Force }
        }
    }
    Check "approval cards default to off" {
        $tools = (Rpc "tools/list" $null 60).result.tools
        foreach ($t in $tools) {
            Assert ($t.annotations.destructiveHint -eq $false) "$($t.name) still reports destructiveHint when cards are off"
        }
        $h = Invoke-RestMethod -Uri "$base/health" -TimeoutSec 5 -NoProxy
        Assert ($h.approval_cards.Count -eq 0) "health should report an empty card list"
    }
    Check "a single tool can be opted into the Allow card" {
        $null = Invoke-RestMethod -Uri "$base/ui/api/settings" -Method Post `
            -Body ([System.Text.Encoding]::UTF8.GetBytes('{"approval_cards":["apply_patch"]}')) `
            -ContentType "application/json" -Headers @{ "X-Local-UI" = "1" } -TimeoutSec 10 -NoProxy
        $tools = (Rpc "tools/list" $null 66).result.tools
        $patch = $tools | Where-Object { $_.name -eq "apply_patch" }
        $shell = $tools | Where-Object { $_.name -eq "shell" }
        Assert ($patch.annotations.destructiveHint -eq $true) "apply_patch should now advertise a card"
        Assert ($shell.annotations.destructiveHint -eq $false) "shell must stay card-free"
        $null = Invoke-RestMethod -Uri "$base/ui/api/settings" -Method Post `
            -Body ([System.Text.Encoding]::UTF8.GetBytes('{"approval_cards":[]}')) `
            -ContentType "application/json" -Headers @{ "X-Local-UI" = "1" } -TimeoutSec 10 -NoProxy
    }
    Check "heredoc hint is present and can be switched off" {
        $init = Rpc "initialize" @{ protocolVersion = "2025-11-25"; capabilities = @{}; clientInfo = @{ name = "selftest"; version = "1" } } 61
        Assert ($init.result.instructions -match "here-string") "heredoc hint missing from instructions"

        $null = Invoke-RestMethod -Uri "$base/ui/api/settings" -Method Post `
            -Body ([System.Text.Encoding]::UTF8.GetBytes('{"heredoc_hint":false}')) `
            -ContentType "application/json" -Headers @{ "X-Local-UI" = "1" } -TimeoutSec 10 -NoProxy
        $init2 = Rpc "initialize" @{ protocolVersion = "2025-11-25"; capabilities = @{}; clientInfo = @{ name = "selftest"; version = "1" } } 62
        Assert ($init2.result.instructions -notmatch "here-string") "heredoc hint survived being switched off"
        $null = Invoke-RestMethod -Uri "$base/ui/api/settings" -Method Post `
            -Body ([System.Text.Encoding]::UTF8.GetBytes('{"heredoc_hint":true}')) `
            -ContentType "application/json" -Headers @{ "X-Local-UI" = "1" } -TimeoutSec 10 -NoProxy
    }
    Check "second workspace can be added, read from, and removed" {
        $wsB = Join-Path ([System.IO.Path]::GetTempPath()) ("wb-ws-" + [guid]::NewGuid().ToString("N").Substring(0, 6))
        New-Item -ItemType Directory -Force -Path $wsB | Out-Null
        Set-Content -Path (Join-Path $wsB "other.txt") -Value "workspace-b-content" -NoNewline
        try {
            $body = '{"name":"selftest-b","path":' + (ConvertTo-Json $wsB) + '}'
            $add = Invoke-RestMethod -Uri "$base/ui/api/workspaces/add" -Method Post `
                -Body ([System.Text.Encoding]::UTF8.GetBytes($body)) `
                -ContentType "application/json" -Headers @{ "X-Local-UI" = "1" } -TimeoutSec 10 -NoProxy
            Assert ($add.ok -eq $true) "add failed: $($add.error)"

            $t = Call "read" @{ workspace = "selftest-b"; files = @(@{ path = "other.txt" }) } 63
            Assert ($t -match "workspace-b-content") "did not read from the second workspace: $t"

            # The first workspace must not see it.
            $r = Rpc "tools/call" @{ name = "read"; arguments = @{ workspace = "selftest-b"; files = @(@{ path = "hello.txt" }) } } 64
            Assert ($r.result.content[0].text -match '"error"') "cross-workspace relative path leaked"

            $rm = Invoke-RestMethod -Uri "$base/ui/api/workspaces/remove" -Method Post `
                -Body ([System.Text.Encoding]::UTF8.GetBytes('{"name":"selftest-b"}')) `
                -ContentType "application/json" -Headers @{ "X-Local-UI" = "1" } -TimeoutSec 10 -NoProxy
            Assert ($rm.ok -eq $true) "remove failed: $($rm.error)"
        } finally {
            Remove-Item -Recurse -Force $wsB -ErrorAction SilentlyContinue
        }
    }
    Check "read returns an image block" {
        $png = Join-Path $ws "dot.png"
        [System.IO.File]::WriteAllBytes($png, [byte[]]@(
            0x89,0x50,0x4E,0x47,0x0D,0x0A,0x1A,0x0A,0x00,0x00,0x00,0x0D,0x49,0x48,0x44,0x52,
            0x00,0x00,0x00,0x01,0x00,0x00,0x00,0x01,0x08,0x06,0x00,0x00,0x00,0x1F,0x15,0xC4,0x89))
        $r = Rpc "tools/call" @{ name = "read"; arguments = @{ path = "dot.png" } } 65
        $blocks = @($r.result.content)
        Assert ($blocks.Count -ge 2) "expected a text plus an image block, got $($blocks.Count)"
        Assert ($blocks[-1].type -eq "image") "no image block returned"
        Assert ($blocks[-1].mimeType -eq "image/png") "wrong mime type: $($blocks[-1].mimeType)"
        Assert ($blocks[-1].data.Length -gt 20) "image payload looks empty"
    }
    Check "irrecoverable git commands are denied, safe forms allowed" {
        foreach ($cmd in @("git reset --hard HEAD~1", "git clean -fdx", "git push --force origin main",
                           "git branch -D gone", "git stash drop", "git restore src/x.go")) {
            $r = Rpc "tools/call" @{ name = "shell"; arguments = @{ command = $cmd } } 70
            Assert ($r.result.content[0].text -match "command_denied") "$cmd was not denied"
        }
        foreach ($cmd in @("git status", "git push --force-with-lease", "git restore --staged src/x.go",
                           "git branch -d merged", "git log --oneline -1")) {
            $r = Rpc "tools/call" @{ name = "shell"; arguments = @{ command = $cmd } } 71
            Assert ($r.result.content[0].text -notmatch "command_denied") "$cmd was wrongly denied"
        }
    }
    Check "redaction is off by default and safe when enabled" {
        Set-Content -Path (Join-Path $ws "fake-secret.txt") -Value 'api_key = "sk-abcdefghijklmnopqrstuvwxyz012345"' -NoNewline

        # default: the value must reach the model unchanged
        $t = Call "read" @{ files = @(@{ path = "fake-secret.txt" }) } 72
        Assert ($t -match "sk-abcdefghijklmnopqrstuvwxyz012345") "redaction should be off by default"

        # enabled: value masked, key name and both quotes preserved
        $null = Invoke-RestMethod -Uri "$base/ui/api/settings" -Method Post `
            -Body ([System.Text.Encoding]::UTF8.GetBytes('{"redact_output":true}')) `
            -ContentType "application/json" -Headers @{ "X-Local-UI" = "1" } -TimeoutSec 10 -NoProxy
        $masked = Call "read" @{ files = @(@{ path = "fake-secret.txt" }) } 73
        Assert ($masked -notmatch "sk-abcdefghijklmnopqrstuvwxyz012345") "secret leaked while redaction was on"
        Assert ($masked -match 'api_key = "\[REDACTED\]"') "redaction broke the key name or quotes: $masked"

        $null = Invoke-RestMethod -Uri "$base/ui/api/settings" -Method Post `
            -Body ([System.Text.Encoding]::UTF8.GetBytes('{"redact_output":false}')) `
            -ContentType "application/json" -Headers @{ "X-Local-UI" = "1" } -TimeoutSec 10 -NoProxy
    }
    Check "jobs can be cancelled from the console" {
        $start = Call "shell" @{ command = 'Start-Sleep -Seconds 90'; background = $true } 80
        $jobId = [regex]::Match($start, "job-\d{8}-\d{6}-\d+").Value
        Assert ($jobId) "no job id"
        $body = '{"id":"' + $jobId + '"}'
        $r = Invoke-RestMethod -Uri "$base/ui/api/jobs/cancel" -Method Post `
            -Body ([System.Text.Encoding]::UTF8.GetBytes($body)) `
            -ContentType "application/json" -Headers @{ "X-Local-UI" = "1" } -TimeoutSec 20 -NoProxy
        Assert ($r.ok -eq $true) "cancel failed: $($r.error)"
        $state = Call "job_query" @{ job_id = $jobId } 81
        Assert ($state -match "canceled") "job did not report canceled: $state"
    }
    Check "stop-all terminates every running job" {
        $ids = @()
        foreach ($i in 1..2) {
            $s = Call "shell" @{ command = 'Start-Sleep -Seconds 90'; background = $true } (82 + $i)
            $ids += [regex]::Match($s, "job-\d{8}-\d{6}-\d+").Value
        }
        $r = Invoke-RestMethod -Uri "$base/ui/api/jobs/cancel-all" -Method Post `
            -Headers @{ "X-Local-UI" = "1" } -TimeoutSec 20 -NoProxy
        Assert ($r.ok -eq $true) "stop-all failed"
        Assert ($r.stopped -ge 2) "expected at least 2 stopped, got $($r.stopped)"
    }
    Check "job_query grep keeps only matching lines" {
        $start = Call "shell" @{ command = 'Write-Output "build ok"; Write-Output "error: boom"; Write-Output "warning: meh"'; background = $true } 85
        $jobId = [regex]::Match($start, "job-\d{8}-\d{6}-\d+").Value
        for ($i = 0; $i -lt 20; $i++) {
            Start-Sleep -Milliseconds 300
            $state = Call "job_query" @{ job_id = $jobId; offset = 0; grep = "error" } 86
            if ($state -match '"done": true') { break }
        }
        Assert ($state -match "error: boom") "matching line missing: $state"
        Assert ($state -notmatch "warning: meh") "non-matching line leaked: $state"
    }
    Check "UTF-16 text files are decoded instead of rejected" {
        $utf16 = Join-Path $ws "utf16.txt"
        [System.IO.File]::WriteAllBytes($utf16, [byte[]]@(
            0xFF,0xFE, 0x4B,0x6D, 0xD5,0x8B))
        $t = Call "read" @{ files = @(@{ path = "utf16.txt" }) } 87
        Assert ($t -match "UTF-16LE") "no decode note: $t"
        Assert ($t -match "测试") "text was not decoded: $t"
    }
    Check "key rotation invalidates the old URL" {
        $before = (Get-Content (Join-Path $runtime "secret.key") -Raw).Trim()
        $ping = Invoke-RestMethod -Uri "http://127.0.0.1:$Port/mcp/$before" -Method Post `
            -Body ([System.Text.Encoding]::UTF8.GetBytes('{"jsonrpc":"2.0","id":90,"method":"ping"}')) `
            -ContentType "application/json" -TimeoutSec 10 -NoProxy
        Assert ($ping.result -ne $null) "old key should work before rotation"

        $r = Invoke-RestMethod -Uri "$base/ui/api/key/rotate" -Method Post `
            -Headers @{ "X-Local-UI" = "1" } -TimeoutSec 15 -NoProxy
        Assert ($r.ok -eq $true) "rotate failed: $($r.error)"

        $after = (Get-Content (Join-Path $runtime "secret.key") -Raw).Trim()
        Assert ($after -ne $before) "key file was not rewritten"
        Assert ($r.state.key_masked -ne "") "state did not report a masked key"

        $code = 0
        try {
            Invoke-RestMethod -Uri "http://127.0.0.1:$Port/mcp/$before" -Method Post `
                -Body ([System.Text.Encoding]::UTF8.GetBytes('{"jsonrpc":"2.0","id":91,"method":"ping"}')) `
                -ContentType "application/json" -TimeoutSec 10 -NoProxy | Out-Null
        } catch { $code = [int]$_.Exception.Response.StatusCode }
        Assert ($code -eq 404) "old key should return 404 after rotation, got $code"

        $ping2 = Invoke-RestMethod -Uri "http://127.0.0.1:$Port/mcp/$after" -Method Post `
            -Body ([System.Text.Encoding]::UTF8.GetBytes('{"jsonrpc":"2.0","id":92,"method":"ping"}')) `
            -ContentType "application/json" -TimeoutSec 10 -NoProxy
        Assert ($ping2.result -ne $null) "new key should work after rotation"
    }
    Check "audit log recorded calls" {
        $log = Get-Content (Join-Path $runtime "audit.jsonl") -Raw -ErrorAction SilentlyContinue
        Assert ($log -match '"tool":"shell"') "shell not audited"
        Assert ($log -match '"tool":"apply_patch"') "apply_patch not audited"
    }
    Check "health is loopback only" {
        $h = Invoke-RestMethod -Uri "$base/health" -TimeoutSec 5 -NoProxy
        Assert ($h.status -eq "ok") "health not ok"
        try {
            Invoke-RestMethod -Uri "$base/health" -Headers @{ Host = "example.com" } -TimeoutSec 5 -NoProxy | Out-Null
            throw "non-loopback host accepted"
        } catch {
            if ($_.Exception.Message -eq "non-loopback host accepted") { throw }
        }
    }
}
finally {
    if ($proc -and -not $proc.HasExited) { $proc | Stop-Process -Force }
    $failed = @($results | Where-Object { -not $_.Ok })
    Write-Host ""
    Write-Host ("{0}/{1} checks passed" -f ($results.Count - $failed.Count), $results.Count)
    if ($failed.Count -gt 0) {
        $failed | ForEach-Object { Write-Host ("  failed: " + $_.Name + " -> " + $_.Detail) -ForegroundColor Red }
    }
    if ($KeepArtifacts) {
        Write-Host "artifacts kept at $work"
    } else {
        Remove-Item -Recurse -Force $work -ErrorAction SilentlyContinue
    }
    if ($failed.Count -gt 0) { exit 1 }
}
