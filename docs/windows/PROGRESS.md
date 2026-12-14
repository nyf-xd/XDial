# 进度记录

每轮推进追加一条，最新的在最上面。只写：做了什么、结果、卡在哪、下一步。

---

## 2026-12-14（离线修复 Beta 14 两处真实拨入阻塞：企业 DNS fail-closed + AnyConnect 启动接线）

- **企业 DNS 仅走隧道**：`core/config/generator.go` 在 Windows 且活动场景把企业域名绑定到 AnyConnect 线时，额外生成 `enterprise-dns`（`type: tcp`, `detour: vpn`, 地址为保留占位 `240.0.0.53`）和域名规则；`core/libbox/tunnel_enterprise_dns.go` 在 AnyConnect 握手成功后用握手下发的首个 IPv4 DNS 替换占位，若握手没有可用 DNS 或配置缺解析器则拒绝启动。sing-box 规则命中后只走指定 transport，失败不会回落 `final`。
- **AnyConnect 启动接线**：`core/windowsservice/anyconnect_windows.go` 根据活动场景选择启动方式：引用启用的 AnyConnect 线时用 `libbox.Start(server, user, pass, config)`（仅当线路显式 `AllowInsecure` 时才走 insecure 变体，默认保持证书校验），否则保持 `StartStandalone`。缺服务器/账号/密码在任何拨号之前报错；启动失败返回错误并 `instance.Stop()`，不留下租约/网卡。切换场景与断开走同一 `wintunRuntime.stop()`/`cleanup` 路径。
- **离线验证**（合成数据，无真实拨号、无外部解析、未取网络锁）：
  - `core/config`：`TestGenerateSingBoxWindowsEnterpriseDNSIsTunnelOnly` 通过（VPN 场景含 `enterprise-dns` 占位与规则；非 VPN 场景不含）。
  - `core/libbox`（文件级 `go test`）：`TestInjectTunnelEnterpriseDNS*` 通过（替换为握手 DNS、缺失 DNS 拒绝启动、普通配置不变）。
  - `core/windowsservice`：`TestStartDataPlane*`、`TestAnyConnectStart*` 通过（VPN 走 `Start`、直连走 `StartStandalone`、显式 insecure 才启用、缺凭据在拨号前拒绝、失败向上传播）。
  - 回归：`core/windowsdesktop` 全量测试通过；`core/windowsservice` 非实机测试通过；构建通过（beta.15）。
- **仍需实拨验证**：真实 AnyConnect 握手与 DNS 下发、企业域名经隧道解析、五站 DNS/HTTPS/出口/分流、断开后网卡路由 DNS 恢复。另注：`core/libbox` 全量测试包在 Windows 主机上因既有 `mobile_underlay_dns_test.go` 缺平台标签无法编译（与本次改动无关），本轮用文件级测试验证了新函数。

---

## 2026-12-14（AnyConnect 导入/凭据提示离线回归 + 后端接线缺口）

- UI：导入公司 Profile 后自动跳到线路页；活动场景使用 AnyConnect 但缺凭据时常驻提示；点连接在 UAC 前拦截并显示 `vpn_credentials_missing`（不启服务、不建网卡）；修复下拉选中项不同步、报错后列表丢失。合成 Profile 离线回归通过（`build/tmp/experience-vpnhint.log`），版本 `v0.0.0-beta.14`（commit `79ba884`）。
- 发现真实拨入阻塞：`WintunIngress.start()` 只调 `libbox.StartStandalone`，未在活动场景为 AnyConnect 时调用 `libbox.Start(server,user,pass,config)`，`vpn` 出站无隧道桥；`GenerateSingBoxWindows` 未传入企业 DNS（内网域名会落到公共解析）。需接入后用真实公司网关验证，未做真实拨号。
- 本机仍无公司受信 Profile（用户库只有默认直连配置），未取锁、未联网、未读凭据。

---

## 2026-12-14（体验版补交：VPN 连接与独立体验模块分离）

