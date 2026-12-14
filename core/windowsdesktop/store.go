package windowsdesktop

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kafeifei/xdial/core/config"
)

const (
	LibraryFileName = "profiles.enc"
	lockFileName    = "profiles.lock"
	libraryAAD      = "XDial Profile Library v1"
	maxLibrary      = 32 << 20
	maxImport       = 8 << 20
)

var (
	ErrAbsent = errors.New("configuration absent")
	// ErrBusy means another program held the library file while it was being
	// replaced. The original file is intact and the operation can be retried.
	ErrBusy       = errors.New("configuration busy")
	ErrUnreadable = errors.New("configuration unreadable")
	ErrConflict   = errors.New("configuration conflict")
	ErrNoScenario = errors.New("no scenario")
	ErrInvalidVPN = errors.New("invalid vpn settings")
)

// KeyStore returns the 32-byte library key. create is true only when no
// library file exists yet.
type KeyStore interface {
	LoadKey(create bool) ([]byte, error)
}

// MemoryKeys is an in-process key store for tests.
type MemoryKeys struct{ key []byte }

func (m *MemoryKeys) LoadKey(create bool) ([]byte, error) {
	if len(m.key) != 32 {
		if !create {
			return nil, ErrUnreadable
		}
		m.key = make([]byte, 32)
		if _, err := rand.Read(m.key); err != nil {
			return nil, err
		}
	}
	return append([]byte(nil), m.key...), nil
}

// Store is the unprivileged user's view of the shared encrypted library.
// The service never receives this directory or its key.
type Store struct {
	dir    string
	keys   KeyStore
	text   string
	digest [32]byte
	absent bool
	ready  bool
}

func Load(dir string, keys KeyStore) (*Store, error) {
	if keys == nil {
		return nil, ErrUnreadable
	}
	store := &Store{dir: dir, keys: keys}
	sealed, err := store.readShared()
	if err != nil {
		return nil, err
	}
	if sealed == nil {
		store.absent = true
		store.ready = true
		return store, ErrAbsent
	}
	key, err := keys.LoadKey(false)
	if err != nil {
		return nil, ErrUnreadable
	}
	plain, err := openLibrary(key, sealed)
	if err != nil {
		return nil, ErrUnreadable
	}
	if _, err = config.ProfileLibraryRuntime(string(plain)); err != nil {
		return nil, ErrUnreadable
	}
	store.text = string(plain)
	store.digest = sha256.Sum256(sealed)
	store.ready = true
	return store, nil
}

func LoadOrCreate(dir string, keys KeyStore) (*Store, error) {
	store, err := Load(dir, keys)
	if err == nil {
		return store, nil
	}
	if !errors.Is(err, ErrAbsent) {
		return nil, err
	}
	created, err := config.NewProfileLibrary("")
	if err != nil {
		return nil, err
	}
	store.text = created
	if err = store.Save(created); err != nil {
		if !errors.Is(err, ErrConflict) {
			return nil, err
		}
		return Load(dir, keys)
	}
	return store, nil
}

func (s *Store) libraryPath() string { return filepath.Join(s.dir, LibraryFileName) }

func (s *Store) Reload() error {
	fresh, err := Load(s.dir, s.keys)
	if err != nil {
		return err
	}
	*s = *fresh
	return nil
}

func (s *Store) Text() (string, error) {
	if s == nil || !s.ready || s.absent {
		return "", ErrAbsent
	}
	return s.text, nil
}

func (s *Store) Runtime() (string, error) {
	text, err := s.Text()
	if err != nil {
		return "", err
	}
	return config.ProfileLibraryRuntime(text)
}

func (s *Store) Save(text string) error {
	if s == nil || !s.ready || len(text) == 0 || len(text) > maxLibrary {
		return ErrUnreadable
	}
	if _, err := config.ProfileLibraryRuntime(text); err != nil {
		return err
	}
	return s.commit(text)
}

func (s *Store) commit(text string) error {
	lock, current, err := s.lockLibrary()
	if err != nil {
		return err
	}
	defer unlockLibrary(lock)
	if current == nil {
		if !s.absent {
			return ErrConflict
		}
	} else if sha256.Sum256(current) != s.digest {
		return ErrConflict
	}
	return s.writeLocked(text, current == nil)
}

