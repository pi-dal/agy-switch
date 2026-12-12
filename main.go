// Command agy-switch switches the Google account used by the Antigravity CLI (agy).
package main

import (
	"errors"
	"flag"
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
  agy-switch save                save the current login
  agy-switch use ACCOUNT         switch to a saved account
  agy-switch label ACCOUNT [TEXT] set or clear a label
  agy-switch rm ACCOUNT          forget a saved account
  agy-switch usage [--cached] [--json]  check current quota or show all saved readings
  agy-switch start [AGY ARGS]    launch agy with restart support
  agy-switch run ACCOUNT [AGY ARGS]  switch then launch agy
  agy-switch restart ACCOUNT     resume this conversation on normal exit from agy
  agy-switch version             print the version

ACCOUNT is an email, label, unique prefix, list number or next.
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() > 0 {
			os.Exit(exit.ExitCode())
		}
		fmt.Fprintln(os.Stderr, "agy-switch:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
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
	case "list", "ls", "usage":
		flags := flag.NewFlagSet(cmd, flag.ContinueOnError)
		asJSON := flags.Bool("json", false, "print JSON")
		var cached bool
		if cmd == "usage" {
			flags.BoolVar(&cached, "cached", false, "read all cached quotas offline")
		}
		if err := flags.Parse(args); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return err
		}
		if flags.NArg() != 0 {
			break
		}
		if cmd == "usage" {
			return usageReport(s, cached, *asJSON)
		}
		return listAccounts(s, *asJSON)
	case "save":
		if len(args) != 0 {
			break
		}
		c, err := s.SaveActive()
		if err != nil {
			return err
		}
		fmt.Println("saved", c.Email)
		return nil
	case "use", "rm", "remove", "label":
		if len(args) != 1 && !(cmd == "label" && len(args) == 2) {
			break
		}
		email, err := s.Resolve(args[0])
		if err != nil {
			return err
		}
		switch cmd {
		case "use":
			if _, err := s.Use(email); err != nil {
				return err
			}
			fmt.Println("switched to", email)
			if n := tui.RunningAgy(); n > 0 {
				fmt.Printf("note: %d running agy session(s) keep their current account until restarted\n", n)
			}
		case "rm", "remove":
			if err := s.Remove(email); err != nil {
				return err
			}
			fmt.Println("forgot", email)
		case "label":
			label := ""
			if len(args) == 2 {
				label = args[1]
			}
			if err := s.SetLabel(email, label); err != nil {
				return err
			}
			fmt.Println("labelled", email)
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
	return errors.New(usage)
}
