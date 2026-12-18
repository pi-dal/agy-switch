// Package agy manages Antigravity CLI (agy) Google account credentials.
//
// agy (and the Antigravity desktop app) share one login stored by go-keyring in
// the macOS login Keychain: service "gemini", account "antigravity", value
// "go-keyring-base64:<base64 JSON>". The JSON is
// {"token": {...}, "auth_method": "consumer", "id_token_email": "..."}.
// Some versions also keep plain-JSON fallback copies under ~/.gemini
// (see github.com/tyuan511/agy-switcher, ClientCredentials.swift).
//
// Saved accounts live in the Keychain under service "agy-switch" (account =
// email). A non-secret index (email, auth method, saved time) is kept in
// ~/.config/agy-switch/profiles.json.
package agy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

const b64Prefix = "go-keyring-base64:"

// Config locates the active credential and the saved-account store.
type Config struct {
	ActiveService string
	ActiveAccount string
	StoreService  string
	IndexPath     string
	GeminiDir     string
	// FileTargets are plain-JSON fallback credential files. They are only
	// rewritten when they already exist.
	FileTargets []string
}

// DefaultConfig returns the real agy locations; env vars override them (for tests).
func DefaultConfig() Config {
	home, _ := os.UserHomeDir()
	env := func(k, def string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return def
	}
	gemini := env("AGY_SWITCH_GEMINI_DIR", filepath.Join(home, ".gemini"))
	return Config{
		ActiveService: env("AGY_SWITCH_ACTIVE_SERVICE", "gemini"),
		ActiveAccount: env("AGY_SWITCH_ACTIVE_ACCOUNT", "antigravity"),
		StoreService:  env("AGY_SWITCH_STORE_SERVICE", "agy-switch"),
		IndexPath:     env("AGY_SWITCH_INDEX", filepath.Join(home, ".config", "agy-switch", "profiles.json")),
		GeminiDir:     gemini,
		FileTargets: []string{
			filepath.Join(gemini, "antigravity-cli", "antigravity-oauth-token"),
			filepath.Join(gemini, "jetski-standalone-oauth-token"),
		},
	}
}

// Credential is one decoded agy login.
type Credential struct {
	Raw        string // keychain form, written back verbatim
	JSON       []byte // decoded JSON payload
	Email      string
	AuthMethod string
	Expiry     string
}

// ParseCredential accepts either the go-keyring-base64 form or plain JSON.
func ParseCredential(raw string) (*Credential, error) {
	payload := []byte(raw)
	if len(raw) > len(b64Prefix) && raw[:len(b64Prefix)] == b64Prefix {
		b, err := base64.StdEncoding.DecodeString(raw[len(b64Prefix):])
		if err != nil {
			return nil, fmt.Errorf("decode agy credential: %w", err)
		}
		payload = b
	} else {
		raw = b64Prefix + base64.StdEncoding.EncodeToString(payload)
	}
	var d struct {
		Token struct {
			Expiry string `json:"expiry"`
		} `json:"token"`
		AuthMethod string `json:"auth_method"`
		Email      string `json:"id_token_email"`
	}
	if err := json.Unmarshal(payload, &d); err != nil {
		return nil, fmt.Errorf("agy credential is not JSON: %w", err)
	}
	if d.Email == "" {
		return nil, errors.New("agy credential has no id_token_email")
	}
	return &Credential{Raw: raw, JSON: payload, Email: d.Email, AuthMethod: d.AuthMethod, Expiry: d.Token.Expiry}, nil
}

// Profile is the non-secret metadata of a saved account.
type Profile struct {
	Email      string `json:"-"`
	Label      string `json:"label,omitempty"`
	AuthMethod string `json:"auth_method"`
	SavedAt    string `json:"saved_at"`
	LastUsed   string `json:"last_used,omitempty"`
	Usage      *Usage `json:"usage,omitempty"`
}

// TimeLayout is the format of Profile.SavedAt and Profile.LastUsed (local time).
const TimeLayout = "2006-01-02 15:04"

