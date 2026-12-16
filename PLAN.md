# localuse — 计划与状态

## 目标

让**任意 MCP 客户端**通过 HTTPS 隧道操作本机：读写代码、执行 shell、跑长任务、驱动本地 CLI agent。
**Gemini 网页版 Task 模式是第一目标**（Custom MCP App，官方支持），但实现上与厂商无关，
见 `docs/CLIENTS.md`。**不做浏览器拦截、不逆向网页 API、不做反代。**

## 已确认的约束

- 隧道：先用 **Tailscale Funnel**，后续可换 Cloudflare Named Tunnel；固定域名。
- 认证：先用 **URL path key**（256-bit，constant-time 比较）；OAuth 2.1 + DCR + PKCE + 配对码作为第二阶段。
- 语言：**Go 单二进制**，Windows 优先。
- 子代理：不自己编排 agent；本地 CLI agent 就是 `job_start` 的子进程，Gemini Task 模式自身并行。
- Google 账号满足 custom app 条件，不是阻塞点。
- Shell：只支持 `pwsh`（默认）和 `bash`（Git Bash）。`powershell` 5.1 和 `cmd` 明确不支持。
- 审批：**默认全自动**，不弹本地审批。唯一"关键 hook"是删除类命令的路径检查。

## 已采纳的两条外部意见（2026-12-12 复核）

### 采纳

1. **不做编排器**：本地只提供 Process/Session Handle；规划、拆任务、重试、并行全部交给 Gemini Task 模式。已删除任何 `agent_*` 计划中的编排语义。
2. **`shell_exec` 超时不杀进程**：等待窗口结束就把 `job_id` 返回给模型，进程继续跑。这条已实现（早期版本会在 1.5s 时把 `Start-Sleep 4` 杀掉，是 bug）。
3. **`job_poll` 带 offset 增量**：只传新增字节，避免重复大段上下文。已实现，并做了 UTF-8 边界回退。
4. **`job_control` 支持 stdin**：已拆成 `job_input`（写 stdin）+ `job_cancel`（杀进程树）。
5. **Windows Job Object**：已用 `golang.org/x/sys/windows` 实现 `KILL_ON_JOB_CLOSE`，实测能杀掉 node 孙进程。
6. **中文编码**：pwsh 前缀强制 UTF-8；子进程注入 `PYTHONUTF8/PYTHONIOENCODING`；`NO_COLOR/TERM=dumb` 去 ANSI。cmd 在中文 Windows 上有 mojibake 风险（控制台 CP 936 + CREATE_NO_WINDOW 竞态），已移除 cmd 支持，仅保留 pwsh 和 bash。
7. **路径越界**：改成"最深已存在祖先做 EvalSymlinks，再接剩余未存在段"，堵住 `link/newfile` 这种绕过。
8. **工具数控制在 12 个**：不再加 `agent_*` 封装，先验证 Task 模式用 shell 直接驱动 CLI agent。新增 `list_models` 用于发现配置的 model profiles。
9. **非交互 job 使用 NUL stdin**：修复 pi.ps1 等 PowerShell shim 因 `$MyInvocation.ExpectingInput` 为真而无限等待 stdin 的问题。交互 job 仍使用真实 pipe 供 `job_input` 写入。
10. **Shell 配置化**：`-shell pwsh|bash` 启动参数，工具描述按配置的 shell 生成，模型只看到适用的语法。cmd 已移除（中文 Windows 上 mojibake 无法可靠解决）。
11. **删除 hook**：`rm/del/Remove-Item/git clean -fdx` 等命令执行前检查所有路径参数；出工作区、工作区根、控制文件（`.runtime`/`.mcp-trash`/`.git`）、shell 变量路径一律拒；工作区内允许。
12. **默认不审批**：不实现本地 Allow/Deny 层。确认弹窗交给客户端自身（Gemini 依据 annotation 弹卡）。
13. **改名 localuse**：客户端无关，不再是 gemini 专用。
14. **GUI 子系统 + 所有子进程 `CREATE_NO_WINDOW`**：用 `-H=windowsgui` 构建后 server 本身没有控制台；任何裸 `exec.Command` 都会让 Windows 给子进程新建控制台窗口，造成黑窗闪烁并抢焦点。UI 每 5s 轮询 `/ui/api/state`、每次都会 spawn `tailscale funnel status` 时，这种闪烁重复到把桌面卡住。现在 `hiddenCmd()` 是唯一进程入口，tunnel status 另有 15s 缓存并在开关时失效，`TestSubprocessesUseHiddenCmd` 阻止裸 `exec.Command` 回归。
15. **`shell_exec` 里的窗口行为由模型负责**：server 只保证自己启动的第一层进程（job shell / helper）无窗口。模型命令自己再启动 GUI 或交互程序（`start`、不隐藏的 `Start-Process`、`notepad`）不归 server 管，也不加命令级拦截。

