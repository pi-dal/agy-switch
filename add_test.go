package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/pi-dal/agy-switch/internal/agy"
	"github.com/pi-dal/agy-switch/internal/sessions"
)

type addMemKC struct {
	mu    sync.Mutex
	items map[string]string
}

func (m *addMemKC) key(svc, acct string) string { return svc + "\x00" + acct }

func (m *addMemKC) Get(svc, acct string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.items[m.key(svc, acct)]
	return v, ok, nil
}

func (m *addMemKC) Set(svc, acct, val string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.items == nil {
		m.items = map[string]string{}
	}
	m.items[m.key(svc, acct)] = val
	return nil
}

func (m *addMemKC) Delete(svc, acct string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, m.key(svc, acct))
	return nil
}

func makeAddCred(t *testing.T, email, tok string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"token":          map[string]any{"access_token": tok, "expiry": "2030-01-01T00:00:00Z"},
		"auth_method":    "consumer",
		"id_token_email": email,
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := agy.ParseCredential(string(b))
	if err != nil {
		t.Fatal(err)
	}
	return c.Raw
}

func TestCLIAddAccount(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HERDR_BIN_PATH", filepath.Join(dir, "no-herdr"))

	kc := &addMemKC{items: map[string]string{}}
	slotFile := filepath.Join(dir, "active_slot.txt")
	fileKC := &fileSlotKC{inner: kc, slotFile: slotFile, t: t}
	store := &agy.Store{
		KC: fileKC,
		Cfg: agy.Config{
			ActiveService: "gemini",
			ActiveAccount: "antigravity",
			StoreService:  "agy-switch",
			IndexPath:     filepath.Join(dir, "profiles.json"),
			GeminiDir:     filepath.Join(dir, "gemini"),
			FileTargets:   []string{filepath.Join(dir, "cli-token")},
		},
	}
	if err := fileKC.Set("gemini", "antigravity", makeAddCred(t, "alice@example.com", "tok-alice")); err != nil {
		t.Fatal(err)
	}

	callsFile := filepath.Join(dir, "agy_calls.txt")
	modeFile := filepath.Join(dir, "mode.txt")
	fakeAgy := filepath.Join(dir, "agy")
	scriptWithSlot := "#!/bin/sh\n" +
		"echo \"$*\" >> " + agy.ShellQuote([]string{callsFile}) + "\n" +
		"if [ \"$1\" = \"logout\" ]; then\n" +
		"  rm -f " + agy.ShellQuote([]string{slotFile}) + "\n" +
		"  exit 0\n" +
		"fi\n" +
		"if [ \"$1\" = \"login\" ]; then\n" +
		"  if [ -f " + agy.ShellQuote([]string{modeFile}) + " ]; then\n" +
		"    code=$(cat " + agy.ShellQuote([]string{modeFile}) + ")\n" +
		"    if [ \"$code\" != \"0\" ]; then exit \"$code\"; fi\n" +
		"  fi\n" +
		"  printf '%s' \"${TEST_LOGIN_EMAIL}\" > " + agy.ShellQuote([]string{slotFile}) + "\n" +
		"  exit 0\n" +
		"fi\n"
	if err := os.WriteFile(fakeAgy, []byte(scriptWithSlot), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Successful `agy-switch add --no-browser` archives alice, signs in carol, and saves carol.
	t.Setenv("TEST_LOGIN_EMAIL", "carol@example.com")
	var out, errOut bytes.Buffer
	app := &cli{
		store:    store,
		syncer:   &sessions.Syncer{Store: store},
		lookPath: func(string) (string, error) { return fakeAgy, nil },
		stdout:   &out,
		stderr:   &errOut,
	}
	if err := app.run([]string{"add", "--no-browser"}, false); err != nil {
		t.Fatalf("cli add failed: %v (stderr=%s)", err, errOut.String())
	}
	if !strings.Contains(out.String(), "added carol@example.com") {
		t.Fatalf("stdout = %q, want 'added carol@example.com'", out.String())
	}
	if !store.Saved("alice@example.com") || !store.Saved("carol@example.com") {
		t.Fatal("expected both alice and carol saved")
	}

	// 2. Cancelled `agy-switch add` (exit 130) restores carol and returns nonzero error.
	if err := os.WriteFile(modeFile, []byte("130"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	err := app.run([]string{"add"}, false)
	if err == nil || !strings.Contains(err.Error(), "sign-in cancelled; restored carol@example.com") {
		t.Fatalf("expected cancelled error restoring carol, got: %v", err)
	}
	active, aErr := store.Active()
	if aErr != nil || active == nil || active.Email != "carol@example.com" {
		t.Fatalf("active after cancel = %v (err=%v), want carol@example.com", active, aErr)
	}
}

type fileSlotKC struct {
	inner    *addMemKC
	slotFile string
	t        *testing.T
}

func (f *fileSlotKC) Get(svc, acct string) (string, bool, error) {
	if svc == "gemini" && acct == "antigravity" {
		b, err := os.ReadFile(f.slotFile)
		if os.IsNotExist(err) {
			return "", false, nil
		}
		if err != nil {
			return "", false, err
		}
		email := strings.TrimSpace(string(b))
		if email == "" {
			return "", false, nil
		}
		return makeAddCred(f.t, email, "tok-"+email), true, nil
	}
	return f.inner.Get(svc, acct)
}

func (f *fileSlotKC) Set(svc, acct, val string) error {
	if svc == "gemini" && acct == "antigravity" {
		c, err := agy.ParseCredential(val)
		if err != nil {
			return err
		}
		return os.WriteFile(f.slotFile, []byte(c.Email), 0o600)
	}
	return f.inner.Set(svc, acct, val)
}

func (f *fileSlotKC) Delete(svc, acct string) error {
	if svc == "gemini" && acct == "antigravity" {
		_ = os.Remove(f.slotFile)
		return nil
	}
	return f.inner.Delete(svc, acct)
}
