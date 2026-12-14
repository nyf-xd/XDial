//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/kafeifei/xdial/core/controlpipe"
	"github.com/kafeifei/xdial/core/windowsdesktop"
	"golang.org/x/sys/windows"
)

// managedService is the hand-test entry point without an installer: the
// desktop prepares a private state directory, launches the service elevated
// through a normal UAC consent when needed, and stops it again on exit.
type managedService struct {
	stateDir string
	pipe     string
	sid      string
	exeDir   string
	route    string
}

func resolveManaged(route string) (*managedService, error) {
	identity, err := controlpipe.CurrentIdentity()
	if err != nil {
		return nil, err
	}
	if identity.UserSID == "" || !strings.HasPrefix(identity.LogonSID, "S-1-5-5-") {
		return nil, errors.New("需要已登录的 Windows 用户会话")
	}
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		if base, err = os.UserCacheDir(); err != nil {
			return nil, err
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return &managedService{
		stateDir: filepath.Join(base, "XDial", "service-"+route),
		pipe:     "xdial-desktop-" + route,
		sid:      identity.UserSID,
		exeDir:   filepath.Dir(exe),
		route:    route,
	}, nil
}

func (m *managedService) Endpoint() windowsdesktop.Endpoint {
	return windowsdesktop.Endpoint{Pipe: m.pipe, ServerSID: m.sid}
}

// prepare creates the private state directory and policy file the elevated
// service requires. Only the owner SID may write them.
func (m *managedService) prepare() error {
	identity, err := controlpipe.CurrentIdentity()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + m.sid + ")")
	if err != nil {
		return err
	}
	attr := &windows.SecurityAttributes{SecurityDescriptor: sd}
	attr.Length = uint32(unsafe.Sizeof(*attr))
	if _, err = os.Stat(m.stateDir); errors.Is(err, os.ErrNotExist) {
		parent := filepath.Dir(m.stateDir)
		if err = os.MkdirAll(parent, 0o700); err != nil {
			return err
		}
		pathW, convErr := windows.UTF16PtrFromString(m.stateDir)
		if convErr != nil {
			return convErr
		}
		if err = windows.CreateDirectory(pathW, attr); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	policy := map[string]any{"version": 1, "pipe": m.pipe, "userSID": identity.UserSID, "logonSID": identity.LogonSID}
	encoded, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	path := filepath.Join(m.stateDir, "policy.json")
	pathW, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	fileSD, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + m.sid + ")")
	if err != nil {
		return err
	}
	fileAttr := &windows.SecurityAttributes{Length: attr.Length, SecurityDescriptor: fileSD}
	if existing, readErr := os.ReadFile(path); readErr == nil && strings.TrimSpace(string(existing)) == string(encoded) {
		return nil
	}
	_ = os.Remove(path)
	handle, err := windows.CreateFile(pathW, windows.GENERIC_WRITE, 0, fileAttr, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(handle), path)
	if _, err = file.Write(encoded); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

func (m *managedService) Running() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	client, err := controlpipe.Dial(ctx, m.pipe, m.sid)
	if err != nil {
		return false
	}
	_ = client.Close()
	return true
}

// Ensure makes sure the elevated service is accepting requests, asking for a
// normal UAC consent when it is not running yet.
func (m *managedService) Ensure(ctx context.Context, progress func(string)) error {
	if err := m.prepare(); err != nil {
		return err
	}
	if m.Running() {
		return nil
	}
	serviceExe := filepath.Join(m.exeDir, "xdial-service.exe")
	if _, err := os.Stat(serviceExe); err != nil {
		return fmt.Errorf("缺少服务程序 %s", serviceExe)
	}
	if progress != nil {
		progress("正在请求管理员权限启动系统服务…")
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	fileW, _ := windows.UTF16PtrFromString(serviceExe)
	argsW, _ := windows.UTF16PtrFromString("serve --state \"" + m.stateDir + "\" --route " + m.route)
	dirW, _ := windows.UTF16PtrFromString(m.exeDir)
	if err := windows.ShellExecute(0, verb, fileW, argsW, dirW, windows.SW_HIDE); err != nil {
		return fmt.Errorf("启动系统服务被拒绝或失败：%w", err)
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if m.Running() {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return errors.New("等待系统服务启动超时")
}

// Shutdown asks the elevated service to exit after withdrawing any ingress.
func (m *managedService) Shutdown(ctx context.Context) error {
	client, err := controlpipe.Dial(ctx, m.pipe, m.sid)
	if err != nil {
		return err
	}
	defer client.Close()
	_, err = client.Call(ctx, "shutdown", nil)
	return err
}
