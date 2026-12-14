# 进度记录

每轮推进追加一条，最新的在最上面。只写：做了什么、结果、卡在哪、下一步。

---

## 2026-12-14（真实 Wi-Fi 补验，未通过）

**做了什么**
- 位置服务 `lfsvc` 正在运行，当前用户的位置同意是 Allow，但系统级 `ConsentStore\location` 仍是 Deny。
- 用恢复后的 `ReadConnectedSSID` 实读。没有注入 SSID，也没有把上次的 `injected` 测试当成这次证据。

**证据**
- `TestReadConnectedSSIDDoesNotFailClosed`：`location permission is off; this is not a missed SSID`。
- `netsh wlan show interfaces` 仍要求打开 `ms-settings:privacy-location`，`WlanQueryInterface` 返回错误 5。没有读到 SSID，因此没有 `observed` 自动切换。

**未验 / 风险**
- 真实 Wi-Fi 自动切换仍未验。系统级位置同意保持 Deny 时，不能把“没读到”当成“未连接”，也不能声称场景已随 SSID 切换。
- `wifi_windows.go` 远程副本曾被截断，已用本地完整版本覆盖工作区；推送前需再核对文件可编译。

**下一步**
- 把系统级位置同意从 Deny 改为 Allow 后，再读一次真实 SSID，并用 `observed` 跑切换。注入事件继续不算。

---

## 2026-12-14（KI-09 与自动选场景）

**做了什么**
- 修复 KI-09：数据面拨本机回环时不再绑到物理网卡，其他目标仍绑定。分流测试端点改回 `127.0.0.1`。
- 自动选场景接到会话：SSID 命中才切换，未命中保持当前；手动选择保持到下一次条件变化。手动 `CommitSwitch` 不会被记成自动切换。注入事件与系统读取用 `injected` / `observed` 区分。
- 实读 SSID 走 WLAN API。本机位置权限关闭，返回拒绝访问，单独标成权限不足，不当成“没连上”。

**证据**
- 提权回归 `TestWintunIngressLive`：`loopback service reachable through the data plane`，外部 `1.1.1.1` 与 DNS 仍通，`exit=0`。断开后无 `XDial` 网卡。日志 `C:\XDial\build\tmp\ki09.log`。
- 提权回归 `TestWintunSplitLive`：回环假代理上，域名/IP 分流与切换后反转均成立，`exit=0`。日志 `C:\XDial\build\tmp\split2.log`。
- 离线：`TestScenarioSelectorSSIDHitMissAndManual`、`TestManualSwitchIsNotAnAutomaticCondition`、`TestManualCommitIsNotAnAutomaticSwitch` 通过。后者是会话模拟，不是真实 Wi-Fi 切换。

**未验 / 风险**
- 真实 SSID 触发未验：`netsh wlan show interfaces` 要求位置权限，`WlanQueryInterface` 返回错误 5。打开位置权限前不能声称自动切换已在本机 Wi-Fi 上发生。
- 地区自动判定未接网络查询，未命中不会换场景。
- AnyConnect 实拨仍待凭据。

**下一步**
- 位置权限打开后再验真实 SSID 变化触发切换，并核对断开后恢复。不把这次注入测试当成该项证据。

---

## 2026-12-14（Wintun 无凭据实机验收）

**做了什么**
- 实机链路跑通（管理员会话，tkpd2026）：`TestWintunIngressLive` 起 `XDial` 网卡 → 校验路由与适配器 DNS → 域名解析 → HTTP(TCP) → 直发 DNS(UDP 53) → 停数据面后 `Withdraw` 仍能删网卡并清路由；`TestWintunSplitLive` 用本机假 Shadowsocks(none) 端点证明：场景一「域名→代理线、1.1.1.1/32→直连」、切换场景后「域名→直连、IP→代理线」都成立。
- 三个真 bug（实机才暴露）：
  1. sing-box 在 Windows 需要入口提供默认 Underlay 接口（`platform: default interface not set`），补 `SetDefaultInterface` + `SetUnderlayInterfaceBinding`。
  2. `IP_UNICAST_IF` 的接口索引必须是网络字节序，写反导致所有出站拨号失败、DNS 看似正常而 TCP 全 EOF。
  3. `CommitSwitch` 退役的旧租约被 `Withdraw` 时会误删新数据面正在用的网卡，补「退役租约 Withdraw 空操作」。
