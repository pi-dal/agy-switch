package agy

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type memKC struct {
	mu    sync.Mutex
	items map[string]string
}

func (m *memKC) key(svc, acct string) string { return svc + "\x00" + acct }

func (m *memKC) Get(svc, acct string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.items[m.key(svc, acct)]
	return v, ok, nil
}

func (m *memKC) Set(svc, acct, val string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.items == nil {
		m.items = map[string]string{}
	}
	m.items[m.key(svc, acct)] = val
	return nil
}

func (m *memKC) Delete(svc, acct string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, m.key(svc, acct))
	return nil
}

func makeRawCred(t *testing.T, email, tok string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"token":          map[string]any{"access_token": tok, "expiry": "2030-01-01T00:00:00Z"},
		"auth_method":    "consumer",
		"id_token_email": email,
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseCredential(string(b))
	if err != nil {
		t.Fatal(err)
	}
	return c.Raw
}

func newSignInTestStore(t *testing.T) (*Store, *memKC, string) {
	t.Helper()
	dir := t.TempDir()
	fallback := filepath.Join(dir, "antigravity-oauth-token")
	if err := os.WriteFile(fallback, []byte(`{"id_token_email":"seed@example.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	kc := &memKC{items: map[string]string{}}
	s := &Store{
		KC: kc,
		Cfg: Config{
			ActiveService: "gemini",
			ActiveAccount: "antigravity",
			StoreService:  "agy-switch",
			IndexPath:     filepath.Join(dir, "profiles.json"),
			GeminiDir:     filepath.Join(dir, "gemini"),
			FileTargets:   []string{fallback},
		},
	}
	return s, kc, fallback
}

func writeFakeAgy(t *testing.T, dir, callsFile string) (string, func(string) (string, error)) {
	t.Helper()
	bin := filepath.Join(dir, "agy")
	script := "#!/bin/sh\n" +
		"echo \"$*\" >> " + ShellQuote([]string{callsFile}) + "\n" +
		"if [ \"$1\" = \"logout\" ]; then\n" +
		"  rm -f " + ShellQuote([]string{filepath.Join(dir, "slot")}) + "\n" +
		"  exit 0\n" +
		"fi\n" +
		"if [ -n \"${FAKE_AGY_EXIT:-}\" ] && [ \"$FAKE_AGY_EXIT\" != \"0\" ]; then\n" +
		"  exit \"$FAKE_AGY_EXIT\"\n" +
		"fi\n" +
		"printf '%s' \"${FAKE_AGY_EMAIL:-}\" > " + ShellQuote([]string{filepath.Join(dir, "slot")}) + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, func(name string) (string, error) {
		return bin, nil
	}
}

func TestSignInArchivesPreviousAndSavesNewAccount(t *testing.T) {
	s, kc, fallback := newSignInTestStore(t)
	dir := t.TempDir()
	callsFile := filepath.Join(dir, "calls.txt")
	_, lookPath := writeFakeAgy(t, dir, callsFile)

	// Start signed in as alice (not yet saved in store).
	if err := kc.Set("gemini", "antigravity", makeRawCred(t, "alice@example.com", "tok-alice")); err != nil {
		t.Fatal(err)
	}

	cmd, err := s.PrepareSignIn(lookPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.PrevEmail != "alice@example.com" || !cmd.Logout || !cmd.NoBrowser {
		t.Fatalf("unexpected SignInCommand: %+v", cmd)
	}
	if !s.Saved("alice@example.com") {
		t.Fatal("expected PrepareSignIn to archive alice@example.com before logout")
	}

	t.Setenv("FAKE_AGY_EMAIL", "carol@example.com")
	var out, errBuf bytes.Buffer
	cmd.SetStdout(&out)
	cmd.SetStderr(&errBuf)
	runErr := cmd.Run()
	if runErr != nil {
		t.Fatalf("SignInCommand.Run() error: %v", runErr)
	}
	// Simulate agy login writing the new credential to Keychain.
	if err := kc.Set("gemini", "antigravity", makeRawCred(t, "carol@example.com", "tok-carol")); err != nil {
		t.Fatal(err)
	}

	res, err := s.CompleteSignIn(cmd.PrevEmail, nil)
	if err != nil {
		t.Fatalf("CompleteSignIn error: %v", err)
	}
	if res.Outcome != SignInAdded || res.Email != "carol@example.com" || res.PrevEmail != "alice@example.com" {
		t.Fatalf("unexpected SignInResult: %+v", res)
	}
	if !s.Saved("carol@example.com") || !s.Saved("alice@example.com") {
		t.Fatal("expected both alice and carol to be saved in store")
	}
	fbBytes, err := os.ReadFile(fallback)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fbBytes), "carol@example.com") {
		t.Fatalf("expected fallback token file synced to carol, got: %s", string(fbBytes))
	}
	calls, err := os.ReadFile(callsFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(calls)); got != "logout\nlogin --no-browser" {
		t.Fatalf("agy calls = %q, want %q", got, "logout\nlogin --no-browser")
	}
}

func TestSignInCancelAndErrorRestorePreviousAccount(t *testing.T) {
	s, kc, fallback := newSignInTestStore(t)
	dir := t.TempDir()
	callsFile := filepath.Join(dir, "calls.txt")
	_, lookPath := writeFakeAgy(t, dir, callsFile)

	if err := kc.Set("gemini", "antigravity", makeRawCred(t, "alice@example.com", "tok-alice")); err != nil {
		t.Fatal(err)
	}

	// 1. User cancels with Ctrl+C (exit 130) after logout clears Keychain.
	cmd, err := s.PrepareSignIn(lookPath, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_AGY_EXIT", "130")
	var errBuf bytes.Buffer
	cmd.SetStderr(&errBuf)
	runErr := cmd.Run()
	_ = kc.Delete("gemini", "antigravity") // simulate agy logout clearing active slot

	res, err := s.CompleteSignIn(cmd.PrevEmail, runErr)
	if err != nil {
		t.Fatalf("expected nil error on interrupt cancel, got: %v", err)
	}
	if res.Outcome != SignInCancelled || res.Email != "alice@example.com" {
		t.Fatalf("unexpected cancel result: %+v", res)
	}
	active, err := s.Active()
	if err != nil || active == nil || active.Email != "alice@example.com" {
		t.Fatalf("expected alice@example.com restored to active Keychain, got %v (err=%v)", active, err)
	}
	fbBytes, _ := os.ReadFile(fallback)
	if !strings.Contains(string(fbBytes), "alice@example.com") {
		t.Fatalf("expected fallback token restored to alice, got: %s", string(fbBytes))
	}

	// 2. Non-interrupt failure (exit 1) also restores alice and reports error.
	t.Setenv("FAKE_AGY_EXIT", "1")
	runErr = cmd.Run()
	_ = kc.Delete("gemini", "antigravity")

	res, err = s.CompleteSignIn(cmd.PrevEmail, runErr)
	if err == nil || !strings.Contains(err.Error(), "restored alice@example.com") {
		t.Fatalf("expected error mentioning restored alice@example.com, got res=%+v err=%v", res, err)
	}
	active, _ = s.Active()
	if active == nil || active.Email != "alice@example.com" {
		t.Fatalf("expected alice@example.com restored after failure, got %v", active)
	}
}
