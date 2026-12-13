# `workspace_info` 精简改造计划（含本轮真机测试记录）

## 1. 背景与目标

本轮在 Gemini Web（`@Web2local`）真机闭环测试中，`workspace_info` 暴露出两个问题：

1. 默认 `depth=3, max_entries=400` 且不跳过 `.worktree/` 与 `.gitignore` 目录，新建嵌套 worktree 后目录树体积直接翻倍，大工程更容易撑爆上下文。
2. 开场直接拼接完整 `git status` 和 `git diff --stat`，在改动较多的仓库里噪音偏大，且缺少分支名信息。

改造目标：将 `workspace_info` 收敛为**零弹窗（`readOnlyHint: true`）的项目定向入口**，只回答四件事——有哪些项目、当前选了哪个、有没有未提交改动、顶层结构长什么样。

## 2. 接口与返回格式设计

### 入参收敛

- 只保留 `workspace`（可选，string）。
- 移除 `depth`、`max_entries`。
- **不增加** `include` 开关，也**不新增**独立的 `list_dir` 工具（深层目录浏览统一走 `shell_exec`）。

### 返回规则

1. **多 workspace 且未传 `workspace` 参数**：保持现状，只列已配置的名称与根路径，不扫目录、不跑 git。
2. **已选 workspace（或仅配置 1 个）**：输出固定 3 块轻量概览（通常 300–500 B）：
   - **项目定位**：`workspace` 名称 + `root` 绝对路径。
   - **Git 一行摘要**：
     - `branch`：当前分支名；detached HEAD 时返回短 SHA；非 git 仓库或检查失败返回 `null`。
     - `dirty`：`true` / `false` / `null`（覆盖已暂存、未暂存、未跟踪条目；非 git 仓库或检查失败为 `null`，不误报成干净）。
     - 附一行简洁计数（如 `staged: 0, unstaged: 1, untracked: 1`），不展开具体文件路径。
   - **顶层入口（固定 `depth=1`，上限 30 项，跳过 `skipDir`）**：
     - 保留 1 层顶层文件和目录名，让 Agent 在零弹窗、只读模式下即可识别项目语言与入口，且不会递归展开 `参考/` 或深层目录。
     - 超过 30 项时仅追加 `... (+N more; use shell_exec to inspect)`。
3. **移除项**：去掉 `depth=3` 递归遍历、完整 `git status` 文件列表、`git diff --stat`。

## 3. 配套联动项（按优先级）

### P0（与 `workspace_info` 联动或已实锤复现）

1. **`shell_exec` / `job_start` 统一 `workspace` 参数**：与文件类工具对齐为 `workspace + 相对 cwd`；多项目未指定时返回候选名，并在回执中回显实际项目与目录，避免“改在 B 项目、跑在 A 项目”。
2. **`job_query` 统一 tail 与游标模式结构**：实测确认当前 tail 模式（不传 `offset`）叠加 `grep` 会把 `status`/`exit_code`/`done`/`job_id` 一并滤掉；需改为统一结构，`grep` 仅作用于日志正文，同时拆分 `wait_ms` 与 `run_timeout_ms`。
3. **`rollback` 强制 `snapshot_id` + 写入后哈希校验**：防止多会话误回滚，也防止冲掉用户在 IDE 里的二次编辑。

### P1（体验与配置收敛）

1. **`read_image` 改为开关且默认关闭**：Gemini Web 会剥离 MCP image block，默认关闭可减少无效工具面；需要接入 Gemini CLI 等支持读图的客户端时再在 `/ui` 开启。
2. **`read_files` 单项失败不拖垮整批 + 补 `next_line` 与未读清单**：实测超 `max_bytes` 截断时缺少续读行号和未处理文件列表。
3. **脱敏正则边界修正**：实测 `redactText` 作用在 `shell_exec` 回显 JSON 的 `command` 字段时会跨过双引号 `"` 破坏该行 JSON，正则应禁止跨越 `"` 和换行。

## 4. 本 worktree（`test/e2e-cover`）已落地修复

- `patch.go`：
  - 新增 `introducesRedactedPlaceholder(oldText, newText)`：按行比对脱敏占位符，既不再把自身含该字面量的源码/测试文件锁死，也堵住“删旧写新”的等量替换绕过。
  - `apply_patch` 回执改为净字节变化 + 改后 `sha256` 前缀。
- `tools.go`：
  - `skipDir` 加入 `.worktree` / `.worktrees`（注意：根级 `search_code` 也会跳过以避免重复命中，显式传 `path: ".worktree/..."` 时仍可正常搜索）。
  - `git_diff` 新增 `cwd` 参数，经 `resolvePathAt` + `hasPathPrefix(dir, base)` 双重校验，防止越界或跨 workspace 读取。
- `query.go`：
  - 修复 `job_query` tail 模式（不传 `offset` / `err_offset`）叠加 `grep` 时把 `status`/`exit_code`/`job_id` 元数据一并滤掉的 Bug，改为只对 `stdout`/`stderr` 正文执行 `filterLines`。
