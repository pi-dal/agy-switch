// Command agy-switch switches the Google account used by the Antigravity CLI (agy).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/pi-dal/agy-switch/internal/agy"
	"github.com/pi-dal/agy-switch/internal/sessions"
	"github.com/pi-dal/agy-switch/internal/tui"
)

// version is set at build time: -ldflags "-X main.version=..."
var version = "dev"

const usage = `agy-switch: switch the Google account used by agy (Antigravity CLI)

usage:
  agy-switch                     interactive TUI
  agy-switch add [--no-browser] [--no-restart]  sign in and save a Google account
  agy-switch list [--json]       list accounts (* = active)
  agy-switch status [--json]     show current login, saved accounts and cached quota
  agy-switch save [--json]       save the current login
  agy-switch use [--no-restart] ACCOUNT [--json]  switch to a saved account
  agy-switch label ACCOUNT [TEXT] [--json] set or clear a label
  agy-switch rm ACCOUNT [--json]  forget a saved account
  agy-switch usage [--cached] [--json]  check current quota or show all saved readings
  agy-switch start [AGY ARGS]    launch supervised agy with automatic quota failover
  agy-switch run ACCOUNT [AGY ARGS]  switch then launch supervised agy
  agy-switch resume [ACCOUNT] [AGY ARGS]  switch and resume last conversation in current dir
  agy-switch restart [ACCOUNT]   switch account on exit (or immediately outside start/run)
  agy-switch ACCOUNT [AGY ARGS]  shorthand for agy-switch run ACCOUNT [AGY ARGS]
  agy-switch version             print the version

ACCOUNT is an email, label, unique prefix, list number, next, other, or auto.
Use --exact before ACCOUNT on use, label, or rm to require an exact saved email.
`

var invalidArgs = errors.New("invalid arguments")

// Only consume flags on account commands. Session arguments belong to agy.
func accountFlags(args []string) (rest []string, asJSON bool) {
	if len(args) == 0 {
		return args, false
	}
	switch args[0] {
	case "status", "list", "ls", "save", "use", "label", "rm", "remove", "usage":
	default:
		return args, false
	}
	rest = []string{args[0]}
	for i, arg := range args[1:] {
		if arg == "--" {
			if args[0] == "use" {
				return append(rest, args[i+1:]...), asJSON
			}
			return append(rest, args[i+2:]...), asJSON
		}
		if arg == "--json" {
			asJSON = true
			continue
		}
		rest = append(rest, arg)
	}
	return rest, asJSON
}

func main() {
	args, asJSON := accountFlags(os.Args[1:])
	if err := run(args, asJSON); err != nil {
		if asJSON {
			code := "command_failed"
			switch {
			case errors.Is(err, invalidArgs):
				code = "invalid_arguments"
			case errors.Is(err, exec.ErrNotFound):
				code = "agy_missing"
			}
			_ = json.NewEncoder(os.Stderr).Encode(map[string]any{"error": map[string]string{"code": code, "message": err.Error()}})
			os.Exit(1)
		}
		if errors.Is(err, invalidArgs) {
			fmt.Fprint(os.Stderr, usage)
			os.Exit(2)
		}
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() > 0 {
			os.Exit(exit.ExitCode())
		}
		fmt.Fprintln(os.Stderr, "agy-switch:", err)
		os.Exit(1)
	}
}

type cli struct {
	store    *agy.Store
	syncer   *sessions.Syncer
	lookPath func(string) (string, error)
	stdin    io.Reader
	stdout   io.Writer
	stderr   io.Writer
	session  sessionOptions
}

func (c *cli) in() io.Reader {
	if c.stdin != nil {
		return c.stdin
	}
	return os.Stdin
}

func (c *cli) out() io.Writer {
	if c.stdout != nil {
		return c.stdout
	}
	return os.Stdout
}

func (c *cli) errOut() io.Writer {
	if c.stderr != nil {
		return c.stderr
	}
	return os.Stderr
}

func (c *cli) getSyncer(s *agy.Store) *sessions.Syncer {
	if c.syncer == nil {
		c.syncer = sessions.New(s)
	}
	if c.syncer.Store == nil {
		c.syncer.Store = s
	}
	return c.syncer
}

func run(args []string, asJSON bool) error {
	app := &cli{stdout: os.Stdout, stderr: os.Stderr}
	return app.run(args, asJSON)
}

