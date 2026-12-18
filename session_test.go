package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pi-dal/agy-switch/internal/agy"
	"github.com/pi-dal/agy-switch/internal/herdr"
	"github.com/pi-dal/agy-switch/internal/sessions"
)

const (
	testAlice   = "alice@example.com"
	testBob     = "bob@example.com"
	testCharlie = "charlie@example.com"
)

// memKeychain is a concurrency-safe in-memory agy.Keychain so tests never touch
// the real macOS login Keychain.
type memKeychain struct {
	mu     sync.Mutex
	items  map[string]string
	getErr error
	setErr error
}

func newMemKeychain() *memKeychain {
	return &memKeychain{items: make(map[string]string)}
}

func (m *memKeychain) key(svc, acct string) string {
	return svc + "\x00" + acct
}

func (m *memKeychain) Get(svc, acct string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getErr != nil {
		return "", false, m.getErr
	}
	v, ok := m.items[m.key(svc, acct)]
	return v, ok, nil
}

func (m *memKeychain) Set(svc, acct, val string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.setErr != nil {
		return m.setErr
	}
	if m.items == nil {
		m.items = make(map[string]string)
	}
	m.items[m.key(svc, acct)] = val
	return nil
}

func (m *memKeychain) Delete(svc, acct string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, m.key(svc, acct))
	return nil
}

// fileKeychain is a flock-synchronized file-backed agy.Keychain for multi-process
// tests (e.g. a real child supervisor process receiving SIGUSR1 from `agy-switch use`).
type fileKeychain struct {
	path string
}

func (f *fileKeychain) withLock(fn func(items map[string]string) error) error {
	lf, err := os.OpenFile(f.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) }()

	items := map[string]string{}
	if b, err := os.ReadFile(f.path); err == nil && len(b) > 0 {
		if err := json.Unmarshal(b, &items); err != nil {
			return err
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if items == nil {
		items = map[string]string{}
	}
	if err := fn(items); err != nil {
		return err
	}
	out, err := json.Marshal(items)
	if err != nil {
		return err
	}
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, f.path)
}

func (f *fileKeychain) key(svc, acct string) string {
	return svc + "|" + acct
}

func (f *fileKeychain) Get(svc, acct string) (string, bool, error) {
	var (
		val string
		ok  bool
	)
	lf, err := os.OpenFile(f.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", false, err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_SH); err != nil {
		return "", false, err
	}
	defer func() { _ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) }()

	b, err := os.ReadFile(f.path)
	if errors.Is(err, os.ErrNotExist) || len(b) == 0 {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	var items map[string]string
	if err := json.Unmarshal(b, &items); err != nil {
		return "", false, err
	}
	val, ok = items[f.key(svc, acct)]
	return val, ok, nil
}

func (f *fileKeychain) Set(svc, acct, val string) error {
	return f.withLock(func(items map[string]string) error {
		items[f.key(svc, acct)] = val
		return nil
	})
}

func (f *fileKeychain) Delete(svc, acct string) error {
	return f.withLock(func(items map[string]string) error {
		delete(items, f.key(svc, acct))
		return nil
	})
}

func testCredPayload(email, tok string) []byte {
	b, err := json.Marshal(map[string]any{
		"token": map[string]any{
			"access_token":  tok,
			"token_type":    "Bearer",
			"refresh_token": "r-" + tok,
			"expiry":        "2027-01-01T00:00:00Z",
			"expires_in":    3600,
		},
		"auth_method":    "consumer",
		"id_token_email": email,
	})
	if err != nil {
		panic(err)
	}
	return b
}

func testCredBlob(email, tok string) string {
	return "go-keyring-base64:" + base64.StdEncoding.EncodeToString(testCredPayload(email, tok))
}

type testEnv struct {
	dir     string
	kc      *memKeychain
	store   *agy.Store
	syncer  *sessions.Syncer
	session sessionOptions
	stdout  bytes.Buffer
	stderr  bytes.Buffer
}

func newIsolatedSyncer(s *agy.Store) *sessions.Syncer {
	return &sessions.Syncer{
		Store: s,
		NewHerdr: func() (*herdr.Client, error) {
			return nil, errors.New("herdr disabled in isolated test env")
		},
		SpawnBackground: func(email string) error {
			return nil
		},
		Ancestors: func() map[int]bool {
			return map[int]bool{}
		},
	}
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	geminiDir := filepath.Join(dir, ".gemini")
	if err := os.MkdirAll(filepath.Join(geminiDir, "antigravity-cli", "presence"), 0o700); err != nil {
		t.Fatalf("mkdir presence: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(geminiDir, "antigravity-cli", "cache"), 0o700); err != nil {
		t.Fatalf("mkdir cache: %v", err)
	}
	kc := newMemKeychain()
	s := &agy.Store{
		KC: kc,
		Cfg: agy.Config{
			ActiveService: "gemini",
			ActiveAccount: "antigravity",
			StoreService:  "agy-switch",
			IndexPath:     filepath.Join(dir, "profiles.json"),
			GeminiDir:     geminiDir,
			FileTargets: []string{
				filepath.Join(geminiDir, "antigravity-cli", "antigravity-oauth-token"),
				filepath.Join(geminiDir, "jetski-standalone-oauth-token"),
			},
		},
	}
	return &testEnv{
		dir:    dir,
		kc:     kc,
		store:  s,
		syncer: newIsolatedSyncer(s),
	}
}

func (e *testEnv) saveAccount(t *testing.T, email, tok, label string) {
	t.Helper()
	if err := e.store.KC.Set(e.store.Cfg.ActiveService, e.store.Cfg.ActiveAccount, testCredBlob(email, tok)); err != nil {
		t.Fatalf("seed active %s: %v", email, err)
	}
	if _, err := e.store.SaveActive(); err != nil {
		t.Fatalf("SaveActive %s: %v", email, err)
	}
	if label != "" {
		if err := e.store.SetLabel(email, label); err != nil {
			t.Fatalf("SetLabel %s=%q: %v", email, label, err)
		}
	}
}

func (e *testEnv) execCLI(rawArgs ...string) (string, string, error) {
	e.stdout.Reset()
	e.stderr.Reset()
	args, asJSON := accountFlags(rawArgs)
	app := &cli{
		store:   e.store,
		syncer:  e.syncer,
		stdout:  &e.stdout,
		stderr:  &e.stderr,
		session: e.session,
	}
	err := app.run(args, asJSON)
	return e.stdout.String(), e.stderr.String(), err
}

func TestAccountFlagsAndListFormatting(t *testing.T) {
	tests := []struct {
		name     string
		in       []string
		wantRest []string
		wantJSON bool
	}{
		{
			name:     "use menubar invocation consumes --json and preserves -- separator before literal email",
			in:       []string{"use", "--json", "--exact", "--", testBob},
			wantRest: []string{"use", "--exact", "--", testBob},
			wantJSON: true,
		},
		{
			name:     "use consumes --json after selector and preserves --no-restart",
			in:       []string{"use", "--no-restart", "work", "--json"},
			wantRest: []string{"use", "--no-restart", "work"},
			wantJSON: true,
		},
		{
			name:     "use does not consume --json after -- literal separator",
			in:       []string{"use", "--", "--json"},
			wantRest: []string{"use", "--", "--json"},
			wantJSON: false,
		},
		{
			name:     "rm consumes --json and strips -- separator",
			in:       []string{"rm", "--json", "--exact", "--", testBob},
			wantRest: []string{"rm", "--exact", testBob},
			wantJSON: true,
		},
		{
			name:     "resume does not consume --json because session args belong to agy",
			in:       []string{"resume", "--json"},
			wantRest: []string{"resume", "--json"},
			wantJSON: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotRest, gotJSON := accountFlags(tc.in)
			if gotJSON != tc.wantJSON || !reflect.DeepEqual(gotRest, tc.wantRest) {
				t.Fatalf("accountFlags(%v) = (%v, %v), want (%v, %v)", tc.in, gotRest, gotJSON, tc.wantRest, tc.wantJSON)
			}
		})
	}

	env := newTestEnv(t)
	env.saveAccount(t, testAlice, "tok-a", "work")
	env.saveAccount(t, testBob, "tok-b", "")

	listText, _, err := env.execCLI("list")
	if err != nil {
		t.Fatalf("list error: %v", err)
	}
	if !strings.Contains(listText, "  1  alice@example.com\twork\tlast used ") {
		t.Fatalf("unexpected alice row in list:\n%s", listText)
	}
	if !strings.Contains(listText, "* 2  bob@example.com\t\tlast used ") {
		t.Fatalf("unexpected bob row in list:\n%s", listText)
	}
	if strings.Contains(listText, "[reserve]") {
		t.Fatalf("list output still contains [reserve]:\n%s", listText)
	}

	for _, removed := range [][]string{
		{"reserve", testAlice},
		{"handoff", testAlice},
		{"herdr-config"},
	} {
		if _, _, err := env.execCLI(removed...); !errors.Is(err, invalidArgs) {
			t.Fatalf("execCLI(%v) err = %v, want invalidArgs", removed, err)
		}
	}
}

