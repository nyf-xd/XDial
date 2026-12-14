//go:build windows

package windowsservice

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/controlpipe"
	"golang.org/x/sys/windows"
)

// TestWindowsServiceClientLive drives the shipped client protocol: an elevated
// service, the authenticated control pipe, connect, traffic through the
// adapter, disconnect and cleanup. It is the end-to-end path the desktop app
// uses, not the ingress in isolation.
func TestWindowsServiceClientLive(t *testing.T) {
	if os.Getenv("XDIAL_WINDOWS_CLIENT") != "1" {
		t.Skip("set XDIAL_WINDOWS_CLIENT=1 in an elevated shell")
	}
	acquireNetworkLock(t)
	identity, err := controlpipe.CurrentIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if identity.UserSID == "" || !strings.HasPrefix(identity.LogonSID, "S-1-5-5-") {
		t.Fatal("an interactive logon session is required")
	}
	if _, err = net.InterfaceByName(config.WindowsTUNName); err == nil {
		t.Fatal("an adapter is already installed before the acceptance started")
	}
	baseline, err := captureNetworkBaseline()
	if err != nil {
		t.Fatal(err)
	}

	root, cleanup, err := privateStateDir(identity.UserSID)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	var random [8]byte
	if _, err = rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	pipe := "xdial-client-" + hex.EncodeToString(random[:])
	policy := fmt.Sprintf(`{"version":1,"pipe":%q,"userSID":%q,"logonSID":%q}`, pipe, identity.UserSID, identity.LogonSID)
	if err = writePrivateFile(filepath.Join(root, "policy.json"), []byte(policy), identity.UserSID); err != nil {
		t.Fatal(err)
	}

	service, err := Open(root)
	if err != nil {
		t.Fatalf("service open: %v", err)
	}
	defer service.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var client *controlpipe.Client
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
		if client, err = controlpipe.Dial(ctx, pipe, identity.UserSID); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("control pipe: %v", err)
	}
	defer client.Close()

	var outcome Outcome
	if err = callOutcome(ctx, client, "status", nil, &outcome); err != nil {
		t.Fatalf("status: %v", err)
	}
	if outcome.Code != CodeOK || outcome.Status.Instance == "" {
		t.Fatalf("status = %+v", outcome)
	}
	instance, revision := outcome.Status.Instance, outcome.Status.Revision

	connect := Mutation{ExpectedInstance: instance, ExpectedRevision: revision, Profile: liveProfile(t)}
	if err = callOutcome(ctx, client, "connect", connect, &outcome); err != nil {
		t.Fatalf("connect: %v", err)
	}
	if outcome.Code != CodeOK {
		cause, _ := os.ReadFile(filepath.Join(root, "failure.log"))
		t.Fatalf("connect code = %q cause = %s", outcome.Code, strings.TrimSpace(string(cause)))
	}
	if err = checkAdapter(t, true); err != nil {
		t.Fatalf("connect did not install the adapter: %v", err)
	}
	if err = fetchThroughDataPlane(ctx, "http://1.1.1.1/"); err != nil {
		t.Fatalf("connected client did not carry traffic: %v", err)
	}
	t.Log("client connect installed the adapter and carried TCP traffic")

	if err = callOutcome(ctx, client, "status", nil, &outcome); err != nil {
		t.Fatalf("status: %v", err)
	}
	disconnect := Mutation{ExpectedInstance: outcome.Status.Instance, ExpectedRevision: outcome.Status.Revision}
	if err = callOutcome(ctx, client, "disconnect", disconnect, &outcome); err != nil {
		t.Fatalf("disconnect: %v", err)
	}
	if outcome.Code != CodeOK {
		t.Fatalf("disconnect code = %q", outcome.Code)
	}
	if err = checkAdapter(t, false); err != nil {
		t.Fatalf("disconnect left the adapter behind: %v", err)
	}
	if err = baseline.Restored(); err != nil {
		t.Fatalf("disconnect did not restore the network: %v", err)
	}
	if err = fetchThroughDataPlane(ctx, "http://1.1.1.1/"); err != nil {
		t.Fatalf("original network was not usable after disconnect: %v", err)
	}
	t.Log("client disconnect restored the adapter, routes, DNS and connectivity")
}

func callOutcome(ctx context.Context, client *controlpipe.Client, operation string, payload any, outcome *Outcome) error {
	var raw json.RawMessage
	var err error
	if payload != nil {
		raw, err = json.Marshal(payload)
		if err != nil {
			return err
		}
	}
	response, err := client.Call(ctx, operation, raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(response, outcome)
}

// privateStateDir creates the state root with a protected DACL that only the
// service user can write, matching what the installer provisions.
func privateStateDir(userSID string) (string, func(), error) {
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + userSID + ")")
	if err != nil {
		return "", nil, err
	}
	attr := &windows.SecurityAttributes{SecurityDescriptor: sd}
	attr.Length = uint32(unsafe.Sizeof(*attr))
	root := filepath.Join(os.TempDir(), "xdial-client-"+fmt.Sprint(time.Now().UnixNano()))
	rootW, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return "", nil, err
	}
	if err = windows.CreateDirectory(rootW, attr); err != nil {
		return "", nil, err
	}
	return root, func() { _ = os.RemoveAll(root) }, nil
}

func writePrivateFile(path string, data []byte, userSID string) error {
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + userSID + ")")
	if err != nil {
		return err
	}
	attr := &windows.SecurityAttributes{SecurityDescriptor: sd}
	attr.Length = uint32(unsafe.Sizeof(*attr))
	pathW, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(pathW, windows.GENERIC_WRITE, 0, attr, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(handle), path)
	if _, err = file.Write(data); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}
