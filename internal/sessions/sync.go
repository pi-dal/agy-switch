//go:build unix

package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pi-dal/agy-switch/internal/agy"
	"github.com/pi-dal/agy-switch/internal/herdr"
)

type Summary struct {
	Restarted int `json:"restarted"` // panes restarted synchronously right now
	Queued    int `json:"queued"`    // remaining idle/working panes + supervisors handed to background sync
}

type Syncer struct {
	Store           *agy.Store
	NewHerdr        func() (*herdr.Client, error) // nil defaults to herdr.New
	SpawnBackground func(email string) error      // nil spawns detached `os.Executable() _sync-sessions <email>`
	Ancestors       func() map[int]bool           // nil walks parent PIDs of os.Getpid() via `ps -o ppid= -p ...`
	StopTimeout     time.Duration                 // default 8s
	UnlockTimeout   time.Duration                 // default 5s
	StartTimeout    time.Duration                 // default 5s
	WaitIdleTimeout time.Duration                 // default 30m
	StaggerDelay    time.Duration                 // default 120ms
	MaxConcurrency  int                           // default 3
	LockWait        time.Duration                 // default 800ms
	SettleDelay     time.Duration                 // default 300ms
}

func New(s *agy.Store) *Syncer {
	return &Syncer{Store: s}
}

func (sy *Syncer) configDir() string {
	return filepath.Dir(sy.Store.Cfg.IndexPath)
}

func (sy *Syncer) stopTimeout() time.Duration {
	if sy.StopTimeout > 0 {
		return sy.StopTimeout
	}
	return 8 * time.Second
}

func (sy *Syncer) unlockTimeout() time.Duration {
	if sy.UnlockTimeout > 0 {
		return sy.UnlockTimeout
	}
	return 5 * time.Second
}

func (sy *Syncer) startTimeout() time.Duration {
	if sy.StartTimeout > 0 {
		return sy.StartTimeout
	}
	return 5 * time.Second
}

func (sy *Syncer) waitIdleTimeout() time.Duration {
	if sy.WaitIdleTimeout > 0 {
		return sy.WaitIdleTimeout
	}
	return 30 * time.Minute
}

func (sy *Syncer) staggerDelay() time.Duration {
	if sy.StaggerDelay > 0 {
		return sy.StaggerDelay
	}
	if sy.StaggerDelay < 0 {
		return 0
	}
	return 120 * time.Millisecond
}

func (sy *Syncer) maxConcurrency() int {
	if sy.MaxConcurrency > 0 {
		return sy.MaxConcurrency
	}
	return 3
}

func (sy *Syncer) lockWait() time.Duration {
	if sy.LockWait > 0 {
		return sy.LockWait
	}
	if sy.LockWait < 0 {
		return 0
	}
	return 800 * time.Millisecond
}

func (sy *Syncer) settleDelay() time.Duration {
	if sy.SettleDelay > 0 {
		return sy.SettleDelay
	}
	if sy.SettleDelay < 0 {
		return 0
	}
	return 300 * time.Millisecond
}

func (sy *Syncer) newHerdr() (*herdr.Client, error) {
	if sy.NewHerdr != nil {
		return sy.NewHerdr()
	}
	return herdr.New()
}