func (s *Store) lockLibrary() (*os.File, []byte, error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, nil, ErrUnreadable
	}
	file, err := os.OpenFile(filepath.Join(s.dir, lockFileName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, nil, ErrUnreadable
	}
	if err = lockFile(file); err != nil {
		file.Close()
		return nil, nil, ErrUnreadable
	}
	current, err := readSealed(s.libraryPath())
	if err != nil {
		unlockLibrary(file)
		return nil, nil, err
	}
	return file, current, nil
}

// readShared reads the sealed library under the same lock writers hold, so
// a reader never keeps the file open while another XDial process replaces
// it. A missing configuration directory reads as an absent library.
func (s *Store) readShared() ([]byte, error) {
	file, err := os.OpenFile(filepath.Join(s.dir, lockFileName), os.O_CREATE|os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return readSealed(s.libraryPath())
	}
	if err != nil {
		return nil, ErrUnreadable
	}
	defer file.Close()
	if err = lockFile(file); err != nil {
		return nil, ErrUnreadable
	}
	defer unlockFile(file)
	return readSealed(s.libraryPath())
}

func (s *Store) writeLocked(text string, creating bool) error {
	key, err := s.keys.LoadKey(creating)
	if errors.Is(err, ErrBusy) {
		return err
	}
	if err != nil {
		return ErrUnreadable
	}
	sealed, err := sealLibrary(key, []byte(text))
	if err != nil {
		return err
	}
	if err = writeSealed(s.libraryPath(), sealed); err != nil {
		return err
	}
	s.text = text
	s.digest = sha256.Sum256(sealed)
	s.absent = false
	s.ready = true
	return nil
}

type Scenario struct {
	ID     string
	Name   string
	Active bool
}

func (s *Store) Scenarios() ([]Scenario, error) {
	runtime, err := s.Runtime()
	if err != nil {
		return nil, err
	}
	return scenariosFromRuntime(runtime)
}

