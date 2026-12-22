package agy

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// SignInOutcome describes what happened after an interactive agy login flow.
type SignInOutcome int

const (
	SignInAdded SignInOutcome = iota
	SignInUpdated
	SignInCancelled
)

// SignInResult is returned by Store.CompleteSignIn after SignInCommand finishes.
type SignInResult struct {
	Outcome   SignInOutcome
	Email     string
	PrevEmail string
}

// SignInCommand runs `agy logout` (when signed in) followed by `agy login`
// attached to the current terminal. It implements Bubble Tea's tea.ExecCommand.
type SignInCommand struct {
	Bin       string
	Logout    bool
	NoBrowser bool
	PrevEmail string

	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

func (c *SignInCommand) SetStdin(r io.Reader)  { c.stdin = r }
func (c *SignInCommand) SetStdout(w io.Writer) { c.stdout = w }
func (c *SignInCommand) SetStderr(w io.Writer) { c.stderr = w }

func (c *SignInCommand) Run() error {
	in := c.stdin
	if in == nil {
		in = os.Stdin
	}
	out := c.stdout
	if out == nil {
		out = os.Stdout
	}
	errOut := c.stderr
	if errOut == nil {
		errOut = os.Stderr
	}

	if c.PrevEmail != "" {
		fmt.Fprintf(errOut, "\nagy-switch: archived %s · signing in with agy (Ctrl+C cancels and restores %s)\n\n", c.PrevEmail, c.PrevEmail)
	} else {
		fmt.Fprintf(errOut, "\nagy-switch: signing in with agy (Ctrl+C to cancel)\n\n")
	}

	if c.Logout {
		logout := exec.Command(c.Bin, "logout")
		logout.Stdin, logout.Stdout, logout.Stderr = in, out, errOut
		if err := logout.Run(); err != nil {
			return fmt.Errorf("agy logout: %w", err)
		}
	}

	args := []string{"login"}
	if c.NoBrowser {
		args = append(args, "--no-browser")
	}
	login := exec.Command(c.Bin, args...)
	login.Stdin, login.Stdout, login.Stderr = in, out, errOut
	return login.Run()
}

// PrepareSignIn locates `agy`, archives the current active login (if any) so it
// cannot be lost during `agy logout`, and returns the interactive SignInCommand.
func (s *Store) PrepareSignIn(lookPath func(string) (string, error), noBrowser bool) (*SignInCommand, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	bin, err := lookPath("agy")
	if err != nil {
		return nil, err
	}
	cur, err := s.Active()
	if err != nil {
		return nil, err
	}
	prevEmail := ""
	if cur != nil {
		saved, err := s.SaveActive()
		if err != nil {
			return nil, err
		}
		if !s.Saved(saved.Email) {
			return nil, fmt.Errorf("could not verify saved login for %s before signing out", saved.Email)
		}
		prevEmail = saved.Email
	}
	return &SignInCommand{
		Bin:       bin,
		Logout:    prevEmail != "",
		NoBrowser: noBrowser,
		PrevEmail: prevEmail,
	}, nil
}

func isInterruptErr(err error) bool {
	if err == nil {
		return false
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

func (s *Store) restorePrevious(prevEmail string) string {
	if prevEmail == "" || !s.Saved(prevEmail) {
		return ""
	}
	for range 2 {
		if c, err := s.Use(prevEmail); err == nil && c != nil {
			return c.Email
		}
	}
	return ""
}

// CompleteSignIn inspects the active login after SignInCommand finishes.
// On cancellation or error, it restores prevEmail (if saved). On success, it
// archives the new credential and aligns active Keychain + fallback token files.
func (s *Store) CompleteSignIn(prevEmail string, runErr error) (SignInResult, error) {
	if runErr != nil {
		restored := s.restorePrevious(prevEmail)
		res := SignInResult{Outcome: SignInCancelled, Email: restored, PrevEmail: prevEmail}
		if isInterruptErr(runErr) {
			return res, nil
		}
		if restored != "" {
			return res, fmt.Errorf("sign-in failed (restored %s): %w", restored, runErr)
		}
		return res, fmt.Errorf("sign-in failed: %w", runErr)
	}

	cur, err := s.Active()
	if err != nil {
		restored := s.restorePrevious(prevEmail)
		return SignInResult{Outcome: SignInCancelled, Email: restored, PrevEmail: prevEmail}, err
	}
	if cur == nil {
		restored := s.restorePrevious(prevEmail)
		res := SignInResult{Outcome: SignInCancelled, Email: restored, PrevEmail: prevEmail}
		if restored != "" {
			return res, fmt.Errorf("no sign-in completed (restored %s)", restored)
		}
		return res, errors.New("no sign-in completed")
	}

	wasSaved := s.Saved(cur.Email)
	saved, err := s.SaveActive()
	if err != nil {
		return SignInResult{PrevEmail: prevEmail}, err
	}
	if _, err := s.Use(saved.Email); err != nil {
		// Retry once if a background refresh raced our read-back check.
		if _, retryErr := s.Use(saved.Email); retryErr != nil {
			return SignInResult{PrevEmail: prevEmail}, err
		}
	}

	outcome := SignInAdded
	if wasSaved || strings.EqualFold(saved.Email, prevEmail) {
		outcome = SignInUpdated
	}
	return SignInResult{
		Outcome:   outcome,
		Email:     saved.Email,
		PrevEmail: prevEmail,
	}, nil
}
