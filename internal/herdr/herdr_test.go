//go:build unix

package herdr_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pi-dal/agy-switch/internal/herdr"
)

func writeExecutable(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write executable %s: %v", path, err)
	}
}

func TestPaneEffectiveCWD(t *testing.T) {
	tests := []struct {
		name string
		pane herdr.Pane
		want string
	}{
		{
			name: "prefers foreground cwd when non-empty",
			pane: herdr.Pane{CWD: "/workspace/root", ForegroundCWD: "/workspace/root/sub"},
			want: "/workspace/root/sub",
		},
		{
			name: "falls back to pane cwd when foreground cwd is empty",
			pane: herdr.Pane{CWD: "/workspace/root", ForegroundCWD: ""},
			want: "/workspace/root",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.pane.EffectiveCWD(); got != tc.want {
				t.Fatalf("EffectiveCWD() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNewBinaryDiscovery(t *testing.T) {
	t.Run("uses HERDR_BIN_PATH when executable exists", func(t *testing.T) {
		bin := filepath.Join(t.TempDir(), "custom-herdr")
		writeExecutable(t, bin, "#!/bin/sh\nexit 0\n")
		t.Setenv("HERDR_BIN_PATH", bin)

		c, err := herdr.New()
		if err != nil {
			t.Fatalf("New() unexpected error: %v", err)
		}
		if c.Bin != bin {
			t.Fatalf("c.Bin = %q, want %q", c.Bin, bin)
		}
	})

	t.Run("returns error when HERDR_BIN_PATH does not exist", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing-herdr")
		t.Setenv("HERDR_BIN_PATH", missing)

		if _, err := herdr.New(); err == nil {
			t.Fatal("New() expected error for missing HERDR_BIN_PATH, got nil")
		}
	})

	t.Run("discovers herdr via PATH when HERDR_BIN_PATH is unset", func(t *testing.T) {
		dir := t.TempDir()
		bin := filepath.Join(dir, "herdr")
		writeExecutable(t, bin, "#!/bin/sh\nexit 0\n")
		t.Setenv("HERDR_BIN_PATH", "")
		t.Setenv("PATH", dir)

		c, err := herdr.New()
		if err != nil {
			t.Fatalf("New() unexpected error: %v", err)
		}
		if c.Bin != bin {
			t.Fatalf("c.Bin = %q, want %q", c.Bin, bin)
		}
	})
}

func TestClientInHerdr(t *testing.T) {
	// Ensure ambient host HERDR_* variables do not leak when c.Env is non-nil.
	t.Setenv("HERDR_ENV", "1")
	t.Setenv("HERDR_PANE_ID", "w1:p1")

	tests := []struct {
		name string
		env  map[string]string
		want bool
	}{
		{
			name: "isolated empty override ignores host env",
			env:  map[string]string{},
			want: false,
		},
		{
			name: "HERDR_ENV=0 is not in herdr",
			env:  map[string]string{"HERDR_ENV": "0"},
			want: false,
		},
		{
			name: "HERDR_ENV=1 detects herdr",
			env:  map[string]string{"HERDR_ENV": "1"},
			want: true,
		},
		{
			name: "HERDR_ACTIVE_PANE_ID detects herdr",
			env:  map[string]string{"HERDR_ACTIVE_PANE_ID": "w2:p1"},
			want: true,
		},
		{
			name: "HERDR_PANE_ID detects herdr",
			env:  map[string]string{"HERDR_PANE_ID": "w2:p2"},
			want: true,
		},
		{
			name: "nil Env reads process environment",
			env:  nil,
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := &herdr.Client{Bin: "/bin/true", Env: tc.env}
			if got := c.InHerdr(); got != tc.want {
				t.Fatalf("InHerdr() = %v, want %v", got, tc.want)
			}
		})
	}
}

type fakeHerdr struct {
	dir     string
	bin     string
	argsLog string
}

func newFakeHerdr(t *testing.T) *fakeHerdr {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "herdr")
	argsLog := filepath.Join(dir, "args.log")

	script := `#!/bin/sh
set -eu
DIR="` + dir + `"
LOG="` + argsLog + `"

{
  first=1
  for arg in "$@"; do
    if [ "$first" -eq 1 ]; then
      printf '%s' "$arg"
      first=0
    else
      printf '\t%s' "$arg"
    fi
  done
  printf '\n'
} >> "$LOG"

cmd="${1:-} ${2:-}"
case "$cmd" in
  "pane list")
    if [ -f "$DIR/list.err" ]; then
      cat "$DIR/list.err" >&2
      exit 1
    fi
    if [ -f "$DIR/list.warn" ]; then
      cat "$DIR/list.warn" >&2
    fi
    cat "$DIR/list.json"
    ;;
  "pane get")
    id="${3:-}"
    safe=$(printf '%s' "$id" | tr ':' '_')
    if [ -f "$DIR/get_${safe}.json" ]; then
      cat "$DIR/get_${safe}.json"
    else
      printf 'pane not found: %s\n' "$id" >&2
      exit 1
    fi
    ;;
  "pane process-info")
    if [ "${3:-}" != "--pane" ]; then
      printf 'expected --pane flag, got %s\n' "${3:-}" >&2
      exit 2
    fi
    id="${4:-}"
    safe=$(printf '%s' "$id" | tr ':' '_')
    if [ -x "$DIR/proc_${safe}.sh" ]; then
      "$DIR/proc_${safe}.sh"
    elif [ -f "$DIR/proc_${safe}.json" ]; then
      cat "$DIR/proc_${safe}.json"
    else
      printf 'process-info not found: %s\n' "$id" >&2
      exit 1
    fi
    ;;
  "agent wait")
    if [ -f "$DIR/wait.err" ]; then
      cat "$DIR/wait.err" >&2
      exit 1
    fi
    printf '{"id":"cli:agent:wait","result":{"status":"idle"}}\n'
    ;;
  "pane run")
    if [ -f "$DIR/run.err" ]; then
      cat "$DIR/run.err" >&2
      exit 1
    fi
    printf '{"id":"cli:pane:run","result":{"ok":true}}\n'
    ;;
  *)
    printf 'unexpected command: %s\n' "$*" >&2
    exit 2
    ;;
esac
`
	writeExecutable(t, bin, script)
	return &fakeHerdr{dir: dir, bin: bin, argsLog: argsLog}
}

func (f *fakeHerdr) writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write fixture %s: %v", name, err)
	}
}

