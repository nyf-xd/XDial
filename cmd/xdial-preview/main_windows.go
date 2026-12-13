// XDial portable UI preview: runs a disposable desktop and service under the current user.
// No SCM installation, elevation, driver, or changes to the system network.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/kafeifei/xdial/core/controlpipe"
	"golang.org/x/sys/windows"
)

func main() {
	diag := len(os.Args) == 2 && os.Args[1] == "--diagnostics"
	if err := run(diag); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if !diag {
			title, _ := windows.UTF16PtrFromString("XDial 桌面预览")
			msg, _ := windows.UTF16PtrFromString("启动失败：" + err.Error())
			windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(msg)), uintptr(unsafe.Pointer(title)), 0x10)
		}
		os.Exit(1)
	}
}
func start(job windows.Handle, exe string, args ...string) (*exec.Cmd, error) {
	cmd := exec.Command(exe, args...)
	cmd.Dir = filepath.Dir(exe)
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err == nil {
		err = windows.AssignProcessToJobObject(job, h)
		windows.CloseHandle(h)
	}
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	return cmd, nil
}
func getStatus(pipe, sid string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 650*time.Millisecond)
	defer cancel()
	c, err := controlpipe.Dial(ctx, pipe, sid)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return c.Call(ctx, "status", nil)
}
func run(diag bool) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	app := filepath.Join(filepath.Dir(self), "app")
	identity, err := controlpipe.CurrentIdentity()
	if err != nil {
		return err
	}
	if identity.UserSID == "" || !strings.HasPrefix(identity.LogonSID, "S-1-5-5-") {
		return errors.New("需要有登录会话的 Windows 用户。")
	}
	var rnd [16]byte
	if _, err = rand.Read(rnd[:]); err != nil {
		return err
	}
	instance := "xdial-preview-" + hex.EncodeToString(rnd[:])
	root := filepath.Join(os.TempDir(), instance)
	// The service checks that both the directory and the file have protected DACLs.
	// Create them private at birth. This preview service runs as this user, never SYSTEM.
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + identity.UserSID + ")")
	if err != nil {
		return err
	}
	attr := &windows.SecurityAttributes{SecurityDescriptor: sd}
	attr.Length = uint32(unsafe.Sizeof(*attr))
	rootW, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return err
	}
	if err = windows.CreateDirectory(rootW, attr); err != nil {
		return err
	}
	defer os.RemoveAll(root)
	policy := map[string]any{"version": 1, "pipe": instance, "userSID": identity.UserSID, "logonSID": identity.LogonSID}
	data, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	policyPath := filepath.Join(root, "policy.json")
	pathW, err := windows.UTF16PtrFromString(policyPath)
	if err != nil {
		return err
	}
	fdSD, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + identity.UserSID + ")")
	if err != nil {
		return err
	}
	fileAttr := &windows.SecurityAttributes{Length: attr.Length, SecurityDescriptor: fdSD}
	fh, err := windows.CreateFile(pathW, windows.GENERIC_WRITE, 0, fileAttr, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fh), policyPath)
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(job)
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return err
	}
	service, err := start(job, filepath.Join(app, "xdial-service.exe"), "serve", "--state", root)
	if err != nil {
		return err
	}
	defer func() { _ = service.Process.Kill(); _ = service.Wait() }()
	var status []byte
	for until := time.Now().Add(12 * time.Second); time.Now().Before(until); {
		if status, err = getStatus(instance, identity.UserSID); err == nil {
			break
		}
		time.Sleep(110 * time.Millisecond)
	}
	if err != nil {
		return fmt.Errorf("试用服务未就绪：%w", err)
	}
	var report struct {
		Code   string
		Status struct {
			Instance     string
			IngressScope string
			Connection   struct{ Phase string }
		}
	}
	if json.Unmarshal(status, &report) != nil || report.Code != "ok" || report.Status.Instance == "" || report.Status.IngressScope != "wintun-absent" || report.Status.Connection.Phase != "disconnected" {
		return errors.New("试用服务未返回预期的未接管状态。")
	}
	if diag {
		fmt.Printf("PREVIEW_READY %s\n", status)
	}
	ui, err := start(job, filepath.Join(app, "xdial-desktop.exe"), "--pipe", instance, "--server-sid", identity.UserSID, "--configuration", filepath.Join(root, "configuration"), "ui")
	if err != nil {
		return err
	}
	return ui.Wait()
}
