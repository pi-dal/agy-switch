package agy

import (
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

// PresenceDir returns the directory where agy holds per-conversation lock files.
func (s *Store) PresenceDir() string {
	return filepath.Join(s.Cfg.GeminiDir, "antigravity-cli", "presence")
}

// LastConversationsPath returns the path to agy's workspace-to-conversation cache JSON.
func (s *Store) LastConversationsPath() string {
	return filepath.Join(s.Cfg.GeminiDir, "antigravity-cli", "cache", "last_conversations.json")
}

func evalSymlinksBestEffort(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(r)
	}
	dir, base := filepath.Dir(p), filepath.Base(p)
	if dir == p {
		return p
	}
	return filepath.Join(evalSymlinksBestEffort(dir), base)
}

func (s *Store) parseLsofConversations(out []byte) map[int]string {
	result := map[int]string{}
	if len(out) == 0 {
		return result
	}
	presClean := filepath.Clean(s.PresenceDir())
	presReal := evalSymlinksBestEffort(presClean)
	currentPID := 0
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) <= 1 {
			continue
		}
		switch line[0] {
		case 'p':
			pid, err := strconv.Atoi(line[1:])
			if err != nil || pid <= 0 {
				currentPID = 0
			} else {
				currentPID = pid
			}
		case 'n':
			if currentPID <= 0 {
				continue
			}
			if _, exists := result[currentPID]; exists {
				continue
			}
			path := line[1:]
			base := filepath.Base(path)
			if !strings.HasSuffix(base, ".lock") {
				continue
			}
			id := strings.TrimSuffix(base, ".lock")
			if id == "" || id == "." {
				continue
			}
			dir := filepath.Clean(filepath.Dir(path))
			if dir != presClean && dir != presReal {
				dirReal := evalSymlinksBestEffort(dir)
				if dirReal != presClean && dirReal != presReal {
					continue
				}
			}
			result[currentPID] = id
		}
	}
	return result
}

// ConversationsForPIDs inspects open file descriptors of pids in a single lsof batch
// to find each process's active agy presence lock.
func (s *Store) ConversationsForPIDs(pids []int) (map[int]string, error) {
	seen := make(map[int]struct{}, len(pids))
	unique := make([]int, 0, len(pids))
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		if _, ok := seen[pid]; ok {
			continue
		}
		seen[pid] = struct{}{}
		unique = append(unique, pid)
	}
	if len(unique) == 0 {
		return map[int]string{}, nil
	}

	var (
		out []byte
		err error
	)
	switch {
	case s.LsofBatchCmd != nil:
		out, err = s.LsofBatchCmd(unique)
		if len(out) == 0 && err != nil {
			return nil, fmt.Errorf("lsof pids: %w", err)
		}
	case s.LsofCmd != nil:
		var (
			buf      strings.Builder
			firstErr error
			anyOK    bool
		)
		for _, pid := range unique {
			b, pErr := s.LsofCmd(pid)
			if len(b) > 0 {
				anyOK = true
				buf.WriteByte('p')
				buf.WriteString(strconv.Itoa(pid))
				buf.WriteByte('\n')
				buf.Write(b)
				buf.WriteByte('\n')
			} else if pErr == nil {
				anyOK = true
			} else if firstErr == nil {
				firstErr = pErr
			}
		}
		if !anyOK && firstErr != nil {
			return nil, fmt.Errorf("lsof pids: %w", firstErr)
		}
		out = []byte(buf.String())
	default:
		parts := make([]string, len(unique))
		for i, pid := range unique {
			parts[i] = strconv.Itoa(pid)
		}
		arg := strings.Join(parts, ",")
		out, err = exec.Command("/usr/sbin/lsof", "-a", "-p", arg, "-Fn").Output()
		if len(out) == 0 && err != nil {
			return nil, fmt.Errorf("lsof pids %s: %w", arg, err)
		}
	}
	return s.parseLsofConversations(out), nil
}

// ConversationForPID inspects open file descriptors of pid to find an active agy presence lock.
func (s *Store) ConversationForPID(pid int) (string, error) {
	if pid <= 0 {
		return "", fmt.Errorf("invalid pid %d", pid)
	}
	convs, err := s.ConversationsForPIDs([]int{pid})
	if err != nil {
		return "", fmt.Errorf("lsof pid %d: %w", pid, err)
	}
	if id, ok := convs[pid]; ok {
		return id, nil
	}
	return "", fmt.Errorf("no open presence lock for pid %d", pid)
}

