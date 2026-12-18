//go:build unix

package sessions_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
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
	alice   = "alice@example.com"
	bob     = "bob@example.com"
	charlie = "charlie@example.com"
)

func TestMain(m *testing.M) {
	base := filepath.Base(os.Args[0])
	role := os.Getenv("AGY_FAKE_ROLE")
	switch {
	case base == "herdr" || role == "herdr":
		os.Exit(runFakeHerdrCLI())
	case base == "agy" || role == "agy":
		os.Exit(runFakeAgyCLI())
	case role == "supervisor":
		os.Exit(runFakeSupervisorCLI())
	default:
		os.Exit(m.Run())
	}
}

func runFakeSupervisorCLI() int {
	readyFile := os.Getenv("AGY_FAKE_READY_FILE")
	sigFile := os.Getenv("AGY_FAKE_SIGUSR1_FILE")

	usr1 := make(chan os.Signal, 4)
	term := make(chan os.Signal, 2)
	signal.Notify(usr1, syscall.SIGUSR1)
	signal.Notify(term, syscall.SIGTERM, syscall.SIGINT)

	if readyFile != "" {
		_ = os.WriteFile(readyFile, []byte("ready\n"), 0o600)
	}

	timeout := time.NewTimer(20 * time.Second)
	defer timeout.Stop()

	count := 0
	for {
		select {
		case <-usr1:
			count++
			if sigFile != "" {
				_ = os.WriteFile(sigFile, []byte(strconv.Itoa(count)), 0o600)
			}
		case <-term:
			return 0
		case <-timeout.C:
			return 0
		}
	}
}

type fakeAgyLaunchRecord struct {
	PID        int      `json:"pid"`
	PaneID     string   `json:"pane_id"`
	Argv       []string `json:"argv"`
	ConvID     string   `json:"conv_id"`
	TokenEmail string   `json:"token_email"`
}

func extractConvFlag(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "--conversation=") {
			return strings.TrimPrefix(a, "--conversation=")
		}
		if (a == "--conversation" || a == "-r" || a == "--resume") && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func runFakeAgyCLI() int {
	stateDir := os.Getenv("AGY_FAKE_STATE_DIR")
	paneID := os.Getenv("AGY_FAKE_PANE_ID")
	geminiDir := os.Getenv("AGY_FAKE_GEMINI_DIR")
	tokenFile := os.Getenv("AGY_FAKE_TOKEN_FILE")
	readyFile := os.Getenv("AGY_FAKE_READY_FILE")
	convID := os.Getenv("AGY_FAKE_INITIAL_CONV")
	if flagConv := extractConvFlag(os.Args[1:]); flagConv != "" {
		convID = flagConv
	}

	term := make(chan os.Signal, 2)
	signal.Notify(term, syscall.SIGTERM, syscall.SIGINT)

	var lockFile *os.File
	if convID != "" && geminiDir != "" {
		presDir := filepath.Join(geminiDir, "antigravity-cli", "presence")
		_ = os.MkdirAll(presDir, 0o700)
		lf, err := os.OpenFile(filepath.Join(presDir, convID+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
		if err == nil {
			if syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
				lockFile = lf
			} else {
				_ = lf.Close()
			}
		}
	}
	defer func() {
		if lockFile != nil {
			_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
			_ = lockFile.Close()
		}
	}()

	tokenEmail := ""
	if tokenFile != "" {
		if raw, err := os.ReadFile(tokenFile); err == nil {
			if cred, err := agy.ParseCredential(string(raw)); err == nil {
				tokenEmail = cred.Email
			}
		}
	}

	if stateDir != "" && paneID != "" {
		_ = withHerdrState(stateDir, func(st *fakeHerdrState) error {
			argv := append([]string(nil), os.Args...)
			if envArgv := os.Getenv("AGY_FAKE_ARGV_JSON"); envArgv != "" {
				var custom []string
				if json.Unmarshal([]byte(envArgv), &custom) == nil && len(custom) > 0 {
					argv = custom
				}
			}
			proc := herdr.Proc{
				PID:     os.Getpid(),
				Name:    "agy",
				Argv0:   argv[0],
				Argv:    argv,
				Cmdline: strings.Join(argv, " "),
			}
			st.Procs[paneID] = []herdr.Proc{proc}
			st.SpawnedPIDs = append(st.SpawnedPIDs, os.Getpid())
			st.Launches = append(st.Launches, fakeAgyLaunchRecord{
				PID:        os.Getpid(),
				PaneID:     paneID,
				Argv:       argv,
				ConvID:     convID,
				TokenEmail: tokenEmail,
			})
			if st.RaceOverwriteOnce && st.RaceOverwritePayload != "" && tokenFile != "" {
				st.RaceOverwriteOnce = false
				_ = os.WriteFile(tokenFile, []byte(st.RaceOverwritePayload), 0o600)
			}
			return nil
		})
	}

	if readyFile != "" {
		_ = os.WriteFile(readyFile, []byte("ready\n"), 0o600)
	}

	timeout := time.NewTimer(25 * time.Second)
	defer timeout.Stop()

	select {
	case <-term:
		return 0
	case <-timeout.C:
		return 0
	}
}

type fakeHerdrState struct {
	GeminiDir            string                  `json:"gemini_dir"`
	TokenFile            string                  `json:"token_file"`
	FailList             bool                    `json:"fail_list"`
	PanesOrder           []string                `json:"panes_order"`
	Panes                map[string]herdr.Pane   `json:"panes"`
	Procs                map[string][]herdr.Proc `json:"procs"`
	WaitGates            map[string]string       `json:"wait_gates"`
	Calls                [][]string              `json:"calls"`
	RunCommands          map[string][]string     `json:"run_commands"`
	SpawnedPIDs          []int                   `json:"spawned_pids"`
	Launches             []fakeAgyLaunchRecord   `json:"launches"`
	RaceOverwriteOnce    bool                    `json:"race_overwrite_once"`
	RaceOverwritePayload string                  `json:"race_overwrite_payload"`
}

func withHerdrState(stateDir string, fn func(st *fakeHerdrState) error) error {
	lockPath := filepath.Join(stateDir, "state.lock")
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) }()

	statePath := filepath.Join(stateDir, "state.json")
	st := &fakeHerdrState{
		Panes:       map[string]herdr.Pane{},
		Procs:       map[string][]herdr.Proc{},
		WaitGates:   map[string]string{},
		RunCommands: map[string][]string{},
	}
	if b, err := os.ReadFile(statePath); err == nil && len(b) > 0 {
		if err := json.Unmarshal(b, st); err != nil {
			return err
		}
		if st.Panes == nil {
			st.Panes = map[string]herdr.Pane{}
		}
		if st.Procs == nil {
			st.Procs = map[string][]herdr.Proc{}
		}
		if st.WaitGates == nil {
			st.WaitGates = map[string]string{}
		}
		if st.RunCommands == nil {
			st.RunCommands = map[string][]string{}
		}
	}
	if err := fn(st); err != nil {
		return err
	}
	out, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(stateDir, ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(out); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), statePath)
}

