//go:build darwin

package agy

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"
)

func TestPresenceAndLastConversationsPaths(t *testing.T) {
	s, _ := newMemStore(t)
	s.Cfg.GeminiDir = "/custom/gemini"
	if got, want := s.PresenceDir(), "/custom/gemini/antigravity-cli/presence"; got != want {
		t.Fatalf("PresenceDir() = %q, want %q", got, want)
	}
	if got, want := s.LastConversationsPath(), "/custom/gemini/antigravity-cli/cache/last_conversations.json"; got != want {
		t.Fatalf("LastConversationsPath() = %q, want %q", got, want)
	}
}

func TestConversationForPID(t *testing.T) {
	t.Run("stubbed lsof across symlinked presence dir", func(t *testing.T) {
		base := t.TempDir()
		realGemini := filepath.Join(base, "real-gemini")
		symGemini := filepath.Join(base, "sym-gemini")
		must(t, os.MkdirAll(filepath.Join(realGemini, "antigravity-cli", "presence"), 0o700))
		must(t, os.Symlink(realGemini, symGemini))

		resolvedPresence, err := filepath.EvalSymlinks(filepath.Join(realGemini, "antigravity-cli", "presence"))
		must(t, err)

		s, _ := newMemStore(t)
		s.Cfg.GeminiDir = symGemini
		var gotPID int
		s.LsofCmd = func(pid int) ([]byte, error) {
			gotPID = pid
			out := "p4321\n" +
				"fcwd\nn/Users/test/project\n" +
				"f3\nn/tmp/unrelated.lock\n" +
				"f4\nn" + filepath.Join(resolvedPresence, ".lock") + "\n" +
				"f5\nn" + filepath.Join(resolvedPresence, "not-a-lock.json") + "\n" +
				"f6\nn" + filepath.Join(resolvedPresence, "5ac9c004-3b5e-422b-b3d4-d86ffd020009.lock") + "\n"
			return []byte(out), nil
		}

		convID, err := s.ConversationForPID(4321)
		must(t, err)
		if gotPID != 4321 || convID != "5ac9c004-3b5e-422b-b3d4-d86ffd020009" {
			t.Fatalf("got pid=%d convID=%q", gotPID, convID)
		}

		// Error when no presence lock is open.
		s.LsofCmd = func(pid int) ([]byte, error) {
			return []byte("p4321\nfcwd\nn/Users/test/project\n"), nil
		}
		if _, err := s.ConversationForPID(4321); err == nil {
			t.Fatal("expected error when no presence lock is open")
		}

		// Error when lsof itself fails.
		s.LsofCmd = func(pid int) ([]byte, error) {
			return nil, errors.New("no such process")
		}
		if _, err := s.ConversationForPID(4321); err == nil {
			t.Fatal("expected error when LsofCmd fails")
		}
	})

	t.Run("real lsof on current process open lock file", func(t *testing.T) {
		s, _ := newMemStore(t)
		must(t, os.MkdirAll(s.PresenceDir(), 0o700))
		lockPath := filepath.Join(s.PresenceDir(), "live-conv-99.lock")
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		must(t, err)
		defer f.Close()

		convID, err := s.ConversationForPID(os.Getpid())
		must(t, err)
		if convID != "live-conv-99" {
			t.Fatalf("ConversationForPID(self) = %q, want %q", convID, "live-conv-99")
		}
	})
}

