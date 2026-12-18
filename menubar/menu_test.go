//go:build darwin

package main

import (
	"errors"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestAccountPanel(t *testing.T) {
	now := time.Now()
	work := account{Email: "alice@example.com", Label: "Work", Usage: &reading{CheckedAt: now, Limits: []limit{{Group: "Gemini", Window: "5h", Remaining: 0.42, Reset: now.Add(2 * time.Hour)}}}}
	home := account{Email: "alex@example.com", Usage: &reading{CheckedAt: now, Limits: []limit{{Group: "Gemini", Window: "Week", Remaining: 0.87, Reset: now.Add(48 * time.Hour)}}}}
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
	check("Work", "In use", "Switch", "42%", "87%", b.email(home.Email), "Switching restarts Herdr agy sessions when idle.")
	if _, ok := view.Find(work.Email); ok {
		t.Fatal("unmasked email")
	}
	b.command, b.target = "use", home.Email
	check("In use", "Switching…", "Switching account…")
	b.finishSwitch(b.state, useResult{}, true, true, errors.New("Failed for "+home.Email), nil)
	check("Failed for "+b.email(home.Email), "Switch")
	if b.state.Active != work.Email {
		t.Fatal("failed switch moved selection")
	}

	// Switch with live session restart feedback (1 synchronous + 4 queued).
	b.command, b.target = "use", home.Email
	next := b.state
	next.Active = home.Email
	b.finishSwitch(next, useResult{Email: home.Email, Restarted: 1, Queued: 4}, true, true, nil, nil)
	check("In use", "Switch", "Restarted 1 agy session · 4 syncing when idle.")
	active, _ := view.Find("In use")
	other, _ := view.Find("Switch")
	if active.Y <= other.Y {
		t.Fatal("selection didn't move in place")
	}

	// Auto switch state & login-only switch feedback.
	b.command, b.target = "use", "auto"
	check("Checking quota & switching…")
	next.Active = work.Email
	b.finishSwitch(next, useResult{Email: work.Email}, false, false, nil, nil)
	check("Switched login · running sessions kept their account.")

	// Notice expires back to default footer text after TTL.
	b.noticeAt = time.Now().Add(-noticeTTL - time.Second)
	check("Switching restarts Herdr agy sessions when idle.")

	b.state = snapshot{Accounts: []account{}}
	check("Run agy login in Terminal to sign in.")
}

func TestExpiredQuotaResetDisplay(t *testing.T) {
	now := time.Now()
	p := account{
		Email: "alice@example.com",
		Usage: &reading{
			CheckedAt: now.Add(-6 * time.Hour),
			Limits: []limit{
				{Group: "Gemini", Window: "5h", Remaining: 0.0, Reset: now.Add(-time.Hour)},
				{Group: "Gemini", Window: "Week", Remaining: 0.76, Reset: now.Add(72 * time.Hour)},
			},
		},
	}
	if got := activeTrayTitle(&p, now); got != " 76%" {
		t.Fatalf("activeTrayTitle with passed 5h reset = %q, want %q", got, " 76%")
	}
	allReset := account{
		Email: "bob@example.com",
		Usage: &reading{
			CheckedAt: now.Add(-10 * time.Hour),
			Limits: []limit{
				{Group: "Gemini", Window: "5h", Remaining: 0.0, Reset: now.Add(-2 * time.Hour)},
			},
		},
	}
	if got := activeTrayTitle(&allReset, now); got != "" {
		t.Fatalf("activeTrayTitle when all windows already reset = %q, want empty", got)
	}

	b := &bar{state: snapshot{Active: p.Email, Accounts: []account{p}}}
	view := ui.NewTester(b.view, panelWidth, 480)
	view.Frame()
	if _, ok := view.Find("Reset"); !ok {
		t.Fatal("expected passed reset time to display 'Reset'")
	}
}
