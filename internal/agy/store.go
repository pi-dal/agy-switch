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
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

const b64Prefix = "go-keyring-base64:"

// Config locates the active credential and the saved-account store.
type Config struct {
	ActiveService string
	ActiveAccount string
	StoreService  string
	IndexPath     string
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
	gemini := filepath.Join(home, ".gemini")
	return Config{
		ActiveService: env("AGY_SWITCH_ACTIVE_SERVICE", "gemini"),
		ActiveAccount: env("AGY_SWITCH_ACTIVE_ACCOUNT", "antigravity"),
		StoreService:  env("AGY_SWITCH_STORE_SERVICE", "agy-switch"),
		IndexPath:     env("AGY_SWITCH_INDEX", filepath.Join(home, ".config", "agy-switch", "profiles.json")),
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
}

// TimeLayout is the format of Profile.SavedAt and Profile.LastUsed (local time).
const TimeLayout = "2006-01-02 15:04"

func stamp() string { return time.Now().Format(TimeLayout) }

type index struct {
	Profiles map[string]Profile `json:"profiles"`
}

// Store performs account operations.
type Store struct {
	KC  Keychain
	Cfg Config
}

func New() *Store { return &Store{KC: SecurityCLI{}, Cfg: DefaultConfig()} }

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
	c, err := s.Active()
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, errors.New("agy is not signed in")
	}
	if err := s.KC.Set(s.Cfg.StoreService, c.Email, c.Raw); err != nil {
		return nil, err
	}
	idx, err := s.load()
	if err != nil {
		return nil, err
	}
	p := idx.Profiles[c.Email] // keep label and last-used
	p.AuthMethod, p.SavedAt = c.AuthMethod, stamp()
	idx.Profiles[c.Email] = p
	return c, s.dump(idx)
}

// Use makes the saved account email the active agy login.
func (s *Store) Use(email string) (*Credential, error) {
	if _, err := s.saved(email); err != nil {
		return nil, err
	}
	// Running agy sessions refresh tokens in place, so the active slot holds the
	// freshest copy of its account: snapshot it before overwriting.
	if cur, err := s.Active(); err != nil {
		return nil, err
	} else if cur != nil {
		if _, err := s.SaveActive(); err != nil {
			return nil, err
		}
	}
	target, err := s.saved(email)
	if err != nil {
		return nil, err
	}
	// Keychain first, then fallback files, so a client watching the files never
	// sees new files while the keychain still holds the old token.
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
	if err := s.SyncFileTargets(target); err != nil {
		return now, fmt.Errorf("keychain switched but fallback file not updated: %w", err)
	}
	if idx, err := s.load(); err == nil {
		p := idx.Profiles[email]
		p.LastUsed = stamp()
		idx.Profiles[email] = p
		_ = s.dump(idx) // metadata only; the switch itself already succeeded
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

// SetLabel sets a short display name for a saved account (empty clears it).
func (s *Store) SetLabel(email, label string) error {
	idx, err := s.load()
	if err != nil {
		return err
	}
	p, ok := idx.Profiles[email]
	if !ok {
		return fmt.Errorf("no saved account %s", email)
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
	if err := s.KC.Delete(s.Cfg.StoreService, email); err != nil {
		return err
	}
	idx, err := s.load()
	if err != nil {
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
