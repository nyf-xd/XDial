//go:build windows

package windowsservice

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/libbox"
	"github.com/sagernet/sing-box/option"
	tun "github.com/sagernet/sing-tun"
	"github.com/sagernet/sing/common/windnsapi"
	"golang.org/x/sys/windows"
)

const (
	ingressScopeWintun       = "wintun"
	ingressScopeWintunAbsent = "wintun-absent"
	// wintunReadyBound bounds the wait for the adapter to appear after the
	// data plane reports started. Wintun creates the adapter synchronously, so
	// this only absorbs the network stack publishing the interface.
	wintunReadyBound = 5 * time.Second
	wintunPollDelay  = 100 * time.Millisecond
)

// WintunIngress is the Windows system ingress for this beta: one owned Wintun
// adapter, routes and adapter DNS installed by sing-tun, and sing-box running
// in this process with the gVisor stack. It deliberately does not provide
// kernel process attribution, so application-scoped rules stay refused by the
// configuration generator.
//
// Ownership: the adapter is created by the data plane through tun.New, but the
// transaction (and therefore the deletion) belongs to this ingress. Withdraw
// stops the data plane, removes the adapter and flushes the resolver cache.
type WintunIngress struct {
	root         string
	mu           sync.Mutex
	live         *wintunLease
	dnsOverrides []config.WindowsDNSOverride
	cleanupOnce  sync.Once
}

// NewWintunIngress binds the ingress to the service state directory. The
// directory must be stable across the process lifetime because sing-box keeps
// its cache there.
func NewWintunIngress(root string) *WintunIngress {
	return &WintunIngress{root: root}
}

// EnableExitCleanup removes the adapter when this process is asked to stop.
// It is the recovery path for an interrupted service. A later manual deletion
// is only a fallback and is not evidence that recovery worked.
func (w *WintunIngress) EnableExitCleanup() {
	if w == nil {
		return
	}
	w.cleanupOnce.Do(func() {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, os.Interrupt)
		go func() {
			<-signals
			w.mu.Lock()
			live := w.live
			w.mu.Unlock()
			if live != nil {
				_ = live.Withdraw(context.Background())
			}
			os.Exit(1)
		}()
	})
}

func (w *WintunIngress) Scope() string {
	if w.Probe(context.Background()) != nil {
		return ingressScopeWintunAbsent
	}
	return ingressScopeWintun
}

// Probe is side-effect free: it only asks whether this process may create a
// Wintun adapter. No adapter, route or resolver is touched.
func (w *WintunIngress) Probe(context.Context) error {
	if err := requireElevation(); err != nil {
		return errors.Join(ErrIngressUnavailable, err)
	}
	if err := requireSupportedWindows(); err != nil {
		return errors.Join(ErrIngressUnavailable, err)
	}
	if w == nil || w.root == "" {
		return errors.Join(ErrIngressUnavailable, errors.New("windows ingress state directory is missing"))
	}
	return nil
}

func (w *WintunIngress) Install(ctx context.Context, req IngressRequest) (IngressLease, error) {
	if err := w.Probe(ctx); err != nil {
		return nil, err
	}
	runtime, err := w.start(ctx, req)
	if err != nil {
		return nil, err
	}
	lease := &wintunLease{ingress: w, runtime: runtime}
	w.mu.Lock()
	w.live = lease
	w.mu.Unlock()
	return lease, nil
}

// PrepareSwitch validates and renders the candidate configuration without
// touching the adapter that is still carrying traffic.
func (w *WintunIngress) PrepareSwitch(ctx context.Context, current IngressLease, req IngressRequest) (IngressCandidate, error) {
	if err := w.Probe(ctx); err != nil {
		return nil, err
	}
	if current == nil {
		return nil, errors.New("windows ingress switch requires a committed lease")
	}
	plan, err := w.plan(req)
	if err != nil {
		return nil, err
	}
	return &wintunCandidate{ingress: w, plan: plan}, nil
}