func TestConversationsForPIDs(t *testing.T) {
	t.Run("empty and non-positive pids short-circuit without running lsof", func(t *testing.T) {
		s, _ := newMemStore(t)
		called := false
		s.LsofBatchCmd = func(pids []int) ([]byte, error) {
			called = true
			return nil, errors.New("must not be called")
		}
		for _, in := range [][]int{nil, {}, {0, -1, -42}} {
			got, err := s.ConversationsForPIDs(in)
			must(t, err)
			if len(got) != 0 {
				t.Fatalf("ConversationsForPIDs(%v) = %v, want empty map", in, got)
			}
			if called {
				t.Fatalf("LsofBatchCmd called for %v", in)
			}
		}
	})

	t.Run("multi-PID batch parsing across symlinked presence dir and partial dead PID exit 1", func(t *testing.T) {
		base := t.TempDir()
		realGemini := filepath.Join(base, "real-gemini")
		symGemini := filepath.Join(base, "sym-gemini")
		must(t, os.MkdirAll(filepath.Join(realGemini, "antigravity-cli", "presence"), 0o700))
		must(t, os.Symlink(realGemini, symGemini))

		resolvedPresence, err := filepath.EvalSymlinks(filepath.Join(realGemini, "antigravity-cli", "presence"))
		must(t, err)

		s, _ := newMemStore(t)
		s.Cfg.GeminiDir = symGemini

		var gotPIDs []int
		s.LsofBatchCmd = func(pids []int) ([]byte, error) {
			gotPIDs = append([]int(nil), pids...)
			out := "n" + filepath.Join(resolvedPresence, "orphan-before-p.lock") + "\n" +
				"p101\n" +
				"fcwd\nn/Users/test/project\n" +
				"f3\nn/tmp/unrelated.lock\n" +
				"f4\nn" + filepath.Join(resolvedPresence, ".lock") + "\n" +
				"f5\nn" + filepath.Join(resolvedPresence, "not-a-lock.json") + "\n" +
				"f6\nn" + filepath.Join(resolvedPresence, "conv-101-first.lock") + "\n" +
				"f7\nn" + filepath.Join(resolvedPresence, "conv-101-second.lock") + "\n" +
				"p202\n" +
				"fcwd\nn/Users/test/no-lock\n" +
				"pbad\n" +
				"f3\nn" + filepath.Join(resolvedPresence, "conv-malformed-pid.lock") + "\n" +
				"p303\n" +
				"f8\nn" + filepath.Join(s.PresenceDir(), "conv-303-sym.lock") + "\r\n"
			// Simulate lsof exiting 1 because dead PID 404 had no matching process.
			return []byte(out), errors.New("exit status 1")
		}

		got, err := s.ConversationsForPIDs([]int{-5, 101, 202, 101, 0, 303, 404})
		must(t, err)
		wantPIDs := []int{101, 202, 303, 404}
		if !reflect.DeepEqual(gotPIDs, wantPIDs) {
			t.Fatalf("unique positive pids = %v, want %v", gotPIDs, wantPIDs)
		}
		want := map[int]string{
			101: "conv-101-first",
			303: "conv-303-sym",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ConversationsForPIDs = %v, want %v", got, want)
		}
	})

	t.Run("returns error only when stdout is empty and lsof fails", func(t *testing.T) {
		s, _ := newMemStore(t)
		s.LsofBatchCmd = func(pids []int) ([]byte, error) {
			return nil, errors.New("lsof failed completely")
		}
		if _, err := s.ConversationsForPIDs([]int{101, 202}); err == nil {
			t.Fatal("expected error when LsofBatchCmd returns empty stdout and non-nil error")
		}
	})

	t.Run("falls back to single-PID LsofCmd when LsofBatchCmd is nil", func(t *testing.T) {
		s, _ := newMemStore(t)
		must(t, os.MkdirAll(s.PresenceDir(), 0o700))
		s.LsofCmd = func(pid int) ([]byte, error) {
			switch pid {
			case 11:
				return []byte("p11\nf4\nn" + filepath.Join(s.PresenceDir(), "conv-11.lock") + "\n"), nil
			case 22:
				return nil, errors.New("pid 22 exited")
			default:
				return []byte("p33\nfcwd\nn/tmp\n"), nil
			}
		}
		got, err := s.ConversationsForPIDs([]int{11, 22, 33})
		must(t, err)
		want := map[int]string{11: "conv-11"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("fallback ConversationsForPIDs = %v, want %v", got, want)
		}
	})

	t.Run("real /usr/sbin/lsof with current process and exited PID", func(t *testing.T) {
		s, _ := newMemStore(t)
		must(t, os.MkdirAll(s.PresenceDir(), 0o700))
		lockPath := filepath.Join(s.PresenceDir(), "live-batch-conv-77.lock")
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		must(t, err)
		defer f.Close()

		short := exec.Command("/usr/bin/true")
		must(t, short.Run())
		deadPID := short.Process.Pid

		selfPID := os.Getpid()
		got, err := s.ConversationsForPIDs([]int{deadPID, selfPID, selfPID})
		must(t, err)
		if got[selfPID] != "live-batch-conv-77" {
			t.Fatalf("ConversationsForPIDs[self=%d] = %q (map=%v), want %q", selfPID, got[selfPID], got, "live-batch-conv-77")
		}
	})
}