func pidIsLive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func runFakeHerdrCLI() int {
	stateDir := filepath.Dir(os.Args[0])
	args := os.Args[1:]

	var snap fakeHerdrState
	err := withHerdrState(stateDir, func(st *fakeHerdrState) error {
		st.Calls = append(st.Calls, append([]string(nil), args...))
		snap = *st
		return nil
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "fake herdr state error: %v\n", err)
		return 2
	}

	if len(args) < 2 {
		fmt.Fprintf(os.Stderr, "unexpected herdr args: %v\n", args)
		return 2
	}

	switch args[0] + " " + args[1] {
	case "pane list":
		if snap.FailList {
			fmt.Fprintln(os.Stderr, "herdr: daemon socket unavailable")
			return 1
		}
		panes := make([]herdr.Pane, 0, len(snap.PanesOrder))
		for _, id := range snap.PanesOrder {
			if p, ok := snap.Panes[id]; ok {
				panes = append(panes, p)
			}
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"id":     "cli:pane:list",
			"result": map[string]any{"panes": panes},
		})
		return 0

	case "pane get":
		if len(args) < 3 {
			return 2
		}
		paneID := args[2]
		p, ok := snap.Panes[paneID]
		if !ok {
			fmt.Fprintf(os.Stderr, "pane not found: %s\n", paneID)
			return 1
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"id":     "cli:pane:get",
			"result": map[string]any{"pane": p},
		})
		return 0

	case "pane process-info":
		if len(args) < 4 || args[2] != "--pane" {
			return 2
		}
		paneID := args[3]
		var live []herdr.Proc
		fgPGID := 100
		for _, pr := range snap.Procs[paneID] {
			if pidIsLive(pr.PID) {
				live = append(live, pr)
				fgPGID = pr.PID
			}
		}
		if live == nil {
			live = []herdr.Proc{}
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"id": "cli:pane:process_info",
			"result": map[string]any{
				"process_info": herdr.ProcessInfo{
					PaneID:              paneID,
					ShellPID:            100,
					ForegroundPGID:      fgPGID,
					ForegroundProcesses: live,
				},
			},
		})
		return 0

	case "agent wait":
		if len(args) < 3 {
			return 2
		}
		paneID := args[2]
		safe := strings.ReplaceAll(paneID, ":", "_")
		_ = os.WriteFile(filepath.Join(stateDir, "waiting_"+safe), []byte("1"), 0o600)

		timeoutMS := int64(10000)
		for i := 3; i+1 < len(args); i++ {
			if args[i] == "--timeout" {
				if v, err := strconv.ParseInt(args[i+1], 10, 64); err == nil && v > 0 {
					timeoutMS = v
				}
			}
		}
		gate := snap.WaitGates[paneID]
		if gate != "" {
			deadline := time.Now().Add(time.Duration(timeoutMS) * time.Millisecond)
			for {
				if _, err := os.Stat(gate); err == nil {
					break
				}
				if time.Now().After(deadline) {
					fmt.Fprintf(os.Stderr, "wait timed out for %s\n", paneID)
					return 1
				}
				time.Sleep(15 * time.Millisecond)
			}
			_ = withHerdrState(stateDir, func(st *fakeHerdrState) error {
				if p, ok := st.Panes[paneID]; ok && p.AgentStatus == "working" {
					p.AgentStatus = "idle"
					st.Panes[paneID] = p
				}
				return nil
			})
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"id":     "cli:agent:wait",
			"result": map[string]any{"status": "idle"},
		})
		return 0

	case "pane run":
		if len(args) < 4 {
			return 2
		}
		paneID, cmdStr := args[2], args[3]
		_ = withHerdrState(stateDir, func(st *fakeHerdrState) error {
			st.RunCommands[paneID] = append(st.RunCommands[paneID], cmdStr)
			return nil
		})
		readyFile := filepath.Join(stateDir, fmt.Sprintf("run_ready_%d", time.Now().UnixNano()))
		devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
		if err != nil {
			return 1
		}
		defer devNull.Close()

		cmd := exec.Command("/bin/sh", "-c", "exec "+cmdStr)
		cmd.Stdin = devNull
		cmd.Stdout = devNull
		cmd.Stderr = devNull
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cmd.Env = append(os.Environ(),
			"PATH="+stateDir+":"+os.Getenv("PATH"),
			"AGY_FAKE_ROLE=agy",
			"AGY_FAKE_STATE_DIR="+stateDir,
			"AGY_FAKE_PANE_ID="+paneID,
			"AGY_FAKE_GEMINI_DIR="+snap.GeminiDir,
			"AGY_FAKE_TOKEN_FILE="+snap.TokenFile,
			"AGY_FAKE_READY_FILE="+readyFile,
		)
		if err := cmd.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "pane run start: %v\n", err)
			return 1
		}
		_ = cmd.Process.Release()
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"id":     "cli:pane:run",
			"result": map[string]any{"ok": true},
		})
		return 0

	default:
		fmt.Fprintf(os.Stderr, "unexpected herdr command: %v\n", args)
		return 2
	}
}

