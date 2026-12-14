package windowsdesktop

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/kafeifei/xdial/core/controlpipe"
)

// OpError is a stable code from the service or this controller.
type OpError struct {
	Code string
	Err  error
}

func (e *OpError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return e.Code + ": " + e.Err.Error()
	}
	return e.Code
}

func (e *OpError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Explain returns a short description for a known code. The code itself stays
// visible; this text does not replace it or claim traffic is captured.
func Explain(code string) string {
	switch code {
	case "", "ok":
		return ""
	case "ingress_unavailable":
		return "系统入口尚未安装，流量没有被接管。这不是连接成功。"
	case "waiting_network":
		return "等待可用网络，连接意图已保留"
	case "maintenance_required":
		return "安装维护未完成，请先恢复或完成升级"
	case "cleanup_required":
		return "上次系统入口未能完整撤销，需要恢复后再连接"
	case "revision_conflict":
		return "服务状态已变化，请再试一次"
	case "invalid_profile_or_missing_cache":
		return "配置无效，或缺少已验证的离线规则缓存"
	case "invalid_state":
		return "服务不在可接受这个操作的状态"
	case "profile_exceeds_control_limit":
		return "配置超过控制接口大小限制"
	case "profile_contains_local_path":
		return "配置里含有本机文件路径或进程号，不能交给服务"
	case "configuration_busy":
		return "配置库正被其他程序占用，原文件未改动，请稍后再试"
	case "service_unavailable":
		return "服务未运行，或管道与服务账号不匹配"
	case "configuration_unreadable":
		return "配置库无法读取，原文件未改动"
	case "configuration_conflict":
		return "配置库已被其他版本更新，请重新打开"
	case "no_scenario":
		return "还没有可连接的场景"
	case "invalid_profile":
		return "配置无法导入或保存"
	case "invalid_credentials":
		return "VPN 服务器、账号或密码无效"
	case "no_vpn_line":
		return "当前 Profile 没有 AnyConnect 线路，请先导入公司 Profile"
	case "vpn_credentials_missing":
		return "公司 VPN 还缺凭据：请到「线路」页填写 VPN 服务器、账号和密码并保存后再连接。"
	case "vpn_backend_unavailable":
		return "此版本没有 VPN 后端，请使用 XDial Wintun 连接 VPN"
	case "experience_missing":
		return "未找到固定体验入口，请确认 XDial-Experience 目录完整。"
	case "experience_launch_failed":
		return "无法启动体验模块，请稍后重试。"
	case "network_observer_failed":
		return "系统网络事实无法读取，已停止沿用旧快照"
	default:
		return "操作未完成"
	}
}

// Status is the service snapshot the desktop is allowed to see.
type Status struct {
	Instance              string          `json:"instance"`
	Revision              uint64          `json:"revision"`
	Connection            json.RawMessage `json:"connection"`
	Ingress               string          `json:"ingress"`
	IngressScope          string          `json:"ingressScope"`
	NetworkObserverFailed bool            `json:"networkObserverFailed"`
	CleanupRequired       bool            `json:"cleanupRequired"`
}

// Service talks to the installed Windows service. It does not start one.
type Service interface {
	Status(ctx context.Context) (Status, error)
	Call(ctx context.Context, operation string, status Status, profile string) (string, Status, error)
}

// View is the desktop snapshot. It does not invent traffic rates or an egress.
type View struct {
	ServiceUp             bool
	Phase                 string
	Desired               bool
	Scenarios             []Scenario
	Profiles              []ProfileSource
	Lines                 []LineInfo
	Rules                 []RuleInfo
	VPN                   VPNState
	Code                  string
	Ingress               string
	IngressScope          string
	NetworkObserverFailed bool
	CleanupRequired       bool
}

func (v View) StatusText() string {
	switch v.Phase {
	case "unavailable":
		return "服务未运行"
	case "disconnected":
		return "未连接"
	case "connecting":
		return "正在连接"
	case "connected":
		return "已连接"
	case "waiting_network":
		return "等待网络"
	case "backoff":
		return "正在重试"
	case "failed":
		return "连接失败"
	default:
		if v.Phase == "" {
			return "未知状态"
		}
		return v.Phase
	}
}

func (v View) IngressText() string {
	if v.Code == "ingress_unavailable" || v.Ingress == "unavailable" || v.IngressScope == "wintun-absent" || v.IngressScope == "wfp-absent" || v.IngressScope == "none" {
		return Explain("ingress_unavailable")
	}
	if v.Ingress == "ready" && (v.IngressScope == "wintun" || v.IngressScope == "wfp") {
		return "系统入口已就绪，流量由 XDial 接管"
	}
	if v.Ingress == "" {
		return ""
	}
	return "系统入口：" + v.Ingress
}

func (v View) ActionText() string {
	if v.Desired {
		if v.Phase == "connected" {
			return "断开"
		}
		return "取消"
	}
	return "连接"
}

// Controller binds the user library to the installed service.
type Controller struct {
	store   *Store
	service Service
}

func New(store *Store, service Service) *Controller {
	return &Controller{store: store, service: service}
}

func (c *Controller) Snapshot(ctx context.Context) View {
	view := View{Phase: "unavailable", Code: "service_unavailable"}
	if c == nil || c.store == nil {
		view.Code = "configuration_unreadable"
		return view
	}
	if err := c.store.Reload(); err != nil {
		view.Code = "configuration_unreadable"
		return view
	}
	scenes, err := c.store.Scenarios()
	if err != nil {
		view.Code = "configuration_unreadable"
		return view
	}
	view.Scenarios = scenes
	if profiles, err := c.store.Profiles(); err == nil {
		view.Profiles = profiles
	}
	if lines, err := c.store.Lines(); err == nil {
		view.Lines = lines
	}
	if rules, err := c.store.Rules(); err == nil {
		view.Rules = rules
	}
	if vpn, err := c.store.VPN(); err == nil {
		view.VPN = vpn
	} else if errors.Is(err, ErrNoVPNLine) {
		view.VPN = VPNState{}
	}
	if uses, complete := c.store.VPNRequirement(); uses && !complete {
		view.VPN.Required = true
	}
	if c.service == nil {
		return view
	}
	status, err := c.service.Status(ctx)
	if err != nil {
		view.Code = "service_unavailable"
		return view
	}
	return viewFrom(status, scenes, "")
}

func (c *Controller) Connect(ctx context.Context) (View, error) {
	if c == nil || c.store == nil {
		return c.fail(ErrUnreadable)
	}
	if err := c.store.Reload(); err != nil {
		return c.fail(err)
	}
	runtime, err := c.store.Runtime()
	if err != nil {
		return c.fail(err)
	}
	scenes, err := scenariosFromRuntime(runtime)
	if err != nil {
		return c.fail(err)
	}
	active := false
	for _, scene := range scenes {
		if scene.Active {
			active = true
			break
		}
	}
	if !active {
		return c.fail(ErrNoScenario)
	}
	if usesVPN, complete := c.store.VPNRequirement(); usesVPN && !complete {
		return c.fail(&OpError{Code: "vpn_credentials_missing", Err: errors.New("anyconnect server, username or password is missing")})
	}
	return c.mutate(ctx, "connect", runtime)
}

func (c *Controller) Disconnect(ctx context.Context) (View, error) {
	return c.mutate(ctx, "disconnect", "")
}

// SelectScenario saves a disconnected choice locally. A desired connection
// submits the new profile to the service; the old connection stays up until
// that service transaction commits.
func (c *Controller) SelectScenario(ctx context.Context, id string) (View, error) {
	next, runtime, err := c.store.PreviewScenario(id)
	if err != nil {
		return c.fail(err)
	}
	current := c.Snapshot(ctx)
	if !current.ServiceUp || !current.Desired {
		if err = c.store.Save(next); err != nil {
			return c.fail(err)
		}
		return c.Snapshot(ctx), nil
	}
	view, err := c.mutate(ctx, "switch", runtime)
	if err != nil {
		return view, err
	}
	if err = c.store.Save(next); err != nil {
		return c.fail(err)
	}
	return c.Snapshot(ctx), nil
}

func (c *Controller) Import(ctx context.Context, raw, name string) (View, error) {
	if strings.Contains(raw, "\x00") || strings.Contains(name, "\x00") {
		return c.fail(ErrUnreadable)
	}
	if err := c.store.ImportProfile(raw, name); err != nil {
		if errors.Is(err, ErrConflict) || errors.Is(err, ErrUnreadable) || errors.Is(err, ErrAbsent) || errors.Is(err, ErrBusy) {
			return c.fail(err)
		}
		view := c.Snapshot(ctx)
		view.Code = "invalid_profile"
		return view, &OpError{Code: "invalid_profile", Err: err}
	}
	return c.Snapshot(ctx), nil
}

// SelectProfile changes which Profile source edits and credentials target.
func (c *Controller) SelectProfile(ctx context.Context, id string) (View, error) {
	next, err := c.store.SelectProfile(id)
	if err != nil {
		return c.fail(err)
	}
	if err = c.store.Save(next); err != nil {
		return c.fail(err)
	}
	return c.Snapshot(ctx), nil
}

// SaveVPN stores the AnyConnect server and credentials in the sealed library.
// An empty password keeps the stored one; the password never enters the View.
func (c *Controller) SaveVPN(ctx context.Context, server, username, password string) (View, error) {
	next, err := c.store.SaveVPN(server, username, password)
	if err != nil {
		if errors.Is(err, ErrInvalidVPN) {
			return c.fail(&OpError{Code: "invalid_credentials", Err: err})
		}
		if errors.Is(err, ErrNoVPNLine) {
			return c.fail(&OpError{Code: "no_vpn_line", Err: err})
		}
		return c.fail(err)
	}
	if err = c.store.Save(next); err != nil {
		return c.fail(err)
	}
	return c.Snapshot(ctx), nil
}

func (c *Controller) mutate(ctx context.Context, operation, profile string) (View, error) {
	var last View
	for attempt := 0; attempt < 2; attempt++ {
		status, err := c.service.Status(ctx)
		if err != nil {
			return c.fail(err)
		}
		code, next, err := c.service.Call(ctx, operation, status, profile)
		if err != nil {
			return c.fail(err)
		}
		scenes, _ := c.store.Scenarios()
		last = viewFrom(next, scenes, code)
		if code == "revision_conflict" && attempt == 0 {
			continue
		}
		if code != "ok" && code != "waiting_network" {
			return last, &OpError{Code: code}
		}
		return last, nil
	}
	return last, &OpError{Code: last.Code}
}

func (c *Controller) fail(err error) (View, error) {
	view := View{Phase: "unavailable"}
	if c != nil && c.store != nil {
		if scenes, sceneErr := c.store.Scenarios(); sceneErr == nil {
			view.Scenarios = scenes
			view.Phase = "disconnected"
		}
		if profiles, err := c.store.Profiles(); err == nil {
			view.Profiles = profiles
		}
		if lines, err := c.store.Lines(); err == nil {
			view.Lines = lines
		}
		if rules, err := c.store.Rules(); err == nil {
			view.Rules = rules
		}
		if vpn, err := c.store.VPN(); err == nil {
			view.VPN = vpn
		} else if errors.Is(err, ErrNoVPNLine) {
			view.VPN = VPNState{}
		}
		if uses, complete := c.store.VPNRequirement(); uses && !complete {
			view.VPN.Required = true
		}
	}
	var op *OpError
	switch {
	case errors.As(err, &op):
		view.Code = op.Code
		return view, err
	case errors.Is(err, ErrConflict):
		view.Code = "configuration_conflict"
	case errors.Is(err, ErrNoScenario):
		view.Code = "no_scenario"
	case errors.Is(err, ErrNoVPNLine):
		view.Code = "no_vpn_line"
	case errors.Is(err, ErrInvalidVPN):
		view.Code = "invalid_credentials"
	case errors.Is(err, ErrBusy):
		view.Code = "configuration_busy"
	case errors.Is(err, ErrAbsent), errors.Is(err, ErrUnreadable):
		view.Code = "configuration_unreadable"
	default:
		view.Code = "service_unavailable"
		view.Phase = "unavailable"
		err = &OpError{Code: view.Code, Err: err}
	}
	if view.Code != "" {
		err = &OpError{Code: view.Code, Err: err}
	}
	return view, err
}

func viewFrom(status Status, scenes []Scenario, code string) View {
	var state struct {
		Desired bool   `json:"desired"`
		Phase   string `json:"phase"`
	}
	if len(status.Connection) != 0 {
		_ = json.Unmarshal(status.Connection, &state)
	}
	phase := state.Phase
	if phase == "" {
		phase = "disconnected"
	}
	if code == "" && status.Ingress == "unavailable" {
		code = "ingress_unavailable"
	}
	view := View{
		ServiceUp:             true,
		Phase:                 phase,
		Desired:               state.Desired,
		Scenarios:             scenes,
		Code:                  code,
		Ingress:               status.Ingress,
		IngressScope:          status.IngressScope,
		NetworkObserverFailed: status.NetworkObserverFailed,
		CleanupRequired:       status.CleanupRequired,
	}
	if status.CleanupRequired && view.Code == "" {
		view.Code = "cleanup_required"
	}
	if status.NetworkObserverFailed && view.Code == "" {
		view.Code = "network_observer_failed"
	}
	return view
}

// controlProfileCode checks a runtime profile before it crosses the control
// pipe. It returns "" when the profile may be sent, otherwise the code the
// window shows. Local file paths and process IDs never travel to the service;
// the check looks at decoded JSON keys and string values, so escape sequences
// such as "a:\\n" inside ordinary strings are not mistaken for paths.
func controlProfileCode(profile string) string {
	if profileTooLarge(profile) {
		return "profile_exceeds_control_limit"
	}
	decoder := json.NewDecoder(strings.NewReader(profile))
	decoder.UseNumber()
	var root any
	if decoder.Decode(&root) != nil || decoder.More() {
		return "invalid_profile"
	}
	if carriesLocalPath(root) {
		return "profile_contains_local_path"
	}
	return ""
}

func carriesLocalPath(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			if strings.EqualFold(key, "pid") || containsLocalPath(key) || carriesLocalPath(child) {
				return true
			}
		}
	case []any:
		for _, child := range v {
			if carriesLocalPath(child) {
				return true
			}
		}
	case string:
		return containsLocalPath(v)
	}
	return false
}

