package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/pi-dal/agy-switch/internal/agy"
	"github.com/pi-dal/agy-switch/internal/sessions"
)

type memKeychain struct {
	mu    sync.Mutex
	items map[string]string
}

func (m *memKeychain) key(svc, acct string) string { return svc + "\x00" + acct }

func (m *memKeychain) Get(svc, acct string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.items[m.key(svc, acct)]
	return v, ok, nil
}

func (m *memKeychain) Set(svc, acct, val string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.items == nil {
		m.items = map[string]string{}
	}
	m.items[m.key(svc, acct)] = val
	return nil
}

func (m *memKeychain) Delete(svc, acct string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, m.key(svc, acct))
	return nil
}

func credRaw(t *testing.T, email, tok string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"token":          map[string]any{"access_token": tok, "expiry": "2026-12-02T00:00:00Z"},
		"auth_method":    "consumer",
		"id_token_email": email,
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := agy.ParseCredential(string(b))
	if err != nil {
		t.Fatal(err)
	}
	return c.Raw
}

func newTestModel(t *testing.T, emails ...string) (*model, *agy.Store) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HERDR_BIN_PATH", filepath.Join(dir, "no-herdr"))
	kc := &memKeychain{items: map[string]string{}}
	s := &agy.Store{
		KC: kc,
		Cfg: agy.Config{
			ActiveService: "gemini",
			ActiveAccount: "antigravity",
			StoreService:  "agy-switch",
			IndexPath:     filepath.Join(dir, "profiles.json"),
			GeminiDir:     filepath.Join(dir, "gemini"),
			FileTargets:   []string{filepath.Join(dir, "cli-token")},
		},
	}
	for i, email := range emails {
		if err := kc.Set("gemini", "antigravity", credRaw(t, email, fmt.Sprintf("tok-%d", i))); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SaveActive(); err != nil {
			t.Fatal(err)
		}
	}
	if len(emails) > 0 {
		if _, err := s.Use(emails[0]); err != nil {
			t.Fatal(err)
		}
	}
	m := newModel(s)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m.Update(m.loadCmd()())
	return m, s
}

func enqueueCmd(msgs chan<- tea.Msg, c tea.Cmd) {
	if c == nil {
		return
	}
	go func() {
		msg := c()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				enqueueCmd(msgs, sub)
			}
			return
		}
		msgs <- msg
	}()
}

func sendKeyMsg(t *testing.T, m *model, keyMsg tea.KeyMsg) {
	t.Helper()
	_, cmd := m.Update(keyMsg)
	msgs := make(chan tea.Msg, 32)
	if m.busy != "" || m.loading {
		enqueueCmd(msgs, cmd)
	}
	deadline := time.After(2 * time.Second)
	for m.busy != "" || m.loading {
		select {
		case msg := <-msgs:
			if _, isSpin := msg.(spinner.TickMsg); isSpin {
				continue
			}
			_, next := m.Update(msg)
			if m.busy != "" || m.loading {
				enqueueCmd(msgs, next)
			}
		case <-deadline:
			t.Fatalf("timed out waiting for TUI command (busy=%q, loading=%v)", m.busy, m.loading)
		}
	}
}