func TestLastConversationForDir(t *testing.T) {
	s, _ := newMemStore(t)

	// Missing cache file -> error.
	if _, err := s.LastConversationForDir(t.TempDir()); err == nil {
		t.Fatal("expected error when last_conversations.json does not exist")
	}

	base := t.TempDir()
	realWS := filepath.Join(base, "real-ws")
	nestedWS := filepath.Join(realWS, "packages", "sub")
	deepDir := filepath.Join(nestedWS, "internal", "pkg")
	must(t, os.MkdirAll(deepDir, 0o700))

	symWS := filepath.Join(base, "sym-ws")
	must(t, os.Symlink(realWS, symWS))

	resolvedWS, err := filepath.EvalSymlinks(realWS)
	must(t, err)

	cache := map[string]string{
		resolvedWS: "conv-root",
		nestedWS:   "conv-nested",
	}
	raw, _ := json.Marshal(cache)
	must(t, os.MkdirAll(filepath.Dir(s.LastConversationsPath()), 0o700))
	must(t, os.WriteFile(s.LastConversationsPath(), raw, 0o600))

	// Exact match via symlinked workspace path.
	got, err := s.LastConversationForDir(symWS)
	must(t, err)
	if got != "conv-root" {
		t.Fatalf("LastConversationForDir(symWS) = %q, want conv-root", got)
	}

	// Subdirectory under symlinked workspace walks up to conv-root.
	subUnderSym := filepath.Join(symWS, "docs")
	must(t, os.MkdirAll(subUnderSym, 0o700))
	got, err = s.LastConversationForDir(subUnderSym)
	must(t, err)
	if got != "conv-root" {
		t.Fatalf("LastConversationForDir(subUnderSym) = %q, want conv-root", got)
	}

	// Deeper workspace match wins over ancestor workspace.
	got, err = s.LastConversationForDir(deepDir)
	must(t, err)
	if got != "conv-nested" {
		t.Fatalf("LastConversationForDir(deepDir) = %q, want conv-nested", got)
	}

	// Symlink to a subdirectory inside realWS finds conv-root rather than an outer ancestor.
	outer := filepath.Join(base, "outer")
	shortcuts := filepath.Join(outer, "shortcuts")
	must(t, os.MkdirAll(shortcuts, 0o700))
	subTarget := filepath.Join(realWS, "cmd")
	must(t, os.MkdirAll(subTarget, 0o700))
	symSub := filepath.Join(shortcuts, "app-cmd")
	must(t, os.Symlink(subTarget, symSub))

	cache[outer] = "conv-outer"
	raw, _ = json.Marshal(cache)
	must(t, os.WriteFile(s.LastConversationsPath(), raw, 0o600))

	got, err = s.LastConversationForDir(symSub)
	must(t, err)
	if got != "conv-root" {
		t.Fatalf("LastConversationForDir(symSub) = %q, want conv-root (not outer ancestor)", got)
	}

	// Unrelated directory -> error.
	other := filepath.Join(base, "untracked")
	must(t, os.MkdirAll(other, 0o700))
	if _, err := s.LastConversationForDir(other); err == nil {
		t.Fatal("expected error for directory outside any recorded workspace")
	}
}

