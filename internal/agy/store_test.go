//go:build darwin

package agy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Round-trips against the real login Keychain using throwaway service names.
// Never touches agy's real entry (gemini/antigravity).

const (
	tActive = "agy-switch-test-active"
	tStore  = "agy-switch-test-store"
	alice   = "alice@example.com"
	bob     = "bob@example.com"
)

func payload(email, tok string) []byte {
	b, _ := json.Marshal(map[string]any{
		"token": map[string]any{"access_token": tok, "token_type": "Bearer", "refresh_token": "r-" + tok,
			"expiry": "2026-12-02T00:00:00Z", "expires_in": 3599},
		"auth_method": "consumer", "id_token_email": email,
	})
	return b
}

func blob(email, tok string) string {
	return b64Prefix + base64.StdEncoding.EncodeToString(payload(email, tok))
}

func newTestStore(t *testing.T) (*Store, SecurityCLI) {
	kc := SecurityCLI{}
	dir := t.TempDir()
	s := &Store{KC: kc, Cfg: Config{
		ActiveService: tActive, ActiveAccount: "antigravity", StoreService: tStore,
		IndexPath:   filepath.Join(dir, "profiles.json"),
		FileTargets: []string{filepath.Join(dir, "cli-token"), filepath.Join(dir, "absent-token")},
	}}
	t.Cleanup(func() {
		kc.Delete(tActive, "antigravity")
		kc.Delete(tStore, alice)
		kc.Delete(tStore, bob)
	})
	return s, kc
}