func scenariosFromRuntime(runtime string) ([]Scenario, error) {
	var doc struct {
		Active string `json:"active_scenario_id"`
		Items  []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"scenarios"`
	}
	if err := json.Unmarshal([]byte(runtime), &doc); err != nil {
		return nil, err
	}
	out := make([]Scenario, 0, len(doc.Items))
	for _, item := range doc.Items {
		if item.ID == "" {
			continue
		}
		name := item.Name
		if name == "" {
			name = item.ID
		}
		out = append(out, Scenario{ID: item.ID, Name: name, Active: item.ID == doc.Active})
	}
	return out, nil
}

func (s *Store) PreviewScenario(id string) (string, string, error) {
	text, err := s.Text()
	if err != nil {
		return "", "", err
	}
	runtime, err := config.ProfileLibraryRuntime(text)
	if err != nil {
		return "", "", err
	}
	scenes, err := scenariosFromRuntime(runtime)
	if err != nil {
		return "", "", err
	}
	found := false
	for _, scene := range scenes {
		if scene.ID == id {
			found = true
			break
		}
	}
	if !found {
		return "", "", ErrNoScenario
	}
	var doc map[string]json.RawMessage
	if err = json.Unmarshal([]byte(runtime), &doc); err != nil {
		return "", "", err
	}
	encoded, err := json.Marshal(id)
	if err != nil {
		return "", "", err
	}
	doc["active_scenario_id"] = encoded
	draft, err := json.Marshal(doc)
	if err != nil {
		return "", "", err
	}
	next, err := config.ApplyProfileLibrarySelection(text, string(draft))
	if err != nil {
		return "", "", err
	}
	projected, err := config.ProfileLibraryRuntime(next)
	if err != nil {
		return "", "", err
	}
	return next, projected, nil
}

func (s *Store) ImportProfile(raw, name string) error {
	text, err := s.Text()
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 80 {
		return fmt.Errorf("source name required")
	}
	if len(raw) == 0 || len(raw) > maxImport {
		return fmt.Errorf("profile exceeds import limit")
	}
	sourceID, err := config.NewProfileSourceID()
	if err != nil {
		return err
	}
	profile, err := config.ImportProfileDocument([]byte(raw), sourceID)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(profile)
	if err != nil {
		return err
	}
	preview, err := config.PreviewProfileLibraryImport(text, string(encoded), name, sourceID, false)
	if err != nil {
		return err
	}
	next, err := config.CommitProfileLibraryPreview(text, preview)
	if err != nil {
		return err
	}
	return s.Save(next)
}

func sealLibrary(key, plain []byte) ([]byte, error) {
	if len(key) != 32 || len(plain) == 0 || len(plain) > maxLibrary {
		return nil, ErrUnreadable
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return nil, err
	}
	sealed := aead.Seal(nil, nonce, plain, []byte(libraryAAD))
	return append(nonce, sealed...), nil
}

func openLibrary(key, sealed []byte) ([]byte, error) {
	if len(key) != 32 || len(sealed) < 12+16 || len(sealed) > maxLibrary+28 {
		return nil, ErrUnreadable
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], []byte(libraryAAD))
	if err != nil {
		return nil, ErrUnreadable
	}
	return plain, nil
}

func readSealed(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxLibrary+28 {
		return nil, ErrUnreadable
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, ErrUnreadable
	}
	defer file.Close()
	buf := make([]byte, info.Size())
	if _, err = io.ReadFull(file, buf); err != nil {
		return nil, ErrUnreadable
	}
	return buf, nil
}

func writeSealed(path string, sealed []byte) error {
	return writeFileAtomic(path, sealed)
}

// renameFile is replaced in tests to simulate another process holding the
// destination open.
var renameFile = os.Rename

const renameAttempts = 10

// writeFileAtomic writes data to a sibling temporary file, syncs it, and
// replaces path. An interruption leaves either the old file or the new one,
// never a partial file. On Windows a reader without FILE_SHARE_DELETE can
// briefly block the replacement; that is retried and then reported as
// ErrBusy with the original file intact.
func writeFileAtomic(path string, data []byte) error {
	temp := path + ".tmp"
	if info, err := os.Lstat(temp); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return ErrUnreadable
		}
		if err = os.Remove(temp); err != nil {
			return ErrUnreadable
		}
	}
	file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrUnreadable
	}
	ok := false
	defer func() {
		if !ok {
			file.Close()
			os.Remove(temp)
		}
	}()
	if _, err = file.Write(data); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		if err = renameFile(temp, path); err == nil {
			break
		}
		if attempt+1 >= renameAttempts {
			return fmt.Errorf("%w: %v", ErrBusy, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	ok = true
	return nil
}

func unlockLibrary(lock *os.File) {
	if lock == nil {
		return
	}
	_ = unlockFile(lock)
	lock.Close()
}

// ReadUserFile reads a user-selected regular file without sending its path to the service.
func ReadUserFile(path string) ([]byte, error) {
	if path == "" || len(path) > 4096 || strings.IndexByte(path, 0) >= 0 {
		return nil, ErrUnreadable
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxImport {
		return nil, ErrUnreadable
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, ErrUnreadable
	}
	defer file.Close()
	buf := make([]byte, info.Size())
	if _, err = io.ReadFull(file, buf); err != nil {
		return nil, ErrUnreadable
	}
	return buf, nil
}

// ProfileSource is one imported or local Profile in the user's library. The
// library keeps every source; the runtime projection merges their lines and
// rules, so this is a management scope rather than a second routing switch.
type ProfileSource struct {
	ID       string
	Name     string
	Selected bool
	HasVPN   bool
}

// VPNState describes the AnyConnect line the window would edit. It never
// carries the saved password, only whether one is present.
type VPNState struct {
	Available   bool
	LineName    string
	Server      string
	Username    string
	HasPassword bool
	// Required is true when the active scenario routes through AnyConnect and
	// the line still lacks a server, username or password.
	Required bool
}

var ErrNoVPNLine = errors.New("no anyconnect line")

// Profiles lists the library sources and marks the currently selected one.
func (s *Store) Profiles() ([]ProfileSource, error) {
	text, err := s.Text()
	if err != nil {
		return nil, err
	}
	summary, err := config.ProfileLibrarySummary(text)
	if err != nil {
		return nil, ErrUnreadable
	}
	var parsed struct {
		Sources []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"sources"`
		EditingID string `json:"editing_id"`
	}
	if err = json.Unmarshal([]byte(summary), &parsed); err != nil {
		return nil, ErrUnreadable
	}
	runtime, err := config.ProfileLibraryRuntime(text)
	if err != nil {
		return nil, ErrUnreadable
	}
	vpnOwners := map[string]bool{}
	var doc struct {
		Lines []struct {
			Type            config.LineType `json:"type"`
			IdentityProfile string          `json:"identity_profile_id"`
		} `json:"lines"`
	}
	if json.Unmarshal([]byte(runtime), &doc) == nil {
		for _, line := range doc.Lines {
			if line.Type == config.LineTypeVPN {
				vpnOwners[line.IdentityProfile] = true
			}
		}
	}
	out := make([]ProfileSource, 0, len(parsed.Sources))
	for _, source := range parsed.Sources {
		out = append(out, ProfileSource{
			ID:       source.ID,
			Name:     source.Name,
			Selected: source.ID == parsed.EditingID,
			HasVPN:   vpnOwners[source.ID],
		})
	}
	return out, nil
}

