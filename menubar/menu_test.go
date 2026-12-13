//go:build darwin

package main

import (
	"errors"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestAccountPanel(t *testing.T) {
	work := account{Email: "alice@example.com", Label: "Work", Usage: &reading{CheckedAt: time.Now(), Limits: []limit{{Group: "Gemini", Window: "5h", Remaining: 0.42}}}}
	home := account{Email: "alex@example.com", Usage: &reading{CheckedAt: time.Now(), Limits: []limit{{Group: "Gemini", Window: "Week", Remaining: 0.87}}}}
	b := &bar{state: snapshot{Active: work.Email, Accounts: []account{work, home}}}
	view := ui.NewTester(b.view, panelWidth, 480)
	check := func(labels ...string) {
		t.Helper()
		view.Frame()
		for _, label := range labels {
			if _, ok := view.Find(label); !ok {
				t.Fatalf("missing %q", label)
			}
		}
	}
	check("Work", "In use", "Switch", "42%", "87%", b.email(home.Email))
	if _, ok := view.Find(work.Email); ok {
		t.Fatal("unmasked email")
	}
	b.command, b.target = "use", home.Email
	check("In use", "Switching…")
	b.finish(b.state, errors.New("Failed for "+home.Email), nil)
	check("Failed for "+b.email(home.Email), "Switch")
	if b.state.Active != work.Email {
		t.Fatal("failed switch moved selection")
	}
	b.command, b.target = "use", home.Email
	next := b.state
	next.Active = home.Email
	b.finish(next, nil, nil)
	check("In use", "Switch")
	active, _ := view.Find("In use")
	other, _ := view.Find("Switch")
	if active.Y <= other.Y {
		t.Fatal("selection didn't move in place")
	}
	b.state = snapshot{Accounts: []account{}}
	check("Run agy login in Terminal to sign in.")
}