### 不采纳（附理由）

| 意见 | 为什么不做 |
|---|---|
| 换 TypeScript / Python | 已用 Go 跑通并有测试；Job Object、进程树、单 exe 分发在 Go 更省事。语言不影响 MCP 兼容性。 |
| 极简到 4～5 个工具（去掉 `job_start`/`job_cancel`） | 保留 `job_start` 是为了语义清晰（"这是长任务，不要等"）；它和 `shell_exec` 共用同一 job 表，成本几乎为零。 |
| `agent_run/agent_poll/agent_stop` 薄封装 | 先不写。`omp` 本机起不来（Bun 版本不足），`pi`/`opencode`/`claude`/`codex` 都能用非交互 flag；先用 shell 验证，真被日志噪音/续聊烦到再加。 |
| 每个后端写 ACP/RPC 适配器 | 同上，属于"用起来之后再优化"的层。 |
| `fs_read` 改名 | 最终收敛为统一只读工具 `read`（单文件 `path` 或最多 8 项 `files`、行范围、sha256，并按魔数自动分流文本/图片/视频/PDF）。 |

## 已完成（v0.2）

- [x] Go 服务骨架：`127.0.0.1:8787`，stateless Streamable HTTP `/mcp/<key>`
- [x] `initialize` / `ping` / `tools/list` / `tools/call`，支持单请求和 JSON-RPC batch
- [x] 协议版本校验（2025-11-25 / 2025-03-26 / 2024-11-05）
- [x] Origin 校验（拒陌生 Origin；无 Origin 的服务端调用放行）
- [x] `/health` 仅 loopback，报告配置的 shell
- [x] URL key 自动生成到 `.runtime/secret.key`，constant-time 比较
- [x] 路径沙箱：canonicalize + symlink 解析 + 多 root 白名单
- [x] 控制文件保护：`secret.key`、审计日志不可被工具读写
- [x] JSONL 审计日志（工具、脱敏参数、耗时、结果）
- [x] 工具：`workspace_info` / `read` / `search_code` / `git_diff`
- [x] 工具：`apply_patch`（多文件原子、CAS、create/append、快照）
- [x] 工具：`rollback`（恢复到最近或指定快照）
- [x] 工具：`shell_exec`（同步短命令，默认 15s / 最大 300s）
- [x] 工具：`job_start` / `job_query` / `job_input` / `job_cancel`（异步、offset 增量、stdin、进程树 kill）
- [x] 工具：`list_models`（列出配置的 model profiles）
- [x] `job_start` 支持 profile 模式：直接执行 argv，绕过 shell
- [x] `shell_exec` 超时转后台（不杀进程），返回 `job_id`
- [x] Shell 配置：`-shell pwsh|bash`，工具描述按配置的 shell 生成（cmd 已移除）
- [x] Windows Job Object（`KILL_ON_JOB_CLOSE`）+ `taskkill /T /F` 兜底
- [x] 命令拒绝表（format/diskpart/vssadmin/cipher 等）+ `-deny` 可扩展
- [x] 写操作串行锁（patch/rollback 互斥）
- [x] UTF-8 强制（pwsh prelude / `PYTHONUTF8` / `chcp 65001`）
- [x] 子进程环境过滤（丢弃 api_key/secret/token/password 类变量）、`NO_COLOR`
- [x] Windows 进程树终止（`taskkill /T /F`）
- [x] 输出 ANSI 清理、head/tail 截断
- [x] 非交互 job 使用 NUL stdin（修复 pi.ps1 等 PowerShell shim 挂起问题）
- [x] Job 保留上限 50 个，自动清理最旧的已完成 job 及其输出文件
- [x] `job_query` wait_ms 支持提前返回（检测输出增长或完成）
- [x] 单元测试：路径逃逸、保护文件、patch/rollback、CAS、脱敏占位符、搜索、shell
- [x] 脚本：`scripts/start.ps1`（构建+启动+可选 Funnel+打印 URL）
- [x] 脚本：`scripts/stop.ps1`、`scripts/smoke.ps1`

