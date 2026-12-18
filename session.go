package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pi-dal/agy-switch/internal/agy"
)

const restartEnv = "AGY_SWITCH_RESTART_FILE"

type restartRequest struct{ Email, Conversation string }

type sessionOptions struct {
	getwd         func() (string, error)
	supervisorPID int
	probeInterval time.Duration
	probeWindow   time.Duration
	lockWait      time.Duration
	settleDelay   time.Duration
	unlockTimeout time.Duration
}

func (o sessionOptions) withDefaults() sessionOptions {
	if o.getwd == nil {
		o.getwd = os.Getwd
	}
	if o.supervisorPID <= 0 {
		o.supervisorPID = os.Getpid()
	}
	if o.probeInterval <= 0 {
		o.probeInterval = 200 * time.Millisecond
	}
	if o.probeWindow <= 0 {
		o.probeWindow = time.Second
	}
	if o.lockWait <= 0 {
		o.lockWait = 800 * time.Millisecond
	}
	if o.settleDelay <= 0 {
		o.settleDelay = 350 * time.Millisecond
	}
	if o.unlockTimeout <= 0 {
		o.unlockTimeout = 3 * time.Second
	}
	return o
}

func selectAndSwitchAccount(s *agy.Store, selector string) (string, error) {
	if selector == "" || strings.EqualFold(selector, "auto") {
		cur, err := s.Active()
		if err != nil {
			return "", err
		}
		curEmail := ""
		if cur != nil {
			curEmail = cur.Email
		}
		targetEmail, _, err := s.SwitchAuto(curEmail)
		if err != nil {
			if curEmail != "" && s.Saved(curEmail) {
				_, _ = s.Use(curEmail)
			}
			return "", err
		}
		return targetEmail, nil
	}
	email, err := s.Resolve(selector)
	if err != nil {
		return "", err
	}
	if _, err := s.Use(email); err != nil {
		return "", err
	}
	return email, nil
}

func parseResumeArgs(args []string) (selector string, agyArgs []string) {
	if len(args) == 0 {
		return "auto", nil
	}
	if args[0] == "--" {
		return "auto", args[1:]
	}
	if strings.HasPrefix(args[0], "-") {
		return "auto", args
	}
	selector = args[0]
	agyArgs = args[1:]
	if len(agyArgs) > 0 && agyArgs[0] == "--" {
		agyArgs = agyArgs[1:]
	}
	return selector, agyArgs
}

func (c *cli) resume(args []string) error {
	opts := c.session.withDefaults()
	selector, agyArgs := parseResumeArgs(args)
	wd, err := opts.getwd()
	if err != nil {
		return err
	}
	convID, err := c.store.LastConversationForDir(wd)
	if err != nil {
		return err
	}
	launchArgs := append(agy.StripSessionArgs(agyArgs), "--conversation="+convID)
	return c.supervise(selector, launchArgs)
}

// requestRestart queues a conversation restart when called inside a supervised
// agy-switch start/run/resume session, or switches the login immediately for
// new sessions when called outside one.
func (c *cli) requestRestart(selector string) error {
	s := c.store
	path, id := os.Getenv(restartEnv), os.Getenv("ANTIGRAVITY_CONVERSATION_ID")
	if path == "" {
		email, err := selectAndSwitchAccount(s, selector)
		if err != nil {
			return err
		}
		if id != "" {
			fmt.Fprintf(c.out(), "Switched to %s for new sessions. Exit agy and run: agy --conversation=%s\n", email, id)
		} else {
			fmt.Fprintf(c.out(), "Switched to %s for new sessions. Exit agy and run: agy-switch resume\n", email)
		}
		return nil
	}
	if id == "" {
		return errors.New("restart needs a conversation inside agy-switch start or run")
	}

	var reqEmail string
	if selector == "" || strings.EqualFold(selector, "auto") {
		reqEmail = "auto"
	} else {
		email, err := s.Resolve(selector)
		if err != nil {
			return err
		}
		if !s.Saved(email) {
			return fmt.Errorf("cannot read saved account %s", email)
		}
		reqEmail = email
	}

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("queue restart (only one per session): %w", err)
	}
	err = json.NewEncoder(f).Encode(restartRequest{Email: reqEmail, Conversation: id})
	if closeErr := f.Close(); err != nil {
		return err
	} else if closeErr != nil {
		return closeErr
	}
	fmt.Fprintf(c.out(), "Exit agy normally to resume this conversation as %s. The account has not changed yet.\n", reqEmail)
	return nil
}

