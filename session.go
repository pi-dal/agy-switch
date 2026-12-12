package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/pi-dal/agy-switch/internal/agy"
)

const restartEnv = "AGY_SWITCH_RESTART_FILE"

type restartRequest struct{ Email, Conversation string }

// Only the child session inherits the path in this private temporary directory.
// Queue exactly one request. The current agy keeps control until it exits.
func requestRestart(s *agy.Store, selector string) error {
	path, id := os.Getenv(restartEnv), os.Getenv("ANTIGRAVITY_CONVERSATION_ID")
	if path == "" || id == "" {
		return errors.New("restart needs a conversation inside agy-switch start or run")
	}
	email, err := s.Resolve(selector)
	if err != nil {
		return err
	}
	if !s.Saved(email) {
		return fmt.Errorf("cannot read saved account %s", email)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("queue restart (only one per session): %w", err)
	}
	err = json.NewEncoder(f).Encode(restartRequest{email, id})
	if closeErr := f.Close(); err != nil {
		return err
	} else if closeErr != nil {
		return closeErr
	}
	fmt.Printf("Exit agy normally to resume this conversation as %s. The account has not changed yet.\n", email)
	return nil
}

func supervise(s *agy.Store, selector string, args []string) error {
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
	if selector != "" {
		email, err := s.Resolve(selector)
		if err != nil {
			return err
		}
		if _, err = s.Use(email); err != nil {
			return err
		}
	}
	// The foreground child receives terminal interrupts directly.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt, syscall.SIGQUIT)
	defer signal.Stop(interrupts)
	for {
		cmd := exec.Command(bin, args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.Env = append(os.Environ(), restartEnv+"="+path)
		if err := cmd.Run(); err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		var req restartRequest
		if json.Unmarshal(data, &req) != nil || req.Email == "" || req.Conversation == "" {
			return errors.New("incomplete restart request")
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		if _, err := s.Use(req.Email); err != nil {
			return fmt.Errorf("restart cancelled: %w", err)
		}
		// Never replay an initial prompt or carry permission flags into another account.
		args = []string{"--conversation=" + req.Conversation}
		fmt.Fprintln(os.Stderr, "Resuming conversation as", req.Email)
	}
}
