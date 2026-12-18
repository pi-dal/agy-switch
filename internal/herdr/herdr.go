//go:build unix

package herdr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type Pane struct {
	PaneID        string `json:"pane_id"`
	TabID         string `json:"tab_id"`
	WorkspaceID   string `json:"workspace_id"`
	Agent         string `json:"agent"`
	AgentStatus   string `json:"agent_status"`
	CWD           string `json:"cwd"`
	ForegroundCWD string `json:"foreground_cwd"`
	Focused       bool   `json:"focused"`
	Title         string `json:"terminal_title_stripped"`
}

func (p Pane) EffectiveCWD() string {
	if p.ForegroundCWD != "" {
		return p.ForegroundCWD
	}
	return p.CWD
}

type Proc struct {
	PID     int      `json:"pid"`
	Name    string   `json:"name"`
	Argv0   string   `json:"argv0"`
	Argv    []string `json:"argv"`
	Cmdline string   `json:"cmdline"`
	CWD     string   `json:"cwd"`
}

type ProcessInfo struct {
	PaneID              string `json:"pane_id"`
	ShellPID            int    `json:"shell_pid"`
	ForegroundPGID      int    `json:"foreground_process_group_id"`
	ForegroundProcesses []Proc `json:"foreground_processes"`
}

type Client struct {
	Bin string            // path to herdr executable
	Env map[string]string // optional env lookup override for tests; nil uses os.Getenv
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode()&0o111 != 0
}

func New() (*Client, error) {
	if envBin := os.Getenv("HERDR_BIN_PATH"); envBin != "" {
		if !isExecutable(envBin) {
			return nil, fmt.Errorf("herdr binary configured in HERDR_BIN_PATH (%q) not found or not executable", envBin)
		}
		return &Client{Bin: envBin}, nil
	}
	if p, err := exec.LookPath("herdr"); err == nil && p != "" {
		return &Client{Bin: p}, nil
	}
	for _, candidate := range []string{"/opt/homebrew/bin/herdr", "/usr/local/bin/herdr"} {
		if isExecutable(candidate) {
			return &Client{Bin: candidate}, nil
		}
	}
	return nil, errors.New("herdr executable not found (checked HERDR_BIN_PATH, PATH, /opt/homebrew/bin/herdr, /usr/local/bin/herdr)")
}

func (c *Client) getenv(k string) string {
	if c != nil && c.Env != nil {
		return c.Env[k]
	}
	return os.Getenv(k)
}

func (c *Client) InHerdr() bool {
	return c.getenv("HERDR_ENV") == "1" ||
		c.getenv("HERDR_ACTIVE_PANE_ID") != "" ||
		c.getenv("HERDR_PANE_ID") != ""
}

