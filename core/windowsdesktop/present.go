package windowsdesktop

import "errors"

// Outcome is the result of the last explicit user action. Periodic status
// refreshes never change it; only the next explicit action replaces it.
type Outcome struct {
	Action  string // "connect" or "disconnect"
	Code    string // failure code; empty when the action succeeded
	Pending bool
}

func actionName(action string) string {
	switch action {
	case "connect":
		return "连接"
	case "disconnect":
		return "断开"
	case "switch":
		return "切换场景"
	case "profile":
		return "选择 Profile"
	case "save":
		return "保存凭据"
	case "import":
		return "导入配置"
	case "experience":
		return "打开体验模块"
	default:
		return "操作"
	}
}

// Present renders the status line and the detail text for the window. A
// failed action stays visible with its code until the next explicit action,
// even when the failure text matches the idle ingress notice.
func Present(view View, last Outcome) (status, detail string) {
	ingress := view.IngressText()
	switch {
	case last.Pending:
		return "正在" + actionName(last.Action) + "…", ingress
	case last.Code != "" && last.Code != "ok":
		status = actionName(last.Action) + "失败 · " + view.StatusText()
		detail = last.Code
		explained := Explain(last.Code)
		if explained != "" {
			detail += "\n" + explained
		}
		if ingress != "" && ingress != explained {
			detail += "\n" + ingress
		}
		return status, detail
	}
	status, detail = view.StatusText(), ingress
	if view.Code != "" && view.Code != "ok" {
		if explained := Explain(view.Code); explained != "" && explained != ingress {
			if detail != "" {
				detail += "\n"
			}
			detail += view.Code + "\n" + explained
		}
	}
	return status, detail
}

// OutcomeCode extracts the failure code reported by an explicit action.
func OutcomeCode(view View, err error) string {
	if err == nil {
		return ""
	}
	var op *OpError
	if errors.As(err, &op) && op.Code != "" {
		return op.Code
	}
	if view.Code != "" && view.Code != "ok" {
		return view.Code
	}
	return "service_unavailable"
}