func TestConversationFlockAndWait(t *testing.T) {
	s, _ := newMemStore(t)
	convID := "conv-flock-1"

	// Missing lock file -> unlocked.
	if s.IsConversationLocked(convID) {
		t.Fatal("non-existent lock file must not report locked")
	}
	must(t, s.WaitConversationUnlocked(convID, 50*time.Millisecond))

	// Existing but unlocked file -> unlocked, and stays unlocked after probing.
	must(t, os.MkdirAll(s.PresenceDir(), 0o700))
	lockPath := filepath.Join(s.PresenceDir(), convID+".lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	must(t, err)
	defer f.Close()

	if s.IsConversationLocked(convID) {
		t.Fatal("unlocked file must report false")
	}

	// Hold exclusive BSD flock (as agy does).
	must(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	if !s.IsConversationLocked(convID) {
		t.Fatal("held LOCK_EX must report true")
	}

	// Wait times out while lock remains held.
	if err := s.WaitConversationUnlocked(convID, 60*time.Millisecond); err == nil {
		t.Fatal("WaitConversationUnlocked must time out while lock stays held")
	}

	// Release lock asynchronously and verify WaitConversationUnlocked succeeds.
	done := make(chan struct{})
	defer func() { <-done }()
	go func() {
		defer close(done)
		time.Sleep(60 * time.Millisecond)
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}()
	must(t, s.WaitConversationUnlocked(convID, time.Second))
	if s.IsConversationLocked(convID) {
		t.Fatal("released lock must report false")
	}
}

func TestStripSessionArgs(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{
			name: "empty",
			in:   nil,
			want: nil,
		},
		{
			name: "strips value session and prompt flags in space and equals forms",
			in: []string{
				"-r", "id1",
				"--resume", "id2",
				"--resume=id3",
				"--conversation", "id4",
				"--conversation=id5",
				"-i", "hello",
				"-i=hello2",
				"--prompt-interactive", "start here",
				"--prompt-interactive=start2",
				"-p", "one shot",
				"-p=shot2",
				"--print", "p1",
				"--print=p2",
				"--prompt", "pr1",
				"--prompt=pr2",
				"--project", "proj1",
				"--project=proj2",
				"--model", "pro",
			},
			want: []string{"--model", "pro"},
		},
		{
			name: "strips boolean session flags",
			in:   []string{"-c", "--continue", "--continue=true", "--new-project", "--new-project=1", "--sandbox"},
			want: []string{"--sandbox"},
		},
		{
			name: "keeps all workspace model and settings value flags and strips positional prompts",
			in: []string{
				"initial positional",
				"--add-dir", "/tmp/a",
				"--add-dir=/tmp/b",
				"--agent", "coder",
				"--effort", "high",
				"--hub-port", "4400",
				"--input-format", "text",
				"--json-schema", `{"type":"object"}`,
				"--log-file", "/tmp/agy.log",
				"--mode", "auto",
				"--model", "claude-opus",
				"--output-format=json",
				"--print-timeout", "30s",
				"--settings", `{"theme":"dark"}`,
				"--dangerously-skip-permissions",
				"trailing prompt that must not replay",
				"--no-server",
				"--server",
				"--remote-agent",
				"--remote-control",
			},
			want: []string{
				"--add-dir", "/tmp/a",
				"--add-dir=/tmp/b",
				"--agent", "coder",
				"--effort", "high",
				"--hub-port", "4400",
				"--input-format", "text",
				"--json-schema", `{"type":"object"}`,
				"--log-file", "/tmp/agy.log",
				"--mode", "auto",
				"--model", "claude-opus",
				"--output-format=json",
				"--print-timeout", "30s",
				"--settings", `{"theme":"dark"}`,
				"--dangerously-skip-permissions",
				"--no-server",
				"--server",
				"--remote-agent",
				"--remote-control",
			},
		},
		{
			name: "strips double dash and everything after it",
			in:   []string{"--model", "pro", "--", "--sandbox", "prompt looking like -flag"},
			want: []string{"--model", "pro"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := StripSessionArgs(tc.in)
			if len(got) == 0 && len(tc.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("StripSessionArgs(%q) =\n  %q\nwant\n  %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestShellQuote(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{nil, ""},
		{[]string{""}, "''"},
		{
			[]string{"agy", "--resume", "5ac9c004-3b5e", "--model=claude:opus_4.6", "alice@example.com", "/Users/pi-dal/dir"},
			"agy --resume 5ac9c004-3b5e --model=claude:opus_4.6 alice@example.com /Users/pi-dal/dir",
		},
		{
			[]string{"agy", "hello world", "it's $HOME", `{"a":1}`, ""},
			`agy 'hello world' 'it'\''s $HOME' '{"a":1}' ''`,
		},
	}
	for _, tc := range cases {
		if got := ShellQuote(tc.in); got != tc.want {
			t.Fatalf("ShellQuote(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