// containsLocalPath looks anywhere in a decoded key or string for a local
// filesystem reference: a file: URL, a drive path (C:\x, or C:/x when the
// drive letter starts a word, so https://host is not one), or a UNC/device
// prefix (\\). Decoded text only holds a backslash when the JSON escaped one,
// so escapes such as "a:\n" do not match.
func containsLocalPath(s string) bool {
	if strings.Contains(strings.ToLower(s), "file:") || strings.Contains(s, `\\`) {
		return true
	}
	for i := 1; i+1 < len(s); i++ {
		if s[i] != ':' || !isASCIILetter(s[i-1]) {
			continue
		}
		if s[i+1] == '\\' {
			return true
		}
		if s[i+1] == '/' && (i == 1 || !isASCIIAlnum(s[i-2])) {
			return true
		}
	}
	return false
}

func isASCIILetter(c byte) bool {
	c |= 0x20
	return c >= 'a' && c <= 'z'
}

func isASCIIAlnum(c byte) bool { return isASCIILetter(c) || (c >= '0' && c <= '9') }

func profileTooLarge(profile string) bool {
	return profile == "" || len(profile) >= controlpipe.MaxFrame
}

// CallBudget is the desktop's bound for one service mutation.
func CallBudget() time.Duration { return 15 * time.Second }