func (sy *Syncer) spawnBackground(email string) error {
	if sy.SpawnBackground != nil {
		return sy.SpawnBackground(email)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer devNull.Close()

	cmd := exec.Command(exe, "_sync-sessions", email)
	cmd.Stdin = devNull
	cmd.Stdout = devNull
	cmd.Stderr = devNull
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func (sy *Syncer) ancestors() map[int]bool {
	if sy.Ancestors != nil {
		if m := sy.Ancestors(); m != nil {
			return m
		}
		return map[int]bool{}
	}
	m := map[int]bool{}
	self := os.Getpid()
	ppid := os.Getppid()
	if self > 0 {
		m[self] = true
	}
	if ppid > 0 {
		m[ppid] = true
	}
	cur := ppid
	for hops := 0; cur > 1 && hops < 64; hops++ {
		out, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(cur)).Output()
		if err != nil {
			break
		}
		next, err := strconv.Atoi(strings.TrimSpace(string(out)))
		if err != nil || next <= 0 {
			break
		}
		if m[next] {
			break
		}
		m[next] = true
		if next <= 1 {
			break
		}
		cur = next
	}
	return m
}

func pidDead(pid int) bool {
	if pid <= 0 {
		return true
	}
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx == nil || ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	if ctx == nil {
		<-timer.C
		return true
	}
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".agy-switch-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func acquireFlock(ctx context.Context, lockPath string, timeout time.Duration) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = f.Close()
			return nil, err
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			break
		}
		step := 25 * time.Millisecond
		if rem < step {
			step = rem
		}
		if !sleepCtx(ctx, step) {
			_ = f.Close()
			return nil, ctx.Err()
		}
	}
	_ = f.Close()
	return nil, fmt.Errorf("acquire lock %s: %w", lockPath, err)
}

func (sy *Syncer) RecordPIDAccount(pid int, email string) error {
	if pid <= 0 || strings.TrimSpace(email) == "" {
		return fmt.Errorf("invalid pid %d or empty email", pid)
	}
	lockPath := filepath.Join(sy.configDir(), "pid_accounts.lock")
	unlock, err := acquireFlock(context.Background(), lockPath, 2*time.Second)
	if err != nil {
		return err
	}
	defer unlock()

	ledgerPath := filepath.Join(sy.configDir(), "pid_accounts.json")
	m := map[string]string{}
	if b, err := os.ReadFile(ledgerPath); err == nil && len(b) > 0 {
		_ = json.Unmarshal(b, &m)
		if m == nil {
			m = map[string]string{}
		}
	}
	for k := range m {
		p, pErr := strconv.Atoi(k)
		if pErr != nil || p <= 0 || pidDead(p) {
			delete(m, k)
		}
	}
	m[strconv.Itoa(pid)] = email
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return atomicWrite(ledgerPath, data, 0o600)
}

func (sy *Syncer) PIDHasAccount(pid int, email string) bool {
	if pid <= 0 || strings.TrimSpace(email) == "" || pidDead(pid) {
		return false
	}
	ledgerPath := filepath.Join(sy.configDir(), "pid_accounts.json")
	b, err := os.ReadFile(ledgerPath)
	if err != nil || len(b) == 0 {
		return false
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return false
	}
	rec, ok := m[strconv.Itoa(pid)]
	return ok && strings.EqualFold(rec, email)
}

type supervisorEntry struct {
	PID   int    `json:"pid"`
	Email string `json:"email"`
}

func (sy *Syncer) supervisorsDir() string {
	return filepath.Join(sy.configDir(), "supervisors")
}

func (sy *Syncer) RegisterSupervisor(pid int, email string) error {
	if pid <= 0 {
		return fmt.Errorf("invalid supervisor pid %d", pid)
	}
	data, err := json.Marshal(supervisorEntry{PID: pid, Email: email})
	if err != nil {
		return err
	}
	path := filepath.Join(sy.supervisorsDir(), strconv.Itoa(pid)+".json")
	return atomicWrite(path, data, 0o600)
}

func (sy *Syncer) UnregisterSupervisor(pid int) {
	if pid <= 0 {
		return
	}
	_ = os.Remove(filepath.Join(sy.supervisorsDir(), strconv.Itoa(pid)+".json"))
}

