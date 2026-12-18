//go:build darwin

// Agy Switch Bar is a menu-only frontend to agy-switch.
package main

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const (
	name      = "Agy Switch Bar"
	noticeTTL = 45 * time.Second
)

var version = "dev"

//go:generate go run assets/generate.go

//go:embed assets/status.png
var icon []byte

type bar struct {
	tray                 *mygo.Tray
	panel                *mygo.Window
	state                snapshot
	fullEmails           bool
	command, target      string
	notice               string
	noticeAt             time.Time
	actionErr, statusErr error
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
		t.OnRightClick(func() {
			t.SetMenu(b.menu())
			t.PopUpMenu()
			if b.tray != nil {
				t.SetMenu(nil)
			}
		})
		b.perform("status")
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
	if b.tray == nil {
		return
	}
	if b.panel != nil {
		b.panel.Close()
		return
	}
	b.panel = mygo.NewFlyout(mygo.FlyoutOptions{
		Tray: b.tray, Placement: mygo.PlacementBottom, Gap: 4,
		Width: panelWidth, Height: b.height(), CornerRadius: 15, Shadow: true,
		Focusable: true, Content: ui.View(b.view),
	})
	b.panel.OnClosed(func() { b.panel = nil })
	b.perform("status")
}

func (b *bar) busy() bool { return b.command != "" }

func sessionWords(n int) string {
	if n == 1 {
		return "1 agy session"
	}
	return fmt.Sprintf("%d agy sessions", n)
}

func switchNotice(res useResult, restart bool) string {
	if !restart {
		return "Switched login · running sessions kept their account."
	}
	switch {
	case res.Restarted > 0 && res.Queued > 0:
		return fmt.Sprintf("Restarted %s · %d syncing when idle.", sessionWords(res.Restarted), res.Queued)
	case res.Restarted > 0:
		return fmt.Sprintf("Restarted %s.", sessionWords(res.Restarted))
	case res.Queued > 0:
		return fmt.Sprintf("Syncing %s when idle.", sessionWords(res.Queued))
	default:
		return ""
	}
}

func (b *bar) activeNotice(now time.Time) string {
	if b.notice == "" {
		return ""
	}
	if !b.noticeAt.IsZero() && now.Sub(b.noticeAt) >= noticeTTL {
		return ""
	}
	return b.notice
}

func (b *bar) switchTo(target string, exact, restart bool) {
	if b.busy() {
		return
	}
	b.command, b.target = "use", target
	b.actionErr = nil
	b.notice, b.noticeAt = "", time.Time{}
	b.update()
	go func() {
		res, err := switchAccount(target, exact, restart)
		state, statusErr := readStatus()
		mygo.RunOnMain(func() { b.finishSwitch(state, res, exact, restart, err, statusErr) })
	}()
}

// One trip at a time, including the confirmation read. Closing the panel
// never cancels a switch or lets an older status overwrite its result.
func (b *bar) perform(command string, args ...string) {
	if command == "use" && len(args) > 0 {
		b.switchTo(args[0], true, true)
		return
	}
	if b.busy() {
		return
	}
	b.command = command
	if command != "status" {
		b.actionErr = nil
		b.notice, b.noticeAt = "", time.Time{}
	}
	b.update()
	go func() {
		var err error
		if command != "status" {
			err = callCLI(nil, command, args...)
		}
		state, statusErr := readStatus()
		mygo.RunOnMain(func() { b.finish(state, err, statusErr) })
	}()
}

func (b *bar) finishSwitch(state snapshot, res useResult, exact, restart bool, err, statusErr error) {
	expected := b.target
	if !exact && res.Email != "" {
		expected = res.Email
	}
	if err == nil && statusErr == nil && expected != "" && state.Active != expected {
		err = errors.New("The active account changed. Try switching again.")
	}
	b.actionErr = err
	if err == nil {
		b.notice = switchNotice(res, restart)
		if b.notice != "" {
			b.noticeAt = time.Now()
		} else {
			b.noticeAt = time.Time{}
		}
	}
	b.state, b.statusErr = state, statusErr
	b.command, b.target = "", ""
	b.update()
}

func (b *bar) finish(state snapshot, err, statusErr error) {
	if b.command == "use" && err == nil && statusErr == nil && state.Active != b.target {
		err = errors.New("The active account changed. Try switching again.")
	}
	if b.command != "status" {
		b.actionErr = err
	}
	b.state, b.statusErr = state, statusErr
	b.command, b.target = "", ""
	b.update()
}

func limitResetPassed(l limit, now time.Time) bool {
	return !l.Reset.IsZero() && !l.Reset.After(now)
}

func activeTrayTitle(p *account, now time.Time) string {
	if p == nil || p.Usage == nil || len(p.Usage.Limits) == 0 {
		return ""
	}
	low, hasLive := 1.0, false
	for _, l := range p.Usage.Limits {
		if limitResetPassed(l, now) {
			continue
		}
		hasLive = true
		low = min(low, l.Remaining)
	}
	if !hasLive {
		return ""
	}
	return fmt.Sprintf(" %.0f%%", low*100)
}

func (b *bar) update() {
	if b.panel != nil {
		if _, h := b.panel.Size(); h != b.height() {
			b.panel.SetSize(panelWidth, b.height())
		}
		b.panel.Invalidate()
	}
	if b.tray == nil {
		return
	}
	title, tip := "", name
	if p := b.active(); p != nil {
		tip = b.email(p.Email)
		if p.Usage != nil && len(p.Usage.Limits) > 0 {
			title = activeTrayTitle(p, time.Now())
			tip += " · Cached quota at " + p.Usage.CheckedAt.Local().Format("Jan 2, 15:04")
		}
	}
	if err := b.problem(); err != nil {
		title, tip = " !", b.errorText(err)
	}
	b.tray.SetTitle(title)
	b.tray.SetToolTip(tip)
}

func (b *bar) active() *account {
	for i, p := range b.state.Accounts {
		if p.Email == b.state.Active {
			return &b.state.Accounts[i]
		}
	}
	return nil
}

func (b *bar) problem() error {
	if b.statusErr != nil {
		return b.statusErr
	}
	return b.actionErr
}
