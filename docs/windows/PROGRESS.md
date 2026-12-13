# 进度记录

每轮推进追加一条，最新的在最上面。只写：做了什么、结果、卡在哪、下一步。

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