// CommitSwitch reuses the same adapter: the data plane is restarted with the
// candidate configuration and the old generation is retired afterwards. This
// is a brief data-plane restart, not a second concurrent generation; the
// interface, its routes and its DNS stay in place so nothing leaks when the
// new generation fails to start.
func (w *WintunIngress) CommitSwitch(ctx context.Context, candidate IngressCandidate) (IngressLease, error) {
	cand, ok := candidate.(*wintunCandidate)
	if !ok || cand == nil || cand.closed || cand.ingress != w {
		return nil, errors.New("windows ingress candidate is not prepared")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w.mu.Lock()
	previous := w.live
	w.mu.Unlock()
	if previous == nil || previous.closed() {
		return nil, errors.New("windows ingress has no committed lease to replace")
	}
	// Stop only the data plane; the adapter, routes and DNS stay installed.
	if err := previous.runtime.stop(); err != nil {
		return nil, errors.Join(err, ErrIngressCleanup)
	}
	next, err := w.start(ctx, cand.plan.request)
	if err != nil {
		// The adapter is still there; bring the previous configuration back so
		// the session either keeps working or reports cleanup explicitly.
		restore, restoreErr := w.start(context.WithoutCancel(ctx), previous.runtime.request)
		if restoreErr != nil {
			previous.markClosed()
			w.mu.Lock()
			w.live = nil
			w.mu.Unlock()
			if cleanupErr := w.cleanup(context.WithoutCancel(ctx)); cleanupErr != nil {
				return nil, errors.Join(err, restoreErr, cleanupErr, ErrIngressCleanup)
			}
			return nil, errors.Join(err, restoreErr)
		}
		previous.replaceRuntime(restore)
		return nil, err
	}
	if next.box != nil {
		next.box.ClearRuntimeDNSCache()
	}
	previous.markClosed()
	lease := &wintunLease{ingress: w, runtime: next}
	cand.closed = true
	w.mu.Lock()
	w.live = lease
	w.mu.Unlock()
	return lease, nil
}

func (w *WintunIngress) AbortSwitch(candidate IngressCandidate) error {
	cand, ok := candidate.(*wintunCandidate)
	if !ok || cand == nil || cand.closed || cand.ingress != w {
		return nil
	}
	cand.closed = true
	return nil
}

type wintunPlan struct {
	request IngressRequest
	config  []byte
	engine  string
}

// SetDNSOverrides replaces generated desktop resolvers for the next plan.
// Tests use it to point two names at two controlled resolvers. Production
// leaves it empty.
func (w *WintunIngress) SetDNSOverrides(overrides []config.WindowsDNSOverride) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.dnsOverrides = append([]config.WindowsDNSOverride(nil), overrides...)
	w.mu.Unlock()
}

func (w *WintunIngress) plan(req IngressRequest) (wintunPlan, error) {
	profile, err := config.ParseRuntimeProfile(req.Profile)
	if err != nil {
		return wintunPlan{}, err
	}
	engine := filepath.Join(w.root, "engine")
	if err = os.MkdirAll(engine, 0o700); err != nil {
		return wintunPlan{}, err
	}
	w.mu.Lock()
	overrides := append([]config.WindowsDNSOverride(nil), w.dnsOverrides...)
	w.mu.Unlock()
	rendered, err := config.GenerateSingBoxWindowsWithDNS(profile, engine, overrides)
	if err != nil {
		return wintunPlan{}, err
	}
	return wintunPlan{
		request: IngressRequest{Profile: append([]byte(nil), req.Profile...), Underlay: req.Underlay},
		config:  rendered,
		engine:  engine,
	}, nil
}

type wintunRuntime struct {
	request IngressRequest
	box     *libbox.Libbox
	config  []byte
	once    sync.Once
	err     error
}

func (w *WintunIngress) start(ctx context.Context, req IngressRequest) (*wintunRuntime, error) {
	plan, err := w.plan(req)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	// A previous run may have died before removing its adapter. Deleting it
	// here is the crash-recovery path: the next start never inherits a stale
	// interface, its routes or its adapter DNS.
	if err = w.clearStale(context.WithoutCancel(ctx)); err != nil {
		return nil, err
	}
	instance := libbox.New(discardCallback{})
	instance.SetTunOpener(wintunOpener)
	if err = prepareUnderlay(instance); err != nil {
		_ = instance.Stop()
		return nil, err
	}
	profile, parseErr := config.ParseRuntimeProfile(plan.request.Profile)
	if parseErr != nil {
		_ = instance.Stop()
		return nil, fmt.Errorf("windows profile is invalid: %w", parseErr)
	}
	vpn, vpnErr := anyConnectStartFor(profile)
	if vpnErr != nil {
		_ = instance.Stop()
		return nil, vpnErr
	}
	if err = startDataPlane(instance, vpn, string(plan.config)); err != nil {
		_ = instance.Stop()
		return nil, fmt.Errorf("windows data plane failed to start: %w", err)
	}
	runtime := &wintunRuntime{request: plan.request, box: instance, config: append([]byte(nil), plan.config...)}
	if err = waitAdapter(ctx); err != nil {
		_ = runtime.stop()
		_ = w.cleanup(context.WithoutCancel(ctx))
		return nil, err
	}
	return runtime, nil
}

func (r *wintunRuntime) stop() error {
	if r == nil {
		return nil
	}
	r.once.Do(func() {
		if r.box != nil {
			r.err = r.box.Stop()
			r.box = nil
		}
	})
	return r.err
}

type wintunLease struct {
	ingress  *WintunIngress
	runtime  *wintunRuntime
	once     sync.Once
	err      error
	isClosed bool
}

func (l *wintunLease) closed() bool { return l == nil || l.isClosed }

func (l *wintunLease) markClosed() {
	if l != nil {
		l.isClosed = true
	}
}

func (l *wintunLease) replaceRuntime(next *wintunRuntime) {
	if l != nil {
		l.runtime = next
	}
}