func (f *fakeHerdr) writeScript(t *testing.T, name, content string) {
	t.Helper()
	writeExecutable(t, filepath.Join(f.dir, name), content)
}

func (f *fakeHerdr) recordedCalls(t *testing.T) [][]string {
	t.Helper()
	raw, err := os.ReadFile(f.argsLog)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read args log: %v", err)
	}
	trimmed := strings.TrimRight(string(raw), "\n")
	if trimmed == "" {
		return nil
	}
	lines := strings.Split(trimmed, "\n")
	out := make([][]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, strings.Split(line, "\t"))
	}
	return out
}

func TestClientCLICommands(t *testing.T) {
	ctx := context.Background()

	t.Run("ListPanes parses real envelope even when stderr has diagnostics", func(t *testing.T) {
		fh := newFakeHerdr(t)
		fh.writeFile(t, "list.warn", "herdr: minor socket notice\n")
		fh.writeFile(t, "list.json", `{
  "id": "cli:pane:list",
  "result": {
    "panes": [
      {
        "agent": "agy",
        "agent_status": "idle",
        "cwd": "/Users/pi-dal/Developer/agy-switch",
        "focused": true,
        "foreground_cwd": "/Users/pi-dal/Developer/agy-switch/cmd",
        "pane_id": "w2:pNB",
        "revision": 2,
        "scroll": {"max_offset_from_bottom": 178, "offset_from_bottom": 0, "viewport_rows": 56},
        "tab_id": "w2:tEF",
        "terminal_id": "term_6623463a6ec961",
        "terminal_title": "\u001b]0;agy --resume\u0007",
        "terminal_title_stripped": "agy --resume",
        "workspace_id": "w2"
      }
    ],
    "type": "pane_list"
  }
}`)
		c := &herdr.Client{Bin: fh.bin, Env: map[string]string{}}
		panes, err := c.ListPanes(ctx)
		if err != nil {
			t.Fatalf("ListPanes() error: %v", err)
		}
		want := []herdr.Pane{
			{
				PaneID:        "w2:pNB",
				TabID:         "w2:tEF",
				WorkspaceID:   "w2",
				Agent:         "agy",
				AgentStatus:   "idle",
				CWD:           "/Users/pi-dal/Developer/agy-switch",
				ForegroundCWD: "/Users/pi-dal/Developer/agy-switch/cmd",
				Focused:       true,
				Title:         "agy --resume",
			},
		}
		if !reflect.DeepEqual(panes, want) {
			t.Fatalf("ListPanes() = %+v, want %+v", panes, want)
		}
	})

	t.Run("GetPane and GetProcessInfo parse real envelopes and propagate CLI errors", func(t *testing.T) {
		fh := newFakeHerdr(t)
		fh.writeFile(t, "get_w2_pNB.json", `{
  "id": "cli:pane:get",
  "result": {
    "pane": {
      "agent": "agy",
      "agent_status": "working",
      "cwd": "/repo",
      "focused": false,
      "foreground_cwd": "/repo/pkg",
      "pane_id": "w2:pNB",
      "revision": 4,
      "scroll": {"max_offset_from_bottom": 10, "offset_from_bottom": 0, "viewport_rows": 40},
      "tab_id": "w2:tEF",
      "terminal_id": "term_1",
      "terminal_title": "agy",
      "terminal_title_stripped": "agy",
      "workspace_id": "w2"
    },
    "type": "pane_info"
  }
}`)
		fh.writeFile(t, "proc_w2_pNB.json", `{
  "id": "cli:pane:process_info",
  "result": {
    "process_info": {
      "foreground_process_group_id": 44643,
      "foreground_processes": [
        {
          "argv": ["agy", "--dangerously-skip-permissions"],
          "argv0": "/opt/homebrew/bin/agy",
          "cmdline": "agy --dangerously-skip-permissions",
          "cwd": "/repo/pkg",
          "name": "agy",
          "pid": 44643
        }
      ],
      "pane_id": "w2:pNB",
      "shell_pid": 24524
    },
    "type": "pane_process_info"
  }
}`)
		c := &herdr.Client{Bin: fh.bin, Env: map[string]string{}}

		pane, err := c.GetPane(ctx, "w2:pNB")
		if err != nil {
			t.Fatalf("GetPane() error: %v", err)
		}
		if pane.PaneID != "w2:pNB" || pane.AgentStatus != "working" || pane.EffectiveCWD() != "/repo/pkg" {
			t.Fatalf("GetPane() unexpected pane: %+v", pane)
		}

		info, err := c.GetProcessInfo(ctx, "w2:pNB")
		if err != nil {
			t.Fatalf("GetProcessInfo() error: %v", err)
		}
		wantInfo := herdr.ProcessInfo{
			PaneID:         "w2:pNB",
			ShellPID:       24524,
			ForegroundPGID: 44643,
			ForegroundProcesses: []herdr.Proc{
				{
					PID:     44643,
					Name:    "agy",
					Argv0:   "/opt/homebrew/bin/agy",
					Argv:    []string{"agy", "--dangerously-skip-permissions"},
					Cmdline: "agy --dangerously-skip-permissions",
					CWD:     "/repo/pkg",
				},
			},
		}
		if !reflect.DeepEqual(info, wantInfo) {
			t.Fatalf("GetProcessInfo() = %+v, want %+v", info, wantInfo)
		}

		if _, err := c.GetPane(ctx, "w9:pMissing"); err == nil || !strings.Contains(err.Error(), "pane not found: w9:pMissing") {
			t.Fatalf("GetPane(missing) error = %v, want stderr message included", err)
		}
	})

	t.Run("WaitIdle and RunInPane pass exact CLI arguments", func(t *testing.T) {
		fh := newFakeHerdr(t)
		c := &herdr.Client{Bin: fh.bin, Env: map[string]string{}}

		if err := c.WaitIdle(ctx, "w2:pNB", 3500*time.Millisecond); err != nil {
			t.Fatalf("WaitIdle() error: %v", err)
		}
		if err := c.RunInPane(ctx, "w2:pNB", "agy --resume conv-42"); err != nil {
			t.Fatalf("RunInPane() error: %v", err)
		}

		gotCalls := fh.recordedCalls(t)
		wantCalls := [][]string{
			{"agent", "wait", "w2:pNB", "--until", "idle", "--until", "done", "--until", "blocked", "--timeout", "3500"},
			{"pane", "run", "w2:pNB", "agy --resume conv-42"},
		}
		if !reflect.DeepEqual(gotCalls, wantCalls) {
			t.Fatalf("recorded CLI calls = %#v, want %#v", gotCalls, wantCalls)
		}
	})
}

