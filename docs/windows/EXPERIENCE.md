# Windows 体验版：三路线公共 UI 与 macOS 对照

> 一个公共界面（`cmd/xdial-desktop`）按 `--route wintun|wfp|windivert` 启动同一套 Win32 窗口；三份独立安装目录与桌面快捷方式。仅 Wintun 有真实系统入口；WFP / WinDivert 在各自支线模块接入前明确显示“后端未接入”，不假装连接、不静默改走 Wintun。

## 与真实 macOS 实现的对照

依据：`macos/Sources/XDial/MainPopover.swift`、`AppState.swift` 状态文案、`XDialPalette.swift`/`XDialBrandPalette.swift` 语义色、`docs/agent/profiles.md`、`docs/agent/windows-desktop.md`。

| 领域 | macOS | Windows 体验版 | 差距/说明 |
|---|---|---|---|
| 主窗 | 菜单栏 Popover：状态头、场景选择、连接/断开、状态条与详情 | 窗口顶部状态行 + 详情；「连接」页：场景下拉、连接/断开/刷新 | 信息层级一致；无流量速率/延迟图 |
| 路由/入口标识 | 状态与入口由 Provider 决定 | 顶部固定显示「路线：Wintun/WFP/WinDivert · 入口状态」，设置页写明实际入口 scope 与限制 | Windows 平台差异：三路线明确分开 |
| 场景 | 全局场景，菜单栏直接切换；已连接时切换走事务 | 「连接」页下拉与「场景」页列表都能切换，走同一 `switch` 事务 | 一致 |
| 线路 | 设置窗口「线路」页可编辑 | 「线路」页只读列表 + AnyConnect 服务器/账号/掩码密码保存 | 不含代理节点编辑器 |
| 规则 | 设置窗口「规则」页可编辑 | 「规则」页只读列表（类型、启用、域名/IP/应用数量） | 无规则编辑器；应用规则在 Windows 生成时拒绝 |
| 设置 | 「通用」等页面 | 「设置」页：Profile 来源下拉、导入 Profile、版本/入口/限制说明 | 无自动更新/日志查看界面 |
| 配色/图标 | 低彩度矿物色语义（accent/success/warning/danger/proxyOnly），品牌图标 | 原生 Win32 控件与系统默认图标，沿用状态语义配色（未自定义主题色） | 视觉主题未对齐；仅功能结构对齐 |
| 托盘 | 菜单栏图标 + 菜单 | 托盘图标 + 右键菜单（打开/连接/断开/刷新/退出），与窗口按钮同一路径 | 一致 |
| 凭据 | Keychain + 库加密 | DPAPI + AES 密封库；密码框掩码、不回显、不写日志 | 无 2FA（已确认不需要） |
| 配置来源 | 设置窗口导入/管理 | 「设置」页导入 Profile；多来源下拉 | 无订阅自动刷新 UI |

## 三路线与互斥

- 入口：桌面 `XDial Wintun` / `XDial WFP` / `XDial WinDivert` 快捷方式，分别指向 `C:\XDial\build\releases\experience\<route>\app\xdial-desktop.exe`，参数 `--route <route>`。
- 服务：`xdial-service.exe serve --state <...>\service-<route> --route <route>`。`routeIngress` 只给 Wintun 真实入口；WFP/WinDivert 返回 `wfp-absent`/`windivert-absent` 且 `Probe` 失败。
- 互斥：`windowsservice` 在连接成功时持有命名互斥 `Local\XDial-Active-Route`，断开/关闭/失败时释放；另一路线连接会得到 `route_busy`。
- 数据：三路线共用同一用户配置库（macOS 为单一库模型）；自动化测试一律用 `--configuration <临时目录>` 与合成 Profile，与用户真实配置隔离。

## 实测（2026-12-14，tkpd2026，提权测试均持有跨线锁）

- GUI 端到端（`build/tmp/experience-gui.log`，合成 Profile）：点「连接」→ 适配器存在、`routes=10`、适配器 DNS `198.18.0.2`、隧道内解析成功、HTTP 200；场景下拉切到「公司备用」→ 适配器仍在、HTTP 200；点「断开」→ 适配器/路由消失、WiFi DNS 恢复、HTTP 200；关窗 → 进程退出、无服务残留。
- 截图（`build/releases/experience/screenshots/`，合成数据）：`wintun-disconnected.png`、`wintun-connected.png`、`wintun-switched.png`。
- `TestWintunAcceptanceLive` 继续覆盖数据面层级的导出出口、DNS 分流、切换反转与断开恢复。

## 未验 / 风险

- WFP、WinDivert 没有独立后端模块，入口只能浏览配置并如实显示不可用；等支线模块接入后重验（不把占位当完成）。
- GUI 级未单独验证分流细节（依赖上面的数据面验收）；未做按应用分流、真实 AnyConnect 拨号、真实内网域名、SSID 自动切换。
- Win32 控件外观与 macOS 的视觉主题未完全一致（配色/图标为平台默认）。
