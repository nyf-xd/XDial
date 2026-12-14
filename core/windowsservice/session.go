package windowsservice

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/controlpipe"
	"github.com/kafeifei/xdial/core/recovery"
)

const (
	CodeOK                    = "ok"
	CodeCancelled             = "cancelled"
	CodeStopped               = "stopped"
	CodeInvalidRequest        = "invalid_request"
	CodeUnknownOperation      = "unknown_operation"
	CodeRevisionConflict      = "revision_conflict"
	CodeInvalidProfile        = "invalid_profile_or_missing_cache"
	CodeInvalidState          = "invalid_state"
	CodeWaitingNetwork        = "waiting_network"
	CodeIngressUnavailable    = "ingress_unavailable"
	CodeNetworkObserverFailed = "network_observer_failed"
	CodeMaintenanceRequired   = "maintenance_required"
	CodeCleanupRequired       = "cleanup_required"
	CodeIngressInstallFailed  = "ingress_install_failed"
	CodeSwitchFailed          = "switch_failed"
	CodeRouteBusy             = "route_busy"
)

// Mutation is the only accepted control payload. Identity fields are rejected
// so a client cannot authorize itself or name a process.
type Mutation struct {
	ExpectedInstance string          `json:"expectedInstance"`
	ExpectedRevision uint64          `json:"expectedRevision"`
	Profile          json.RawMessage `json:"profile,omitempty"`
}

// Status is safe to return to the admitted client. It never includes a Profile,
// credential, route or DNS server.
type Status struct {
	Instance              string          `json:"instance"`
	Revision              uint64          `json:"revision"`
	Connection            json.RawMessage `json:"connection"`
	Ingress               string          `json:"ingress"`
	IngressScope          string          `json:"ingressScope"`
	UnderlayScope         string          `json:"underlayScope"`
	NetworkObserverFailed bool            `json:"networkObserverFailed"`
	CleanupRequired       bool            `json:"cleanupRequired"`
}

// Outcome is the business result. The Windows pipe keeps its own transport
// code; this code is what clients act on.
type Outcome struct {
	Code   string `json:"code"`
	Status Status `json:"status"`
}

// Timer stops one scheduled recovery wake.
type Timer interface{ Stop() bool }

// Options wires platform facts around the shared recovery controller.
// ReadUnderlay reports an opaque identity and must not rank interfaces.
// Maintenance, when set, is the separate install or upgrade lock.
type Options struct {
	Ingress       SystemIngress
	ReadUnderlay  func() (string, error)
	Now           func() int64
	After         func(time.Duration, func()) Timer
	Maintenance   func() (func(), error)
	UnderlayScope string
	// RouteLock enforces one connected route per session; the service sets it
	// so three hand-test entries cannot own traffic at the same time.
	RouteLock bool
	// ReportFailure, when set, receives install and switch errors that the
	// protocol only surfaces as a code. It exists so a host can log the cause
	// without exposing it to the pipe client.
	ReportFailure func(error)
}

// Session owns one service instance. A restart constructs a new Session and
// does not restore a connection intent.
type Session struct {
	ingress       SystemIngress
	readUnderlay  func() (string, error)
	now           func() int64
	after         func(time.Duration, func()) Timer
	maintenance   func() (func(), error)
	reportFailure func(error)
	routeLock     bool
	underlayScope string
	instance      string
	revision      uint64
	controller    *recovery.ConnectionController
	lease         IngressLease
	profile       json.RawMessage
	underlay      string
	scenarios     *ScenarioSelector
	condition     string
	cleanup       bool
	networkFailed bool
	retry         Timer
	gate          chan struct{}
	ctx           context.Context
	cancel        context.CancelFunc
	closeOnce     sync.Once
	closeErr      error
}