func TestFindAgyProcess(t *testing.T) {
	tests := []struct {
		name   string
		procs  []herdr.Proc
		wantOK bool
		wantID int
	}{
		{
			name:   "empty process list",
			procs:  nil,
			wantOK: false,
		},
		{
			name: "ignores agy-switch and zsh",
			procs: []herdr.Proc{
				{PID: 100, Name: "zsh", Argv0: "-zsh", Argv: []string{"-zsh"}},
				{PID: 101, Name: "agy-switch", Argv0: "/usr/local/bin/agy-switch", Argv: []string{"/usr/local/bin/agy-switch", "handoff"}},
			},
			wantOK: false,
		},
		{
			name: "matches by Name == agy and picks first match",
			procs: []herdr.Proc{
				{PID: 201, Name: "agy"},
				{PID: 202, Name: "agy"},
			},
			wantOK: true,
			wantID: 201,
		},
		{
			name: "matches by filepath.Base(Argv0) == agy",
			procs: []herdr.Proc{
				{PID: 301, Name: "node", Argv0: "/opt/homebrew/bin/agy"},
			},
			wantOK: true,
			wantID: 301,
		},
		{
			name: "matches by filepath.Base(Argv[0]) == agy",
			procs: []herdr.Proc{
				{PID: 401, Name: "wrapper", Argv0: "", Argv: []string{"/Users/pi-dal/.local/bin/agy", "--resume"}},
			},
			wantOK: true,
			wantID: 401,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := herdr.FindAgyProcess(herdr.ProcessInfo{ForegroundProcesses: tc.procs})
			if ok != tc.wantOK {
				t.Fatalf("FindAgyProcess() ok = %v, want %v (got=%+v)", ok, tc.wantOK, got)
			}
			if tc.wantOK && got.PID != tc.wantID {
				t.Fatalf("FindAgyProcess() PID = %d, want %d", got.PID, tc.wantID)
			}
		})
	}
}