func stamp() string { return time.Now().Format(TimeLayout) }

type index struct {
	Profiles map[string]Profile `json:"profiles"`
}

// Store performs account operations.
type Store struct {
	KC           Keychain
	Cfg          Config
	UsageCmd     func(ctx context.Context) ([]byte, error)
	LsofCmd      func(pid int) ([]byte, error)
	LsofBatchCmd func(pids []int) ([]byte, error)
}

func New() *Store { return &Store{KC: SecurityCLI{}, Cfg: DefaultConfig()} }

// Serialize index and Keychain changes across TUI and CLI processes.
// agy itself doesn't use this lock, so switches also recheck the active value.
func (s *Store) lock() (func(), error) {
	if err := os.MkdirAll(filepath.Dir(s.Cfg.IndexPath), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(s.Cfg.IndexPath+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for i := 0; i < 20; i++ {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.Close()
	return nil, fmt.Errorf("another agy-switch operation may be in progress: %w", err)
}

func (s *Store) load() (*index, error) {
	idx := &index{Profiles: map[string]Profile{}}
	b, err := os.ReadFile(s.Cfg.IndexPath)
	if errors.Is(err, os.ErrNotExist) {
		return idx, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, idx); err != nil {
		return nil, fmt.Errorf("read %s: %w", s.Cfg.IndexPath, err)
	}
	if idx.Profiles == nil {
		idx.Profiles = map[string]Profile{}
	}
	return idx, nil
}

func (s *Store) dump(idx *index) error {
	b, _ := json.MarshalIndent(idx, "", "  ")
	return atomicWrite(s.Cfg.IndexPath, b, 0o600)
}

// Profiles lists saved accounts sorted by email.
func (s *Store) Profiles() ([]Profile, error) {
	idx, err := s.load()
	if err != nil {
		return nil, err
	}
	out := make([]Profile, 0, len(idx.Profiles))
	for e, p := range idx.Profiles {
		p.Email = e
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Email < out[j].Email })
	return out, nil
}

// Active returns the signed-in credential, or nil when signed out.
func (s *Store) Active() (*Credential, error) {
	raw, ok, err := s.KC.Get(s.Cfg.ActiveService, s.Cfg.ActiveAccount)
	if err != nil || !ok {
		return nil, err
	}
	return ParseCredential(raw)
}

// SaveActive snapshots the signed-in account into the store.
func (s *Store) SaveActive() (*Credential, error) {
	unlock, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	c, err := s.Active()
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, errors.New("agy is not signed in")
	}
	idx, err := s.load()
	if err != nil {
		return nil, err
	}
	return c, s.save(idx, c)
}

func (s *Store) save(idx *index, c *Credential) error {
	if err := s.KC.Set(s.Cfg.StoreService, c.Email, c.Raw); err != nil {
		return err
	}
	p := idx.Profiles[c.Email]
	p.AuthMethod, p.SavedAt = c.AuthMethod, stamp()
	idx.Profiles[c.Email] = p
	return s.dump(idx)
}

// Use makes a saved account the active agy login.
func (s *Store) Use(email string) (*Credential, error) {
	unlock, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	idx, err := s.load()
	if err != nil {
		return nil, err
	}
	cur, err := s.Active()
	if err != nil {
		return nil, err
	}
	target, err := s.saved(email)
	if err != nil {
		return nil, err
	}
	if cur != nil {
		// Archive the actual observed credential before any overwrite.
		if err := s.save(idx, cur); err != nil {
			return nil, err
		}
		if cur.Email == email {
			target = cur
		}
	}
	again, err := s.Active()
	if err != nil {
		return nil, err
	}
	if (again == nil) != (cur == nil) || (cur != nil && again.Raw != cur.Raw) {
		return nil, errors.New("login changed during switch, retry")
	}
	if err := s.KC.Set(s.Cfg.ActiveService, s.Cfg.ActiveAccount, target.Raw); err != nil {
		return nil, err
	}
	now, err := s.Active()
	if err != nil {
		return nil, err
	}
	if now == nil || now.Email != email {
		return nil, errors.New("switch did not take effect (keychain read-back mismatch)")
	}
	p := idx.Profiles[email]
	p.LastUsed = stamp()
	idx.Profiles[email] = p
	if saveErr := s.dump(idx); saveErr != nil {
		return now, fmt.Errorf("keychain switched but metadata not updated: %w", saveErr)
	}
	if syncErr := s.SyncFileTargets(now); syncErr != nil {
		return now, fmt.Errorf("keychain switched but fallback file not updated: %w", syncErr)
	}
	return now, nil
}

// SyncFileTargets rewrites existing fallback files with c's plain JSON.
// Files that do not exist are never created. The returned error names the
// first file that could not be written; the caller decides how fatal that is.
func (s *Store) SyncFileTargets(c *Credential) error {
	for _, f := range s.Cfg.FileTargets {
		if _, err := os.Stat(f); err == nil {
			if err := atomicWrite(f, c.JSON, 0o600); err != nil {
				return fmt.Errorf("%s: %w", f, err)
			}
		}
	}
	return nil
}

// FileTargetEmails returns the account email of each existing fallback file.
// Files that are missing or unreadable as agy credentials are omitted.
func (s *Store) FileTargetEmails() map[string]string {
	out := map[string]string{}
	for _, f := range s.Cfg.FileTargets {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if c, err := ParseCredential(string(b)); err == nil {
			out[f] = c.Email
		}
	}
	return out
}

// HealFileTargets repairs fallback files whose email disagrees with the
// keychain login. agy refreshes tokens in place and (re)creates these files
// from whichever identity a running session holds, so after a switch they can
// silently diverge from the keychain; new sessions then read them and start
// under the wrong account. Returns the healed files.
func (s *Store) HealFileTargets(active *Credential) ([]string, error) {
	var healed []string
	for f, email := range s.FileTargetEmails() {
		if email == active.Email {
			continue
		}
		if err := atomicWrite(f, active.JSON, 0o600); err != nil {
			return healed, fmt.Errorf("heal %s: %w", f, err)
		}
		healed = append(healed, f)
	}
	return healed, nil
}

// ActiveMatches reports whether email is the active keychain login and matches
// every existing readable fallback credential file.
func (s *Store) ActiveMatches(email string) (bool, error) {
	active, err := s.Active()
	if err != nil {
		return false, err
	}
	if active == nil || !strings.EqualFold(active.Email, email) {
		return false, nil
	}
	for _, fEmail := range s.FileTargetEmails() {
		if !strings.EqualFold(fEmail, email) {
			return false, nil
		}
	}
	return true, nil
}

// SetLabel sets a short display name for a saved account (empty clears it).
func (s *Store) SetLabel(email, label string) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	idx, err := s.load()
	if err != nil {
		return err
	}
	p, ok := idx.Profiles[email]
	if !ok {
		return fmt.Errorf("no saved account %s", email)
	}
	label = strings.TrimSpace(label)
	if err := checkLabel(idx, email, label); err != nil {
		return err
	}
	p.Label = label
	idx.Profiles[email] = p
	return s.dump(idx)
}

// Saved verifies that a retrievable credential for email exists in the store.
func (s *Store) Saved(email string) bool {
	_, err := s.saved(email)
	return err == nil
}

func (s *Store) saved(email string) (*Credential, error) {
	raw, ok, err := s.KC.Get(s.Cfg.StoreService, email)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("no saved credential for %s", email)
	}
	c, err := ParseCredential(raw)
	if err != nil {
		return nil, err
	}
	if c.Email != email {
		return nil, fmt.Errorf("saved credential for %s belongs to %s", email, c.Email)
	}
	return c, nil
}

// Remove forgets a saved account (does not touch the active login).
func (s *Store) Remove(email string) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	idx, err := s.load()
	if err != nil {
		return err
	}
	if err := s.KC.Delete(s.Cfg.StoreService, email); err != nil {
		return err
	}
	delete(idx.Profiles, email)
	return s.dump(idx)
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".agy-switch-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