func New(opts Options) (*Session, error) {
	if opts.Ingress == nil {
		return nil, errors.New("system ingress required")
	}
	if opts.ReadUnderlay == nil {
		return nil, errors.New("underlay observer required")
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	now := opts.Now
	if now == nil {
		started := time.Now()
		now = func() int64 { return time.Since(started).Milliseconds() }
	}
	after := opts.After
	if after == nil {
		after = func(delay time.Duration, fn func()) Timer { return time.AfterFunc(delay, fn) }
	}
	scope := opts.UnderlayScope
	if scope == "" {
		scope = "unspecified"
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Session{
		ingress: opts.Ingress, readUnderlay: opts.ReadUnderlay, now: now, after: after,
		maintenance: opts.Maintenance, reportFailure: opts.ReportFailure, routeLock: opts.RouteLock, underlayScope: scope, instance: hex.EncodeToString(nonce),
		controller: recovery.NewConnectionController(), gate: make(chan struct{}, 1), ctx: ctx, cancel: cancel,
	}
	s.gate <- struct{}{}
	return s, nil
}

func strictJSON(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}

func validateProfile(profile json.RawMessage) error {
	if len(profile) == 0 || len(profile) > controlpipe.MaxFrame {
		return errors.New("invalid profile")
	}
	parsed, err := config.ParseRuntimeProfile(profile)
	if err != nil {
		return err
	}
	_, err = config.BuildConnectionPlan(parsed)
	return err
}

// Handle runs one admitted operation. The caller has already authenticated the
// peer. Payload identity is not consulted.
func (s *Session) Handle(ctx context.Context, operation string, payload []byte) Outcome {
	select {
	case <-ctx.Done():
		return s.outcomeUnlocked(CodeCancelled)
	case <-s.ctx.Done():
		return s.outcomeUnlocked(CodeStopped)
	case <-s.gate:
	}
	defer func() { s.gate <- struct{}{} }()
	if s.ctx.Err() != nil {
		return s.outcome(CodeStopped)
	}
	if ctx.Err() != nil {
		return s.outcome(CodeCancelled)
	}
	if operation == "status" {
		if len(payload) != 0 {
			return s.outcome(CodeInvalidRequest)
		}
		return s.outcome(CodeOK)
	}
	if operation != "connect" && operation != "switch" && operation != "disconnect" {
		return s.outcome(CodeUnknownOperation)
	}
	if len(payload) == 0 || len(payload) > controlpipe.MaxFrame {
		return s.outcome(CodeInvalidRequest)
	}
	var mutation Mutation
	if strictJSON(payload, &mutation) != nil {
		return s.outcome(CodeInvalidRequest)
	}
	if mutation.ExpectedInstance != s.instance || mutation.ExpectedRevision != s.revision {
		return s.outcome(CodeRevisionConflict)
	}
	if operation == "disconnect" {
		if len(mutation.Profile) != 0 {
			return s.outcome(CodeInvalidRequest)
		}
		s.revision++
		if s.disconnect() != nil {
			return s.outcome(CodeCleanupRequired)
		}
		return s.outcome(CodeOK)
	}
	if err := validateProfile(mutation.Profile); err != nil {
		return s.outcome(CodeInvalidProfile)
	}
	if operation == "connect" && s.lease == nil {
		s.cancelRecovery()
	}
	code := s.apply(ctx, operation, mutation.Profile)
	if operation == "connect" && s.lease == nil && code != CodeWaitingNetwork {
		s.cancelRecovery()
	}
	return s.outcome(code)
}

// NoteNetwork wakes recovery after an OS network fact change. A read error is
// terminal for this process: the service stops carrying traffic and refuses
// new connections instead of reusing a stale snapshot.
func (s *Session) NoteNetwork(err error) {
	select {
	case <-s.ctx.Done():
		return
	case <-s.gate:
	}
	defer func() { s.gate <- struct{}{} }()
	if err != nil {
		s.failObserver()
		return
	}
	if s.networkFailed {
		return
	}
	if s.lease != nil {
		identity, readErr := s.readUnderlay()
		if readErr != nil {
			s.failObserver()
			return
		}
		if identity == s.underlay {
			return
		}
		// A replacement underlay is a candidate switch. The committed lease
		// keeps carrying traffic until that switch commits.
		if identity != "" && s.profile != nil {
			ctx, cancel := context.WithTimeout(s.ctx, 45*time.Second)
			defer cancel()
			_ = s.switchProfile(ctx, s.profile, identity)
			return
		}
		s.revision++
		if s.withdraw() != nil {
			s.cancelRecovery()
		} else {
			s.controller.ObserveUnderlay("")
			s.resume()
		}
		return
	}
	s.resume()
}

func (s *Session) failObserver() {
	s.networkFailed = true
	if s.lease != nil || s.profile != nil {
		s.revision++
		_ = s.disconnect()
	}
}

func (s *Session) apply(ctx context.Context, operation string, profile json.RawMessage) string {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	if s.maintenance != nil && (operation == "connect" || operation == "switch") {
		release, err := s.maintenance()
		if err != nil {
			return CodeMaintenanceRequired
		}
		if release != nil {
			defer release()
		}
	}
	if s.networkFailed {
		return CodeNetworkObserverFailed
	}
	if s.cleanup {
		return CodeCleanupRequired
	}
	if (operation == "connect") != (s.lease == nil) {
		return CodeInvalidState
	}
	if err := ctx.Err(); err != nil {
		return CodeCancelled
	}
	if err := s.ingress.Probe(ctx); err != nil {
		if errors.Is(err, ErrIngressUnavailable) {
			return CodeIngressUnavailable
		}
		return CodeIngressInstallFailed
	}
	identity, err := s.readUnderlay()
	if err != nil {
		s.networkFailed = true
		return CodeNetworkObserverFailed
	}
	if identity == "" {
		if operation != "connect" {
			return CodeSwitchFailed
		}
		s.controller.RequestConnection(true)
		s.controller.ObserveUnderlay("")
		if s.profile == nil {
			s.revision++
		}
		s.profile = append(json.RawMessage(nil), profile...)
		return CodeWaitingNetwork
	}
	if s.lease == nil {
		return s.connect(ctx, profile, identity)
	}
	return s.switchProfile(ctx, profile, identity)
}

// NoteCondition evaluates one SSID or region observation. A manual selection
// stays in place, and a miss does not switch. source separates an OS reading
// from an injected fact; this method never treats a manual commit as automatic.
func (s *Session) NoteCondition(ssid, country string, source ScenarioSource) (ScenarioDecision, string) {
	select {
	case <-s.ctx.Done():
		return ScenarioDecision{}, CodeStopped
	case <-s.gate:
	}
	defer func() { s.gate <- struct{}{} }()
	if s.scenarios == nil || s.profile == nil {
		return ScenarioDecision{}, CodeInvalidState
	}
	fact := strings.TrimSpace(ssid) + "\n" + strings.ToUpper(strings.TrimSpace(country))
	if fact == s.condition {
		selected, manual := s.scenarios.Selected()
		return ScenarioDecision{ScenarioID: selected, Reason: "unchanged", Source: source, Manual: manual}, CodeOK
	}
	// A manual choice holds only until the condition itself changes.
	if s.condition != "" {
		s.scenarios.ReleaseManual()
	}
	decision, err := s.scenarios.Observe(ssid, country, source)
	if err != nil {
		return ScenarioDecision{}, CodeInvalidRequest
	}
	s.condition = fact
	if !decision.Applied || s.lease == nil {
		return decision, CodeOK
	}
	ctx, cancel := context.WithTimeout(s.ctx, 45*time.Second)
	defer cancel()
	code := s.switchProfile(ctx, s.scenarios.Profile(), s.underlay)
	if code != CodeOK {
		decision.Applied = false
	}
	return decision, code
}

func (s *Session) connect(ctx context.Context, profile json.RawMessage, identity string) string {
	s.controller.RequestConnection(true)
	s.controller.ObserveUnderlay(identity)
	epoch := s.controller.NextAttempt(s.now())
	if epoch == 0 {
		return CodeWaitingNetwork
	}
	s.profile = append(json.RawMessage(nil), profile...)
	s.revision++
	if s.routeLock {
		if lockErr := acquireActiveRoute(); lockErr != nil {
			return CodeRouteBusy
		}
	}
	lease, err := s.ingress.Install(ctx, IngressRequest{Profile: s.profile, Underlay: identity})
	if err == nil {
		check, readErr := s.readUnderlay()
		err = readErr
		if err == nil && check != identity {
			err = errUnderlayChanged
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = s.ctx.Err()
	}
	if err != nil {
		if s.routeLock {
			releaseActiveRoute()
		}
		s.fail("install", err)
		if lease != nil && s.withdrawLease(lease) != nil {
			s.lease = lease
			s.cleanup = true
		}
		retryable := !s.cleanup && ctx.Err() == nil && s.ctx.Err() == nil &&
			(errors.Is(err, errUnderlayChanged) || recovery.IsTransient(err))
		now := s.now()
		s.controller.CompleteAttempt(epoch, false, retryable, now)
		if retryable {
			if delay := s.controller.RetryAfter(now); delay >= 0 {
				s.scheduleRetry(time.Duration(delay) * time.Millisecond)
			}
			return CodeWaitingNetwork
		}
		if ctx.Err() != nil || s.ctx.Err() != nil {
			return CodeCancelled
		}
		return CodeIngressInstallFailed
	}
	s.lease = lease
	s.underlay = identity
	s.rememberScenarios(profile)
	s.controller.CompleteAttempt(epoch, true, false, 0)
	return CodeOK
}

func (s *Session) switchProfile(ctx context.Context, profile json.RawMessage, identity string) string {
	current := s.lease
	candidate, err := s.ingress.PrepareSwitch(ctx, current, IngressRequest{Profile: profile, Underlay: identity})
	if err == nil {
		check, readErr := s.readUnderlay()
		err = readErr
		if err == nil && check != identity {
			err = errUnderlayChanged
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = s.ctx.Err()
	}
	if err != nil {
		if s.abortCandidate(candidate) {
			return CodeCleanupRequired
		}
		return CodeSwitchFailed
	}
	next, err := s.ingress.CommitSwitch(ctx, candidate)
	if err != nil {
		s.fail("switch", err)
	}
	if err != nil || next == nil {
		if errors.Is(err, ErrIngressCleanup) {
			_ = s.withdraw()
		}
		if s.abortCandidate(candidate) || s.cleanup {
			return CodeCleanupRequired
		}
		return CodeSwitchFailed
	}
	s.lease = next
	s.profile = append(json.RawMessage(nil), profile...)
	s.underlay = identity
	s.revision++
	s.rememberScenarios(profile)
	return CodeOK
}

func (s *Session) rememberScenarios(profile json.RawMessage) {
	selector, err := NewScenarioSelector(profile, nil, true)
	if err != nil {
		s.scenarios = nil
		return
	}
	// A connect or manual switch is an explicit choice until a later condition changes.
	selected, _ := selector.Selected()
	_ = selector.SelectManual(selected)
	s.scenarios = selector
	s.condition = ""
}

func (s *Session) fail(operation string, err error) {
	if s.reportFailure == nil || err == nil {
		return
	}
	s.reportFailure(fmt.Errorf("%s: %w", operation, err))
}

func (s *Session) scheduleRetry(delay time.Duration) {
	if s.retry != nil {
		s.retry.Stop()
	}
	revision := s.revision
	s.retry = s.after(delay, func() {
		select {
		case <-s.ctx.Done():
			return
		case <-s.gate:
		}
		defer func() { s.gate <- struct{}{} }()
		if s.revision == revision && s.ctx.Err() == nil {
			s.resume()
		}
	})
}

func (s *Session) resume() {
	if s.lease != nil || s.profile == nil || s.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, 45*time.Second)
	defer cancel()
	switch s.apply(ctx, "connect", s.profile) {
	case CodeOK, CodeWaitingNetwork:
	default:
		s.cancelRecovery()
	}
}

func (s *Session) cancelRecovery() {
	s.controller.RequestConnection(false)
	s.profile = nil
	if s.retry != nil {
		s.retry.Stop()
		s.retry = nil
	}
}

func (s *Session) disconnect() error {
	s.cancelRecovery()
	if s.routeLock {
		defer releaseActiveRoute()
	}
	err := s.withdraw()
	if cleaner, ok := s.ingress.(pendingCleaner); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if perr := cleaner.ReleasePending(ctx); perr != nil {
			s.cleanup = true
			err = errors.Join(err, perr)
		}
	}
	return err
}

func (s *Session) abortCandidate(candidate IngressCandidate) bool {
	if candidate == nil {
		return s.cleanup
	}
	if err := s.ingress.AbortSwitch(candidate); err != nil {
		s.cleanup = true
	}
	return s.cleanup
}

type pendingCleaner interface {
	ReleasePending(context.Context) error
}

func (s *Session) withdraw() error {
	if s.lease == nil {
		return nil
	}
	lease := s.lease
	if err := s.withdrawLease(lease); err != nil {
		s.cleanup = true
		return err
	}
	if s.lease == lease {
		s.lease = nil
	}
	s.underlay = ""
	return nil
}

func (s *Session) withdrawLease(lease IngressLease) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return lease.Withdraw(ctx)
}

func (s *Session) status() Status {
	ingress := "ready"
	if s.ingress.Probe(context.Background()) != nil {
		ingress = "unavailable"
	}
	return Status{
		Instance: s.instance, Revision: s.revision, Connection: json.RawMessage(s.controller.Snapshot()),
		Ingress: ingress, IngressScope: s.ingress.Scope(), UnderlayScope: s.underlayScope,
		NetworkObserverFailed: s.networkFailed, CleanupRequired: s.cleanup,
	}
}

func (s *Session) outcome(code string) Outcome {
	return Outcome{Code: code, Status: s.status()}
}

func (s *Session) outcomeUnlocked(code string) Outcome {
	select {
	case <-s.gate:
		defer func() { s.gate <- struct{}{} }()
		return s.outcome(code)
	default:
		return Outcome{Code: code}
	}
}

// Close withdraws a committed ingress and refuses later mutations. It does not
// persist the Profile or reconnect on the next start.
func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		s.cancel()
		<-s.gate
		s.closeErr = s.disconnect()
		s.gate <- struct{}{}
	})
	return s.closeErr
}

var errUnderlayChanged = errors.New("underlay changed")