func TestHasNonAgyWrapper(t *testing.T) {
	tests := []struct {
		name    string
		procs   []herdr.Proc
		wantPID int
		wantOK  bool
	}{
		{
			name:   "empty foreground processes",
			procs:  nil,
			wantOK: false,
		},
		{
			name: "bare agy without wrapper",
			procs: []herdr.Proc{
				{PID: 201, Name: "agy", Argv0: "/opt/homebrew/bin/agy"},
			},
			wantOK: false,
		},
		{
			name: "agy with non-agy-switch process like zsh",
			procs: []herdr.Proc{
				{PID: 100, Name: "zsh", Argv0: "-zsh"},
				{PID: 201, Name: "agy", Argv0: "/opt/homebrew/bin/agy"},
			},
			wantOK: false,
		},
		{
			name: "agy-switch alone without agy running",
			procs: []herdr.Proc{
				{PID: 300, Name: "agy-switch", Argv0: "/usr/local/bin/agy-switch"},
			},
			wantOK: false,
		},
		{
			name: "agy-switch by Name supervising agy",
			procs: []herdr.Proc{
				{PID: 300, Name: "agy-switch", Argv: []string{"agy-switch", "start"}},
				{PID: 301, Name: "agy", Argv0: "/opt/homebrew/bin/agy"},
			},
			wantPID: 300,
			wantOK:  true,
		},
		{
			name: "agy-switch by Argv0 basename supervising agy",
			procs: []herdr.Proc{
				{PID: 401, Name: "node", Argv0: "/opt/homebrew/bin/agy"},
				{PID: 400, Name: "supervisor", Argv0: "/usr/local/bin/agy-switch"},
			},
			wantPID: 400,
			wantOK:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotPID, ok := herdr.HasNonAgyWrapper(herdr.ProcessInfo{ForegroundProcesses: tc.procs})
			if ok != tc.wantOK || gotPID != tc.wantPID {
				t.Fatalf("HasNonAgyWrapper() = (%d, %v), want (%d, %v)", gotPID, ok, tc.wantPID, tc.wantOK)
			}
		})
	}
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
	t.Fatalf("timed out waiting for file %s", path)
}