- 公共 UI 非 Wintun 路线的「连接」不再拉起服务或建网卡，直接返回 `vpn_backend_unavailable`；新增各自独立的体验按钮（WFP：体验本机应用策略 → `XDial-WFP-体验版.exe`；WinDivert：打开离线分流模拟 → `启动-WinDivert体验.cmd`）。路径编译期固定，不解析可写 manifest，不自动提权。
- 构建 `v0.0.0-beta.10`（commit `d1057a0`），重新部署三路线目录并保留旧包；从桌面快捷方式实测（`build/tmp/experience-split.log`）：两版点连接不建网卡不启服务；体验按钮分别打开 WFP 体验程序与 WinDivert 离线模拟；退出无我方残留。截图 `wfp-vpn-denied.png`、`windivert-vpn-denied.png`。
- 边界：WFP 仅按应用阻断验证（独立模块，非分流/非隧道）；WinDivert 仅离线模拟；均不作为 SystemIngress、不显示已连接。

---

## 2026-12-14（体验版：三路线公共 UI 入口）

**做了什么**
- 公共 UI（`cmd/xdial-desktop/ui_windows.go`）改为五页：连接（场景下拉、连接/断开/刷新）、线路（只读列表 + AnyConnect 凭据掩码编辑）、规则（只读列表）、场景（列表选择即切换）、设置（Profile 来源下拉、导入 Profile、路线/入口/限制说明）。顶部固定显示「路线：Wintun/WFP/WinDivert · 入口状态」。
- 窗口数据层新增线路/规则摘要（`View.Lines`、`View.Rules`），不含任何密码。
- 三路线：`--route wintun|wfp|windivert`；服务每个路线独立状态目录与管道；`windowsservice.OpenRoute` 只给 Wintun 真实入口，WFP/WinDivert 返回 `wfp-absent`/`windivert-absent` 不可用状态（不假装、不静默回退 Wintun）。服务连接时持有命名互斥 `Local\XDial-Active-Route`（`route_busy`），同一时间仅一条路线可连接。
- 三个独立安装目录与桌面快捷方式：`XDial Wintun`、`XDial WFP`、`XDial WinDivert` → `C:\XDial\build\releases\experience\<route>\app\xdial-desktop.exe`。保留 Beta 6 及原快捷方式。
- 交接目录 `C:\Users\tkpdwin\XDial-Experience\common\`：`manifest.json`、脱敏截图；`docs/windows/EXPERIENCE.md` 记录与 macOS 的实现对照与差距。

**证据**
- 构建 `v0.0.0-beta.7`（commit `84a142b`）ZIP 校验 + 冒烟三条 PASS（`build/tmp/experience-smoke.log`）。
- GUI 端到端（`build/tmp/experience-gui.log`，合成 Profile，持锁）：点「连接」→ 适配器、`routes=10`、适配器 DNS `198.18.0.2`、隧道内解析成功、HTTP 200；场景下拉切到「公司备用」→ 适配器仍在、HTTP 200；点「断开」→ 适配器/路由消失、WiFi DNS 恢复、HTTP 200；关窗 → 进程退出、无服务残留。
- WFP/WinDivert 入口启动正常（`build/tmp/experience-side-shots.log`），截图显示「后端未接入，不能接管流量」，未创建适配器。
- 脱敏截图：`build/releases/experience/screenshots/{wintun-disconnected,wintun-connected,wintun-switched,wfp-disconnected,windivert-disconnected}.png`。

**未验 / 风险**
- WFP 与 WinDivert 后端模块尚未由支线交付（`XDial-Experience` 下暂无 wfp/windivert 内容），入口只能浏览配置并如实显示不可用；不能算独立后端完成。
- GUI 级只用直连/切换场景验证连通；分流细节仍由 `TestWintunAcceptanceLive` 覆盖。
- 三路线互斥的跨进程实测受锁占用影响未做，仅代码路径与错误码就绪。
- 公司 AnyConnect 真实拨号、内网域名、SSID 自动切换仍未验。

**下一步**
- 收到 WFP / WinDivert 支线模块后接入 `routeIngress` 并分别复测，按路线分别回报。

---

## 2026-12-14（Beta 5 重测 + Beta 6 可手测：掩码凭据、Profile/场景、按需提权）

**跨线网络测试锁**
- 新增 `C:\Users\tkpdwin\XDial-PoC-network.lock`（不删除锁文件）。所有提权实机测试在 Go 测试内用 `CreateFile` 以 FileShare.None 独占打开并持有到清理和基线核对结束；锁忙或发现已有 VPN 会话时跳过，不抢锁、不停别的任务。托管模式 e2e 脚本同样先取锁并持有到核对结束。
- 本轮未改位置权限，未拨公司 AnyConnect，未用真实内网名。所有凭据为合成测试值（`vpn.example.test` / `alice` / `synthetic-*`）。

**A. Beta 5 隔离复测（原包，不覆盖）**
- 原包隔离到 `build/releases/beta5/`：SHA-256 `83caa694e426c025751a3aedcb5c9c2e0f697f216d446c5c1a959dc8f08d8ff9`，`BUILD.json` commit `9712c25`；构建与冒烟脚本与该提交相比无差异。
- 冒烟（非提权）：新日志 `build/tmp/beta5-smoke.log`，三条 PASS。
- 打包客户端 e2e（提权服务 + 隔离二进制 + 合成直连 Profile，新日志 `build/tmp/beta5-e2e.log`）：connect 后适配器存在、`routes=10`、适配器 DNS `198.18.0.2`、DNS 解析成功、HTTP 200；disconnect 后适配器消失、`routes=0`、WiFi DNS 与基线一致、HTTP 200。
- 入口分流/切换验收（`TestWintunAcceptanceLive`，新日志 `build/tmp/beta5-acceptance.log`）：直连出口真实到公网、代理出口命中假 SS 标记、`alpha`/`beta` 分到两个受控解析器、切换后出口反转、断开后网卡/路由/DNS/连通性恢复，PASS。核心入口代码与 `9712c25` 无差异。
- 未覆盖：公司 AnyConnect 实拨与内网域名、真实 Profile 的 DoH 上游、SSID 自动切换（受位置权限限制）。

**B. Beta 6（commit `49a3f55`，包 `build/releases/beta6/XDial-Windows-x64-Preview-v0.0.0-beta.6.zip`，SHA-256 `8d7c59f783191601022f781bcda1adfbd19cb4082a82b8602b70cf6a42ca8e15`）**
- 桌面库/控制器：列出并持久化 Profile 来源选择；读取/保存 AnyConnect 线路的服务器、账号、密码（空密码保留旧值）；`View` 只暴露是否有密码，不携带密码；新增错误码 `no_vpn_line`、`invalid_credentials`。
- Windows UI：新增 Profile 下拉、场景下拉（切换走现有切换事务）、VPN 服务器/账号输入框、掩码密码框（ES_PASSWORD）、保存凭据、导入 Profile（文件对话框）；刷新不覆盖正在编辑的字段；退出时先断开再停托管服务。
- 按需管理员服务：无安装参数时进入托管模式，在 `%LOCALAPPDATA%\XDial\service` 建私有状态与 policy，点击连接或 CLI `connect` 时用正常 UAC（`ShellExecute runas`）启动 `xdial-service.exe serve`；新增控制操作 `shutdown` 供退出时停止服务；CLI 增加 `stop`。
- 构建与验证：构建通过（含 ZIP 校验与 vcs 干净校验）；非提权冒烟三条 PASS（`build/tmp/beta6-smoke.log`）；窗口结构核对（`build/tmp/beta6-ui.log`）：2 个 ComboBox、3 个 Edit（密码框 `masked=True`）、5 个按钮，启动后无适配器；UI 内保存合成凭据并重开回填成功（`build/tmp/beta6-ui-save.log`，密码框不回显、保存后清空）；托管模式端到端（`build/tmp/beta6-managed.log`）：非提权 CLI `connect` 经 UAC 拉起服务并连接成功（适配器、`routes=10`、DNS `198.18.0.2`、HTTP 200），`disconnect` 后适配器/路由消失，`stop` 后无服务进程残留。
- 桌面快捷方式：`C:\Users\tkpdwin\Desktop\XDial Beta 6.lnk` → `C:\XDial\build\releases\beta6\install\app\xdial-desktop.exe`（实际客户端，非预览壳）。已实测快捷方式可启动窗口、启动后不拨号、关闭即退出（`build/tmp/beta6-shortcut.log`）。

**未验 / 风险**
- 公司 AnyConnect 真实登录需用户在本机界面输入真实凭据，单列待用户手测；无 2FA 需求已确认，当前仅支持账号/密码。
- UI 的“连接”按钮触发 UAC 弹窗需人工点“是”；自动化环境用 CLI 走通同一 `Ensure` 路径。
- 真实 Profile 的 DoH 上游组合、内网域名分流、SSID 自动切换仍未验。
- 旧版 `core/config` 的 macOS `.app` 路径测试在 Windows 主机仍失败，与本轮无关。

**下一步**
- 用户按手测步骤在 Beta 6 输入公司 VPN 服务器/账号/密码并连接验证；随后补安装脚本与自动升级实机验收。

---

## 2026-12-14（Wintun 客户端可用：出口、DNS、切换、崩溃恢复、打包验证）

**做了什么**
- 纠正上一轮的无效证据：测试域名解析到 `127.0.0.1/127.0.0.2`，Windows 回环流量不进 TUN，两个 HTTP 标记只是本机监听，不能算接管。改成解析到真实公网 `1.1.1.1`，用假 Shadowsocks 端点是否出现标记来区分直连/代理出口。
- 适配器发布自己的 DNS `198.18.0.2`，并显式加 `hijack-dns`；数据面提供清缓存接口，切换后清系统和数据面 DNS 缓存。
- 修复假 SS 端点的读法（首包已带请求体，不能再等第二包）。
- 崩溃恢复：进程被杀后残留的适配器由下一次启动的 `clearStale` 清掉；服务入口启用退出清理。
- 修复客户端阻塞点：底层快照把刚装的 `XDial` 网卡也算进去，导致每次连接都报 `underlay changed`。现在从快照排除自有适配器。
- 新增 `TestWindowsServiceClientLive`：提权服务 + 鉴权管道 + connect/断开，走客户端真实协议。

**证据（均提权实机，日志 `C:\XDial\build\tmp\{all,client,e2e}.log`）**
- `TestWintunAcceptanceLive` PASS：直连域名真实到达公网（Cloudflare 409/1001），代理域名返回假 SS 标记；`alpha`/`beta` 分别命中两个受控解析器（`203.0.113.11` / `203.0.113.22`）；切换后直连域名改走代理线，反向成立；断开后网卡、路由、DNS 与原有连通性均恢复。
- `TestWintunExitCleanupLive` PASS：子进程装好入口后被强杀，适配器残留；重启后自动清残留、重新过流量、断开干净。
- `TestWindowsServiceClientLive` PASS：管道 connect → 网卡就位且 TCP 可达；disconnect → 网卡/路由/DNS 恢复。
- 打包验证：`XDial-Windows-x64-Preview-v0.0.0-beta.5.zip` 构建 + 冒烟三条 PASS；解包后用 `xdial-service.exe` + `xdial-desktop.exe import/connect/disconnect` 实测：`adapter=True`、`routes=10`、`dns=198.18.0.2`、隧道内解析成功、HTTP 200；断开后 `adapter_after=False`、HTTP 200。

**未验 / 风险**
- 预览启动器按设计要求非提权（入口会显示未安装），真实使用需提权服务；这与打包 CLI 实测一致。
- 公司 AnyConnect 实拨、内网域名、真实 SSID 自动切换仍未验。
- `core/config` 的 `TestRuntimeConfigurationFingerprintPrefixIsPinned` 在 Windows 主机上本就失败（示例用 macOS `.app` 路径），与本轮改动无关。

**下一步**
- 接公司拨入后验内网分流；补安装脚本与自动升级的实机验收。
- WFP 用户态与 WinDivert PoC 本轮未开工（仓库内仍只有计划条目），仍按原安排待办，不阻塞主线。

---

## 2026-12-14（续：DNS 分流已分开，切换出口未反转）

**做了什么**
- 从 `cfa556c` 继续。查清代理域名查询进入数据面后被送进只支持 TCP 的假代理，所以第二个解析器收不到 UDP。测试改为两个受控 DNS 都直接收 UDP，并去掉这条测试绕行。
- 适配器 DNS `198.18.0.2` 仍保留。系统查询由数据面劫持后进入分流，不再要求系统改用 Wi-Fi 之外的解析器。

**证据**
- 系统客户端先后得到 `DIRECT` 与 `PROXY` 两个出口标记。
- DNS 分流通过：`alpha.xdial.test` 到达直连受控解析器并返回 `203.0.113.11`，`beta.xdial.test` 到达代理解析器并返回 `203.0.113.22`。日志 `C:\XDial\build\tmp\accept.log`。
- 切换未通过。运行配置确认已把 `direct.xdial.test` 改到代理解析器，切换后该解析器也收到了查询，但它仍回答 `127.0.0.1`，系统因此仍到达 `DIRECT`。清系统缓存和数据面缓存都没有改变这个结果。

**未验 / 风险**
- 切换前后出口反转没有通过证据。
- 异常退出自动恢复还没跑。当前清理仍是测试失败后的 `Withdraw` 兜底。
- 公司拨入与真实内网名未测。

**下一步**
- 查清代理解析器在规则反转后仍返回旧地址的原因，再复测切换和异常退出恢复。

---

## 2026-12-14（真实流量、DNS 分流、断开恢复）

**做了什么**
- 从当前分支 `1173e36` 重新编译，不引用 `e81d694`。新增 `TestWintunAcceptanceLive`，用普通系统客户端、两个受控 DNS 和切换前后的出口标记做验收。
- Windows 适配器显式发布 DNS `198.18.0.2`，并加一条发往该地址的 `hijack-dns` 规则。

**证据**
- 直连接管通过：系统客户端访问 `direct.xdial.test` 得到本机 `DIRECT` 标记，不是仅有连通。日志 `C:\XDial\build\tmp\accept.log`。
- DNS 分流未通过。代理域名 `proxy.xdial.test` 的查询没有到达受控上游，系统返回 `no such host`。入口期间 `XDial` 的 DNS 是 `198.18.0.2`，但系统实际仍向 Wi-Fi 的 `172.24.4.79:53` 发送测试查询。
- 断开恢复未进入断言。测试失败后由测试进程的 `Withdraw` 清理，网卡与接口度量已恢复；这不是“异常退出后程序自动恢复”的证据。

**未验 / 风险**
- 代理出口、切换前后反转、两个域名分别到达两个 DNS 上游，都还没有通过证据。
- 正常断开与异常退出后的自动恢复未测。外部回滚只作为失败兜底，不能算产品恢复。
- 公司 AnyConnect 与内部域名仍待凭据，未向公网发送真实内网名。

**下一步**
- 让 Windows 系统解析改走 `198.18.0.2`，再复测 DNS 分流、代理出口和断开恢复。

---

## 2026-12-14（系统级位置同意改为 Allow 后仍未读到 SSID）

**做了什么**
- 只改 `HKLM\...\ConsentStore\location` 的 `Value`：Deny → Allow。位置策略不存在，没有改其他权限。
- 改完后再次实读 SSID。没有注入名称，也没有跑自动切换。

**证据**
- 改前 `value=Deny`，改后注册表与复查都是 `Allow`。日志 `C:\XDial\build\tmp\loc-allow.log`。
- `ReadConnectedSSID` 仍返回权限不足。`netsh wlan show interfaces` 仍指向 `ms-settings:privacy-location`，`WlanQueryInterface` 仍返回错误 5。
- 位置传感器覆盖项 `SensorPermissionState=0`，这次没有改它。

**未验 / 风险**
- 没有真实 SSID，因此没有 `observed` 自动切换。注入测试不能补这项证据。
- 系统级位置同意已是 Allow，但 Windows 仍拒绝 WLAN 查询。剩下的传感器权限是另一项设置，本次未改。

**下一步**
- 若要继续，需要单独决定是否打开位置传感器权限。只改 ConsentStore 不足以读到 SSID。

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
