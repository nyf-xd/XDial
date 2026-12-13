# 进度记录

每轮推进追加一条，最新的在最上面。只写：做了什么、结果、卡在哪、下一步。

---

## 2026-12-13（阶段一：本机链路跑通）

**做了什么**
- 环境从零装齐（tkpd2026，Win11）：winget 装 Git 2.56.1（自带 bash 5.3.20 / patch / cksum）与 Go 1.27.4；Python 沿用 3.13.13。Git/Go 已加入用户 PATH。
- 克隆：先 `git config --global core.longpaths true`，克隆到短路径 `C:\XDial`（避免长路径 checkout 静默失败），分支 `cindy/windows-wintun`，起点 `ef79d3b`。
- `bash scripts/prepare-patched-go-mod.sh` 成功：生成 `build/patched-go/{xdial.work,xdial.mod,xdial.sum,inputs.manifest}`，tailscale / sing-box / sslcon 三个 patch 集全部打上。
- 构建：`python scripts/windows_preview.py build build/preview v0.0.0-beta.1` → `XDial-Windows-x64-Preview-v0.0.0-beta.1.zip`（13.7 MB）+ `.sha256`。
- 冒烟：`powershell -NoProfile -File scripts/test-windows-preview.ps1 -Archive <zip>` 三条全 PASS。

**结论**
- 现有 Windows 预览链路在本机可用，可作为 Wintun 改造基线：ZIP 校验、未签名校验、真实 `XDialDesktop` 窗口 + 已认证服务状态（`disconnected` / `ingressScope=wfp-absent`）、关窗后 launcher/app/服务退出且 SCM 注册未变。

**本机环境坑（换机器照此处理）**
- PowerShell 默认执行策略禁 .ps1：已设 `CurrentUser=RemoteSigned`；不改则 `test-windows-preview.ps1` 直接报 UnauthorizedAccess。
- `prepare-patched-go-mod.sh` 在 Windows 上调用 `python3`，本机只有 `python.exe`：在其目录补了一份 `python3.exe` 别名。
- 从 PowerShell 调 `bash` 时 PATH 需显式含 `/usr/bin`、`/c/Program Files/Git/cmd`、`/c/Program Files/Go/bin`，否则脚本里 tail/git 找不到。
- `go.mod` 要求 go 1.26.5，本机 1.27.4 满足下限，`GOTOOLCHAIN=auto` 未触发额外工具链下载；后续构建脚本仍显式固定版本，避免机器差异。

**卡点**
- AnyConnect 账号/证书未提供：拨号相关验收项继续挂起，Wintun ingress 先按不依赖拨号的路径推进。

**下一步**
- 按 PLAN 实现 `core/windowsservice` 的 Wintun `SystemIngress`（Scope/Probe/Install/PrepareSwitch/CommitSwitch/AbortSwitch），再接 controller 起停与清理。

---

## 2026-12-13（准备日）

**已完成**
- 仓库确认：`nyf-xd/XDial`（fork，admin 权限）。约 95 个 `cindy/*` 分支；`cindy/windows-preview-release` 的 `core/windowsservice/ingress.go` 与上游一致（blob 698fd6e），未包含 Windows ingress 实现，无重复劳动。
- 基线：分支 `cindy/windows-wintun` 建于上游 main（`33d4fe03`）；fork main（`33d2adbf`，12-10）仍落后上游约两天。
- 现状：`core/windowsservice` 已有服务、会话、策略、SCM、网络变化骨架；`core/windowsdesktop` 已有控制器与配置存储；系统入口返回 `ErrIngressUnavailable`。
- macOS 规则面：域名 / IP-CIDR / 远程规则集 / 应用（Bundle ID、路径、进程名）/ 反向；应用身份经 SOCKS 凭据下发，属 macOS 专属路径。
- 建立文档骨架（PLAN / ACCEPTANCE / DECISIONS / PROGRESS / KNOWN-ISSUES）。
- 环境：MacWin（Win10 19045，Go 1.21.6、git 2.30）；tkpd2026（Win11 26300）待授权远程控制。

**阻塞**
- tkpd2026 远程控制授权未开。
- AnyConnect 测试账号、证书与二次验证方式未提供。

**下一步**
- 实现 Wintun ingress 最小闭环（起 TUN → 路由 → sing-box → DNS）。
- 并行写 Windows 构建脚本与 AC-01～AC-12 自动化脚本骨架。
