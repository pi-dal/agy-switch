//go:build darwin

// Agy Switch Bar is a menu-only frontend to agy-switch.
package main

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

const name = "Agy Switch Bar"

var version = "dev"

//go:embed assets/status.png
var icon []byte

type bar struct {
	tray       *mygo.Tray
	busy       bool
	tracking   bool
	fullEmails bool
	status     string
	generation int
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(name, version)
		return
	}
	// Finder launches apps without the user's interactive shell configuration.
	home, _ := os.UserHomeDir()
	dirs := []string{os.Getenv("PATH"), "/opt/homebrew/bin", "/usr/local/bin", "/opt/homebrew/opt/agy-switch/bin", "/usr/local/opt/agy-switch/bin"}
	if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local/bin"), filepath.Join(home, ".local/share/mise/installs/agy/latest"), filepath.Join(home, ".local/share/mise/shims"))
	}
	os.Setenv("PATH", strings.Join(dirs, ":"))
	b := &bar{}
	mygo.App.SetName(name)
	mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	mygo.App.OnWindowAllClosed(func() {})
	mygo.App.OnSecondInstance(func([]string, string) { b.open() })
	mygo.App.WhenReady(func() {
		t, err := mygo.NewTray(mygo.TrayOptions{ID: "agy-switch-bar", Icon: icon, IconIsTemplate: true, ToolTip: name})
		if err != nil {
			mygo.Dialog.Error(name, err.Error())
			mygo.App.Quit()
			return
		}
		b.tray = t
		t.OnClick(b.open)
		t.OnRightClick(b.open)
	})
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
		if b.tray != nil {
			b.tray.Destroy()
			b.tray = nil
		}
	})
	if err := mygo.App.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func (b *bar) open() {
	if b.tray == nil || b.tracking {
		return
	}
	b.tracking = true
	go func() {
		state, err := readStatus()
		mygo.RunOnMain(func() {
			defer func() { b.tracking = false }()
			if b.tray == nil {
				return
			}
			b.tray.SetMenu(b.menu(state, err))
			b.tray.PopUpMenu()
			if b.tray != nil {
				b.tray.SetMenu(nil)
			}
		})
	}()
}

// Keep account operations off AppKit's main thread. Feedback lives in the
// status item after macOS dismisses the menu, including when a command fails.
func (b *bar) perform(label, done, command string, args ...string) {
	if b.busy {
		return
	}
	b.busy = true
	b.generation++
	generation := b.generation
	b.status = label + "…"
	b.tray.SetTitle(" …")
	b.tray.SetToolTip(b.status)
	go func() {
		err := callCLI(nil, command, args...)
		mygo.RunOnMain(func() {
			b.busy = false
			if b.tray == nil {
				return
			}
			if err != nil {
				b.status = b.errorText(err)
				b.tray.SetTitle(" !")
				b.tray.SetToolTip(b.status)
				return
			}
			b.status = ""
			b.tray.SetTitle(" " + done)
			b.tray.SetToolTip(name)
			time.AfterFunc(2500*time.Millisecond, func() {
				mygo.RunOnMain(func() {
					if b.tray != nil && b.generation == generation {
						b.tray.SetTitle("")
					}
				})
			})
		})
	}()
}