func (c *cli) run(args []string, asJSON bool) error {
	if len(args) == 1 {
		switch args[0] {
		case "version", "--version":
			fmt.Fprintln(c.out(), "agy-switch", version)
			return nil
		case "-h", "--help", "help":
			fmt.Fprint(c.out(), usage)
			return nil
		}
	}
	if runtime.GOOS != "darwin" {
		return errors.New("only macOS is supported (agy keeps credentials in the Keychain)")
	}
	s := c.store
	if s == nil {
		s = agy.New()
		c.store = s
	}
	if len(args) == 0 {
		return tui.Run(s)
	}
	cmd, args := args[0], args[1:]
	switch cmd {
	case "status", "list", "ls", "usage":
		if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") && !asJSON {
			fmt.Fprint(c.out(), usage)
			return nil
		}
		if cmd == "usage" {
			if len(args) == 0 {
				return usageReport(c.out(), s, false, asJSON)
			}
			if len(args) == 1 && args[0] == "--cached" {
				return usageReport(c.out(), s, true, asJSON)
			}
			break
		}
		if len(args) != 0 {
			break
		}
		return listAccounts(c.out(), s, cmd == "status", asJSON)
	case "add":
		if asJSON {
			break
		}
		var noBrowser, noRestart bool
		for _, a := range args {
			switch a {
			case "--no-browser":
				noBrowser = true
			case "--no-restart":
				noRestart = true
			case "-h", "--help":
				fmt.Fprint(c.out(), usage)
				return nil
			default:
				return invalidArgs
			}
		}
		return c.addAccount(noBrowser, noRestart)
	case "save":
		if len(args) != 0 {
			break
		}
		cred, err := s.SaveActive()
		if err != nil {
			return err
		}
		return accountResult(c.out(), asJSON, "saved", cred.Email)
	case "_sync-sessions":
		if len(args) != 1 || args[0] == "" {
			break
		}
		return c.getSyncer(s).ReconcileAll(context.Background(), args[0])
	case "use":
		var exact, noRestart bool
		for len(args) > 0 {
			if args[0] == "--" {
				args = args[1:]
				break
			}
			if args[0] == "--no-restart" {
				noRestart = true
				args = args[1:]
				continue
			}
			if args[0] == "--exact" {
				exact = true
				args = args[1:]
				continue
			}
			if strings.HasPrefix(args[0], "-") {
				return invalidArgs
			}
			break
		}
		if len(args) != 1 || args[0] == "" {
			break
		}
		selector := args[0]
		var (
			email string
			err   error
		)
		if !exact && strings.EqualFold(selector, "auto") {
			email, err = selectAndSwitchAccount(s, "auto")
			if err != nil {
				return err
			}
		} else {
			email, err = s.Resolve(selector)
			if err != nil {
				return err
			}
			if exact && email != selector {
				return errors.New("saved account changed, reopen the account list")
			}
			if _, err := s.Use(email); err != nil {
				return err
			}
		}
		var sum sessions.Summary
		if !noRestart {
			sum, _ = c.getSyncer(s).AfterSwitch(context.Background(), email)
		}
		if asJSON {
			return json.NewEncoder(c.out()).Encode(map[string]any{
				"email":     email,
				"restarted": sum.Restarted,
				"queued":    sum.Queued,
			})
		}
		fmt.Fprintln(c.out(), "switched to", email)
		c.printSyncSummary(sum, noRestart)
		return nil
	case "rm", "remove", "label":
		exact := len(args) > 0 && args[0] == "--exact"
		if exact {
			args = args[1:]
		}
		if len(args) != 1 && !(cmd == "label" && len(args) == 2) {
			break
		}
		email, err := s.Resolve(args[0])
		if err != nil {
			return err
		}
		if exact && email != args[0] {
			return errors.New("saved account changed, reopen the account list")
		}
		switch cmd {
		case "rm", "remove":
			if err := s.Remove(email); err != nil {
				return err
			}
			return accountResult(c.out(), asJSON, "forgot", email)
		case "label":
			label := ""
			if len(args) == 2 {
				label = args[1]
			}
			if err := s.SetLabel(email, label); err != nil {
				return err
			}
			return accountResult(c.out(), asJSON, "labelled", email)
		}
		return nil
	case "start":
		return c.supervise("", args)
	case "run":
		if len(args) > 0 && args[0] != "" {
			return c.supervise(args[0], args[1:])
		}
	case "resume":
		return c.resume(args)
	case "restart":
		if len(args) == 0 {
			return c.requestRestart("")
		}
		if len(args) == 1 {
			return c.requestRestart(args[0])
		}
	default:
		if !asJSON && !strings.HasPrefix(cmd, "-") {
			if email, err := s.Resolve(cmd); err == nil {
				return c.supervise(email, args)
			}
		}
	}
	return invalidArgs
}

func (c *cli) printSyncSummary(sum sessions.Summary, noRestart bool) {
	if sum.Restarted > 0 && sum.Queued > 0 {
		fmt.Fprintf(c.out(), "restarted %d agy session(s), %d syncing in background\n", sum.Restarted, sum.Queued)
	} else if sum.Restarted > 0 {
		fmt.Fprintf(c.out(), "restarted %d agy session(s)\n", sum.Restarted)
	} else if sum.Queued > 0 {
		fmt.Fprintf(c.out(), "syncing %d agy session(s) in background\n", sum.Queued)
	} else if !noRestart {
		if n := tui.RunningAgy(); n > 0 {
			fmt.Fprintf(c.out(), "note: %d running agy session(s) keep their current account until restarted\n", n)
		}
	}
}

func (c *cli) addAccount(noBrowser, noRestart bool) error {
	s := c.store
	cmd, err := s.PrepareSignIn(c.lookPath, noBrowser)
	if err != nil {
		return err
	}
	cmd.SetStdin(c.in())
	cmd.SetStdout(c.out())
	cmd.SetStderr(c.errOut())
	runErr := cmd.Run()
	res, err := s.CompleteSignIn(cmd.PrevEmail, runErr)
	if err != nil {
		return err
	}
	if res.Outcome == agy.SignInCancelled {
		if res.Email != "" {
			return fmt.Errorf("sign-in cancelled; restored %s", res.Email)
		}
		return errors.New("sign-in cancelled")
	}
	verb := "added"
	if res.Outcome == agy.SignInUpdated {
		verb = "updated"
	}
	fmt.Fprintln(c.out(), verb, res.Email)
	var sum sessions.Summary
	changed := !strings.EqualFold(res.Email, res.PrevEmail)
	if !noRestart && changed {
		sum, _ = c.getSyncer(s).AfterSwitch(context.Background(), res.Email)
	}
	if changed {
		c.printSyncSummary(sum, noRestart)
	}
	return nil
}

func accountResult(w io.Writer, asJSON bool, verb, email string) error {
	if asJSON {
		return json.NewEncoder(w).Encode(map[string]string{"email": email})
	}
	fmt.Fprintln(w, verb, email)
	return nil
}
