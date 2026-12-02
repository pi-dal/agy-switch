// Command agy-switch switches the Google account used by the Antigravity CLI (agy).
package main

import (
	"fmt"
	"os"
	"runtime"

	"github.com/pi-dal/agy-switch/internal/agy"
	"github.com/pi-dal/agy-switch/internal/tui"
)

// version is set at build time: -ldflags "-X main.version=..."
var version = "dev"

const usage = `agy-switch: switch the Google account used by agy (Antigravity CLI)

usage:
  agy-switch              interactive TUI
  agy-switch list         list saved accounts (* = active)
  agy-switch save         save the currently signed-in account
  agy-switch use EMAIL    switch to a saved account
  agy-switch rm EMAIL     forget a saved account
  agy-switch label EMAIL [TEXT]  set (or clear) an account's label
  agy-switch version      print the version
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "agy-switch:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 1 && (args[0] == "version" || args[0] == "--version") {
		fmt.Println("agy-switch", version)
		return nil
	}
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		fmt.Print(usage)
		return nil
	}
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("only macOS is supported (agy keeps credentials in the Keychain)")
	}
	s := agy.New()
	if len(args) == 0 {
		return tui.Run(s)
	}
	switch cmd := args[0]; {
	case cmd == "list" || cmd == "ls":
		active, err := s.Active()
		if err != nil {
			return err
		}
		ps, err := s.Profiles()
		if err != nil {
			return err
		}
		for _, p := range ps {
			mark := " "
			if active != nil && active.Email == p.Email {
				mark = "*"
			}
			fmt.Printf("%s %s\t%s\tlast used %s\n", mark, p.Email, p.Label, orDash(p.LastUsed))
		}
	case cmd == "save":
		c, err := s.SaveActive()
		if err != nil {
			return err
		}
		fmt.Println("saved", c.Email)
	case cmd == "use" && len(args) == 2:
		c, err := s.Use(args[1])
		if err != nil {
			return err
		}
		fmt.Println("switched to", c.Email)
		if n := tui.RunningAgy(); n > 0 {
			fmt.Printf("note: %d running agy session(s) keep their current account until restarted\n", n)
		}
	case (cmd == "rm" || cmd == "remove") && len(args) == 2:
		if err := s.Remove(args[1]); err != nil {
			return err
		}
		fmt.Println("forgot", args[1])
	case cmd == "label" && (len(args) == 2 || len(args) == 3):
		label := ""
		if len(args) == 3 {
			label = args[2]
		}
		if err := s.SetLabel(args[1], label); err != nil {
			return err
		}
		fmt.Println("labelled", args[1])
	case cmd == "-h" || cmd == "--help" || cmd == "help":
		fmt.Print(usage)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	return nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