// SelectProfile changes which source edits target. It returns the next
// library text; the caller saves it.
func (s *Store) SelectProfile(id string) (string, error) {
	text, err := s.Text()
	if err != nil {
		return "", err
	}
	next, err := config.SelectProfileLibrarySource(text, id)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	if _, err = config.ProfileLibraryRuntime(next); err != nil {
		return "", ErrUnreadable
	}
	return next, nil
}

func editingProfileID(text string) string {
	summary, err := config.ProfileLibrarySummary(text)
	if err != nil {
		return ""
	}
	var parsed struct {
		EditingID string `json:"editing_id"`
	}
	if json.Unmarshal([]byte(summary), &parsed) != nil {
		return ""
	}
	return parsed.EditingID
}

// vpnTarget returns the AnyConnect line of the selected source, or the first
// enabled AnyConnect line when that source has none.
func vpnTarget(runtime, editing string) (json.RawMessage, *config.Line, error) {
	var doc struct {
		Lines []config.Line `json:"lines"`
	}
	if err := json.Unmarshal([]byte(runtime), &doc); err != nil {
		return nil, nil, ErrUnreadable
	}
	var fallback *config.Line
	for i := range doc.Lines {
		line := &doc.Lines[i]
		if line.Type != config.LineTypeVPN {
			continue
		}
		if editing != "" && line.IdentityProfileID == editing {
			raw, _ := json.Marshal(line)
			return raw, line, nil
		}
		if fallback == nil && line.Enabled {
			fallback = line
		}
	}
	if fallback != nil {
		raw, _ := json.Marshal(fallback)
		return raw, fallback, nil
	}
	return nil, nil, ErrNoVPNLine
}

// VPN reports the AnyConnect line the window edits. The password stays sealed.
func (s *Store) VPN() (VPNState, error) {
	text, err := s.Text()
	if err != nil {
		return VPNState{}, err
	}
	runtime, err := config.ProfileLibraryRuntime(text)
	if err != nil {
		return VPNState{}, ErrUnreadable
	}
	_, line, err := vpnTarget(runtime, editingProfileID(text))
	if err != nil {
		return VPNState{}, err
	}
	name := line.Name
	if name == "" {
		name = line.ID
	}
	return VPNState{
		Available:   true,
		LineName:    name,
		Server:      line.VPNServer,
		Username:    line.VPNUsername,
		HasPassword: line.VPNPassword != "",
	}, nil
}

// SaveVPN writes the AnyConnect server and credentials into the library. An
// empty password keeps the stored one. The next library text is returned
// sealed only after the caller saves it; nothing here logs a value.
func (s *Store) SaveVPN(server, username, password string) (string, error) {
	text, err := s.Text()
	if err != nil {
		return "", err
	}
	server = strings.TrimSpace(server)
	username = strings.TrimSpace(username)
	if server == "" || len(server) > 255 || strings.ContainsAny(server, " \t\r\n\x00") {
		return "", fmt.Errorf("%w: server", ErrInvalidVPN)
	}
	if username == "" || len(username) > 256 || strings.ContainsAny(username, "\r\n\x00") {
		return "", fmt.Errorf("%w: username", ErrInvalidVPN)
	}
	if len(password) > 1024 || strings.IndexByte(password, 0) >= 0 {
		return "", fmt.Errorf("%w: password", ErrInvalidVPN)
	}
	runtime, err := config.ProfileLibraryRuntime(text)
	if err != nil {
		return "", ErrUnreadable
	}
	_, line, err := vpnTarget(runtime, editingProfileID(text))
	if err != nil {
		return "", err
	}
	if password == "" && line.VPNPassword == "" {
		return "", fmt.Errorf("%w: password required", ErrInvalidVPN)
	}
	var doc map[string]json.RawMessage
	if err = json.Unmarshal([]byte(runtime), &doc); err != nil {
		return "", ErrUnreadable
	}
	var lines []map[string]json.RawMessage
	if err = json.Unmarshal(doc["lines"], &lines); err != nil {
		return "", ErrUnreadable
	}
	changed := false
	for i := range lines {
		id := ""
		_ = json.Unmarshal(lines[i]["id"], &id)
		kind := ""
		_ = json.Unmarshal(lines[i]["type"], &kind)
		if kind != string(config.LineTypeVPN) || id != line.ID {
			continue
		}
		set := func(key, value string) {
			encoded, _ := json.Marshal(value)
			lines[i][key] = encoded
		}
		set("vpn_server", server)
		set("vpn_username", username)
		if password != "" {
			set("vpn_password", password)
		}
		changed = true
		break
	}
	if !changed {
		return "", ErrNoVPNLine
	}
	encodedLines, err := json.Marshal(lines)
	if err != nil {
		return "", ErrUnreadable
	}
	doc["lines"] = encodedLines
	draft, err := json.Marshal(doc)
	if err != nil {
		return "", ErrUnreadable
	}
	next, err := config.ApplyProfileLibraryRuntime(text, string(draft))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	if _, err = config.ProfileLibraryRuntime(next); err != nil {
		return "", ErrUnreadable
	}
	return next, nil
}