## 待你操作

1. **开启 Tailscale Funnel**（tailnet 级开关，需要账号所有者在浏览器授权）：
   打开 Tailscale CLI 打印的 `https://login.tailscale.com/f/funnel?node=<node-id>` 链接批准。
2. 开启后运行 `scripts/start.ps1`，把打印的 `https://<machine>.<tailnet>.ts.net/mcp/<key>` 填入
   `gemini.google.com/devmode`（Streamable HTTP）。
3. 在 Task 模式里 `@app` 一次，先让它 `workspace_info`，确认读工具不弹确认。

## 下一步（按顺序）

1. 验证本地 CLI agent（`pi -p` / `opencode --prompt` / `claude -p` / `codex exec`）经 `job_start` + `job_query` 的闭环；`omp` 需先 `bun upgrade` 到 1.4.4+。配置 `profiles.json` 后可用 `list_models` 发现可用后端。
2. 本地 Console（`127.0.0.1:8787/ui`，仅 loopback）：实时工具调用、diff、job 列表、审批开关。
3. 服务端审批：写操作/shell 在 Console 里 Allow/Deny，默认开启，60s 超时拒绝。
4. OAuth 2.1 + DCR + PKCE + 6 位配对码（替换 URL key，保留 URL key 作为调试模式）。
5. `agent_start/query/cancel` 薄封装（profile 化 claude/codex/zcode，worktree 隔离，3KB 报告）。**注意**：当前设计不提供编排器，只暴露 process handles 和 profile lookup；agent 的规划、拆任务、重试、并行全部由 Gemini Task 模式负责。
6. 并发加固：`max_concurrent_jobs` 可配、每 job 独立 worktree、写操作串行化。
7. 安装器（Windows 服务/计划任务）、日志轮转、`doctor`。
8. Cloudflare Named Tunnel 支持（config 生成 + `protocol: http2`）。

## 已知限制

- 目前没有 OAuth：URL 泄漏 = 本机执行权。只在本机测试或可信网络使用。
- shell 不是沙箱：以服务账号权限运行。测试用独立账户/VM。
- `job_*` 状态只在内存里，重启后丢失（输出文件仍在 `.runtime/jobs`）。
- 单个 `tools/call` 上限 120s；更长的操作必须走 `job_start`。
- `search_code` 是逐文件正则扫描，不建索引；超大仓库会慢。
- 没有 Windows 服务封装，当前靠 `start.ps1` 前台/隐藏进程运行。
- Funnel 是 Tailscale beta 功能，带宽受限、只有 443/8443/10000 端口。
- 非交互 job 的 stdin 是 NUL，不能通过 `job_input` 写入；只有 `interactive=true` 的 job 才有真实 stdin pipe。