func (c *Client) run(ctx context.Context, args ...string) ([]byte, error) {
	if c == nil || strings.TrimSpace(c.Bin) == "" {
		return nil, errors.New("herdr binary path is empty")
	}
	cmd := exec.CommandContext(ctx, c.Bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if detail != "" {
			return nil, fmt.Errorf("herdr %s: %w: %s", strings.Join(args, " "), err, detail)
		}
		return nil, fmt.Errorf("herdr %s: %w", strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}

func (c *Client) ListPanes(ctx context.Context) ([]Pane, error) {
	out, err := c.run(ctx, "pane", "list")
	if err != nil {
		return nil, err
	}
	var env struct {
		Result struct {
			Panes []Pane `json:"panes"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		return nil, fmt.Errorf("decode herdr pane list: %w", err)
	}
	return env.Result.Panes, nil
}

func (c *Client) GetPane(ctx context.Context, paneID string) (Pane, error) {
	if strings.TrimSpace(paneID) == "" {
		return Pane{}, errors.New("pane ID is required")
	}
	out, err := c.run(ctx, "pane", "get", paneID)
	if err != nil {
		return Pane{}, err
	}
	var env struct {
		Result struct {
			Pane Pane `json:"pane"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		return Pane{}, fmt.Errorf("decode herdr pane get %s: %w", paneID, err)
	}
	return env.Result.Pane, nil
}

func (c *Client) GetProcessInfo(ctx context.Context, paneID string) (ProcessInfo, error) {
	if strings.TrimSpace(paneID) == "" {
		return ProcessInfo{}, errors.New("pane ID is required")
	}
	out, err := c.run(ctx, "pane", "process-info", "--pane", paneID)
	if err != nil {
		return ProcessInfo{}, err
	}
	var env struct {
		Result struct {
			ProcessInfo ProcessInfo `json:"process_info"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		return ProcessInfo{}, fmt.Errorf("decode herdr pane process-info %s: %w", paneID, err)
	}
	return env.Result.ProcessInfo, nil
}

func (c *Client) WaitIdle(ctx context.Context, paneID string, timeout time.Duration) error {
	if strings.TrimSpace(paneID) == "" {
		return errors.New("pane ID is required")
	}
	ms := timeout.Milliseconds()
	if timeout > 0 && ms == 0 {
		ms = 1
	}
	_, err := c.run(
		ctx,
		"agent", "wait", paneID,
		"--until", "idle",
		"--until", "done",
		"--until", "blocked",
		"--timeout", strconv.FormatInt(ms, 10),
	)
	return err
}

func (c *Client) RunInPane(ctx context.Context, paneID, command string) error {
	if strings.TrimSpace(paneID) == "" {
		return errors.New("pane ID is required")
	}
	_, err := c.run(ctx, "pane", "run", paneID, command)
	return err
}

func isAgyProcess(p Proc) bool {
	return p.Name == "agy" ||
		filepath.Base(p.Argv0) == "agy" ||
		(len(p.Argv) > 0 && filepath.Base(p.Argv[0]) == "agy")
}

func FindAgyProcess(info ProcessInfo) (Proc, bool) {
	for _, p := range info.ForegroundProcesses {
		if isAgyProcess(p) {
			return p, true
		}
	}
	return Proc{}, false
}

func HasNonAgyWrapper(info ProcessInfo) (wrapperPID int, ok bool) {
	agyIdx := -1
	for i, p := range info.ForegroundProcesses {
		if isAgyProcess(p) {
			agyIdx = i
			break
		}
	}
	if agyIdx < 0 {
		return 0, false
	}
	for i, p := range info.ForegroundProcesses {
		if i == agyIdx {
			continue
		}
		if p.Name == "agy-switch" || filepath.Base(p.Argv0) == "agy-switch" {
			return p.PID, true
		}
	}
	return 0, false
}

func pidHasExited(pid int) bool {
	if pid <= 0 {
		return true
	}
	err := syscall.Kill(pid, 0)
	return errors.Is(err, syscall.ESRCH)
}

func atShellPrompt(info ProcessInfo) bool {
	if _, ok := FindAgyProcess(info); ok {
		return false
	}
	for _, p := range info.ForegroundProcesses {
		if info.ShellPID <= 0 || p.PID != info.ShellPID {
			return false
		}
	}
	return true
}

func (c *Client) StopAgyGracefully(ctx context.Context, paneID string, pid int, timeout time.Duration) error {
	if pid > 0 {
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("send SIGTERM to agy (pid %d): %w", pid, err)
		}
	}

	pollCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	timeoutErr := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("timed out waiting for agy (pid %d) in pane %s to exit cleanly", pid, paneID)
	}

	checkExited := func() (bool, error) {
		if !pidHasExited(pid) {
			return false, nil
		}
		info, err := c.GetProcessInfo(pollCtx, paneID)
		if err != nil {
			if pollCtx.Err() != nil {
				return false, timeoutErr()
			}
			return false, err
		}
		return atShellPrompt(info) && pidHasExited(pid), nil
	}

	if done, err := checkExited(); err != nil {
		return err
	} else if done {
		return nil
	}

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-pollCtx.Done():
			return timeoutErr()
		case <-ticker.C:
			done, err := checkExited()
			if err != nil {
				return err
			}
			if done {
				return nil
			}
		}
	}
}

func (c *Client) WaitForAgyStart(ctx context.Context, paneID string, oldPID int, timeout time.Duration) (Proc, error) {
	pollCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	timeoutErr := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("timed out waiting for agy to start in pane %s", paneID)
	}

	checkStarted := func() (Proc, bool, error) {
		info, err := c.GetProcessInfo(pollCtx, paneID)
		if err != nil {
			if pollCtx.Err() != nil {
				return Proc{}, false, timeoutErr()
			}
			return Proc{}, false, err
		}
		if proc, ok := FindAgyProcess(info); ok && proc.PID > 0 && proc.PID != oldPID {
			return proc, true, nil
		}
		return Proc{}, false, nil
	}

	if proc, ok, err := checkStarted(); err != nil {
		return Proc{}, err
	} else if ok {
		return proc, nil
	}

	ticker := time.NewTicker(60 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-pollCtx.Done():
			return Proc{}, timeoutErr()
		case <-ticker.C:
			proc, ok, err := checkStarted()
			if err != nil {
				return Proc{}, err
			}
			if ok {
				return proc, nil
			}
		}
	}
}