func get(t *testing.T, kc SecurityCLI, svc, acct string) string {
	t.Helper()
	v, _, err := kc.Get(svc, acct)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSaveSwitchSnapshot(t *testing.T) {
	s, kc := newTestStore(t)
	must(t, os.WriteFile(s.Cfg.FileTargets[0], payload(alice, "a1"), 0o600))

	must(t, kc.Set(tActive, "antigravity", blob(alice, "a1")))
	_, err := s.SaveActive()
	must(t, err)
	must(t, kc.Set(tActive, "antigravity", blob(bob, "b1"))) // signed in as bob
	_, err = s.SaveActive()
	must(t, err)

	ps, err := s.Profiles()
	must(t, err)
	if len(ps) != 2 || ps[0].Email != alice || ps[1].Email != bob {
		t.Fatalf("profiles = %+v", ps)
	}

	must(t, kc.Set(tActive, "antigravity", blob(bob, "b2"))) // agy refreshed bob's token
	c, err := s.Use(alice)
	must(t, err)
	if c.Email != alice || get(t, kc, tActive, "antigravity") != blob(alice, "a1") {
		t.Fatal("active not alice")
	}
	if get(t, kc, tStore, bob) != blob(bob, "b2") {
		t.Fatal("bob's refreshed token was not snapshotted before switching")
	}
	if b, _ := os.ReadFile(s.Cfg.FileTargets[0]); string(b) != string(payload(alice, "a1")) {
		t.Fatal("existing fallback file not updated")
	}
	if _, err := os.Stat(s.Cfg.FileTargets[1]); !os.IsNotExist(err) {
		t.Fatal("absent fallback file must not be created")
	}

	_, err = s.Use(bob)
	must(t, err)
	if get(t, kc, tActive, "antigravity") != blob(bob, "b2") {
		t.Fatal("switch back did not restore bob's fresh token")
	}
}

func TestUseUnknownRemove(t *testing.T) {
	s, kc := newTestStore(t)
	if _, err := s.Use("nobody@example.com"); err == nil {
		t.Fatal("expected error for unknown account")
	}
	must(t, kc.Set(tActive, "antigravity", blob(alice, "a1")))
	_, err := s.SaveActive()
	must(t, err)
	if get(t, kc, tStore, alice) != blob(alice, "a1") {
		t.Fatal("save did not store credential")
	}
	must(t, s.Remove(alice))
	if ps, _ := s.Profiles(); len(ps) != 0 {
		t.Fatalf("profiles = %+v", ps)
	}
	if _, ok, _ := kc.Get(tStore, alice); ok {
		t.Fatal("keychain item not removed")
	}
}

func TestHealFileTargets(t *testing.T) {
	s, kc := newTestStore(t)
	must(t, kc.Set(tActive, "antigravity", blob(alice, "a1")))
	active, err := s.Active()
	must(t, err)

	// A running session rewrote the fallback file with the wrong identity.
	must(t, os.WriteFile(s.Cfg.FileTargets[0], payload(bob, "b9"), 0o600))
	healed, err := s.HealFileTargets(active)
	must(t, err)
	if len(healed) != 1 || healed[0] != s.Cfg.FileTargets[0] {
		t.Fatalf("healed = %v", healed)
	}
	if b, _ := os.ReadFile(s.Cfg.FileTargets[0]); string(b) != string(payload(alice, "a1")) {
		t.Fatal("stale fallback file not realigned with the keychain login")
	}
	if _, err := os.Stat(s.Cfg.FileTargets[1]); !os.IsNotExist(err) {
		t.Fatal("healing must not create absent fallback files")
	}

	// Already aligned: nothing to heal.
	healed, err = s.HealFileTargets(active)
	must(t, err)
	if len(healed) != 0 {
		t.Fatalf("healed = %v, want none", healed)
	}
}

func TestSavedVerify(t *testing.T) {
	s, kc := newTestStore(t)
	if s.Saved(alice) {
		t.Fatal("Saved must be false before anything is stored")
	}
	must(t, kc.Set(tActive, "antigravity", blob(alice, "a1")))
	_, err := s.SaveActive()
	must(t, err)
	if !s.Saved(alice) {
		t.Fatal("Saved must be true after SaveActive")
	}
	if s.Saved(bob) {
		t.Fatal("Saved must be false for an account never stored")
	}
}

func TestParsePlainJSON(t *testing.T) {
	c, err := ParseCredential(string(payload(alice, "x")))
	must(t, err)
	if c.Email != alice || c.Raw != blob(alice, "x") {
		t.Fatalf("got %+v", c)
	}
}

func TestLabelAndLastUsedSurviveResave(t *testing.T) {
	s, kc := newTestStore(t)
	must(t, kc.Set(tActive, "antigravity", blob(alice, "a1")))
	_, err := s.SaveActive()
	must(t, err)
	must(t, kc.Set(tActive, "antigravity", blob(bob, "b1")))
	_, err = s.SaveActive()
	must(t, err)
	must(t, s.SetLabel(alice, "work"))
	if err := s.SetLabel("nobody@example.com", "x"); err == nil {
		t.Fatal("labelling an unknown account must fail")
	}

	_, err = s.Use(alice) // re-saves bob, stamps alice's last use
	must(t, err)
	_, err = s.SaveActive() // re-save alice
	must(t, err)
	ps, err := s.Profiles()
	must(t, err)
	if ps[0].Label != "work" || ps[0].LastUsed == "" {
		t.Fatalf("alice = %+v; label/last-used lost on re-save", ps[0])
	}
	if ps[1].LastUsed != "" {
		t.Fatalf("bob = %+v; never switched to, last-used must be empty", ps[1])
	}
}

type memKeychain struct {
	items  map[string]string
	getErr error
}

func (m *memKeychain) key(svc, acct string) string { return svc + "\x00" + acct }

func (m *memKeychain) Get(svc, acct string) (string, bool, error) {
	if m.getErr != nil {
		return "", false, m.getErr
	}
	v, ok := m.items[m.key(svc, acct)]
	return v, ok, nil
}

func (m *memKeychain) Set(svc, acct, val string) error {
	if m.items == nil {
		m.items = map[string]string{}
	}
	m.items[m.key(svc, acct)] = val
	return nil
}

func (m *memKeychain) Delete(svc, acct string) error {
	delete(m.items, m.key(svc, acct))
	return nil
}

func newMemStore(t *testing.T) (*Store, *memKeychain) {
	t.Helper()
	dir := t.TempDir()
	kc := &memKeychain{items: map[string]string{}}
	s := &Store{
		KC: kc,
		Cfg: Config{
			ActiveService: "gemini",
			ActiveAccount: "antigravity",
			StoreService:  "agy-switch",
			IndexPath:     filepath.Join(dir, "profiles.json"),
			GeminiDir:     filepath.Join(dir, "gemini"),
			FileTargets:   []string{filepath.Join(dir, "cli-token"), filepath.Join(dir, "absent-token")},
		},
	}
	return s, kc
}

func TestDefaultConfigGeminiDir(t *testing.T) {
	custom := filepath.Join(t.TempDir(), "custom-gemini")
	t.Setenv("AGY_SWITCH_GEMINI_DIR", custom)
	cfg := DefaultConfig()
	if cfg.GeminiDir != custom {
		t.Fatalf("GeminiDir = %q, want %q", cfg.GeminiDir, custom)
	}
}

func TestProfileMetadataSurvivesMutationsAndHasNoReserve(t *testing.T) {
	if _, ok := reflect.TypeOf(Profile{}).FieldByName("Reserve"); ok {
		t.Fatal("Profile must not have a Reserve field")
	}
	if _, ok := reflect.TypeOf(&Store{}).MethodByName("SetReserve"); ok {
		t.Fatal("Store must not have a SetReserve method")
	}

	s, kc := newMemStore(t)
	must(t, kc.Set("gemini", "antigravity", blob(alice, "a1")))
	_, err := s.SaveActive()
	must(t, err)
	must(t, kc.Set("gemini", "antigravity", blob(bob, "b1")))
	_, err = s.SaveActive()
	must(t, err)

	// Legacy "reserve": true in on-disk JSON is ignored and dropped on next write.
	rawLegacy := `{"profiles":{"` + alice + `":{"label":"team","reserve":true,"auth_method":"consumer","saved_at":"2026-12-18 10:00"},"bob@example.com":{"auth_method":"consumer","saved_at":"2026-12-18 10:00"}}}`
	must(t, os.WriteFile(s.Cfg.IndexPath, []byte(rawLegacy), 0o600))

	s.UsageCmd = func(_ context.Context) ([]byte, error) {
		return usageJSON(0.8, time.Now().Add(time.Hour)), nil
	}
	_, err = s.Use(alice)
	must(t, err)
	_, _, err = s.RefreshUsage()
	must(t, err)
	_, err = s.SaveActive()
	must(t, err)

	ps, err := s.Profiles()
	must(t, err)
	if ps[0].Label != "team" || ps[0].LastUsed == "" || ps[0].Usage == nil {
		t.Fatalf("alice = %+v; want Label=team, LastUsed, and Usage preserved", ps[0])
	}
	onDisk, err := os.ReadFile(s.Cfg.IndexPath)
	must(t, err)
	if strings.Contains(string(onDisk), "reserve") {
		t.Fatalf("index JSON still contains reserve field:\n%s", onDisk)
	}
}

func TestActiveMatches(t *testing.T) {
	s, kc := newMemStore(t)

	// Signed out -> false, nil.
	ok, err := s.ActiveMatches(alice)
	must(t, err)
	if ok {
		t.Fatal("signed-out store must not match")
	}

	// Keychain matches (case-insensitive) and no fallback files exist -> true.
	must(t, kc.Set("gemini", "antigravity", blob(alice, "a1")))
	ok, err = s.ActiveMatches("ALICE@EXAMPLE.COM")
	must(t, err)
	if !ok {
		t.Fatal("expected case-insensitive match when no fallback files exist")
	}

	// Different requested email -> false.
	ok, err = s.ActiveMatches(bob)
	must(t, err)
	if ok {
		t.Fatal("expected mismatch for bob")
	}

	// Existing fallback file with different account -> false.
	must(t, os.WriteFile(s.Cfg.FileTargets[0], payload(bob, "b1"), 0o600))
	ok, err = s.ActiveMatches(alice)
	must(t, err)
	if ok {
		t.Fatal("divergent fallback file must make ActiveMatches false")
	}

	// Existing fallback file aligned -> true.
	must(t, os.WriteFile(s.Cfg.FileTargets[0], payload(alice, "a1"), 0o600))
	ok, err = s.ActiveMatches("Alice@Example.com")
	must(t, err)
	if !ok {
		t.Fatal("aligned keychain and fallback file must match")
	}

	// Keychain error -> false, err.
	kc.getErr = errors.New("keychain locked")
	ok, err = s.ActiveMatches(alice)
	if err == nil || ok {
		t.Fatalf("got (%v, %v), want (false, error)", ok, err)
	}
}