func (sy *Syncer) signalSupervisors(targetEmail string) (int, map[int]bool, map[int]bool) {
	signaledPIDs := map[int]bool{}
	onTargetPIDs := map[int]bool{}
	entries, err := os.ReadDir(sy.supervisorsDir())
	if err != nil {
		return 0, signaledPIDs, onTargetPIDs
	}
	self := os.Getpid()
	signaled := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		fullPath := filepath.Join(sy.supervisorsDir(), name)
		b, rErr := os.ReadFile(fullPath)
		if rErr != nil {
			continue
		}
		var sup supervisorEntry
		if err := json.Unmarshal(b, &sup); err != nil {
			continue
		}
		if sup.PID <= 0 {
			if p, pErr := strconv.Atoi(strings.TrimSuffix(name, ".json")); pErr == nil {
				sup.PID = p
			}
		}
		if sup.PID <= 0 || pidDead(sup.PID) {
			_ = os.Remove(fullPath)
			continue
		}
		if sup.PID == self {
			continue
		}
		if strings.EqualFold(sup.Email, targetEmail) {
			onTargetPIDs[sup.PID] = true
			continue
		}
		if kErr := syscall.Kill(sup.PID, syscall.SIGUSR1); errors.Is(kErr, syscall.ESRCH) {
			_ = os.Remove(fullPath)
			continue
		} else if kErr == nil {
			signaledPIDs[sup.PID] = true
			signaled++
		}
	}
	return signaled, signaledPIDs, onTargetPIDs
}

func (sy *Syncer) SignalSupervisors(targetEmail string) int {
	n, _, _ := sy.signalSupervisors(targetEmail)
	return n
}

type paneTarget struct {
	pane herdr.Pane
	proc herdr.Proc
}

type paneWithInfo struct {
	pane herdr.Pane
	info herdr.ProcessInfo
	err  error
}