// LastConversationForDir looks up the most recent conversation ID for dir or its nearest workspace ancestor.
func (s *Store) LastConversationForDir(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("empty directory")
	}
	if !filepath.IsAbs(dir) {
		if abs, err := filepath.Abs(dir); err == nil {
			dir = abs
		}
	}
	b, err := os.ReadFile(s.LastConversationsPath())
	if err != nil {
		return "", err
	}
	var raw map[string]string
	if err := json.Unmarshal(b, &raw); err != nil {
		return "", fmt.Errorf("read %s: %w", s.LastConversationsPath(), err)
	}
	byClean := make(map[string]string, len(raw))
	byReal := make(map[string]string, len(raw))
	for k, v := range raw {
		if k == "" || v == "" {
			continue
		}
		byClean[filepath.Clean(k)] = v
		byReal[evalSymlinksBestEffort(k)] = v
	}

	lookup := func(p string) (string, bool) {
		if id, ok := byClean[p]; ok {
			return id, true
		}
		pReal := evalSymlinksBestEffort(p)
		if id, ok := byClean[pReal]; ok {
			return id, true
		}
		if id, ok := byReal[pReal]; ok {
			return id, true
		}
		return "", false
	}

	curClean := filepath.Clean(dir)
	curReal := evalSymlinksBestEffort(curClean)
	for {
		if id, ok := lookup(curClean); ok {
			return id, nil
		}
		if curReal != curClean {
			if id, ok := lookup(curReal); ok {
				return id, nil
			}
		}
		nextClean := filepath.Dir(curClean)
		nextReal := filepath.Dir(curReal)
		if nextClean == curClean && nextReal == curReal {
			break
		}
		curClean = nextClean
		curReal = nextReal
	}
	return "", fmt.Errorf("no last conversation found for %s", dir)
}

// IsConversationLocked reports whether another process currently holds a BSD flock on convID's presence lock.
func (s *Store) IsConversationLocked(convID string) bool {
	if convID == "" {
		return false
	}
	f, err := os.Open(filepath.Join(s.PresenceDir(), convID+".lock"))
	if err != nil {
		return false
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return false
	}
	return errors.Is(err, syscall.EWOULDBLOCK)
}

// WaitConversationUnlocked polls IsConversationLocked every 40ms until unlocked or timeout expires.
func (s *Store) WaitConversationUnlocked(convID string, timeout time.Duration) error {
	if !s.IsConversationLocked(convID) {
		return nil
	}
	deadline := time.Now().Add(timeout)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			break
		}
		step := 40 * time.Millisecond
		if rem < step {
			step = rem
		}
		time.Sleep(step)
		if !s.IsConversationLocked(convID) {
			return nil
		}
	}
	return fmt.Errorf("timed out waiting for conversation %s to unlock", convID)
}

var (
	stripValueFlags = map[string]bool{
		"r":                  true,
		"resume":             true,
		"conversation":       true,
		"i":                  true,
		"prompt-interactive": true,
		"p":                  true,
		"print":              true,
		"prompt":             true,
		"project":            true,
	}
	stripBoolFlags = map[string]bool{
		"c":           true,
		"continue":    true,
		"new-project": true,
	}
	keepValueFlags = map[string]bool{
		"add-dir":       true,
		"agent":         true,
		"effort":        true,
		"hub-port":      true,
		"input-format":  true,
		"json-schema":   true,
		"log-file":      true,
		"mode":          true,
		"model":         true,
		"output-format": true,
		"print-timeout": true,
		"settings":      true,
	}
)

// StripSessionArgs removes session-targeting flags, initial prompt flags, and bare
// positional arguments while keeping workspace, model, and permission flags.
func StripSessionArgs(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			continue
		}
		trimmed := strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
		name, _, hasEq := strings.Cut(trimmed, "=")
		if stripValueFlags[name] {
			if !hasEq && i+1 < len(args) {
				i++
			}
			continue
		}
		if stripBoolFlags[name] {
			continue
		}
		out = append(out, a)
		if keepValueFlags[name] && !hasEq && i+1 < len(args) {
			i++
			out = append(out, args[i])
		}
	}
	return out
}

func isSafeShellByte(c byte) bool {
	return (c >= 'A' && c <= 'Z') ||
		(c >= 'a' && c <= 'z') ||
		(c >= '0' && c <= '9') ||
		c == '_' || c == '.' || c == '/' || c == ':' || c == '=' || c == '@' || c == '-'
}

func isSafeShellWord(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isSafeShellByte(s[i]) {
			return false
		}
	}
	return true
}

// ShellQuote joins args into a space-separated POSIX sh/zsh command string.
func ShellQuote(args []string) string {
	if len(args) == 0 {
		return ""
	}
	parts := make([]string, len(args))
	for i, a := range args {
		if isSafeShellWord(a) {
			parts[i] = a
		} else {
			parts[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	return strings.Join(parts, " ")
}