// Withdraw is idempotent. It stops the data plane first so no flow keeps
// running while the adapter is removed, then restores the system to the state
// before Install: no XDial adapter, no XDial routes, flushed resolver cache.
func (l *wintunLease) Withdraw(ctx context.Context) error {
	if l == nil || l.closed() {
		// A lease retired by CommitSwitch no longer owns the adapter; the
		// committed candidate does. Cleanup here would delete it under traffic.
		return nil
	}
	l.once.Do(func() {
		var err error
		if l.runtime != nil {
			err = l.runtime.stop()
		}
		if cleanupErr := l.ingress.cleanup(ctx); cleanupErr != nil {
			err = errors.Join(err, cleanupErr)
		}
		l.isClosed = true
		l.err = err
		l.ingress.mu.Lock()
		if l.ingress.live == l {
			l.ingress.live = nil
		}
		l.ingress.mu.Unlock()
	})
	return l.err
}

type wintunCandidate struct {
	ingress *WintunIngress
	plan    wintunPlan
	closed  bool
}

func (w *WintunIngress) clearStale(ctx context.Context) error {
	if _, err := net.InterfaceByName(config.WindowsTUNName); err != nil {
		return nil
	}
	if err := deleteAdapter(config.WindowsTUNName); err != nil {
		return err
	}
	if err := waitAdapterGone(ctx, config.WindowsTUNName); err != nil {
		return err
	}
	return windnsapi.FlushResolverCache()
}

func (w *WintunIngress) cleanup(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var problems []error
	if err := deleteAdapter(config.WindowsTUNName); err != nil {
		problems = append(problems, err)
	}
	if err := waitAdapterGone(ctx, config.WindowsTUNName); err != nil {
		problems = append(problems, err)
	}
	if err := windnsapi.FlushResolverCache(); err != nil {
		problems = append(problems, err)
	}
	if len(problems) > 0 {
		return errors.Join(append([]error{ErrIngressCleanup}, problems...)...)
	}
	return nil
}

// wintunOpener is the seam sing-box calls for its TUN inbound. XDial lets
// sing-tun create the adapter so routes, addresses and adapter DNS are applied
// by the same code path the configuration was rendered for.
func wintunOpener(options *tun.Options, _ option.TunPlatformOptions) (tun.Tun, error) {
	if options == nil {
		return nil, errors.New("windows tun options are missing")
	}
	if strings.TrimSpace(options.Name) == "" {
		options.Name = config.WindowsTUNName
	}
	// gVisor terminates flows in this process (the configuration pins stack:
	// gvisor); the adapter never needs the Windows TCP/IP injection path.
	device, err := tun.New(*options)
	if err != nil {
		return nil, fmt.Errorf("create wintun adapter: %w", err)
	}
	return device, nil
}

func waitAdapter(ctx context.Context) error {
	deadline := time.Now().Add(wintunReadyBound)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := net.InterfaceByName(config.WindowsTUNName); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("wintun adapter %q did not appear", config.WindowsTUNName)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wintunPollDelay):
		}
	}
}

func waitAdapterGone(ctx context.Context, name string) error {
	deadline := time.Now().Add(wintunReadyBound)
	for {
		if _, err := net.InterfaceByName(name); err != nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("wintun adapter %q is still installed", name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wintunPollDelay):
		}
	}
}

// prepareUnderlay feeds sing-box the interface facts it cannot read itself on
// Windows: XDial's platform seam replaces sing-box's own network monitor, so
// the default interface must come from the OS routing table before start.
// Binding outbound sockets keeps the data plane out of its own adapter.
func prepareUnderlay(instance *libbox.Libbox) error {
	name, index, err := underlayInterface()
	if err != nil {
		return err
	}
	instance.SetDefaultInterface(name, index)
	instance.SetUnderlayInterfaceBinding(true)
	return nil
}

// underlayInterface picks the interface the OS routes public traffic through
// and never returns the adapter this ingress owns. The exclusion only matters
// during a switch, when XDial's own routes are still installed.
func underlayInterface() (string, int, error) {
	var index uint32
	destination := &windows.SockaddrInet4{Addr: [4]byte{8, 8, 8, 8}}
	if err := windows.GetBestInterfaceEx(destination, &index); err == nil {
		if device, lookupErr := net.InterfaceByIndex(int(index)); lookupErr == nil && device.Name != config.WindowsTUNName {
			return device.Name, device.Index, nil
		}
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return "", 0, err
	}
	for _, device := range interfaces {
		if device.Name == config.WindowsTUNName || device.Flags&net.FlagUp == 0 || device.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := device.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			ip, _, parseErr := net.ParseCIDR(address.String())
			if parseErr == nil && ip.To4() != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
				return device.Name, device.Index, nil
			}
		}
	}
	return "", 0, errors.New("no underlay interface is available")
}

type discardCallback struct{}

func (discardCallback) OnStatusChanged(string) {}
func (discardCallback) OnError(int, string)    {}

func requireElevation() error {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token); err != nil {
		return err
	}
	defer token.Close()
	if !token.IsElevated() {
		return errors.New("wintun requires an elevated service process")
	}
	return nil
}

func requireSupportedWindows() error {
	major, minor, _ := windows.RtlGetNtVersionNumbers()
	if major < 10 {
		return fmt.Errorf("windows 10 or later is required (found %d.%d)", major, minor)
	}
	return nil
}