var sessionOtherValueFlags = map[string]bool{
	"i":                  true,
	"prompt-interactive": true,
	"p":                  true,
	"print":              true,
	"prompt":             true,
	"project":            true,
	"add-dir":            true,
	"agent":              true,
	"effort":             true,
	"hub-port":           true,
	"input-format":       true,
	"json-schema":        true,
	"log-file":           true,
	"mode":               true,
	"model":              true,
	"output-format":      true,
	"print-timeout":      true,
	"settings":           true,
}

func extractConversationArg(args []string) string {
	var found string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			continue
		}
		trimmed := strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
		name, val, hasEq := strings.Cut(trimmed, "=")
		switch name {
		case "conversation", "r", "resume":
			if hasEq {
				if val != "" {
					found = val
				}
			} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				if args[i] != "" {
					found = args[i]
				}
			}
		default:
			if sessionOtherValueFlags[name] && !hasEq && i+1 < len(args) {
				i++
			}
		}
	}
	return found
}

func isCleanOrInterruptExit(err error) bool {
	if err == nil {
		return true
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	if exitErr.ExitCode() == 130 {
		return true
	}
	if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() && ws.Signal() == syscall.SIGINT {
		return true
	}
	return false
}

func sleepUntilOrDone(done <-chan struct{}, d time.Duration) bool {
	if d <= 0 {
		select {
		case <-done:
			return false
		default:
			return true
		}
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
		return false
	case <-timer.C:
		return true
	}
}

func (c *cli) supervise(selector string, initialArgs []string) error {
	s := c.store
	opts := c.session.withDefaults()
	sy := c.getSyncer(s)
	supPID := opts.supervisorPID

	bin, err := exec.LookPath("agy")
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "agy-switch-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "restart.json")

	expectedEmail := ""
	if selector != "" {
		email, err := selectAndSwitchAccount(s, selector)
		if err != nil {
			return err
		}
		expectedEmail = email
	}

	currentEmail := expectedEmail
	if currentEmail == "" {
		if cur, err := s.Active(); err == nil && cur != nil {
			currentEmail = cur.Email
		}
	}
	if currentEmail != "" {
		_ = sy.RegisterSupervisor(supPID, currentEmail)
	}
	defer sy.UnregisterSupervisor(supPID)

	wd, _ := opts.getwd()
	baseArgs := agy.StripSessionArgs(initialArgs)
	args := slices.Clone(initialArgs)
	knownConvID := extractConversationArg(args)
	retriedStartup := false

	// The foreground child receives terminal interrupts directly.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt, syscall.SIGQUIT)
	defer signal.Stop(interrupts)

	usr1 := make(chan os.Signal, 1)
	signal.Notify(usr1, syscall.SIGUSR1)
	defer signal.Stop(usr1)

	for {
		if cid := extractConversationArg(args); cid != "" {
			knownConvID = cid
		}

		cmd := exec.Command(bin, args...)
		if wd != "" {
			cmd.Dir = wd
		}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, c.out(), c.errOut()
		cmd.Env = append(os.Environ(), restartEnv+"="+path)
		if err := cmd.Start(); err != nil {
			return err
		}
		pid := cmd.Process.Pid
		if currentEmail != "" {
			_ = sy.RecordPIDAccount(pid, currentEmail)
		}

		var (
			mu             sync.Mutex
			capturedConvID = knownConvID
			raceTriggered  bool
			raceConvID     string
			usr1Target     string
			done           = make(chan struct{})
			wg             sync.WaitGroup
		)

		iterEmail := currentEmail
		checkTarget := expectedEmail
		canRetryRace := expectedEmail != "" && !retriedStartup
		seeded := knownConvID

		wg.Add(1)
		go func() {
			defer wg.Done()
			if seeded != "" {
				deadline := time.Now().Add(opts.lockWait)
				for !s.IsConversationLocked(seeded) {
					rem := time.Until(deadline)
					if rem <= 0 {
						break
					}
					step := 25 * time.Millisecond
					if rem < step {
						step = rem
					}
					if !sleepUntilOrDone(done, step) {
						return
					}
				}
			} else {
				deadline := time.Now().Add(opts.probeWindow)
				for {
					rem := time.Until(deadline)
					if rem <= 0 {
						break
					}
					step := opts.probeInterval
					if rem < step {
						step = rem
					}
					if !sleepUntilOrDone(done, step) {
						return
					}
					if id, pErr := s.ConversationForPID(pid); pErr == nil && id != "" {
						mu.Lock()
						capturedConvID = id
						mu.Unlock()
						break
					}
				}
			}

			mu.Lock()
			cid := capturedConvID
			mu.Unlock()
			if canRetryRace && cid != "" {
				if !sleepUntilOrDone(done, opts.settleDelay) {
					return
				}
				if ok, mErr := s.ActiveMatches(checkTarget); mErr == nil && !ok {
					mu.Lock()
					shouldStop := usr1Target == ""
					if shouldStop {
						raceTriggered = true
						raceConvID = cid
					}
					mu.Unlock()
					if shouldStop {
						_ = cmd.Process.Signal(syscall.SIGTERM)
					}
				}
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				case <-usr1:
					active, err := s.Active()
					if err != nil || active == nil || strings.EqualFold(active.Email, iterEmail) {
						continue
					}
					mu.Lock()
					needProbe := capturedConvID == ""
					mu.Unlock()
					if needProbe {
						if id, pErr := s.ConversationForPID(pid); pErr == nil && id != "" {
							mu.Lock()
							if capturedConvID == "" {
								capturedConvID = id
							}
							mu.Unlock()
						}
					}
					mu.Lock()
					usr1Target = active.Email
					mu.Unlock()
					_ = cmd.Process.Signal(syscall.SIGTERM)
				}
			}
		}()

		runErr := cmd.Wait()
		close(done)
		wg.Wait()

		if capturedConvID != "" {
			knownConvID = capturedConvID
		}

		if usr1Target != "" {
			_ = os.Remove(path)
			cid := knownConvID
			if cid == "" && wd != "" {
				cid, _ = s.LastConversationForDir(wd)
			}
			if cid != "" {
				knownConvID = cid
				_ = s.WaitConversationUnlocked(cid, opts.unlockTimeout)
			}
			if active, aErr := s.Active(); aErr == nil && active != nil && active.Email != "" {
				usr1Target = active.Email
			}
			_, _ = s.Use(usr1Target)
			currentEmail = usr1Target
			expectedEmail = usr1Target
			retriedStartup = false
			_ = sy.RegisterSupervisor(supPID, currentEmail)
			if cid != "" {
				args = append(slices.Clone(baseArgs), "--conversation="+cid)
			} else {
				args = slices.Clone(baseArgs)
			}
			fmt.Fprintln(c.errOut(), "Resuming conversation as", usr1Target)
			continue
		}

		if raceTriggered {
			retriedStartup = true
			_ = s.WaitConversationUnlocked(raceConvID, opts.unlockTimeout)
			if _, err := s.Use(expectedEmail); err != nil {
				return err
			}
			knownConvID = raceConvID
			args = append(slices.Clone(baseArgs), "--conversation="+raceConvID)
			continue
		}

		data, err := os.ReadFile(path)
		if !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return err
			}
			var req restartRequest
			if json.Unmarshal(data, &req) != nil || req.Email == "" || req.Conversation == "" {
				_ = os.Remove(path)
				return errors.New("incomplete restart request")
			}
			if err := os.Remove(path); err != nil {
				return err
			}
			targetEmail, err := selectAndSwitchAccount(s, req.Email)
			if err != nil {
				return fmt.Errorf("restart cancelled: %w", err)
			}
			_ = s.WaitConversationUnlocked(req.Conversation, opts.unlockTimeout)
			if _, err := s.Use(targetEmail); err != nil {
				return fmt.Errorf("restart cancelled: %w", err)
			}
			currentEmail = targetEmail
			expectedEmail = targetEmail
			retriedStartup = false
			_ = sy.RegisterSupervisor(supPID, currentEmail)
			knownConvID = req.Conversation
			args = append(slices.Clone(baseArgs), "--conversation="+req.Conversation)
			fmt.Fprintln(c.errOut(), "Resuming conversation as", targetEmail)
			continue
		}

		if isCleanOrInterruptExit(runErr) {
			cid := knownConvID
			if cid == "" && wd != "" {
				cid, _ = s.LastConversationForDir(wd)
			}
			if cid != "" {
				curEmail, u, uErr := s.RefreshUsage()
				if uErr == nil && u.Exhausted(time.Now()) {
					fmt.Fprintf(c.errOut(), "agy-switch: %s is out of quota, switching automatically…\n", curEmail)
					nextEmail, _, swErr := s.SwitchAuto(curEmail)
					if swErr != nil {
						if curEmail != "" && s.Saved(curEmail) {
							_, _ = s.Use(curEmail)
						}
						fmt.Fprintf(c.errOut(), "agy-switch: %v\n", swErr)
						return nil
					}
					_ = s.WaitConversationUnlocked(cid, opts.unlockTimeout)
					_, _ = s.Use(nextEmail)
					currentEmail = nextEmail
					expectedEmail = nextEmail
					retriedStartup = false
					_ = sy.RegisterSupervisor(supPID, currentEmail)
					knownConvID = cid
					args = append(slices.Clone(baseArgs), "--conversation="+cid)
					fmt.Fprintln(c.errOut(), "Resuming conversation as", nextEmail)
					continue
				}
			}
		}

		return runErr
	}
}
