//go:build windows

package windowsservice

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/kafeifei/xdial/core/controlpipe"
	"golang.org/x/sys/windows"
)

func TestWindowsUnprotectedPolicyIsRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.json")
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	err := privateObject(path, "S-1-5-18")
	if !errors.Is(err, ErrPolicyNotPrivate) {
		t.Fatalf("unprotected policy error = %v", err)
	}
}

func TestWindowsOpenDoesNotInstallIngress(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "policy.json"), policyForTest(), 0600); err != nil {
		t.Fatal(err)
	}
	if err := grantCurrentUserOnly(dir); err != nil {
		t.Fatal(err)
	}
	if err := grantCurrentUserOnly(filepath.Join(dir, "policy.json")); err != nil {
		t.Fatal(err)
	}
	service, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Close() })
	status := service.session.Handle(context.Background(), "status", nil)
	if status.Code != CodeOK || status.Status.Ingress != "unavailable" || status.Status.IngressScope != ingressScopeWintunAbsent || status.Status.UnderlayScope != "interfaces-only" {
		t.Fatalf("status %+v", status)
	}
	raw, err := json.Marshal(Mutation{ExpectedInstance: service.session.instance, ExpectedRevision: service.session.revision, Profile: validProfile(t)})
	if err != nil {
		t.Fatal(err)
	}
	out := service.session.Handle(context.Background(), "connect", raw)
	if out.Code != CodeIngressUnavailable {
		t.Fatalf("connect = %s", out.Code)
	}
	if err = service.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	again.Close()
}

func policyForTest() []byte {
	raw, _ := json.Marshal(Policy{Version: 1, Pipe: "xdial-test-control", UserSID: "S-1-5-21-1-2-3-4", LogonSID: "S-1-5-5-1-2"})
	return raw
}

func grantCurrentUserOnly(path string) error {
	identity, err := controlpipe.CurrentIdentity()
	if err != nil {
		return err
	}
	sid, err := windows.StringToSid(identity.UserSID)
	if err != nil {
		return err
	}
	var pinner runtime.Pinner
	pinner.Pin(sid)
	defer pinner.Unpin()
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_USER,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}}, nil)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}
