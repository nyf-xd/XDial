//go:build windows

package windowsservice

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/kafeifei/xdial/core/controlpipe"
	"golang.org/x/sys/windows"
)

// ServiceName is the SCM service name. This package does not register it.
const ServiceName = "XDialService"

// Service is one SCM or console process. It does not install itself or restore
// a connection after restart.
type Service struct {
	session   *Session
	server    *controlpipe.Server
	lock      *os.File
	notify    windows.Handle
	wake      chan struct{}
	ctx       context.Context
	cancel    context.CancelFunc
	observer  sync.WaitGroup
	shutdown  chan struct{}
	closeOnce sync.Once
	closeErr  error
}

// Open reads installer-owned policy, locks the state directory, and exposes the
// authenticated pipe. It stays disconnected. A missing or unprotected policy
// refuses startup instead of inventing an admission rule.
// OpenRoute starts the service for one hand-test route. Only the Wintun route
// has a system ingress in this build; the others report an explicit absent
// scope instead of pretending to carry traffic.
func OpenRoute(root, route string) (*Service, error) {
	return openWithIngress(root, routeIngress(root, route))
}

func Open(root string) (*Service, error) {
	return OpenRoute(root, "wintun")
}

func openWithIngress(root string, ingress SystemIngress) (*Service, error) {
	enableExitCleanup(ingress)
	if !filepath.IsAbs(root) {
		return nil, errors.New("state directory must be absolute")
	}
	info, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errors.New("state directory must be a real directory")
	}
	if err = rejectReparse(root); err != nil {
		return nil, err
	}
	policyPath := filepath.Join(root, "policy.json")
	raw, err := readLimited(policyPath, policyLimit)
	if err != nil {
		return nil, err
	}
	policy, err := parsePolicy(raw)
	if err != nil {
		return nil, err
	}
	var identity controlpipe.Identity
	identity, err = controlpipe.CurrentIdentity()
	if err != nil {
		return nil, err
	}
	if err = privateObject(root, identity.UserSID); err != nil {
		return nil, err
	}
	if err = privateObject(policyPath, identity.UserSID); err != nil {
		return nil, err
	}
	lock, err := lockState(root)
	if err != nil {
		return nil, err
	}
	service := &Service{lock: lock, shutdown: make(chan struct{}, 1)}
	service.ctx, service.cancel = context.WithCancel(context.Background())
	success := false
	defer func() {
		if !success {
			service.Close()
		}
	}()
	service.session, err = New(Options{
		Ingress:       ingress,
		ReadUnderlay:  readInterfaceUnderlay,
		Maintenance:   func() (func(), error) { return maintenanceLease(root) },
		UnderlayScope: "interfaces-only",
		RouteLock:     true,
		ReportFailure: func(err error) {
			if os.Getenv("XDIAL_WINDOWS_TRACE_FAILURES") != "1" {
				return
			}
			_ = os.WriteFile(filepath.Join(root, "failure.log"), []byte(time.Now().Format(time.RFC3339)+" "+err.Error()+"\n"), 0o600)
		},
	})
	if err != nil {
		return nil, err
	}
	if _, err = readInterfaceUnderlay(); err != nil {
		return nil, err
	}
	service.notify, service.wake, err = subscribeInterfaces()
	if err != nil {
		return nil, err
	}
	service.observer.Add(1)
	go service.watch()
	service.server, err = controlpipe.Listen(policy.Pipe, controlpipe.Identity{UserSID: policy.UserSID, LogonSID: policy.LogonSID}, service.handlers())
	if err != nil {
		return nil, err
	}
	go service.server.Serve(service.ctx)
	success = true
	return service, nil
}

// ShutdownRequested fires when the desktop asks this service to exit. The
// serve loop closes the service, which withdraws any committed ingress.
func (s *Service) ShutdownRequested() <-chan struct{} { return s.shutdown }

func (s *Service) handlers() map[string]controlpipe.Handler {
	handlers := make(map[string]controlpipe.Handler, 5)
	handlers["shutdown"] = func(_ context.Context, _ controlpipe.Identity, payload json.RawMessage) (json.RawMessage, error) {
		if len(payload) != 0 {
			return nil, errors.New("invalid shutdown request")
		}
		raw, err := json.Marshal(Outcome{Code: CodeOK, Status: s.session.status()})
		if err != nil {
			return nil, errors.New("invalid control response")
		}
		select {
		case s.shutdown <- struct{}{}:
		default:
		}
		return raw, nil
	}
	for _, operation := range []string{"status", "connect", "switch", "disconnect"} {
		op := operation
		handlers[op] = func(ctx context.Context, _ controlpipe.Identity, payload json.RawMessage) (json.RawMessage, error) {
			outcome := s.session.Handle(ctx, op, payload)
			raw, err := json.Marshal(outcome)
			if err != nil {
				return nil, errors.New("invalid control response")
			}
			return raw, nil
		}
	}
	return handlers
}

func (s *Service) watch() {
	defer s.observer.Done()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
			s.session.NoteNetwork(nil)
		}
	}
}

// Close stops admission and withdraws any committed ingress. It does not delete
// the installer policy or change system routes.
func (s *Service) Close() error {
	s.closeOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
		if s.server != nil {
			s.server.Close()
		}
		if s.session != nil {
			s.closeErr = s.session.Close()
		}
		s.observer.Wait()
		if s.notify != 0 {
			windows.CancelMibChangeNotify2(s.notify)
			s.notify = 0
		}
		clearWake(s.wake)
		if s.lock != nil {
			s.lock.Close()
		}
	})
	return s.closeErr
}

func lockState(dir string) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(dir, "state.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	err = windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
	if err != nil {
		file.Close()
		return nil, errors.New("service state is already locked")
	}
	return file, nil
}

func maintenanceLease(dir string) (func(), error) {
	file, err := os.OpenFile(filepath.Join(dir, "maintenance.lock"), os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	err = windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
	if err != nil {
		file.Close()
		return nil, err
	}
	return func() { file.Close() }, nil
}

// newServiceIngress installs the Wintun ingress and enables the product
// shutdown path: an interrupted service removes its own adapter instead of
// leaving it for the next start to clear.
func newServiceIngress(root string) *WintunIngress {
	ingress := NewWintunIngress(root)
	ingress.EnableExitCleanup()
	return ingress
}

// enableExitCleanup turns on the Wintun shutdown path when this route owns an
// adapter. Unavailable routes have nothing to clean.
func enableExitCleanup(ingress SystemIngress) {
	if wintun, ok := ingress.(*WintunIngress); ok {
		wintun.EnableExitCleanup()
	}
}