func TestStopAgyGracefully(t *testing.T) {
	ctx := context.Background()

	t.Run("sends SIGTERM to real child process and waits for clean exit", func(t *testing.T) {
		fh := newFakeHerdr(t)
		readyFile := filepath.Join(fh.dir, "child.ready")
		termFile := filepath.Join(fh.dir, "child.term")

		cmd := exec.Command("/bin/sh", "-c", fmt.Sprintf(
			`trap 'touch %q; exit 0' TERM; touch %q; while :; do sleep 0.05; done`,
			termFile, readyFile,
		))
		if err := cmd.Start(); err != nil {
			t.Fatalf("start child: %v", err)
		}
		pid := cmd.Process.Pid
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

		fh.writeScript(t, "proc_w2_pGrace.sh", fmt.Sprintf(`#!/bin/sh
if kill -0 %d 2>/dev/null; then
  printf '{"result":{"process_info":{"pane_id":"w2:pGrace","shell_pid":10,"foreground_process_group_id":%d,"foreground_processes":[{"pid":%d,"name":"agy"}]}}}\n'
else
  printf '{"result":{"process_info":{"pane_id":"w2:pGrace","shell_pid":10,"foreground_process_group_id":10,"foreground_processes":[]}}}\n'
fi
`, pid, pid, pid))

		c := &herdr.Client{Bin: fh.bin, Env: map[string]string{}}
		if err := c.StopAgyGracefully(ctx, "w2:pGrace", pid, 3*time.Second); err != nil {
			t.Fatalf("StopAgyGracefully() unexpected error: %v", err)
		}
		if _, err := os.Stat(termFile); err != nil {
			t.Fatalf("expected child SIGTERM trap marker %s: %v", termFile, err)
		}
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("expected ESRCH after clean stop, got %v", err)
		}
	})

	t.Run("treats ESRCH PID as exited and still waits for herdr process-info to clear", func(t *testing.T) {
		fh := newFakeHerdr(t)
		// Spawn and immediately reap a short-lived process to obtain a guaranteed ESRCH PID.
		short := exec.Command("/bin/sh", "-c", "exit 0")
		if err := short.Start(); err != nil {
			t.Fatalf("start short process: %v", err)
		}
		deadPID := short.Process.Pid
		_ = short.Wait()

		counterFile := filepath.Join(fh.dir, "lag.count")
		fh.writeScript(t, "proc_w2_pLag.sh", fmt.Sprintf(`#!/bin/sh
if [ ! -f %q ]; then
  echo 1 > %q
  printf '{"result":{"process_info":{"pane_id":"w2:pLag","shell_pid":10,"foreground_process_group_id":%d,"foreground_processes":[{"pid":%d,"name":"agy"}]}}}\n'
else
  echo 2 > %q
  printf '{"result":{"process_info":{"pane_id":"w2:pLag","shell_pid":10,"foreground_process_group_id":10,"foreground_processes":[]}}}\n'
fi
`, counterFile, counterFile, deadPID, deadPID, counterFile))

		c := &herdr.Client{Bin: fh.bin, Env: map[string]string{}}
		if err := c.StopAgyGracefully(ctx, "w2:pLag", deadPID, 3*time.Second); err != nil {
			t.Fatalf("StopAgyGracefully() unexpected error: %v", err)
		}
		raw, err := os.ReadFile(counterFile)
		if err != nil || strings.TrimSpace(string(raw)) != "2" {
			t.Fatalf("expected StopAgyGracefully to poll until process-info cleared; count=%q err=%v", string(raw), err)
		}
	})

	t.Run("never sends SIGKILL and returns descriptive timeout error when process ignores SIGTERM", func(t *testing.T) {
		fh := newFakeHerdr(t)
		readyFile := filepath.Join(fh.dir, "stuck.ready")

		cmd := exec.Command("/bin/sh", "-c", fmt.Sprintf(
			`trap '' TERM; touch %q; while :; do sleep 0.1; done`,
			readyFile,
		))
		if err := cmd.Start(); err != nil {
			t.Fatalf("start stubborn child: %v", err)
		}
		pid := cmd.Process.Pid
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

		fh.writeFile(t, "proc_w2_pStuck.json", fmt.Sprintf(
			`{"result":{"process_info":{"pane_id":"w2:pStuck","shell_pid":10,"foreground_process_group_id":%d,"foreground_processes":[{"pid":%d,"name":"agy"}]}}}`,
			pid, pid,
		))

		c := &herdr.Client{Bin: fh.bin, Env: map[string]string{}}
		err := c.StopAgyGracefully(ctx, "w2:pStuck", pid, 250*time.Millisecond)
		wantMsg := fmt.Sprintf("timed out waiting for agy (pid %d) in pane w2:pStuck to exit cleanly", pid)
		if err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("StopAgyGracefully() error = %v, want %q", err, wantMsg)
		}
		if killErr := syscall.Kill(pid, 0); killErr != nil {
			t.Fatalf("stubborn child died (err=%v); StopAgyGracefully must never send SIGKILL", killErr)
		}
	})

	t.Run("waits until ForegroundProcesses is completely empty even after agy disappears", func(t *testing.T) {
		fh := newFakeHerdr(t)
		short := exec.Command("/bin/sh", "-c", "exit 0")
		if err := short.Start(); err != nil {
			t.Fatalf("start short process: %v", err)
		}
		deadPID := short.Process.Pid
		_ = short.Wait()

		stepFile := filepath.Join(fh.dir, "wrapper.step")
		fh.writeScript(t, "proc_w2_pWrap.sh", fmt.Sprintf(`#!/bin/sh
step=0
if [ -f %q ]; then
  step=$(cat %q)
fi
step=$((step + 1))
echo "$step" > %q

if [ "$step" -eq 1 ]; then
  printf '{"result":{"process_info":{"pane_id":"w2:pWrap","shell_pid":10,"foreground_process_group_id":88,"foreground_processes":[{"pid":88,"name":"sh"},{"pid":%d,"name":"agy"}]}}}\n'
elif [ "$step" -eq 2 ]; then
  printf '{"result":{"process_info":{"pane_id":"w2:pWrap","shell_pid":10,"foreground_process_group_id":88,"foreground_processes":[{"pid":88,"name":"sh"}]}}}\n'
else
  printf '{"result":{"process_info":{"pane_id":"w2:pWrap","shell_pid":10,"foreground_process_group_id":10,"foreground_processes":[]}}}\n'
fi
`, stepFile, stepFile, stepFile, deadPID))

		c := &herdr.Client{Bin: fh.bin, Env: map[string]string{}}
		if err := c.StopAgyGracefully(ctx, "w2:pWrap", deadPID, 3*time.Second); err != nil {
			t.Fatalf("StopAgyGracefully() unexpected error: %v", err)
		}
		raw, err := os.ReadFile(stepFile)
		if err != nil || strings.TrimSpace(string(raw)) != "3" {
			t.Fatalf("expected StopAgyGracefully to wait until ForegroundProcesses became empty at step 3; step=%q err=%v", strings.TrimSpace(string(raw)), err)
		}
	})

	t.Run("times out when agy exits but non-agy foreground process remains", func(t *testing.T) {
		fh := newFakeHerdr(t)
		short := exec.Command("/bin/sh", "-c", "exit 0")
		if err := short.Start(); err != nil {
			t.Fatalf("start short process: %v", err)
		}
		deadPID := short.Process.Pid
		_ = short.Wait()

		fh.writeFile(t, "proc_w2_pLingering.json",
			`{"result":{"process_info":{"pane_id":"w2:pLingering","shell_pid":10,"foreground_process_group_id":88,"foreground_processes":[{"pid":88,"name":"sh"}]}}}`,
		)

		c := &herdr.Client{Bin: fh.bin, Env: map[string]string{}}
		err := c.StopAgyGracefully(ctx, "w2:pLingering", deadPID, 200*time.Millisecond)
		if err == nil {
			t.Fatal("StopAgyGracefully() expected timeout error while non-agy foreground process remained, got nil")
		}
	})

	t.Run("succeeds when real Herdr reports shell_pid itself as the sole foreground process", func(t *testing.T) {
		fh := newFakeHerdr(t)
		short := exec.Command("/bin/sh", "-c", "exit 0")
		if err := short.Start(); err != nil {
			t.Fatalf("start short process: %v", err)
		}
		deadPID := short.Process.Pid
		_ = short.Wait()

		fh.writeFile(t, "proc_w2_pRealShell.json",
			`{"result":{"process_info":{"pane_id":"w2:pRealShell","shell_pid":15539,"foreground_process_group_id":15539,"foreground_processes":[{"argv":["-zsh"],"argv0":"zsh","cmdline":"-zsh","cwd":"/private/tmp","name":"zsh","pid":15539}]}}}`,
		)

		c := &herdr.Client{Bin: fh.bin, Env: map[string]string{}}
		if err := c.StopAgyGracefully(ctx, "w2:pRealShell", deadPID, 3*time.Second); err != nil {
			t.Fatalf("StopAgyGracefully() failed on real Herdr idle shell payload: %v", err)
		}
	})
}