// memKeychain is a thread-safe in-memory agy.Keychain so tests never touch macOS login Keychain.
type memKeychain struct {
	mu    sync.RWMutex
	items map[string]string
}

func (m *memKeychain) key(svc, acct string) string { return svc + "\x00" + acct }

func (m *memKeychain) Get(svc, acct string) (string, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.items[m.key(svc, acct)]
	return v, ok, nil
}

func (m *memKeychain) Set(svc, acct, val string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.items == nil {
		m.items = map[string]string{}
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

func credPayload(email, tok string) []byte {
	b, _ := json.Marshal(map[string]any{
		"token": map[string]any{
			"access_token":  tok,
			"token_type":    "Bearer",
			"refresh_token": "r-" + tok,
			"expiry":        "2026-12-31T00:00:00Z",
			"expires_in":    3599,
		},
		"auth_method":    "consumer",
		"id_token_email": email,
	})
	return b
}

func credBlob(email, tok string) string {
	return "go-keyring-base64:" + base64.StdEncoding.EncodeToString(credPayload(email, tok))
}

func newTestStore(t *testing.T) (*agy.Store, *memKeychain) {
	t.Helper()
	dir := t.TempDir()
	kc := &memKeychain{items: map[string]string{}}
	tokenFile := filepath.Join(dir, "cli-token")
	if err := os.WriteFile(tokenFile, credPayload(alice, "tok-alice"), 0o600); err != nil {
		t.Fatalf("write initial token file: %v", err)
	}
	s := &agy.Store{
		KC: kc,
		Cfg: agy.Config{
			ActiveService: "gemini",
			ActiveAccount: "antigravity",
			StoreService:  "agy-switch",
			IndexPath:     filepath.Join(dir, "config", "profiles.json"),
			GeminiDir:     filepath.Join(dir, "gemini"),
			FileTargets:   []string{tokenFile},
		},
	}
	for _, acct := range []struct{ email, tok string }{
		{alice, "tok-alice"},
		{bob, "tok-bob"},
		{charlie, "tok-charlie"},
	} {
		if err := kc.Set("gemini", "antigravity", credBlob(acct.email, acct.tok)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SaveActive(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Use(alice); err != nil {
		t.Fatal(err)
	}
	return s, kc
}

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

func waitForFileOrErr(t *testing.T, path string, errCh <-chan error, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case err := <-errCh:
			t.Fatalf("unexpected early return while waiting for %s: %v", path, err)
		default:
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

func spawnDeadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("/usr/bin/true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run /usr/bin/true: %v", err)
	}
	return cmd.Process.Pid
}

func spawnSupervisorChild(t *testing.T) (pid int, sigFile string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	dir := t.TempDir()
	readyFile := filepath.Join(dir, "sup.ready")
	sigFile = filepath.Join(dir, "sup.usr1")

	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(),
		"AGY_FAKE_ROLE=supervisor",
		"AGY_FAKE_READY_FILE="+readyFile,
		"AGY_FAKE_SIGUSR1_FILE="+sigFile,
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start supervisor child: %v", err)
	}
	reaped := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(reaped)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-reaped
	})
	waitForFile(t, readyFile, 3*time.Second)
	return cmd.Process.Pid, sigFile
}

func TestPIDAccountLedgerPrunesDeadAndMatchesCaseInsensitive(t *testing.T) {
	s, _ := newTestStore(t)
	sy := sessions.New(s)

	deadPID := spawnDeadPID(t)
	livePID, _ := spawnSupervisorChild(t)

	configDir := filepath.Dir(s.Cfg.IndexPath)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ledgerPath := filepath.Join(configDir, "pid_accounts.json")
	staleJSON := fmt.Sprintf(`{%q:%q}`, strconv.Itoa(deadPID), alice)
	if err := os.WriteFile(ledgerPath, []byte(staleJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	if sy.PIDHasAccount(deadPID, alice) {
		t.Fatalf("dead PID %d must not report PIDHasAccount=true", deadPID)
	}
	if sy.PIDHasAccount(0, alice) || sy.PIDHasAccount(-1, alice) {
		t.Fatal("non-positive PID must not report PIDHasAccount=true")
	}

	if err := sy.RecordPIDAccount(livePID, bob); err != nil {
		t.Fatalf("RecordPIDAccount: %v", err)
	}
	if !sy.PIDHasAccount(livePID, "BOB@EXAMPLE.COM") {
		t.Fatalf("expected live PID %d to match bob case-insensitively", livePID)
	}
	if sy.PIDHasAccount(livePID, alice) {
		t.Fatalf("live PID %d recorded for bob must not match alice", livePID)
	}

	raw, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatalf("read pid_accounts.json: %v", err)
	}
	var ledger map[string]string
	if err := json.Unmarshal(raw, &ledger); err != nil {
		t.Fatalf("unmarshal pid_accounts.json: %v", err)
	}
	if _, exists := ledger[strconv.Itoa(deadPID)]; exists {
		t.Fatalf("expected dead PID %d to be pruned from pid_accounts.json, got %v", deadPID, ledger)
	}
	if got := ledger[strconv.Itoa(livePID)]; got != bob {
		t.Fatalf("ledger[%d] = %q, want %q", livePID, got, bob)
	}
}

func TestSupervisorRegistrySignalsLiveSupervisors(t *testing.T) {
	s, _ := newTestStore(t)
	sy := sessions.New(s)

	alicePID, aliceSigFile := spawnSupervisorChild(t)
	bobPID, bobSigFile := spawnSupervisorChild(t)
	deadPID := spawnDeadPID(t)

	if err := sy.RegisterSupervisor(alicePID, alice); err != nil {
		t.Fatalf("RegisterSupervisor(alice): %v", err)
	}
	if err := sy.RegisterSupervisor(bobPID, "BOB@example.com"); err != nil {
		t.Fatalf("RegisterSupervisor(bob): %v", err)
	}
	if err := sy.RegisterSupervisor(deadPID, alice); err != nil {
		t.Fatalf("RegisterSupervisor(dead): %v", err)
	}
	// Registering current process PID must never signal os.Getpid() (which would terminate the test process!).
	if err := sy.RegisterSupervisor(os.Getpid(), alice); err != nil {
		t.Fatalf("RegisterSupervisor(self): %v", err)
	}
	defer sy.UnregisterSupervisor(os.Getpid())

	signaled := sy.SignalSupervisors(bob)
	if signaled != 1 {
		t.Fatalf("SignalSupervisors(bob) = %d, want 1", signaled)
	}

	waitForFile(t, aliceSigFile, 2*time.Second)

	// Give bob supervisor a brief window to ensure no spurious SIGUSR1 was sent.
	time.Sleep(80 * time.Millisecond)
	if _, err := os.Stat(bobSigFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("supervisor already on bob must not receive SIGUSR1 (stat err=%v)", err)
	}

	supDir := filepath.Join(filepath.Dir(s.Cfg.IndexPath), "supervisors")
	deadFile := filepath.Join(supDir, strconv.Itoa(deadPID)+".json")
	if _, err := os.Stat(deadFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale dead supervisor file %s to be removed, stat err=%v", deadFile, err)
	}

	sy.UnregisterSupervisor(alicePID)
	aliceFile := filepath.Join(supDir, strconv.Itoa(alicePID)+".json")
	if _, err := os.Stat(aliceFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected UnregisterSupervisor to remove %s, stat err=%v", aliceFile, err)
	}
}

type fakeHerdrEnv struct {
	t        *testing.T
	stateDir string
	binPath  string
	store    *agy.Store
}

func newFakeHerdrEnv(t *testing.T, s *agy.Store) *fakeHerdrEnv {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	stateDir := filepath.Join(t.TempDir(), "herdr")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir herdr stateDir: %v", err)
	}
	herdrBin := filepath.Join(stateDir, "herdr")
	agyBin := filepath.Join(stateDir, "agy")
	if err := os.Symlink(exe, herdrBin); err != nil {
		t.Fatalf("symlink herdr: %v", err)
	}
	if err := os.Symlink(exe, agyBin); err != nil {
		t.Fatalf("symlink agy: %v", err)
	}

	err = withHerdrState(stateDir, func(st *fakeHerdrState) error {
		st.GeminiDir = s.Cfg.GeminiDir
		if len(s.Cfg.FileTargets) > 0 {
			st.TokenFile = s.Cfg.FileTargets[0]
		}
		return nil
	})
	if err != nil {
		t.Fatalf("init fakeHerdrState: %v", err)
	}

	env := &fakeHerdrEnv{
		t:        t,
		stateDir: stateDir,
		binPath:  herdrBin,
		store:    s,
	}
	t.Cleanup(func() {
		st := env.snapshot()
		for _, pid := range st.SpawnedPIDs {
			if pid > 0 && pid != os.Getpid() {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	return env
}

func (e *fakeHerdrEnv) client() *herdr.Client {
	return &herdr.Client{Bin: e.binPath, Env: map[string]string{"HERDR_ENV": "1"}}
}

func (e *fakeHerdrEnv) newClientFunc() func() (*herdr.Client, error) {
	return func() (*herdr.Client, error) {
		return e.client(), nil
	}
}

func (e *fakeHerdrEnv) snapshot() fakeHerdrState {
	e.t.Helper()
	var snap fakeHerdrState
	if err := withHerdrState(e.stateDir, func(st *fakeHerdrState) error {
		snap = *st
		return nil
	}); err != nil {
		e.t.Fatalf("snapshot herdr state: %v", err)
	}
	return snap
}

func (e *fakeHerdrEnv) addAgyPane(pane herdr.Pane, convID string, argv []string) int {
	e.t.Helper()
	if pane.Agent == "" {
		pane.Agent = "agy"
	}
	if len(argv) == 0 {
		argv = []string{"agy"}
	}
	err := withHerdrState(e.stateDir, func(st *fakeHerdrState) error {
		st.PanesOrder = append(st.PanesOrder, pane.PaneID)
		st.Panes[pane.PaneID] = pane
		return nil
	})
	if err != nil {
		e.t.Fatalf("register pane %s: %v", pane.PaneID, err)
	}

	readyFile := filepath.Join(e.stateDir, "init_ready_"+strings.ReplaceAll(pane.PaneID, ":", "_"))
	argvJSON, _ := json.Marshal(argv)
	agyBin := filepath.Join(e.stateDir, "agy")

	cmd := exec.Command(agyBin, argv[1:]...)
	tokenFile := ""
	if len(e.store.Cfg.FileTargets) > 0 {
		tokenFile = e.store.Cfg.FileTargets[0]
	}
	cmd.Env = append(os.Environ(),
		"AGY_FAKE_ROLE=agy",
		"AGY_FAKE_STATE_DIR="+e.stateDir,
		"AGY_FAKE_PANE_ID="+pane.PaneID,
		"AGY_FAKE_GEMINI_DIR="+e.store.Cfg.GeminiDir,
		"AGY_FAKE_TOKEN_FILE="+tokenFile,
		"AGY_FAKE_READY_FILE="+readyFile,
		"AGY_FAKE_INITIAL_CONV="+convID,
		"AGY_FAKE_ARGV_JSON="+string(argvJSON),
	)
	if err := cmd.Start(); err != nil {
		e.t.Fatalf("start initial agy for %s: %v", pane.PaneID, err)
	}
	reaped := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(reaped)
	}()
	e.t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-reaped
	})
	waitForFile(e.t, readyFile, 3*time.Second)
	return cmd.Process.Pid
}

func newFastSyncer(s *agy.Store, fh *fakeHerdrEnv) *sessions.Syncer {
	sy := sessions.New(s)
	if fh != nil {
		sy.NewHerdr = fh.newClientFunc()
	}
	// Keep real process/flock mechanics with brisk test timings.
	sy.StopTimeout = 3 * time.Second
	sy.UnlockTimeout = 3 * time.Second
	sy.StartTimeout = 3 * time.Second
	sy.WaitIdleTimeout = 5 * time.Second
	sy.StaggerDelay = 20 * time.Millisecond
	sy.LockWait = 150 * time.Millisecond
	sy.SettleDelay = 40 * time.Millisecond
	sy.Ancestors = func() map[int]bool { return map[int]bool{os.Getpid(): true} }
	return sy
}

func TestAfterSwitchGracefulWhenHerdrUnavailable(t *testing.T) {
	ctx := context.Background()

	t.Run("NewHerdr error returns zero error and preserves signaled supervisor count", func(t *testing.T) {
		s, _ := newTestStore(t)
		supPID, supSigFile := spawnSupervisorChild(t)

		sy := sessions.New(s)
		if err := sy.RegisterSupervisor(supPID, alice); err != nil {
			t.Fatal(err)
		}
		sy.NewHerdr = func() (*herdr.Client, error) {
			return nil, errors.New("herdr binary not found")
		}

		if _, err := s.Use(bob); err != nil {
			t.Fatal(err)
		}
		sum, err := sy.AfterSwitch(ctx, bob)
		if err != nil {
			t.Fatalf("AfterSwitch() unexpected error: %v", err)
		}
		want := sessions.Summary{Restarted: 0, Queued: 1}
		if sum != want {
			t.Fatalf("AfterSwitch() = %+v, want %+v", sum, want)
		}
		waitForFile(t, supSigFile, 2*time.Second)
	})

	t.Run("herdr pane list failure returns Summary{}, nil", func(t *testing.T) {
		s, _ := newTestStore(t)
		fh := newFakeHerdrEnv(t, s)
		if err := withHerdrState(fh.stateDir, func(st *fakeHerdrState) error {
			st.FailList = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		sy := newFastSyncer(s, fh)
		if _, err := s.Use(bob); err != nil {
			t.Fatal(err)
		}
		sum, err := sy.AfterSwitch(ctx, bob)
		if err != nil {
			t.Fatalf("AfterSwitch() unexpected error: %v", err)
		}
		if sum != (sessions.Summary{}) {
			t.Fatalf("AfterSwitch() = %+v, want empty Summary", sum)
		}
	})
}

func TestAfterSwitchRestartsFocusedIdleAndQueuesRest(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	fh := newFakeHerdrEnv(t, s)

	focusedOldPID := fh.addAgyPane(
		herdr.Pane{PaneID: "w1:pFocused", Agent: "agy", AgentStatus: "idle", Focused: true, CWD: "/repo/a"},
		"conv-focused",
		[]string{"agy", "--dangerously-skip-permissions", "-p", "one-shot prompt", "--conversation=conv-focused"},
	)
	unfocusedOldPID := fh.addAgyPane(
		herdr.Pane{PaneID: "w1:pIdle2", Agent: "agy", AgentStatus: "idle", Focused: false, CWD: "/repo/b"},
		"conv-idle2",
		[]string{"agy", "--model", "pro"},
	)
	workingOldPID := fh.addAgyPane(
		herdr.Pane{PaneID: "w1:pWork", Agent: "agy", AgentStatus: "working", Focused: false, CWD: "/repo/c"},
		"conv-work",
		[]string{"agy"},
	)

	sy := newFastSyncer(s, fh)
	var bgEmails []string
	sy.SpawnBackground = func(email string) error {
		bgEmails = append(bgEmails, email)
		return nil
	}

	if _, err := s.Use(bob); err != nil {
		t.Fatal(err)
	}
	sum, err := sy.AfterSwitch(ctx, bob)
	if err != nil {
		t.Fatalf("AfterSwitch() error: %v", err)
	}
	wantSum := sessions.Summary{Restarted: 1, Queued: 2}
	if sum != wantSum {
		t.Fatalf("AfterSwitch() = %+v, want %+v", sum, wantSum)
	}

	if len(bgEmails) != 1 || bgEmails[0] != bob {
		t.Fatalf("SpawnBackground calls = %v, want [%s]", bgEmails, bob)
	}

	// Old focused PID must have exited cleanly; unfocused idle and working PIDs must still be untouched.
	if pidIsLive(focusedOldPID) {
		t.Fatalf("expected focused old PID %d to be stopped", focusedOldPID)
	}
	if !pidIsLive(unfocusedOldPID) {
		t.Fatalf("expected unfocused idle PID %d to remain running for background reconcile", unfocusedOldPID)
	}
	if !pidIsLive(workingOldPID) {
		t.Fatalf("expected working PID %d to remain running until idle", workingOldPID)
	}

	snap := fh.snapshot()
	gotCmds := snap.RunCommands["w1:pFocused"]
	wantCmd := "agy --dangerously-skip-permissions --conversation=conv-focused"
	if len(gotCmds) != 1 || gotCmds[0] != wantCmd {
		t.Fatalf("w1:pFocused run commands = %q, want [%q]", gotCmds, wantCmd)
	}
	if len(snap.RunCommands["w1:pIdle2"]) != 0 || len(snap.RunCommands["w1:pWork"]) != 0 {
		t.Fatalf("unexpected synchronous RunInPane on non-focused/working panes: %+v", snap.RunCommands)
	}

	// New focused PID must be recorded in pid_accounts.json for bob and holding conv-focused flock.
	focusedProcs := snap.Procs["w1:pFocused"]
	if len(focusedProcs) != 1 || focusedProcs[0].PID == focusedOldPID || !pidIsLive(focusedProcs[0].PID) {
		t.Fatalf("expected live relaunched agy in w1:pFocused, got %+v", focusedProcs)
	}
	newFocusedPID := focusedProcs[0].PID
	if !sy.PIDHasAccount(newFocusedPID, bob) {
		t.Fatalf("expected new focused PID %d to be recorded for %s", newFocusedPID, bob)
	}
	if !s.IsConversationLocked("conv-focused") {
		t.Fatal("expected relaunched agy to hold BSD flock on conv-focused")
	}
}

func TestAfterSwitchSkipsAncestorFocusedAndSignalsWrappedPane(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	fh := newFakeHerdrEnv(t, s)

	// Focused idle pane is our own ancestor (e.g. user ran `! agy-switch use bob` inside agy).
	ancestorPID := fh.addAgyPane(
		herdr.Pane{PaneID: "w1:pSelf", Agent: "agy", AgentStatus: "idle", Focused: true, CWD: "/repo/self"},
		"conv-self",
		[]string{"agy"},
	)

	// Wrapped pane supervised by `agy-switch` wrapper process (and also registered in supervisors/).
	wrapperPID, wrapperSigFile := spawnSupervisorChild(t)
	wrappedAgyPID := fh.addAgyPane(
		herdr.Pane{PaneID: "w1:pWrapped", Agent: "agy", AgentStatus: "idle", Focused: false, CWD: "/repo/wrap"},
		"conv-wrap",
		[]string{"agy"},
	)
	if err := withHerdrState(fh.stateDir, func(st *fakeHerdrState) error {
		st.Procs["w1:pWrapped"] = append([]herdr.Proc{{
			PID:   wrapperPID,
			Name:  "agy-switch",
			Argv0: "/usr/local/bin/agy-switch",
			Argv:  []string{"agy-switch", "start"},
		}}, st.Procs["w1:pWrapped"]...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	sy := newFastSyncer(s, fh)
	if err := sy.RegisterSupervisor(wrapperPID, alice); err != nil {
		t.Fatal(err)
	}
	sy.Ancestors = func() map[int]bool {
		return map[int]bool{os.Getpid(): true, ancestorPID: true}
	}
	var bgCalled bool
	sy.SpawnBackground = func(email string) error {
		bgCalled = true
		return nil
	}

	if _, err := s.Use(bob); err != nil {
		t.Fatal(err)
	}
	sum, err := sy.AfterSwitch(ctx, bob)
	if err != nil {
		t.Fatalf("AfterSwitch() error: %v", err)
	}
	// 0 synchronously restarted; 1 supervisor/wrapper (not double-counted!) + 1 deferred ancestor pane = 2 queued.
	want := sessions.Summary{Restarted: 0, Queued: 2}
	if sum != want {
		t.Fatalf("AfterSwitch() = %+v, want %+v", sum, want)
	}
	if !bgCalled {
		t.Fatal("expected SpawnBackground to be called for deferred ancestor pane")
	}
	if !pidIsLive(ancestorPID) {
		t.Fatal("ancestor focused agy must NOT be synchronously killed by AfterSwitch")
	}
	if !pidIsLive(wrappedAgyPID) {
		t.Fatal("wrapped pane agy must not be killed directly via StopAgyGracefully")
	}
	waitForFile(t, wrapperSigFile, 2*time.Second)
	snap := fh.snapshot()
	if len(snap.RunCommands["w1:pWrapped"]) != 0 {
		t.Fatalf("must not RunInPane on wrapped pane, got %v", snap.RunCommands["w1:pWrapped"])
	}
}

func TestAfterSwitchStartupRaceGuardRetriesOnce(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	fh := newFakeHerdrEnv(t, s)

	oldPID := fh.addAgyPane(
		herdr.Pane{PaneID: "w1:pRace", Agent: "agy", AgentStatus: "idle", Focused: true, CWD: "/repo/race"},
		"conv-race",
		[]string{"agy"},
	)

	// Arm a one-shot stale overwrite of cli-token back to alice during the first relaunch.
	if err := withHerdrState(fh.stateDir, func(st *fakeHerdrState) error {
		st.RaceOverwriteOnce = true
		st.RaceOverwritePayload = string(credPayload(alice, "stale-refresh"))
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	sy := newFastSyncer(s, fh)
	sy.SpawnBackground = func(string) error { return nil }

	if _, err := s.Use(bob); err != nil {
		t.Fatal(err)
	}
	sum, err := sy.AfterSwitch(ctx, bob)
	if err != nil {
		t.Fatalf("AfterSwitch() error: %v", err)
	}
	if sum != (sessions.Summary{Restarted: 1, Queued: 0}) {
		t.Fatalf("AfterSwitch() = %+v, want Restarted=1 Queued=0", sum)
	}

	snap := fh.snapshot()
	if gotRuns := len(snap.RunCommands["w1:pRace"]); gotRuns != 2 {
		t.Fatalf("expected 2 RunInPane calls due to retry-once race guard, got %d (%v)", gotRuns, snap.RunCommands["w1:pRace"])
	}
	ok, err := s.ActiveMatches(bob)
	if err != nil || !ok {
		t.Fatalf("expected Store.ActiveMatches(bob) == true after race retry, got ok=%v err=%v", ok, err)
	}
	finalProcs := snap.Procs["w1:pRace"]
	if len(finalProcs) != 1 || finalProcs[0].PID == oldPID || !sy.PIDHasAccount(finalProcs[0].PID, bob) {
		t.Fatalf("expected final retried PID recorded for bob, got %+v", finalProcs)
	}
}

func TestReconcileAllRollsIdleAndWaitsForWorking(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	fh := newFakeHerdrEnv(t, s)

	// Populate last_conversations.json for /repo/blank to verify blank panes with no open lock stay blank.
	if err := os.MkdirAll(filepath.Dir(s.LastConversationsPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.LastConversationsPath(), []byte(`{"/repo/blank":"cached-conv-must-not-be-used"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	alreadyBobPID := fh.addAgyPane(
		herdr.Pane{PaneID: "w1:pFocused", Agent: "agy", AgentStatus: "idle", Focused: true, CWD: "/repo/a"},
		"conv-focused",
		[]string{"agy", "--conversation=conv-focused"},
	)
	customAgyPath := filepath.Join(fh.stateDir, "agy")
	idleConvOldPID := fh.addAgyPane(
		herdr.Pane{PaneID: "w1:pIdleConv", Agent: "agy", AgentStatus: "idle", Focused: false, CWD: "/repo/b"},
		"conv-idle",
		[]string{customAgyPath, "--model", "pro", "--resume", "conv-idle"},
	)
	idleBlankOldPID := fh.addAgyPane(
		herdr.Pane{PaneID: "w1:pIdleBlank", Agent: "agy", AgentStatus: "idle", Focused: false, CWD: "/repo/blank"},
		"", // brand-new blank pane with no open presence lock
		[]string{"agy", "--dangerously-skip-permissions"},
	)
	workingOldPID := fh.addAgyPane(
		herdr.Pane{PaneID: "w1:pWorking", Agent: "agy", AgentStatus: "working", Focused: false, CWD: "/repo/work"},
		"conv-work",
		[]string{"agy", "--effort", "high"},
	)

	gateFile := filepath.Join(fh.stateDir, "release_working.gate")
	if err := withHerdrState(fh.stateDir, func(st *fakeHerdrState) error {
		st.WaitGates["w1:pWorking"] = gateFile
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Use(bob); err != nil {
		t.Fatal(err)
	}
	sy := newFastSyncer(s, fh)
	if err := sy.RecordPIDAccount(alreadyBobPID, bob); err != nil {
		t.Fatal(err)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- sy.ReconcileAll(ctx, bob)
	}()

	// Wait until ReconcileAll reaches WaitIdle on w1:pWorking.
	waitForFileOrErr(t, filepath.Join(fh.stateDir, "waiting_w1_pWorking"), errCh, 25*time.Second)

	// While waiting on the working pane, sync.lock MUST already be released!
	syncLockPath := filepath.Join(filepath.Dir(s.Cfg.IndexPath), "sync.lock")
	lf, err := os.OpenFile(syncLockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open sync.lock: %v", err)
	}
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lf.Close()
		t.Fatalf("sync.lock must be released before waiting on working panes, got flock err: %v", err)
	}
	_ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
	_ = lf.Close()

	// Verify focused pane (already on bob) was skipped, both idle panes rolled, and working pane is still running.
	midSnap := fh.snapshot()
	if !pidIsLive(alreadyBobPID) || len(midSnap.RunCommands["w1:pFocused"]) != 0 {
		t.Fatalf("expected already-restarted focused PID %d to be skipped", alreadyBobPID)
	}
	if pidIsLive(idleConvOldPID) {
		t.Fatalf("expected unfocused idle PID %d to have been stopped", idleConvOldPID)
	}
	if pidIsLive(idleBlankOldPID) {
		t.Fatalf("expected unfocused blank idle PID %d to have been stopped", idleBlankOldPID)
	}
	if !pidIsLive(workingOldPID) {
		t.Fatalf("expected working PID %d to remain alive until agent wait completes", workingOldPID)
	}

	wantIdleConvCmd := customAgyPath + " --model pro --conversation=conv-idle"
	if cmds := midSnap.RunCommands["w1:pIdleConv"]; len(cmds) != 1 || cmds[0] != wantIdleConvCmd {
		t.Fatalf("w1:pIdleConv commands = %q, want [%q]", cmds, wantIdleConvCmd)
	}
	// Blank pane must NOT include --conversation!
	if cmds := midSnap.RunCommands["w1:pIdleBlank"]; len(cmds) != 1 || cmds[0] != "agy --dangerously-skip-permissions" {
		t.Fatalf("w1:pIdleBlank commands = %q, want [\"agy --dangerously-skip-permissions\"] (blank stays blank)", cmds)
	}

	// Now release the working pane so herdr agent wait completes and transitions status to idle.
	if err := os.WriteFile(gateFile, []byte("idle\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("ReconcileAll() returned error: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for ReconcileAll to finish")
	}

	finalSnap := fh.snapshot()
	if pidIsLive(workingOldPID) {
		t.Fatalf("expected working old PID %d to be stopped after becoming idle", workingOldPID)
	}
	if cmds := finalSnap.RunCommands["w1:pWorking"]; len(cmds) != 1 || cmds[0] != "agy --effort high --conversation=conv-work" {
		t.Fatalf("w1:pWorking commands = %q, want [\"agy --effort high --conversation=conv-work\"]", cmds)
	}

	// Confirm exact `herdr agent wait` flags were invoked.
	foundWait := false
	for _, call := range finalSnap.Calls {
		if len(call) >= 9 &&
			call[0] == "agent" && call[1] == "wait" && call[2] == "w1:pWorking" &&
			call[3] == "--until" && call[4] == "idle" &&
			call[5] == "--until" && call[6] == "done" &&
			call[7] == "--until" && call[8] == "blocked" {
			foundWait = true
			break
		}
	}
	if !foundWait {
		t.Fatalf("expected herdr agent wait --until idle --until done --until blocked call, got calls: %v", finalSnap.Calls)
	}

	for _, paneID := range []string{"w1:pIdleConv", "w1:pIdleBlank", "w1:pWorking"} {
		procs := finalSnap.Procs[paneID]
		if len(procs) != 1 || !sy.PIDHasAccount(procs[0].PID, bob) {
			t.Fatalf("expected restarted pane %s PID to be recorded for %s, got %+v", paneID, bob, procs)
		}
	}
}

func TestReconcileAllAbortsWhenSuperseded(t *testing.T) {
	ctx := context.Background()

	t.Run("aborts immediately when active account already changed before start", func(t *testing.T) {
		s, _ := newTestStore(t)
		fh := newFakeHerdrEnv(t, s)

		idlePID := fh.addAgyPane(
			herdr.Pane{PaneID: "w1:pIdle", Agent: "agy", AgentStatus: "idle", Focused: false, CWD: "/repo/a"},
			"conv-a",
			[]string{"agy"},
		)

		// Superseded: store switched to charlie before ReconcileAll(bob) runs.
		if _, err := s.Use(charlie); err != nil {
			t.Fatal(err)
		}

		sy := newFastSyncer(s, fh)
		if err := sy.ReconcileAll(ctx, bob); err != nil {
			t.Fatalf("ReconcileAll() unexpected error: %v", err)
		}

		if !pidIsLive(idlePID) {
			t.Fatalf("superseded ReconcileAll must not stop PID %d", idlePID)
		}
		snap := fh.snapshot()
		if len(snap.RunCommands["w1:pIdle"]) != 0 {
			t.Fatalf("superseded ReconcileAll must not RunInPane, got %v", snap.RunCommands["w1:pIdle"])
		}
	})

	t.Run("aborts waiting working pane when superseded mid-reconcile", func(t *testing.T) {
		s, _ := newTestStore(t)
		fh := newFakeHerdrEnv(t, s)

		idlePID := fh.addAgyPane(
			herdr.Pane{PaneID: "w1:pIdle", Agent: "agy", AgentStatus: "idle", Focused: false, CWD: "/repo/a"},
			"conv-a",
			[]string{"agy"},
		)
		workPID := fh.addAgyPane(
			herdr.Pane{PaneID: "w1:pWork", Agent: "agy", AgentStatus: "working", Focused: false, CWD: "/repo/b"},
			"conv-b",
			[]string{"agy"},
		)

		gateFile := filepath.Join(fh.stateDir, "superseded_work.gate")
		if err := withHerdrState(fh.stateDir, func(st *fakeHerdrState) error {
			st.WaitGates["w1:pWork"] = gateFile
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		if _, err := s.Use(bob); err != nil {
			t.Fatal(err)
		}
		sy := newFastSyncer(s, fh)

		errCh := make(chan error, 1)
		go func() {
			errCh <- sy.ReconcileAll(ctx, bob)
		}()

		waitForFileOrErr(t, filepath.Join(fh.stateDir, "waiting_w1_pWork"), errCh, 25*time.Second)
		if pidIsLive(idlePID) {
			t.Fatalf("expected initial ready pane PID %d to have rolled onto bob before supersede", idlePID)
		}

		// User switches to charlie while w1:pWork is still working!
		if _, err := s.Use(charlie); err != nil {
			t.Fatal(err)
		}
		// Now w1:pWork finishes its turn.
		if err := os.WriteFile(gateFile, []byte("idle\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("ReconcileAll() unexpected error: %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("timed out waiting for superseded ReconcileAll to exit")
		}

		// Stale ReconcileAll(bob) must NOT have stopped or restarted w1:pWork onto bob!
		if !pidIsLive(workPID) {
			t.Fatalf("superseded ReconcileAll(bob) must leave w1:pWork PID %d untouched for charlie reconciler", workPID)
		}
		snap := fh.snapshot()
		if len(snap.RunCommands["w1:pWork"]) != 0 {
			t.Fatalf("superseded ReconcileAll(bob) must not RunInPane on w1:pWork, got %v", snap.RunCommands["w1:pWork"])
		}
	})
}