- 新增/修改：`core/libbox/platform_socket_bind_windows.go`（Windows 出站绑定）、`core/libbox/platform_socket_bind_other.go`（排除 windows）、`core/windowsservice/wintun_windows.go`（默认接口、修复点）、`wintun_windows_test.go`、`wintun_split_windows_test.go`。

**证据（日志原文）**
- `live.log`：`DNS through the adapter resolved [...]`、`PASS TestWintunIngressLive`。
- `split.log`：`manual scenario: domain -> proxy line OK` / `IP -> direct line OK`；`switched scenario: domain -> direct line OK` / `IP -> proxy line OK`；`PASS`。
- 断开后 `Get-NetAdapter -Name XDial` 为空，`netsh` 无 XDial 路由。

**未验 / 风险**
- AnyConnect 真实拨号、公司内网域名解析：等凭据，单列待验。
- 自动选场景（SSID/地区）未实现；本轮验的是手动场景 + 切换提交路径。
- 回环目标不可达（出站绑定到物理网卡）：本机测试端点改用 Underlay 地址；若有走 127.0.0.1 的内部服务需单独排除。
- 切换是数据面热重启，提交瞬间有短暂断流。

**下一步**
- 接 AnyConnect（`libbox.Start` 带凭证）与企业 DNS；WFP 用户态支线、WinDivert PoC 并行开工。

---

## 2026-12-14（Wintun 入口骨架）

**做了什么**
- 工具链收口：`go 1.27.4` 与 `go-json-experiment/json` 不兼容（`json.SkipFunc` 未定义），libbox 无法编译。改为 `GOTOOLCHAIN=go1.26.5` 重建 `build/patched-go`，`scripts/windows_preview.py` 现从 `go.mod` 读取版本并显式固定，同时加 `with_gvisor,with_utls` 构建标签。
- `core/config`：新增 `PlatformWindows`（`GenerateSingBoxWindows`）。TUN 入口 = `interface_name: XDial` + `auto_route` + `stack: gvisor`；路由用 `auto_detect_interface` 而非 macOS 的 `default_interface` 快照；AnyConnect 线路走进程内 `vpn` 出口；DNS 沿用桌面分域语义；应用规则集照旧拒绝。
- `core/windowsservice`：新增 `WintunIngress`（`wintun_windows.go`）实现 `SystemIngress`：Probe 只检查提权与系统版本；Install 渲染配置、用 `libbox` 进程内启动 sing-box（`TunOpener` → `tun.New` 建 Wintun 网卡），等待 `XDial` 接口出现；Withdraw 停数据面 → SetupAPI 删除网卡 → 等接口消失 → 刷新解析缓存，幂等。`service_windows.go` 改为装配 `NewWintunIngress(root)`，未提权时 scope 为 `wintun-absent`。
- 测试：新增 `generator_windows_test.go`（TUN/路由/vpn 出口形状、应用规则拒绝）；`core/windowsservice` 测试改为断言 `wintun-absent`；`scripts/test-windows-preview.ps1` 接受未提权 scope。

**结论**
- Windows 目标下 `core/libbox`、`core/windowsservice`、`core/config` 均可编译并通过 vet；数据面以库形式进 service 的方案成立（不需要外置 sing-box.exe）。
- 预览 ZIP 现在包含 gVisor 数据面，体积 41 MB；许可证清单补上 divert-go 的 `LICENCE` 拼写。

**卡点**
- 当前会话非提权，Wintun 网卡创建/删除与路由、DNS 接管没有实机证据；需要管理员会话或 UAC 授权才能跑 KI-05 的验证。
- AnyConnect 账号/证书仍未提供，VPN 线路未拨通。

**下一步**
- 提权环境实测自检已写好（\`core/windowsservice/wintun_windows_test.go\`，默认跳过）：管理员会话里执行
  \`$env:XDIAL_WINTUN_LIVE='1'; $env:GOWORK='C:\XDial\build\patched-go\xdial.work'; $env:GOTOOLCHAIN='go1.26.5'; go test -tags with_gvisor,with_utls ./core/windowsservice -run WintunIngressLive -v\`，它会建网卡、验证路由/适配器 DNS、走一次 HTTP，再断开并确认网卡/路由消失。
- 接 AnyConnect：用 `libbox.Start` 带凭证启动 `vpn` 出口，补企业 DNS 与服务器地址排除。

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