type fakeAgyLaunch struct {
	PID           int      `json:"pid"`
	Args          []string `json:"args"`
	ObservedEmail string   `json:"observed_email"`
	ConvID        string   `json:"conv_id"`
	RestartFile   string   `json:"restart_file"`
}

// TestFakeAgyHelper runs as a real child process when invoked via the fake `agy`
// wrapper script in t.TempDir(). It acquires a real BSD flock on PresenceDir/<conv>.lock,
// records its startup args and observed credential file email, and responds to SIGTERM
// or configured exit modes.
func TestFakeAgyHelper(t *testing.T) {
	if os.Getenv("AGY_TEST_FAKE_CHILD") != "1" {
		return
	}
	var args []string
	for i, a := range os.Args {
		if a == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	stateDir := os.Getenv("AGY_TEST_STATE_DIR")
	geminiDir := os.Getenv("AGY_TEST_GEMINI_DIR")

	convID := os.Getenv("AGY_TEST_DEFAULT_CONV")
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "--conversation=") {
			convID = strings.TrimPrefix(a, "--conversation=")
		} else if a == "--conversation" && i+1 < len(args) {
			convID = args[i+1]
			i++
		} else if strings.HasPrefix(a, "--resume=") {
			convID = strings.TrimPrefix(a, "--resume=")
		} else if (a == "-r" || a == "--resume") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			convID = args[i+1]
			i++
		}
	}
	if forced := os.Getenv("AGY_TEST_FORCE_LOCK_CONV"); forced != "" {
		convID = forced
	}

	var lockFile *os.File
	if convID != "" && geminiDir != "" {
		lockPath := filepath.Join(geminiDir, "antigravity-cli", "presence", convID+".lock")
		_ = os.MkdirAll(filepath.Dir(lockPath), 0o700)
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err == nil {
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
				lockFile = f
			} else {
				_ = f.Close()
			}
		}
	}
	releaseLock := func() {
		if lockFile != nil {
			_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
			_ = lockFile.Close()
			lockFile = nil
		}
	}
	defer releaseLock()

	obsEmail := ""
	if geminiDir != "" {
		tokPath := filepath.Join(geminiDir, "antigravity-cli", "antigravity-oauth-token")
		if raw, err := os.ReadFile(tokPath); err == nil {
			if cred, err := agy.ParseCredential(string(raw)); err == nil {
				obsEmail = cred.Email
			}
		}
	}

	rec := fakeAgyLaunch{
		PID:           os.Getpid(),
		Args:          args,
		ObservedEmail: obsEmail,
		ConvID:        convID,
		RestartFile:   os.Getenv("AGY_SWITCH_RESTART_FILE"),
	}
	if stateDir != "" {
		line, _ := json.Marshal(rec)
		f, err := os.OpenFile(filepath.Join(stateDir, "launches.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
		_ = os.WriteFile(filepath.Join(stateDir, fmt.Sprintf("ready.%d", os.Getpid())), []byte("1"), 0o600)
	}

	mode := os.Getenv("AGY_TEST_MODE")
	if stateDir != "" {
		if b, err := os.ReadFile(filepath.Join(stateDir, "next_mode")); err == nil {
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			if len(lines) > 0 && lines[0] != "" {
				mode = strings.TrimSpace(lines[0])
				rest := strings.Join(lines[1:], "\n")
				_ = os.WriteFile(filepath.Join(stateDir, "next_mode"), []byte(rest), 0o600)
			}
		}
	}

	if strings.HasPrefix(mode, "queue-restart:") {
		target := strings.TrimPrefix(mode, "queue-restart:")
		rf := os.Getenv("AGY_SWITCH_RESTART_FILE")
		if rf != "" && convID != "" {
			b, _ := json.Marshal(restartRequest{Email: target, Conversation: convID})
			_ = os.WriteFile(rf, b, 0o600)
		}
		mode = "exit0"
	}

	switch mode {
	case "exit0":
		time.Sleep(80 * time.Millisecond)
		releaseLock()
		os.Exit(0)
	case "exit1":
		time.Sleep(30 * time.Millisecond)
		releaseLock()
		os.Exit(1)
	case "exit130":
		time.Sleep(80 * time.Millisecond)
		releaseLock()
		os.Exit(130)
	case "sigint":
		time.Sleep(80 * time.Millisecond)
		releaseLock()
		signal.Reset(syscall.SIGINT)
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		time.Sleep(time.Second)
	default: // "hold": stay alive holding flock until SIGTERM
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
		<-sigs
		releaseLock()
		os.Exit(0)
	}
}

// TestSupervisorHelper runs a real supervised `agy-switch` session in a child OS
// process sharing a fileKeychain with the parent test so real SIGUSR1 signals
// delivered by `agy-switch use` can be verified end-to-end.
func TestSupervisorHelper(t *testing.T) {
	if os.Getenv("AGY_TEST_SUPERVISOR_CHILD") != "1" {
		return
	}
	var childArgs []string
	for i, a := range os.Args {
		if a == "--" {
			childArgs = os.Args[i+1:]
			break
		}
	}
	kcPath := os.Getenv("AGY_TEST_KC_PATH")
	indexPath := os.Getenv("AGY_TEST_INDEX_PATH")
	geminiDir := os.Getenv("AGY_TEST_GEMINI_DIR")
	workDir := os.Getenv("AGY_TEST_WORKDIR")

	s := &agy.Store{
		KC: &fileKeychain{path: kcPath},
		Cfg: agy.Config{
			ActiveService: "gemini",
			ActiveAccount: "antigravity",
			StoreService:  "agy-switch",
			IndexPath:     indexPath,
			GeminiDir:     geminiDir,
			FileTargets: []string{
				filepath.Join(geminiDir, "antigravity-cli", "antigravity-oauth-token"),
				filepath.Join(geminiDir, "jetski-standalone-oauth-token"),
			},
		},
		UsageCmd: func(ctx context.Context) ([]byte, error) {
			return usageJSONResponse(0.90), nil
		},
	}
	app := &cli{
		store:   s,
		syncer:  newIsolatedSyncer(s),
		stdout:  os.Stdout,
		stderr:  os.Stderr,
		session: fastSessionOpts(workDir),
	}
	args, asJSON := accountFlags(childArgs)
	if err := app.run(args, asJSON); err != nil {
		fmt.Fprintln(os.Stderr, "supervisor helper error:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

type fakeRig struct {
	t        *testing.T
	env      *testEnv
	binDir   string
	stateDir string
	herdrDir string
	agyBin   string
	herdrBin string
	argsLog  string
	mu       sync.Mutex
	spawned  []*exec.Cmd
}

func newFakeRig(t *testing.T, env *testEnv) *fakeRig {
	t.Helper()
	// Ensure fallback token file exists so Use() syncs it and fake agy can observe active email.
	if err := os.MkdirAll(filepath.Dir(env.store.Cfg.FileTargets[0]), 0o700); err != nil {
		t.Fatalf("mkdir token dir: %v", err)
	}
	if active, _ := env.store.Active(); active != nil {
		if err := os.WriteFile(env.store.Cfg.FileTargets[0], active.JSON, 0o600); err != nil {
			t.Fatalf("seed fallback token: %v", err)
		}
	}

	base := t.TempDir()
	binDir := filepath.Join(base, "bin")
	stateDir := filepath.Join(base, "agy-state")
	herdrDir := filepath.Join(base, "herdr-state")
	for _, d := range []string{binDir, stateDir, herdrDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	testBin, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	agyBin := filepath.Join(binDir, "agy")
	agyScript := fmt.Sprintf(`#!/bin/sh
export AGY_TEST_FAKE_CHILD=1
export AGY_TEST_STATE_DIR=%q
export AGY_TEST_GEMINI_DIR=%q
exec %q -test.run=^TestFakeAgyHelper$ -- "$@"
`, stateDir, env.store.Cfg.GeminiDir, testBin)
	if err := os.WriteFile(agyBin, []byte(agyScript), 0o755); err != nil {
		t.Fatalf("write fake agy: %v", err)
	}

	herdrBin := filepath.Join(binDir, "herdr")
	argsLog := filepath.Join(herdrDir, "calls.log")
	herdrScript := fmt.Sprintf(`#!/bin/sh
set -eu
HDIR=%q
LOG=%q
PATH=%q:"$PATH"
export PATH

{
  first=1
  for a in "$@"; do
    if [ "$first" -eq 1 ]; then
      printf '%%s' "$a"
      first=0
    else
      printf '\t%%s' "$a"
    fi
  done
  printf '\n'
} >> "$LOG"

sub="${1:-} ${2:-}"
case "$sub" in
  "pane list")
    cat "$HDIR/list.json"
    ;;
  "pane get")
    id="${3:-}"
    safe=$(printf '%%s' "$id" | tr ':' '_')
    cat "$HDIR/get_${safe}.json"
    ;;
  "pane process-info")
    id="${4:-}"
    safe=$(printf '%%s' "$id" | tr ':' '_')
    pid=""
    if [ -f "$HDIR/pid_${safe}" ]; then
      pid=$(cat "$HDIR/pid_${safe}")
    fi
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
      argv_json='["agy"]'
      if [ -f "$HDIR/argv_${safe}.json" ]; then
        argv_json=$(cat "$HDIR/argv_${safe}.json")
      fi
      cwd_val=""
      if [ -f "$HDIR/cwd_${safe}" ]; then
        cwd_val=$(cat "$HDIR/cwd_${safe}")
      fi
      printf '{"result":{"process_info":{"pane_id":"%%s","shell_pid":100,"foreground_process_group_id":%%s,"foreground_processes":[{"pid":%%s,"name":"agy","argv0":%q,"argv":%%s,"cwd":"%%s"}]}}}\n' \
        "$id" "$pid" "$pid" "$argv_json" "$cwd_val"
    else
      printf '{"result":{"process_info":{"pane_id":"%%s","shell_pid":100,"foreground_process_group_id":100,"foreground_processes":[]}}}\n' "$id"
    fi
    ;;
  "agent wait")
    id="${3:-}"
    safe=$(printf '%%s' "$id" | tr ':' '_')
    if [ -f "$HDIR/idle_get_${safe}.json" ]; then
      cp "$HDIR/idle_get_${safe}.json" "$HDIR/get_${safe}.json.tmp.$$"
      mv "$HDIR/get_${safe}.json.tmp.$$" "$HDIR/get_${safe}.json"
    fi
    printf '{"result":{"status":"idle"}}\n'
    ;;
  "pane run")
    id="${3:-}"
    cmd="${4:-}"
    safe=$(printf '%%s' "$id" | tr ':' '_')
    printf '%%s\n' "$cmd" >> "$HDIR/runs_${safe}.log"
    run_cwd="."
    if [ -f "$HDIR/cwd_${safe}" ]; then
      run_cwd=$(cat "$HDIR/cwd_${safe}")
    fi
    (
      cd "$run_cwd"
      export AGY_TEST_MODE=hold
      nohup /bin/sh -c "exec $cmd" >/dev/null 2>&1 &
      newpid=$!
      printf '%%s' "$newpid" > "$HDIR/pid_${safe}.tmp.$$"
      mv "$HDIR/pid_${safe}.tmp.$$" "$HDIR/pid_${safe}"
    )
    printf '["agy"]' > "$HDIR/argv_${safe}.json.tmp.$$"
    mv "$HDIR/argv_${safe}.json.tmp.$$" "$HDIR/argv_${safe}.json"
    printf '{"result":{"ok":true}}\n'
    ;;
  *)
    printf 'unexpected herdr args: %%s\n' "$*" >&2
    exit 2
    ;;
esac
`, herdrDir, argsLog, binDir, agyBin)
	if err := os.WriteFile(herdrBin, []byte(herdrScript), 0o755); err != nil {
		t.Fatalf("write fake herdr: %v", err)
	}

	rig := &fakeRig{
		t:        t,
		env:      env,
		binDir:   binDir,
		stateDir: stateDir,
		herdrDir: herdrDir,
		agyBin:   agyBin,
		herdrBin: herdrBin,
		argsLog:  argsLog,
	}

	t.Cleanup(func() {
		rig.killAll()
	})
	return rig
}

func (r *fakeRig) killAll() {
	r.mu.Lock()
	cmds := append([]*exec.Cmd(nil), r.spawned...)
	r.mu.Unlock()
	for _, c := range cmds {
		if c.Process != nil {
			_ = c.Process.Kill()
			_, _ = c.Process.Wait()
		}
	}
	entries, _ := os.ReadDir(r.herdrDir)
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), "pid_") && !strings.Contains(ent.Name(), ".tmp.") {
			if b, err := os.ReadFile(filepath.Join(r.herdrDir, ent.Name())); err == nil {
				if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 0 {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
	}
}

func (r *fakeRig) configurePanes(panes ...herdr.Pane) {
	r.t.Helper()
	for _, pane := range panes {
		safe := strings.ReplaceAll(pane.PaneID, ":", "_")
		getEnv := map[string]any{"result": map[string]any{"pane": pane}}
		b, _ := json.Marshal(getEnv)
		if err := os.WriteFile(filepath.Join(r.herdrDir, "get_"+safe+".json"), b, 0o644); err != nil {
			r.t.Fatalf("write get pane %s: %v", pane.PaneID, err)
		}
		cwd := pane.EffectiveCWD()
		if cwd == "" {
			cwd = r.env.dir
		}
		_ = os.WriteFile(filepath.Join(r.herdrDir, "cwd_"+safe), []byte(cwd), 0o644)
	}
	listEnv := map[string]any{"result": map[string]any{"panes": panes}}
	lb, _ := json.Marshal(listEnv)
	if err := os.WriteFile(filepath.Join(r.herdrDir, "list.json"), lb, 0o644); err != nil {
		r.t.Fatalf("write list panes: %v", err)
	}
}

func (r *fakeRig) spawnLiveAgy(paneID, cwd, defaultConv string, agyArgs ...string) int {
	r.t.Helper()
	cmd := exec.Command(r.agyBin, agyArgs...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(),
		"AGY_TEST_MODE=hold",
		"AGY_TEST_FORCE_LOCK_CONV="+defaultConv,
	)
	if err := cmd.Start(); err != nil {
		r.t.Fatalf("spawnLiveAgy: %v", err)
	}
	r.mu.Lock()
	r.spawned = append(r.spawned, cmd)
	r.mu.Unlock()
	go func() { _ = cmd.Wait() }()

	pid := cmd.Process.Pid
	readyPath := filepath.Join(r.stateDir, fmt.Sprintf("ready.%d", pid))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(readyPath); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(readyPath); err != nil {
		r.t.Fatalf("timed out waiting for fake agy pid %d ready", pid)
	}

	safe := strings.ReplaceAll(paneID, ":", "_")
	_ = os.WriteFile(filepath.Join(r.herdrDir, "pid_"+safe), []byte(strconv.Itoa(pid)), 0o644)
	fullArgv := append([]string{"agy"}, agyArgs...)
	ab, _ := json.Marshal(fullArgv)
	_ = os.WriteFile(filepath.Join(r.herdrDir, "argv_"+safe+".json"), ab, 0o644)
	_ = os.WriteFile(filepath.Join(r.herdrDir, "cwd_"+safe), []byte(cwd), 0o644)
	return pid
}

func (r *fakeRig) launches() []fakeAgyLaunch {
	r.t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.stateDir, "launches.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		r.t.Fatalf("read launches: %v", err)
	}
	var out []fakeAgyLaunch
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var l fakeAgyLaunch
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			r.t.Fatalf("unmarshal launch %q: %v", line, err)
		}
		out = append(out, l)
	}
	return out
}

func (r *fakeRig) herdrClient(herdrEnv map[string]string) *herdr.Client {
	if herdrEnv == nil {
		herdrEnv = map[string]string{}
	}
	return &herdr.Client{Bin: r.herdrBin, Env: herdrEnv}
}

func (r *fakeRig) setNextModes(modes ...string) {
	r.t.Helper()
	content := strings.Join(modes, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(r.stateDir, "next_mode"), []byte(content), 0o600); err != nil {
		r.t.Fatalf("write next_mode: %v", err)
	}
}

func fastSessionOpts(wd string) sessionOptions {
	return sessionOptions{
		getwd:         func() (string, error) { return wd, nil },
		probeInterval: 20 * time.Millisecond,
		probeWindow:   1500 * time.Millisecond,
		lockWait:      1500 * time.Millisecond,
		settleDelay:   60 * time.Millisecond,
		unlockTimeout: 2 * time.Second,
	}
}

func usageJSONResponse(remaining float64) []byte {
	return []byte(fmt.Sprintf(`{
		"status": "SUCCESS",
		"command": {
			"data": {
				"groups": [
					{
						"name": "Claude / GPT",
						"buckets": [
							{"window": "5h", "remaining_fraction": %v, "reset_time": "2030-01-01T00:00:00Z"}
						]
					}
				]
			}
		}
	}`, remaining))
}

func writeLastConversations(t *testing.T, s *agy.Store, mapping map[string]string) {
	t.Helper()
	b, err := json.Marshal(mapping)
	if err != nil {
		t.Fatalf("marshal last_conversations: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.LastConversationsPath()), 0o700); err != nil {
		t.Fatalf("mkdir cache: %v", err)
	}
	if err := os.WriteFile(s.LastConversationsPath(), b, 0o600); err != nil {
		t.Fatalf("write last_conversations: %v", err)
	}
}

func TestUseRestartsHerdrFocusedPaneAndQueuesBackground(t *testing.T) {
	env := newTestEnv(t)
	env.saveAccount(t, testAlice, "tok-a", "personal")
	env.saveAccount(t, testBob, "tok-b", "work")
	env.saveAccount(t, testCharlie, "tok-c", "-dash")
	if _, err := env.store.Use(testAlice); err != nil {
		t.Fatalf("Use alice: %v", err)
	}

	rig := newFakeRig(t, env)
	workDir := filepath.Join(env.dir, "multi-pane-proj")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workDir: %v", err)
	}

	paneFocus := herdr.Pane{
		PaneID:      "w1:pFocus",
		TabID:       "w1:t1",
		WorkspaceID: "w1",
		Agent:       "agy",
		AgentStatus: "idle",
		CWD:         workDir,
		Focused:     true,
	}
	paneIdle := herdr.Pane{
		PaneID:      "w1:pIdle",
		TabID:       "w1:t2",
		WorkspaceID: "w1",
		Agent:       "agy",
		AgentStatus: "idle",
		CWD:         workDir,
		Focused:     false,
	}
	paneWork := herdr.Pane{
		PaneID:      "w1:pWork",
		TabID:       "w1:t3",
		WorkspaceID: "w1",
		Agent:       "agy",
		AgentStatus: "working",
		CWD:         workDir,
		Focused:     false,
	}
	rig.configurePanes(paneFocus, paneIdle, paneWork)

	pidFocus := rig.spawnLiveAgy("w1:pFocus", workDir, "conv-focus-1", "--dangerously-skip-permissions", "--model", "opus", "-p", "do-not-replay")
	pidIdle := rig.spawnLiveAgy("w1:pIdle", workDir, "conv-idle-2", "--effort", "high")
	pidWork := rig.spawnLiveAgy("w1:pWork", workDir, "conv-work-3", "--mode", "code")

	var (
		bgMu      sync.Mutex
		bgSpawned []string
	)
	env.syncer = &sessions.Syncer{
		Store:    env.store,
		NewHerdr: func() (*herdr.Client, error) { return rig.herdrClient(nil), nil },
		SpawnBackground: func(email string) error {
			bgMu.Lock()
			bgSpawned = append(bgSpawned, email)
			bgMu.Unlock()
			return nil
		},
		Ancestors:       func() map[int]bool { return map[int]bool{} },
		StopTimeout:     3 * time.Second,
		UnlockTimeout:   3 * time.Second,
		StartTimeout:    3 * time.Second,
		WaitIdleTimeout: 3 * time.Second,
		StaggerDelay:    10 * time.Millisecond,
		LockWait:        1500 * time.Millisecond,
		SettleDelay:     50 * time.Millisecond,
	}

	// 1. Argument validation on `use` and `_sync-sessions`.
	for _, bad := range [][]string{
		{"use"},
		{"use", "--"},
		{"use", "--unknown-flag", "work"},
		{"use", "work", "extra"},
		{"use", "-dash"}, // leading `-` without `--` is rejected as an unknown flag
		{"_sync-sessions"},
		{"_sync-sessions", ""},
		{"_sync-sessions", testAlice, "extra"},
	} {
		if _, _, err := env.execCLI(bad...); !errors.Is(err, invalidArgs) {
			t.Fatalf("execCLI(%v) err = %v, want invalidArgs", bad, err)
		}
	}

	// 2. `--no-restart` switches credentials without touching any running Herdr panes (and `--` allows `-dash` label).
	out, _, err := env.execCLI("use", "--no-restart", "--", "-dash")
	if err != nil {
		t.Fatalf("use --no-restart -- -dash error: %v", err)
	}
	if !strings.HasPrefix(out, "switched to charlie@example.com\n") {
		t.Fatalf("unexpected --no-restart output: %q", out)
	}
	if strings.Contains(out, "\nrestarted ") || strings.Contains(out, "\nsyncing ") {
		t.Fatalf("--no-restart output must not restart or sync sessions: %q", out)
	}
	outJSON, _, err := env.execCLI("use", "--no-restart", "--json", "--exact", "--", testAlice)
	if err != nil {
		t.Fatalf("use --no-restart --exact alice --json error: %v", err)
	}
	var noRestartRes struct {
		Email     string `json:"email"`
		Restarted int    `json:"restarted"`
		Queued    int    `json:"queued"`
	}
	if err := json.Unmarshal([]byte(outJSON), &noRestartRes); err != nil {
		t.Fatalf("unmarshal --no-restart json %q: %v", outJSON, err)
	}
	if noRestartRes.Email != testAlice || noRestartRes.Restarted != 0 || noRestartRes.Queued != 0 {
		t.Fatalf("noRestart json = %+v, want email=%s restarted=0 queued=0", noRestartRes, testAlice)
	}
	for _, pid := range []int{pidFocus, pidIdle, pidWork} {
		if err := syscall.Kill(pid, 0); err != nil {
			t.Fatalf("expected pid %d still alive after --no-restart, got %v", pid, err)
		}
	}
	if len(rig.launches()) != 3 || len(bgSpawned) != 0 {
		t.Fatalf("after --no-restart: launches=%d bgSpawned=%v, want 3 and []", len(rig.launches()), bgSpawned)
	}

	// 3. `--exact` rejects a label instead of exact email.
	if _, _, err := env.execCLI("use", "--json", "--exact", "--", "work"); err == nil || !strings.Contains(err.Error(), "saved account changed") {
		t.Fatalf("use --exact work err = %v, want saved account changed error", err)
	}

	// 4. Exact `Agy Switch Bar` invocation: `agy-switch use --json --exact -- bob@example.com`
	// Restarts ONLY the focused idle pane synchronously and queues the remaining 2 panes for background sync.
	barOut, _, err := env.execCLI("use", "--json", "--exact", "--", testBob)
	if err != nil {
		t.Fatalf("menubar use --json --exact -- bob error: %v", err)
	}
	var barRes struct {
		Email     string `json:"email"`
		Restarted int    `json:"restarted"`
		Queued    int    `json:"queued"`
	}
	if err := json.Unmarshal([]byte(barOut), &barRes); err != nil {
		t.Fatalf("unmarshal menubar use json %q: %v", barOut, err)
	}
	if barRes.Email != testBob || barRes.Restarted != 1 || barRes.Queued != 2 {
		t.Fatalf("menubar use json = %+v, want email=%s restarted=1 queued=2", barRes, testBob)
	}
	// Verify compatibility with menubar/client.go's narrower `account` decoder.
	var menuBarRow struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal([]byte(barOut), &menuBarRow); err != nil || menuBarRow.Email != testBob {
		t.Fatalf("menubar client decode failed: row=%+v err=%v", menuBarRow, err)
	}

	// Focused pane's old agy exited, while unfocused idle & working panes are still running their original PIDs.
	if err := syscall.Kill(pidFocus, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("expected focused pid %d to have exited, kill(0)=%v", pidFocus, err)
	}
	if err := syscall.Kill(pidIdle, 0); err != nil {
		t.Fatalf("expected unfocused idle pid %d still running before _sync-sessions: %v", pidIdle, err)
	}
	if err := syscall.Kill(pidWork, 0); err != nil {
		t.Fatalf("expected working pid %d still running before _sync-sessions: %v", pidWork, err)
	}
	bgMu.Lock()
	gotBG := append([]string(nil), bgSpawned...)
	bgMu.Unlock()
	if !reflect.DeepEqual(gotBG, []string{testBob}) {
		t.Fatalf("bgSpawned = %v, want [%s]", gotBG, testBob)
	}

	launchesAfterUse := rig.launches()
	if len(launchesAfterUse) != 4 {
		t.Fatalf("launches count after use = %d, want 4 (3 initial + 1 focused restart): %+v", len(launchesAfterUse), launchesAfterUse)
	}
	gotFocusRelaunch := launchesAfterUse[3]
	wantFocusArgs := []string{"--dangerously-skip-permissions", "--model", "opus", "--conversation=conv-focus-1"}
	if !reflect.DeepEqual(gotFocusRelaunch.Args, wantFocusArgs) || gotFocusRelaunch.ObservedEmail != testBob {
		t.Fatalf("focused relaunch = %+v, want args=%v email=%s", gotFocusRelaunch, wantFocusArgs, testBob)
	}

	// 5. Prepare working pane -> idle transition when `herdr agent wait w1:pWork` runs, then execute `_sync-sessions`.
	paneWorkIdle := paneWork
	paneWorkIdle.AgentStatus = "idle"
	ib, _ := json.Marshal(map[string]any{"result": map[string]any{"pane": paneWorkIdle}})
	if err := os.WriteFile(filepath.Join(rig.herdrDir, "idle_get_w1_pWork.json"), ib, 0o644); err != nil {
		t.Fatalf("write idle_get_w1_pWork.json: %v", err)
	}

	if _, _, err := env.execCLI("_sync-sessions", testBob); err != nil {
		t.Fatalf("_sync-sessions error: %v", err)
	}

	for _, oldPID := range []int{pidIdle, pidWork} {
		if err := syscall.Kill(oldPID, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("expected old pid %d to have exited after _sync-sessions, kill(0)=%v", oldPID, err)
		}
	}

	callsRaw, _ := os.ReadFile(rig.argsLog)
	if !strings.Contains(string(callsRaw), "agent\twait\tw1:pWork\t--until\tidle\t") {
		t.Fatalf("expected herdr agent wait on w1:pWork during _sync-sessions, calls:\n%s", string(callsRaw))
	}

	allLaunches := rig.launches()
	if len(allLaunches) != 6 {
		t.Fatalf("total launches after _sync-sessions = %d, want 6: %+v", len(allLaunches), allLaunches)
	}
	byConv := map[string]fakeAgyLaunch{}
	for _, l := range allLaunches[3:] {
		byConv[l.ConvID] = l
	}
	if got := byConv["conv-idle-2"]; !reflect.DeepEqual(got.Args, []string{"--effort", "high", "--conversation=conv-idle-2"}) || got.ObservedEmail != testBob {
		t.Fatalf("reconciled idle pane launch = %+v", got)
	}
	if got := byConv["conv-work-3"]; !reflect.DeepEqual(got.Args, []string{"--mode", "code", "--conversation=conv-work-3"}) || got.ObservedEmail != testBob {
		t.Fatalf("reconciled working pane launch = %+v", got)
	}

	// 6. Verify human-readable `use` output when switching all 3 now-idle panes back to alice,
	// and when only 1 focused idle pane needs restarting (`restarted 1 agy session(s)` without queued suffix).
	rig.configurePanes(paneFocus, paneIdle, paneWorkIdle)
	humanOut, _, err := env.execCLI("use", "personal")
	if err != nil {
		t.Fatalf("human use personal error: %v", err)
	}
	wantHuman := "switched to alice@example.com\nrestarted 1 agy session(s), 2 syncing in background\n"
	if humanOut != wantHuman {
		t.Fatalf("human use output = %q, want %q", humanOut, wantHuman)
	}

	rig.configurePanes(paneFocus)
	singleOut, _, err := env.execCLI("use", "work")
	if err != nil {
		t.Fatalf("single pane use work error: %v", err)
	}
	wantSingle := "switched to bob@example.com\nrestarted 1 agy session(s)\n"
	if singleOut != wantSingle {
		t.Fatalf("single pane use output = %q, want %q", singleOut, wantSingle)
	}

	// 7. Verify lazy syncer initialization when cli.syncer is nil (isolated via HERDR_BIN_PATH).
	t.Setenv("HERDR_BIN_PATH", filepath.Join(env.dir, "missing-herdr"))
	env.syncer = nil
	if _, _, err := env.execCLI("use", "personal", "--json"); err != nil {
		t.Fatalf("use with nil syncer lazy-init error: %v", err)
	}
}

func TestSuperviseLiveSwitchOnSIGUSR1(t *testing.T) {
	dir := t.TempDir()
	geminiDir := filepath.Join(dir, ".gemini")
	for _, sub := range []string{
		filepath.Join(geminiDir, "antigravity-cli", "presence"),
		filepath.Join(geminiDir, "antigravity-cli", "cache"),
	} {
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", sub, err)
		}
	}
	kcPath := filepath.Join(dir, "keychain.json")
	fkc := &fileKeychain{path: kcPath}
	indexPath := filepath.Join(dir, "profiles.json")
	s := &agy.Store{
		KC: fkc,
		Cfg: agy.Config{
			ActiveService: "gemini",
			ActiveAccount: "antigravity",
			StoreService:  "agy-switch",
			IndexPath:     indexPath,
			GeminiDir:     geminiDir,
			FileTargets: []string{
				filepath.Join(geminiDir, "antigravity-cli", "antigravity-oauth-token"),
				filepath.Join(geminiDir, "jetski-standalone-oauth-token"),
			},
		},
		UsageCmd: func(ctx context.Context) ([]byte, error) {
			return usageJSONResponse(0.90), nil
		},
	}
	env := &testEnv{
		dir:    dir,
		store:  s,
		syncer: newIsolatedSyncer(s),
	}
	env.saveAccount(t, testAlice, "tok-a", "personal")
	env.saveAccount(t, testBob, "tok-b", "work")
	if _, err := env.store.Use(testAlice); err != nil {
		t.Fatalf("Use alice: %v", err)
	}

	workDir := filepath.Join(dir, "sup-live-ws")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workDir: %v", err)
	}
	rig := newFakeRig(t, env)
	// Launch 0 (alice) holds until SIGUSR1 #1 -> Launch 1 (bob) holds until SIGUSR1 #2 -> Launch 2 (alice) exits 0.
	// This round-trip proves supervise updates currentEmail + supervisor registry after each live switch.
	rig.setNextModes("hold", "hold", "exit0")

	testBin, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	supCmd := exec.Command(
		testBin,
		"-test.run=^TestSupervisorHelper$",
		"--",
		"start",
		"--dangerously-skip-permissions",
		"--model", "opus",
		"-p", "first-turn-prompt",
	)
	supCmd.Dir = workDir
	var supStdout, supStderr bytes.Buffer
	supCmd.Stdout = &supStdout
	supCmd.Stderr = &supStderr
	supCmd.Env = append(os.Environ(),
		"AGY_TEST_SUPERVISOR_CHILD=1",
		"AGY_TEST_KC_PATH="+kcPath,
		"AGY_TEST_INDEX_PATH="+indexPath,
		"AGY_TEST_GEMINI_DIR="+geminiDir,
		"AGY_TEST_WORKDIR="+workDir,
		"AGY_TEST_DEFAULT_CONV=conv-sup-live-77",
		"PATH="+rig.binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
	if err := supCmd.Start(); err != nil {
		t.Fatalf("start supervisor child: %v", err)
	}
	supPID := supCmd.Process.Pid
	t.Cleanup(func() {
		if supCmd.Process != nil {
			_ = supCmd.Process.Kill()
			_, _ = supCmd.Process.Wait()
		}
	})

	supRegPath := filepath.Join(dir, "supervisors", strconv.Itoa(supPID)+".json")
	deadline := time.Now().Add(4 * time.Second)
	var firstLaunch fakeAgyLaunch
	ready := false
	for time.Now().Before(deadline) {
		ls := rig.launches()
		_, regErr := os.Stat(supRegPath)
		if len(ls) == 1 && regErr == nil && env.syncer.PIDHasAccount(ls[0].PID, testAlice) && env.store.IsConversationLocked("conv-sup-live-77") {
			firstLaunch = ls[0]
			ready = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("timed out waiting for supervisor (pid %d) and child agy to register; launches=%+v stderr=%s", supPID, rig.launches(), supStderr.String())
	}

	// Run `agy-switch use work` in parent process — must signal the live supervisor via SIGUSR1.
	useOut, _, err := env.execCLI("use", "work")
	if err != nil {
		t.Fatalf("use work error: %v", err)
	}
	wantUseOut := "switched to bob@example.com\nsyncing 1 agy session(s) in background\n"
	if useOut != wantUseOut {
		t.Fatalf("use work output = %q, want %q", useOut, wantUseOut)
	}

	// Wait until supervisor restarts child #2 under bob@example.com and updates its registry entry.
	var secondLaunch fakeAgyLaunch
	ready2 := false
	deadline2 := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline2) {
		ls := rig.launches()
		if len(ls) == 2 && env.syncer.PIDHasAccount(ls[1].PID, testBob) && env.store.IsConversationLocked("conv-sup-live-77") {
			secondLaunch = ls[1]
			ready2 = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !ready2 {
		t.Fatalf("timed out waiting for 2nd child agy under bob; launches=%+v stderr=%s", rig.launches(), supStderr.String())
	}

	// Switch back to `personal` (alice) — only signals supervisor if supervisor updated its registered email to bob!
	useBackOut, _, err := env.execCLI("use", "personal")
	if err != nil {
		t.Fatalf("use personal error: %v", err)
	}
	wantBackOut := "switched to alice@example.com\nsyncing 1 agy session(s) in background\n"
	if useBackOut != wantBackOut {
		t.Fatalf("use personal output = %q, want %q", useBackOut, wantBackOut)
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- supCmd.Wait()
	}()
	select {
	case wErr := <-waitDone:
		if wErr != nil {
			t.Fatalf("supervisor exited with error: %v\nstderr:\n%s", wErr, supStderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for supervisor to switch back to alice and finish\nstderr:\n%s", supStderr.String())
	}

	// Both previous child agy processes must have stopped cleanly on SIGTERM.
	for _, oldPID := range []int{firstLaunch.PID, secondLaunch.PID} {
		if err := syscall.Kill(oldPID, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("expected child agy pid %d to have exited, kill(0)=%v", oldPID, err)
		}
	}

	// Launches 1 and 2 must have preserved flags, stripped -p prompt, captured --conversation, and switched credentials.
	launches := rig.launches()
	if len(launches) != 3 {
		t.Fatalf("launches = %+v, want 3 (initial alice + bob + alice)", launches)
	}
	if launches[0].ObservedEmail != testAlice {
		t.Fatalf("launch 0 email = %q, want %q", launches[0].ObservedEmail, testAlice)
	}
	wantResumeArgs := []string{"--dangerously-skip-permissions", "--model", "opus", "--conversation=conv-sup-live-77"}
	if !reflect.DeepEqual(launches[1].Args, wantResumeArgs) || launches[1].ObservedEmail != testBob {
		t.Fatalf("launch 1 = %+v, want args=%v email=%s", launches[1], wantResumeArgs, testBob)
	}
	if !reflect.DeepEqual(launches[2].Args, wantResumeArgs) || launches[2].ObservedEmail != testAlice {
		t.Fatalf("launch 2 = %+v, want args=%v email=%s", launches[2], wantResumeArgs, testAlice)
	}
	if !strings.Contains(supStderr.String(), "Resuming conversation as bob@example.com") ||
		!strings.Contains(supStderr.String(), "Resuming conversation as alice@example.com") {
		t.Fatalf("supervisor stderr missing resume notices:\n%s", supStderr.String())
	}

	// Supervisor registration file must be cleaned up when supervise exits.
	if _, err := os.Stat(supRegPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected supervisor registry %s removed on exit, stat err=%v", supRegPath, err)
	}
}

func TestResumeArgParsingAndExecution(t *testing.T) {
	setup := func(t *testing.T) (*testEnv, *fakeRig, string) {
		t.Helper()
		env := newTestEnv(t)
		env.saveAccount(t, testAlice, "tok-a", "personal")
		env.saveAccount(t, testBob, "tok-b", "work")
		if _, err := env.store.Use(testAlice); err != nil {
			t.Fatalf("Use alice: %v", err)
		}
		env.store.UsageCmd = func(ctx context.Context) ([]byte, error) {
			cur, _ := env.store.Active()
			if cur != nil && cur.Email == testBob {
				return usageJSONResponse(0.85), nil
			}
			// Once resumed as bob and exiting cleanly, bob is still healthy (0.85), so no second failover!
			return usageJSONResponse(0.0), nil
		}
		workDir := filepath.Join(env.dir, "resume-ws")
		_ = os.MkdirAll(workDir, 0o755)
		writeLastConversations(t, env.store, map[string]string{workDir: "conv-res-101"})

		rig := newFakeRig(t, env)
		t.Setenv("PATH", rig.binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		env.session = fastSessionOpts(workDir)
		return env, rig, workDir
	}

	t.Run("0 args defaults to auto failover and resumes workspace conversation", func(t *testing.T) {
		env, rig, _ := setup(t)
		rig.setNextModes("exit0")

		if _, _, err := env.execCLI("resume"); err != nil {
			t.Fatalf("resume() error: %v", err)
		}
		launches := rig.launches()
		if len(launches) != 1 {
			t.Fatalf("launches = %+v, want 1", launches)
		}
		if !reflect.DeepEqual(launches[0].Args, []string{"--conversation=conv-res-101"}) || launches[0].ObservedEmail != testBob {
			t.Fatalf("launch = %+v, want --conversation=conv-res-101 as bob", launches[0])
		}
	})

	t.Run("leading flag treats selector as auto and forwards agy flags", func(t *testing.T) {
		env, rig, _ := setup(t)
		rig.setNextModes("exit0")

		if _, _, err := env.execCLI("resume", "--dangerously-skip-permissions", "--model", "opus", "-p", "strip-me"); err != nil {
			t.Fatalf("resume with flags error: %v", err)
		}
		launches := rig.launches()
		wantArgs := []string{"--dangerously-skip-permissions", "--model", "opus", "--conversation=conv-res-101"}
		if len(launches) != 1 || !reflect.DeepEqual(launches[0].Args, wantArgs) || launches[0].ObservedEmail != testBob {
			t.Fatalf("launches = %+v, want args=%v as bob", launches, wantArgs)
		}
	})

	t.Run("leading -- treats selector as auto", func(t *testing.T) {
		env, rig, _ := setup(t)
		rig.setNextModes("exit0")

		if _, _, err := env.execCLI("resume", "--", "--effort", "high"); err != nil {
			t.Fatalf("resume -- error: %v", err)
		}
		launches := rig.launches()
		wantArgs := []string{"--effort", "high", "--conversation=conv-res-101"}
		if len(launches) != 1 || !reflect.DeepEqual(launches[0].Args, wantArgs) || launches[0].ObservedEmail != testBob {
			t.Fatalf("launches = %+v, want args=%v as bob", launches, wantArgs)
		}
	})

	t.Run("explicit account with optional -- switches to requested account", func(t *testing.T) {
		env, rig, _ := setup(t)
		rig.setNextModes("exit0")

		if _, _, err := env.execCLI("resume", "work", "--", "--add-dir", "/tmp/extra"); err != nil {
			t.Fatalf("resume work -- error: %v", err)
		}
		launches := rig.launches()
		wantArgs := []string{"--add-dir", "/tmp/extra", "--conversation=conv-res-101"}
		if len(launches) != 1 || !reflect.DeepEqual(launches[0].Args, wantArgs) || launches[0].ObservedEmail != testBob {
			t.Fatalf("launches = %+v, want args=%v as bob", launches, wantArgs)
		}
	})

	t.Run("missing conversation in directory fails before mutating active account", func(t *testing.T) {
		env, _, _ := setup(t)
		unmapped := filepath.Join(env.dir, "unmapped")
		_ = os.MkdirAll(unmapped, 0o755)
		env.session = fastSessionOpts(unmapped)

		if _, _, err := env.execCLI("resume", "work"); err == nil || errors.Is(err, invalidArgs) {
			t.Fatalf("expected non-invalidArgs error when directory has no last conversation, got %v", err)
		}
		if cur, _ := env.store.Active(); cur == nil || cur.Email != testAlice {
			t.Fatalf("active account mutated on failed resume: %+v", cur)
		}
	})
}

func TestSuperviseAutoQuotaFailover(t *testing.T) {
	t.Run("captures convID via background ConversationForPID and auto-switches on exhausted clean exit while preserving baseArgs", func(t *testing.T) {
		env := newTestEnv(t)
		env.saveAccount(t, testAlice, "tok-a", "personal")
		env.saveAccount(t, testBob, "tok-b", "work")
		_, _ = env.store.Use(testAlice)

		env.store.UsageCmd = func(ctx context.Context) ([]byte, error) {
			cur, _ := env.store.Active()
			if cur != nil && cur.Email == testAlice {
				return usageJSONResponse(0.0), nil // alice exhausted
			}
			return usageJSONResponse(0.90), nil // bob healthy
		}

		workDir := filepath.Join(env.dir, "sup-proj")
		_ = os.MkdirAll(workDir, 0o755)
		rig := newFakeRig(t, env)
		t.Setenv("PATH", rig.binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		// Brand-new session: no --conversation flag passed, child locks conv-probed-55.
		t.Setenv("AGY_TEST_DEFAULT_CONV", "conv-probed-55")
		rig.setNextModes("exit0", "exit0")
		opts := fastSessionOpts(workDir)
		opts.supervisorPID = 424242
		env.session = opts

		_, stderr, err := env.execCLI("start", "--dangerously-skip-permissions", "--model", "opus", "-p", "first-turn-only")
		if err != nil {
			t.Fatalf("start auto-failover error: %v", err)
		}

		launches := rig.launches()
		if len(launches) != 2 {
			t.Fatalf("launches count = %d, want 2: %+v", len(launches), launches)
		}
		if launches[0].ObservedEmail != testAlice {
			t.Fatalf("launch 0 email = %q, want %q", launches[0].ObservedEmail, testAlice)
		}
		wantFirstArgs := []string{"--dangerously-skip-permissions", "--model", "opus", "-p", "first-turn-only"}
		if !reflect.DeepEqual(launches[0].Args, wantFirstArgs) {
			t.Fatalf("launch 0 args = %v, want %v", launches[0].Args, wantFirstArgs)
		}

		wantSecondArgs := []string{"--dangerously-skip-permissions", "--model", "opus", "--conversation=conv-probed-55"}
		if !reflect.DeepEqual(launches[1].Args, wantSecondArgs) || launches[1].ObservedEmail != testBob {
			t.Fatalf("launch 1 = %+v, want args=%v email=%s", launches[1], wantSecondArgs, testBob)
		}
		if !strings.Contains(stderr, "agy-switch: alice@example.com is out of quota, switching automatically…") ||
			!strings.Contains(stderr, "Resuming conversation as bob@example.com") {
			t.Fatalf("unexpected stderr:\n%s", stderr)
		}
		if _, err := os.Stat(filepath.Join(env.dir, "supervisors", "424242.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected custom supervisorPID registry unregistered on exit, stat err=%v", err)
		}
	})

	for _, exitMode := range []string{"exit130", "sigint"} {
		t.Run("auto-switches when user interrupts exhausted session via "+exitMode, func(t *testing.T) {
			env := newTestEnv(t)
			env.saveAccount(t, testAlice, "tok-a", "")
			env.saveAccount(t, testBob, "tok-b", "work")
			_, _ = env.store.Use(testAlice)
			env.store.UsageCmd = func(ctx context.Context) ([]byte, error) {
				cur, _ := env.store.Active()
				if cur != nil && cur.Email == testAlice {
					return usageJSONResponse(0.0), nil
				}
				return usageJSONResponse(0.80), nil
			}

			workDir := filepath.Join(env.dir, "int-proj")
			_ = os.MkdirAll(workDir, 0o755)
			rig := newFakeRig(t, env)
			t.Setenv("PATH", rig.binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			rig.setNextModes(exitMode, "exit0")
			env.session = fastSessionOpts(workDir)

			_, _, err := env.execCLI("start", "--conversation=conv-int-7", "--effort", "high")
			if err != nil {
				t.Fatalf("start (%s) error: %v", exitMode, err)
			}
			launches := rig.launches()
			if len(launches) != 2 || launches[1].ObservedEmail != testBob {
				t.Fatalf("launches (%s) = %+v, want 2nd launch as bob", exitMode, launches)
			}
		})
	}

	t.Run("does not failover on non-interrupt crash exit status 1", func(t *testing.T) {
		env := newTestEnv(t)
		env.saveAccount(t, testAlice, "tok-a", "")
		env.saveAccount(t, testBob, "tok-b", "work")
		_, _ = env.store.Use(testAlice)
		env.store.UsageCmd = func(ctx context.Context) ([]byte, error) {
			return usageJSONResponse(0.0), nil
		}

		workDir := filepath.Join(env.dir, "crash-proj")
		_ = os.MkdirAll(workDir, 0o755)
		rig := newFakeRig(t, env)
		t.Setenv("PATH", rig.binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		rig.setNextModes("exit1")
		env.session = fastSessionOpts(workDir)

		_, _, err := env.execCLI("start", "--conversation=conv-crash-1")
		if err == nil {
			t.Fatal("expected non-nil error when child exits 1")
		}
		if len(rig.launches()) != 1 {
			t.Fatalf("expected 1 launch without failover on crash, got %d", len(rig.launches()))
		}
	})

	t.Run("all accounts exhausted prints error, restores curEmail, and returns nil", func(t *testing.T) {
		env := newTestEnv(t)
		env.saveAccount(t, testAlice, "tok-a", "")
		env.saveAccount(t, testBob, "tok-b", "")
		_, _ = env.store.Use(testAlice)
		env.store.UsageCmd = func(ctx context.Context) ([]byte, error) {
			return usageJSONResponse(0.0), nil
		}

		workDir := filepath.Join(env.dir, "all-out")
		_ = os.MkdirAll(workDir, 0o755)
		rig := newFakeRig(t, env)
		t.Setenv("PATH", rig.binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		rig.setNextModes("exit0")
		env.session = fastSessionOpts(workDir)

		_, stderr, err := env.execCLI("start", "--conversation=conv-all-out")
		if err != nil {
			t.Fatalf("expected nil return when all accounts exhausted after clean exit, got %v", err)
		}
		if !strings.Contains(stderr, "out of quota") {
			t.Fatalf("expected out of quota notice on stderr, got %q", stderr)
		}
		if ok, _ := env.store.ActiveMatches(testAlice); !ok {
			t.Fatal("expected active account restored to alice when SwitchAuto fails")
		}
	})
}

func TestSuperviseExplicitRestartAndRequestRestart(t *testing.T) {
	t.Run("inside session: requestRestart with 0 args queues auto and supervise preserves baseArgs across restart", func(t *testing.T) {
		env := newTestEnv(t)
		env.saveAccount(t, testAlice, "tok-a", "")
		env.saveAccount(t, testBob, "tok-b", "work")
		_, _ = env.store.Use(testAlice)
		env.store.UsageCmd = func(ctx context.Context) ([]byte, error) {
			return usageJSONResponse(0.85), nil
		}

		// Verify requestRestart queuing directly with 0 args ("auto").
		reqPath := filepath.Join(t.TempDir(), "restart.json")
		t.Setenv(restartEnv, reqPath)
		t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "conv-req-auto")
		out, _, err := env.execCLI("restart")
		if err != nil {
			t.Fatalf("restart (0 args) inside session error: %v", err)
		}
		if !strings.Contains(out, "Exit agy normally") {
			t.Fatalf("unexpected restart output: %q", out)
		}
		b, err := os.ReadFile(reqPath)
		if err != nil {
			t.Fatalf("read restart.json: %v", err)
		}
		var queued restartRequest
		if err := json.Unmarshal(b, &queued); err != nil || queued.Email != "auto" || queued.Conversation != "conv-req-auto" {
			t.Fatalf("queued = %+v, err = %v", queued, err)
		}
		// Duplicate restart in the same session must fail (O_EXCL).
		if _, _, err := env.execCLI("restart", "work"); err == nil {
			t.Fatal("expected second restart in same session to fail")
		}
		_ = os.Remove(reqPath)
		// Explicit account selector resolves to saved email in restart.json.
		if _, _, err := env.execCLI("restart", "work"); err != nil {
			t.Fatalf("restart work inside session error: %v", err)
		}
		b2, _ := os.ReadFile(reqPath)
		var queued2 restartRequest
		if err := json.Unmarshal(b2, &queued2); err != nil || queued2.Email != testBob || queued2.Conversation != "conv-req-auto" {
			t.Fatalf("queued2 = %+v, err = %v", queued2, err)
		}

		// Clear env and run supervise end-to-end with queue-restart:auto.
		t.Setenv(restartEnv, "")
		t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "")
		workDir := filepath.Join(env.dir, "req-proj")
		_ = os.MkdirAll(workDir, 0o755)
		rig := newFakeRig(t, env)
		t.Setenv("PATH", rig.binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		rig.setNextModes("queue-restart:auto", "exit0")
		env.session = fastSessionOpts(workDir)

		_, stderr, err := env.execCLI("start", "--dangerously-skip-permissions", "--effort", "high", "--conversation=conv-explicit-9")
		if err != nil {
			t.Fatalf("supervise queue-restart:auto error: %v", err)
		}
		launches := rig.launches()
		if len(launches) != 2 {
			t.Fatalf("launches = %+v, want 2", launches)
		}
		wantArgs := []string{"--dangerously-skip-permissions", "--effort", "high", "--conversation=conv-explicit-9"}
		if !reflect.DeepEqual(launches[1].Args, wantArgs) || launches[1].ObservedEmail != testBob {
			t.Fatalf("2nd launch = %+v, want args=%v as bob", launches[1], wantArgs)
		}
		if !strings.Contains(stderr, "Resuming conversation as bob@example.com") {
			t.Fatalf("stderr missing resume message: %q", stderr)
		}
	})

	t.Run("outside session: restart switches immediately and prints exact resume command", func(t *testing.T) {
		env := newTestEnv(t)
		env.saveAccount(t, testAlice, "tok-a", "")
		env.saveAccount(t, testBob, "tok-b", "work")
		_, _ = env.store.Use(testAlice)
		env.store.UsageCmd = func(ctx context.Context) ([]byte, error) {
			return usageJSONResponse(0.80), nil
		}

		t.Setenv(restartEnv, "")
		t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "conv-outside-12")
		out, _, err := env.execCLI("restart")
		if err != nil {
			t.Fatalf("restart outside (with conv env) error: %v", err)
		}
		want := "Switched to bob@example.com for new sessions. Exit agy and run: agy --conversation=conv-outside-12"
		if strings.TrimSpace(out) != want {
			t.Fatalf("out = %q, want %q", strings.TrimSpace(out), want)
		}

		// Without ANTIGRAVITY_CONVERSATION_ID, prints `agy-switch resume`.
		t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "")
		out2, _, err := env.execCLI("restart", testAlice)
		if err != nil {
			t.Fatalf("restart outside (no conv env) error: %v", err)
		}
		want2 := "Switched to alice@example.com for new sessions. Exit agy and run: agy-switch resume"
		if strings.TrimSpace(out2) != want2 {
			t.Fatalf("out2 = %q, want %q", strings.TrimSpace(out2), want2)
		}
	})
}

func TestSuperviseStartupRaceRetryOnceAndShorthand(t *testing.T) {
	env := newTestEnv(t)
	env.saveAccount(t, testAlice, "tok-a", "")
	env.saveAccount(t, testBob, "tok-b", "work")
	_, _ = env.store.Use(testAlice)
	env.store.UsageCmd = func(ctx context.Context) ([]byte, error) {
		return usageJSONResponse(0.90), nil
	}

	workDir := filepath.Join(env.dir, "short-race")
	_ = os.MkdirAll(workDir, 0o755)
	rig := newFakeRig(t, env)
	t.Setenv("PATH", rig.binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AGY_TEST_DEFAULT_CONV", "conv-short-race-1")
	// Attempt #1 holds (waiting for SIGTERM from startup race check); attempt #2 exits 0 cleanly!
	rig.setNextModes("hold", "exit0")
	opts := fastSessionOpts(workDir)
	opts.settleDelay = 90 * time.Millisecond
	env.session = opts

	stopWatcher := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stopWatcher:
				return
			default:
			}
			if len(rig.launches()) >= 1 {
				_ = env.kc.Set(env.store.Cfg.ActiveService, env.store.Cfg.ActiveAccount, testCredBlob(testAlice, "race-tok"))
				_ = os.WriteFile(env.store.Cfg.FileTargets[0], testCredPayload(testAlice, "race-tok"), 0o600)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	// Invoke via top-level shorthand: `agy-switch work --dangerously-skip-permissions -p "once"`
	_, _, err := env.execCLI("work", "--dangerously-skip-permissions", "-p", "once")
	close(stopWatcher)
	wg.Wait()
	if err != nil {
		t.Fatalf("shorthand supervise with startup race retry error: %v", err)
	}

	launches := rig.launches()
	if len(launches) != 2 {
		t.Fatalf("launches = %+v, want 2 (initial SIGTERMed + 1 retry)", launches)
	}
	wantRetryArgs := []string{"--dangerously-skip-permissions", "--conversation=conv-short-race-1"}
	if !reflect.DeepEqual(launches[1].Args, wantRetryArgs) || launches[1].ObservedEmail != testBob {
		t.Fatalf("retry launch = %+v, want args=%v email=%s", launches[1], wantRetryArgs, testBob)
	}

	// Unknown command that matches no subcommand and no saved account returns invalidArgs.
	if _, _, err := env.execCLI("definitely-not-an-account"); !errors.Is(err, invalidArgs) {
		t.Fatalf("unknown command err = %v, want invalidArgs", err)
	}
}

func TestUseAutoSkipsExhausted(t *testing.T) {
	env := newTestEnv(t)
	env.saveAccount(t, testAlice, "tok-a", "a")
	env.saveAccount(t, testBob, "tok-b", "b")
	env.saveAccount(t, testCharlie, "tok-c", "healthy")
	_, _ = env.store.Use(testAlice)

	env.store.UsageCmd = func(ctx context.Context) ([]byte, error) {
		cur, _ := env.store.Active()
		switch cur.Email {
		case testBob:
			return usageJSONResponse(0.0), nil // bob exhausted -> skip
		case testCharlie:
			return usageJSONResponse(0.85), nil // charlie has quota
		default:
			return usageJSONResponse(0.0), nil
		}
	}

	out, _, err := env.execCLI("use", "auto", "--json")
	if err != nil {
		t.Fatalf("use auto --json error: %v", err)
	}
	var got struct {
		Email     string `json:"email"`
		Restarted int    `json:"restarted"`
		Queued    int    `json:"queued"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.Email != testCharlie {
		t.Fatalf("use auto --json output = %q (err=%v), want email=%s", out, err, testCharlie)
	}
	if _, _, err := env.execCLI("use", "--exact", "auto"); err == nil {
		t.Fatal("use --exact auto must fail")
	}
	if _, _, err := env.execCLI("rm", "auto"); err == nil {
		t.Fatal("rm auto must fail")
	}
}
