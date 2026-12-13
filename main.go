// Command agy-switch switches the Google account used by the Antigravity CLI (agy).
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"

	"github.com/pi-dal/agy-switch/internal/agy"
	"github.com/pi-dal/agy-switch/internal/tui"
)

// version is set at build time: -ldflags "-X main.version=..."
var version = "dev"

const usage = `agy-switch: switch the Google account used by agy (Antigravity CLI)

usage:
  agy-switch                     interactive TUI
  agy-switch list [--json]       list accounts (* = active)
  agy-switch status [--json]     show current login, saved accounts and cached quota
  agy-switch save [--json]       save the current login
  agy-switch use ACCOUNT [--json] switch to a saved account
  agy-switch label ACCOUNT [TEXT] [--json] set or clear a label
  agy-switch rm ACCOUNT [--json]  forget a saved account
  agy-switch usage [--cached] [--json]  check current quota or show all saved readings
  agy-switch start [AGY ARGS]    launch agy with restart support
  agy-switch run ACCOUNT [AGY ARGS]  switch then launch agy
  agy-switch restart ACCOUNT     resume this conversation on normal exit from agy
  agy-switch version             print the version

ACCOUNT is an email, label, unique prefix, list number or next.
Use --exact before ACCOUNT to require an exact saved email.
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

func run(args []string, asJSON bool) error {
	if len(args) == 1 {
		switch args[0] {
		case "version", "--version":
			fmt.Println("agy-switch", version)
			return nil
		case "-h", "--help", "help":
			fmt.Print(usage)
			return nil
		}
	}
	if runtime.GOOS != "darwin" {
		return errors.New("only macOS is supported (agy keeps credentials in the Keychain)")
	}
	s := agy.New()
	if len(args) == 0 {
		return tui.Run(s)
	}
	cmd, args := args[0], args[1:]
	switch cmd {
	case "status", "list", "ls", "usage":
		if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") && !asJSON {
			fmt.Print(usage)
			return nil
		}
		if cmd == "usage" {
			if len(args) == 0 {
				return usageReport(s, false, asJSON)
			}
			if len(args) == 1 && args[0] == "--cached" {
				return usageReport(s, true, asJSON)
			}
			break
		}
		if len(args) != 0 {
			break
		}
		return listAccounts(s, cmd == "status", asJSON)
	case "save":
		if len(args) != 0 {
			break
		}
		c, err := s.SaveActive()
		if err != nil {
			return err
		}
		return accountResult(asJSON, "saved", c.Email)
	case "use", "rm", "remove", "label":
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
		case "use":
			if _, err := s.Use(email); err != nil {
				return err
			}
			if err := accountResult(asJSON, "switched to", email); err != nil || asJSON {
				return err
			}
			if n := tui.RunningAgy(); n > 0 {
				fmt.Printf("note: %d running agy session(s) keep their current account until restarted\n", n)
			}
		case "rm", "remove":
			if err := s.Remove(email); err != nil {
				return err
			}
			return accountResult(asJSON, "forgot", email)
		case "label":
			label := ""
			if len(args) == 2 {
				label = args[1]
			}
			if err := s.SetLabel(email, label); err != nil {
				return err
			}
			return accountResult(asJSON, "labelled", email)
		}
		return nil
	case "start":
		return supervise(s, "", args)
	case "run":
		if len(args) > 0 && args[0] != "" {
			return supervise(s, args[0], args[1:])
		}
	case "restart":
		if len(args) == 1 {
			return requestRestart(s, args[0])
		}
	}
	return invalidArgs
}

func accountResult(asJSON bool, verb, email string) error {
	if asJSON {
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"email": email})
	}
	fmt.Println(verb, email)
	return nil
}