- `blob.go` + `image.go` + `tools.go` + `main.go`：
  - 将原 `read_files` 与 `read_image` 合并为统一只读工具 **`read`**（支持单文件 `path` 简写或最多 8 项 `files` 批量读取），按魔数自动区分文本与媒体（PNG/JPEG/GIF/WebP、MP4/WebM、PDF，上限 `maxMediaBytes = 64 MiB`）。
  - 新增 `/blob/<token>` 临时签名媒体下载端点（256-bit 随机 token、**60s TTL**、**最多 1 次下载**即失效、`Cache-Control: no-store`、`X-Content-Type-Options: nosniff`、单请求 60s `SetWriteDeadline` 防慢客户端挂起，并在 `audit.jsonl` 记录 `http:blob` 访问日志但不落盘 token）。
  - 安全说明：`/blob/<token>` 刻意不走 `/mcp/<key>` 鉴权（供云端沙盒 `curl` 拉取），依赖 256-bit capability token + 60s/1 次消费收敛泄露窗口；`recordPublicHost(r)` 仅在已鉴权的 `/mcp/<key>` 请求上记录公网入口，优先读 `X-Forwarded-Proto`（若被反代剥离则默认 `https`），兼容 Tailscale Funnel、Cloudflare Tunnel、ngrok 及混合反代。
  - 实测通过 Tailscale Funnel 端到端拉取并原生多模态读取图片（`poster.png` / `poster_v2.png`）、视频（`showcase.mp4` / `showcase_v2.mp4`）与 9 页 PDF（`Strata-Paper.pdf`）均成功。
- `settings.go` + `ui.go` + `ui_page.go`：
  - 将原单一 `Heredoc hint` 开关升级为 **Instructions & Prompts** 配置区：支持独立勾选多条预制提示词（含 `heredoc`、`prefer_omp`、`verify_before_report`、`concise_reports`），并支持自由编辑与保存 `custom_prompt`，下次 `initialize` 即刻生效（无需重启）。
- `profiles.go`：
  - Windows 下 `BuildArgv` 将多行 `prompt` 中的 `\r\n`/`\n` 折叠为空格，修复 `.cmd`/`.ps1` shim（如 `pi.cmd`）在首个换行截断提示词的问题。
- `scripts/hot_swap.ps1`：
  - 归档参数化热更新脚本（配合一次性交互计划任务 `schtasks /CREATE ... /IT /F` 脱离 `KILL_ON_JOB_CLOSE` Job Object），并按 `omp/19.5.1` 代码审查建议补齐精确路径杀进程、轮询退出等待（替代固定 sleep）与 `try/catch` 失败自动回滚。
- `e2e_fixes_test.go`：补齐上述所有修复的单元测试（含等量替换拦截、跨 workspace `cwd` 拦截、tail+`grep` 保留元数据、`/blob/` token 生命周期与多行 prompt 折叠），`go vet` 与 `go test -count=1 ./...` 均已通过。

## 5. 子代理实测对比（`qwen4-35b-a3b`）

**当前选型策略**：默认优先使用 **`omp`**（`omp/19.5.1`）；`pi` 与 `opencode` 遗留问题后续继续排查。

| CLI（实测版本） | 嵌套 worktree `cwd` | 输出体积/风格 | 实测表现与遗留问题 |
|---|---|---|---|
| `omp/19.5.1`（`Bun 1.4.5`） | 严格遵守（无漂移） | 极简纯文本（~1.5 KB） | 只读审查 47.2s 找出 `hot_swap.ps1` 2 处真实缺陷（无回滚/固定 sleep）；在重型视觉任务中能自主做多轮关键帧自检与 A/B 对比，并完成 1080p 30fps 黑洞视频 v2 渲染（202.5s）。小瑕疵：只读题中因 `maxMediaBytes` 在 `image.go` 而误称全仓无大小限制。 |
| `pi-qwen-a3b`（`pi 1.5.2`，上游最新 `1.10.0`） | 严格遵守（无漂移） | 极简纯文本（~1.9 KB） | 只读代码审查精准（51.0s 命中 `patch.go`/`tools.go` 3 处真实缺陷）；但无流式 stderr 进度，重型任务偶发静默失败（exit 1 且 stdout/stderr 均空）。当前本地落后 5 个 minor 版本，待 `pi update` 升至 `1.10.0` 后复测。 |
| `oc-qwen-a3b`（`opencode v2.0.21`） | 干净目录遵守；嵌套 git worktree 会向上漂移至父 `.git` | `--format json` 膨胀至 75.4 KB（源码打印两遍） | 后续排查：在 `profiles.json` 中移除 `--format json` 并验证 worktree 边界行为。 |

## 6. 多模态视觉指导闭环验证（`demo_video/`）

- 零手改代码，全程通过 `/blob/<token>` 原生读图/读视频进行两轮视觉批评与定向指导：
  - **v1**（`showcase.mp4`）：灰紫金属噪点团块 + 硬地平线接缝 + 均匀白点粒子，缺乏对比度与光晕。
  - **v2**（`showcase_v2.mp4` 13.27 MB / 1920×1080 / 30fps / 10.0s / 10.61 Mbps + `poster_v2.png` 1.36 MB）：相对论黑洞引力透镜吸积盘，含上下弯曲吸积盘、锐利光子环、左侧多普勒增亮、深空背景压黑（`#101018`）、多尺度 HDR 光晕与暖色水平变形镜头眩光、爱因斯坦环拉伸星空及平滑轨道运镜，已逐帧验收通过。