func TestWaitForAgyStart(t *testing.T) {
	ctx := context.Background()

	t.Run("polls until new agy PID different from oldPID appears", func(t *testing.T) {
		fh := newFakeHerdr(t)
		stateFile := filepath.Join(fh.dir, "start.step")
		fh.writeScript(t, "proc_w2_pStart.sh", fmt.Sprintf(`#!/bin/sh
step=0
if [ -f %q ]; then
  step=$(cat %q)
fi
step=$((step + 1))
echo "$step" > %q

if [ "$step" -eq 1 ]; then
  printf '{"result":{"process_info":{"pane_id":"w2:pStart","shell_pid":10,"foreground_process_group_id":555,"foreground_processes":[{"pid":555,"name":"agy"}]}}}\n'
elif [ "$step" -eq 2 ]; then
  printf '{"result":{"process_info":{"pane_id":"w2:pStart","shell_pid":10,"foreground_process_group_id":10,"foreground_processes":[{"pid":10,"name":"zsh"}]}}}\n'
else
  printf '{"result":{"process_info":{"pane_id":"w2:pStart","shell_pid":10,"foreground_process_group_id":777,"foreground_processes":[{"pid":777,"name":"agy","cmdline":"agy --resume conv-9"}]}}}\n'
fi
`, stateFile, stateFile, stateFile))

		c := &herdr.Client{Bin: fh.bin, Env: map[string]string{}}
		proc, err := c.WaitForAgyStart(ctx, "w2:pStart", 555, 3*time.Second)
		if err != nil {
			t.Fatalf("WaitForAgyStart() unexpected error: %v", err)
		}
		if proc.PID != 777 || proc.Cmdline != "agy --resume conv-9" {
			t.Fatalf("WaitForAgyStart() = %+v, want PID 777", proc)
		}
	})

	t.Run("returns timeout error when only oldPID remains", func(t *testing.T) {
		fh := newFakeHerdr(t)
		fh.writeFile(t, "proc_w2_pNever.json", `{"result":{"process_info":{"pane_id":"w2:pNever","shell_pid":10,"foreground_process_group_id":555,"foreground_processes":[{"pid":555,"name":"agy"}]}}}`)

		c := &herdr.Client{Bin: fh.bin, Env: map[string]string{}}
		if _, err := c.WaitForAgyStart(ctx, "w2:pNever", 555, 220*time.Millisecond); err == nil {
			t.Fatal("WaitForAgyStart() expected timeout error, got nil")
		}
	})
}