func fetchAgyPaneInfos(ctx context.Context, client *herdr.Client, panes []herdr.Pane) []paneWithInfo {
	var candidates []herdr.Pane
	for _, p := range panes {
		if p.Agent == "agy" {
			candidates = append(candidates, p)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	results := make([]paneWithInfo, len(candidates))
	var wg sync.WaitGroup
	wg.Add(len(candidates))
	for i, p := range candidates {
		go func(idx int, pane herdr.Pane) {
			defer wg.Done()
			info, err := client.GetProcessInfo(ctx, pane.PaneID)
			results[idx] = paneWithInfo{pane: pane, info: info, err: err}
		}(i, p)
	}
	wg.Wait()
	return results
}

func (sy *Syncer) AfterSwitch(ctx context.Context, targetEmail string) (Summary, error) {
	signaled, signaledPIDs, onTargetPIDs := sy.signalSupervisors(targetEmail)

	client, err := sy.newHerdr()
	if err != nil {
		return Summary{Queued: signaled}, nil
	}
	panes, err := client.ListPanes(ctx)
	if err != nil {
		return Summary{Queued: signaled}, nil
	}

	inspected := fetchAgyPaneInfos(ctx, client, panes)
	self := os.Getpid()
	var targets []paneTarget
	for _, item := range inspected {
		if item.err != nil {
			continue
		}
		if wrapperPID, hasWrapper := herdr.HasNonAgyWrapper(item.info); hasWrapper {
			if wrapperPID > 0 && wrapperPID != self && !onTargetPIDs[wrapperPID] && !signaledPIDs[wrapperPID] {
				if syscall.Kill(wrapperPID, syscall.SIGUSR1) == nil {
					signaledPIDs[wrapperPID] = true
					signaled++
				}
			}
			continue
		}
		if proc, ok := herdr.FindAgyProcess(item.info); ok {
			if sy.PIDHasAccount(proc.PID, targetEmail) {
				continue
			}
			targets = append(targets, paneTarget{pane: item.pane, proc: proc})
		}
	}

	if len(targets) == 0 {
		return Summary{Queued: signaled}, nil
	}

	pids := make([]int, len(targets))
	for i, t := range targets {
		pids[i] = t.proc.PID
	}
	convs, _ := sy.Store.ConversationsForPIDs(pids)
	anc := sy.ancestors()

	restarted := 0
	for _, t := range targets {
		if t.pane.Focused && t.pane.AgentStatus != "working" && !anc[t.proc.PID] {
			if err := sy.restartPane(ctx, client, t.pane, t.proc, convs[t.proc.PID], targetEmail); err == nil {
				restarted = 1
			}
			break
		}
	}

	remaining := len(targets) - restarted
	sum := Summary{Restarted: restarted, Queued: signaled}
	if remaining > 0 {
		if err := sy.spawnBackground(targetEmail); err != nil {
			return sum, err
		}
		sum.Queued += remaining
	}
	return sum, nil
}

func (sy *Syncer) waitForLockAndSettle(ctx context.Context, convID string) error {
	if convID != "" {
		deadline := time.Now().Add(sy.lockWait())
		for !sy.Store.IsConversationLocked(convID) {
			rem := time.Until(deadline)
			if rem <= 0 {
				break
			}
			step := 25 * time.Millisecond
			if rem < step {
				step = rem
			}
			if !sleepCtx(ctx, step) {
				return ctx.Err()
			}
		}
	}
	if !sleepCtx(ctx, sy.settleDelay()) {
		return ctx.Err()
	}
	return nil
}

func (sy *Syncer) restartPane(ctx context.Context, client *herdr.Client, pane herdr.Pane, proc herdr.Proc, convID, targetEmail string) error {
	agyExe := "agy"
	if len(proc.Argv) > 0 && strings.Contains(proc.Argv[0], "/") {
		agyExe = proc.Argv[0]
	}

	var keptArgs []string
	if len(proc.Argv) > 1 {
		keptArgs = agy.StripSessionArgs(proc.Argv[1:])
	}

	cmdArgs := make([]string, 0, 2+len(keptArgs))
	cmdArgs = append(cmdArgs, agyExe)
	cmdArgs = append(cmdArgs, keptArgs...)
	if convID != "" {
		cmdArgs = append(cmdArgs, "--conversation="+convID)
	}
	cmdStr := agy.ShellQuote(cmdArgs)

	if err := client.StopAgyGracefully(ctx, pane.PaneID, proc.PID, sy.stopTimeout()); err != nil {
		return err
	}
	if convID != "" {
		if err := sy.Store.WaitConversationUnlocked(convID, sy.unlockTimeout()); err != nil {
			return err
		}
	}

	cur, err := sy.Store.Active()
	if err != nil {
		return err
	}
	if cur == nil {
		return errors.New("agy is not signed in")
	}
	effectiveEmail := targetEmail
	if !strings.EqualFold(cur.Email, targetEmail) {
		if sy.Store.Saved(cur.Email) {
			effectiveEmail = cur.Email
		}
	} else if sy.Store.Saved(cur.Email) {
		effectiveEmail = cur.Email
	}

	launchOnce := func(prevPID int) (herdr.Proc, error) {
		if _, err := sy.Store.Use(effectiveEmail); err != nil {
			return herdr.Proc{}, err
		}
		if err := client.RunInPane(ctx, pane.PaneID, cmdStr); err != nil {
			return herdr.Proc{}, err
		}
		started, err := client.WaitForAgyStart(ctx, pane.PaneID, prevPID, sy.startTimeout())
		if err != nil {
			return herdr.Proc{}, err
		}
		if err := sy.waitForLockAndSettle(ctx, convID); err != nil {
			return herdr.Proc{}, err
		}
		return started, nil
	}

	started, err := launchOnce(proc.PID)
	if err != nil {
		return err
	}

	if ok, mErr := sy.Store.ActiveMatches(effectiveEmail); mErr == nil && !ok {
		if err := client.StopAgyGracefully(ctx, pane.PaneID, started.PID, sy.stopTimeout()); err != nil {
			return err
		}
		if convID != "" {
			if err := sy.Store.WaitConversationUnlocked(convID, sy.unlockTimeout()); err != nil {
				return err
			}
		}
		started, err = launchOnce(started.PID)
		if err != nil {
			return err
		}
	}

	_ = sy.RecordPIDAccount(started.PID, effectiveEmail)
	return nil
}

func (sy *Syncer) acquireSyncLock(ctx context.Context, timeout time.Duration) (func(), error) {
	return acquireFlock(ctx, filepath.Join(sy.configDir(), "sync.lock"), timeout)
}

func (sy *Syncer) activeIsTarget(targetEmail string) bool {
	cur, err := sy.Store.Active()
	return err == nil && cur != nil && strings.EqualFold(cur.Email, targetEmail)
}

func (sy *Syncer) ReconcileAll(ctx context.Context, targetEmail string) error {
	unlock, err := sy.acquireSyncLock(ctx, 20*time.Second)
	if err != nil {
		return err
	}
	releaseLock := sync.OnceFunc(unlock)
	defer releaseLock()

	if !sy.activeIsTarget(targetEmail) {
		releaseLock()
		return nil
	}

	client, err := sy.newHerdr()
	if err != nil {
		return nil
	}
	panes, err := client.ListPanes(ctx)
	if err != nil {
		return nil
	}

	inspected := fetchAgyPaneInfos(ctx, client, panes)
	var targets []paneTarget
	for _, item := range inspected {
		if item.err != nil {
			continue
		}
		if _, hasWrapper := herdr.HasNonAgyWrapper(item.info); hasWrapper {
			continue
		}
		if proc, ok := herdr.FindAgyProcess(item.info); ok {
			if sy.PIDHasAccount(proc.PID, targetEmail) {
				continue
			}
			targets = append(targets, paneTarget{pane: item.pane, proc: proc})
		}
	}
	if len(targets) == 0 {
		return nil
	}

	pids := make([]int, len(targets))
	for i, t := range targets {
		pids[i] = t.proc.PID
	}
	convs, _ := sy.Store.ConversationsForPIDs(pids)

	var ready, working []paneTarget
	for _, t := range targets {
		if t.pane.AgentStatus == "working" {
			working = append(working, t)
		} else {
			ready = append(ready, t)
		}
	}

	if len(ready) > 0 {
		sem := make(chan struct{}, sy.maxConcurrency())
		var readyWG sync.WaitGroup
		stagger := sy.staggerDelay()
	readyLoop:
		for i, t := range ready {
			if ctx.Err() != nil || !sy.activeIsTarget(targetEmail) {
				break readyLoop
			}
			if i > 0 && stagger > 0 {
				if !sleepCtx(ctx, stagger) || !sy.activeIsTarget(targetEmail) {
					break readyLoop
				}
			}
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				break readyLoop
			}
			if ctx.Err() != nil || !sy.activeIsTarget(targetEmail) {
				<-sem
				break readyLoop
			}
			cid := convs[t.proc.PID]
			readyWG.Add(1)
			go func(target paneTarget, convID string) {
				defer readyWG.Done()
				defer func() { <-sem }()
				if !sy.activeIsTarget(targetEmail) {
					return
				}
				_ = sy.restartPane(ctx, client, target.pane, target.proc, convID, targetEmail)
			}(t, cid)
		}
		readyWG.Wait()
	}

	// Release sync.lock before waiting on working panes so newer switches are never blocked.
	releaseLock()

	if len(working) > 0 {
		var workWG sync.WaitGroup
		waitTimeout := sy.waitIdleTimeout()
		for _, wp := range working {
			initialConv := convs[wp.proc.PID]
			initialPID := wp.proc.PID
			paneID := wp.pane.PaneID
			workWG.Add(1)
			go func() {
				defer workWG.Done()
				if err := client.WaitIdle(ctx, paneID, waitTimeout); err != nil || !sy.activeIsTarget(targetEmail) {
					return
				}
				wUnlock, err := sy.acquireSyncLock(ctx, 20*time.Second)
				if err != nil {
					return
				}
				defer wUnlock()

				if !sy.activeIsTarget(targetEmail) {
					return
				}
				pane, err := client.GetPane(ctx, paneID)
				if err != nil || pane.AgentStatus == "working" {
					return
				}
				info, err := client.GetProcessInfo(ctx, paneID)
				if err != nil {
					return
				}
				if _, hasWrapper := herdr.HasNonAgyWrapper(info); hasWrapper {
					return
				}
				proc, ok := herdr.FindAgyProcess(info)
				if !ok || sy.PIDHasAccount(proc.PID, targetEmail) {
					return
				}
				cid, _ := sy.Store.ConversationForPID(proc.PID)
				if cid == "" && proc.PID == initialPID {
					cid = initialConv
				}
				_ = sy.restartPane(ctx, client, pane, proc, cid, targetEmail)
			}()
		}
		workWG.Wait()
	}

	return nil
}