// LineInfo is one Line for the common UI. Secrets are never included.
type LineInfo struct {
	ID          string
	Name        string
	Type        string
	Enabled     bool
	Server      string
	Username    string
	HasPassword bool
}

// RuleInfo is one RuleSet summary for the common UI.
type RuleInfo struct {
	ID      string
	Name    string
	Type    string
	Enabled bool
	Domains int
	CIDRs   int
	Apps    int
}

func (s *Store) Lines() ([]LineInfo, error) {
	runtime, err := s.Runtime()
	if err != nil {
		return nil, err
	}
	profile, err := config.ParseRuntimeProfile([]byte(runtime))
	if err != nil {
		return nil, ErrUnreadable
	}
	out := make([]LineInfo, 0, len(profile.Lines))
	for _, line := range profile.Lines {
		name := line.Name
		if name == "" {
			name = line.ID
		}
		out = append(out, LineInfo{
			ID: line.ID, Name: name, Type: string(line.Type), Enabled: line.Enabled,
			Server: line.VPNServer, Username: line.VPNUsername, HasPassword: line.VPNPassword != "",
		})
	}
	return out, nil
}

func (s *Store) Rules() ([]RuleInfo, error) {
	runtime, err := s.Runtime()
	if err != nil {
		return nil, err
	}
	profile, err := config.ParseRuntimeProfile([]byte(runtime))
	if err != nil {
		return nil, ErrUnreadable
	}
	out := make([]RuleInfo, 0, len(profile.RuleSets))
	for _, rule := range profile.RuleSets {
		name := rule.Name
		if name == "" {
			name = rule.ID
		}
		out = append(out, RuleInfo{
			ID: rule.ID, Name: name, Type: string(rule.Type), Enabled: rule.Enabled,
			Domains: len(rule.Domains), CIDRs: len(rule.CIDRs), Apps: len(rule.Applications),
		})
	}
	return out, nil
}

// VPNRequirement reports whether the active scenario routes through an
// AnyConnect line and, if so, whether that line still lacks a server, a
// username or a password. It lets the window explain the missing step before
// asking the service to build a data plane that cannot authenticate.
func (s *Store) VPNRequirement() (usesVPN bool, complete bool) {
	runtime, err := s.Runtime()
	if err != nil {
		return false, true
	}
	profile, err := config.ParseRuntimeProfile([]byte(runtime))
	if err != nil {
		return false, true
	}
	active := profile.ActiveScenario()
	if active == nil {
		return false, true
	}
	referenced := map[string]bool{}
	if active.DefaultLineID != "" {
		referenced[active.DefaultLineID] = true
	}
	for _, binding := range active.Bindings {
		if binding.LineID != "" {
			referenced[binding.LineID] = true
		}
	}
	for id := range referenced {
		line := profile.FindLine(id)
		if line == nil || line.Type != config.LineTypeVPN || !line.Enabled {
			continue
		}
		usesVPN = true
		if strings.TrimSpace(line.VPNServer) == "" || strings.TrimSpace(line.VPNUsername) == "" || line.VPNPassword == "" {
			return true, false
		}
	}
	return usesVPN, true
}