func sendKey(t *testing.T, m *model, r rune) {
	t.Helper()
	sendKeyMsg(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
}

func TestSwitchAccountRunsAfterSwitchAndShowsSummary(t *testing.T) {
	const (
		alice = "alice@example.com"
		bob   = "bob@example.com"
	)

	t.Run("default_afterSwitch_on_enter", func(t *testing.T) {
		m, s := newTestModel(t, alice, bob)
		if m.afterSwitch == nil {
			t.Fatal("expected newModel to initialize afterSwitch")
		}

		sendKey(t, m, 'j')
		sendKeyMsg(t, m, tea.KeyMsg{Type: tea.KeyEnter})

		active, err := s.Active()
		if err != nil {
			t.Fatal(err)
		}
		if active == nil || active.Email != bob {
			t.Fatalf("Store.Active() = %v, want %q", active, bob)
		}
		view := ansi.Strip(m.View())
		if !strings.Contains(view, "Switched to "+bob) {
			t.Fatalf("expected status %q in view:\n%s", "Switched to "+bob, view)
		}
	})

	cases := []struct {
		name       string
		useQuick   bool
		summary    sessions.Summary
		wantStatus string
	}{
		{
			name:       "quick_key_restarted_only",
			useQuick:   true,
			summary:    sessions.Summary{Restarted: 1},
			wantStatus: "Switched to bob@example.com · restarted 1 session(s)",
		},
		{
			name:       "enter_queued_only",
			useQuick:   false,
			summary:    sessions.Summary{Queued: 3},
			wantStatus: "Switched to bob@example.com · syncing 3 session(s)",
		},
		{
			name:       "quick_key_restarted_and_queued",
			useQuick:   true,
			summary:    sessions.Summary{Restarted: 1, Queued: 2},
			wantStatus: "Switched to bob@example.com · restarted 1, 2 syncing",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, s := newTestModel(t, alice, bob)

			var (
				mu               sync.Mutex
				calledEmails     []string
				activeDuringCall string
			)
			m.afterSwitch = func(_ context.Context, email string) (sessions.Summary, error) {
				mu.Lock()
				defer mu.Unlock()
				calledEmails = append(calledEmails, email)
				if cur, err := s.Active(); err == nil && cur != nil {
					activeDuringCall = cur.Email
				}
				return tc.summary, nil
			}

			// Pressing enter on the already-active account (alice, row 1) must not trigger afterSwitch.
			sendKeyMsg(t, m, tea.KeyMsg{Type: tea.KeyEnter})
			mu.Lock()
			if len(calledEmails) != 0 {
				t.Fatalf("afterSwitch called on already-active account: %v", calledEmails)
			}
			mu.Unlock()

			if tc.useQuick {
				sendKey(t, m, '2')
			} else {
				sendKey(t, m, 'j')
				sendKeyMsg(t, m, tea.KeyMsg{Type: tea.KeyEnter})
			}

			active, err := s.Active()
			if err != nil {
				t.Fatal(err)
			}
			if active == nil || active.Email != bob {
				t.Fatalf("Store.Active() = %v, want %q", active, bob)
			}

			mu.Lock()
			gotCalls := append([]string(nil), calledEmails...)
			gotActiveDuring := activeDuringCall
			mu.Unlock()

			if len(gotCalls) != 1 || gotCalls[0] != bob {
				t.Fatalf("afterSwitch calls = %v, want [%q]", gotCalls, bob)
			}
			if gotActiveDuring != bob {
				t.Fatalf("Store.Active() during afterSwitch = %q, want %q (Store.Use must run first)", gotActiveDuring, bob)
			}

			view := ansi.Strip(m.View())
			if !strings.Contains(view, tc.wantStatus) {
				t.Fatalf("expected status %q in view:\n%s", tc.wantStatus, view)
			}
		})
	}
}

func TestRunningSessionsHeaderNotice(t *testing.T) {
	m, s := newTestModel(t, "alice@example.com")
	active, err := s.Active()
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := s.Profiles()
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		running int
		want    string
	}{
		{running: 0, want: ""},
		{running: 1, want: "1 agy session running · switching restarts Herdr sessions when idle"},
		{running: 2, want: "2 agy sessions running · switching restarts Herdr sessions when idle"},
	}

	for _, tc := range cases {
		m.Update(snapshotMsg{
			active:   active,
			profiles: profiles,
			running:  tc.running,
		})
		view := ansi.Strip(m.View())
		if tc.want == "" {
			if strings.Contains(view, "switching restarts Herdr sessions when idle") {
				t.Fatalf("expected no running-sessions banner when running=0:\n%s", view)
			}
			continue
		}
		if !strings.Contains(view, tc.want) {
			t.Fatalf("running=%d: expected %q in view:\n%s", tc.running, tc.want, view)
		}
	}
}
