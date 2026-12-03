// Package tui is the bubbletea account switcher UI.
package tui

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/pi-dal/agy-switch/internal/agy"
)

// ---------------------------------------------------------------- styles

var (
	cAccent = lipgloss.AdaptiveColor{Light: "#1f5fa8", Dark: "#7aa2f7"}
	cGood   = lipgloss.AdaptiveColor{Light: "#2b6e2f", Dark: "#9ece6a"}
	cBad    = lipgloss.AdaptiveColor{Light: "#b3261e", Dark: "#f7768e"}
	cWarn   = lipgloss.AdaptiveColor{Light: "#8a5300", Dark: "#e0af68"}
	cMuted  = lipgloss.AdaptiveColor{Light: "#5c6370", Dark: "#9aa5ce"}
	cRule   = lipgloss.AdaptiveColor{Light: "#d0d4dc", Dark: "#3b4261"}
	cSelBg  = lipgloss.AdaptiveColor{Light: "#e6eaf2", Dark: "#292e42"}

	sPlain  = lipgloss.NewStyle()
	sTitle  = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	sAccent = lipgloss.NewStyle().Foreground(cAccent)
	sGood   = lipgloss.NewStyle().Foreground(cGood)
	sBad    = lipgloss.NewStyle().Foreground(cBad)
	sWarn   = lipgloss.NewStyle().Foreground(cWarn)
	sMuted  = lipgloss.NewStyle().Foreground(cMuted)
	sRule   = lipgloss.NewStyle().Foreground(cRule)
	sBold   = lipgloss.NewStyle().Bold(true)
	sKey    = lipgloss.NewStyle().Foreground(cMuted).Width(11)
)

// addScript prints the official sign-in steps, then hands the terminal to agy.
const addScript = `printf '\nagy-switch: add an account (official sign-in)\n  1. in agy, run /logout (skip if agy asks you to sign in)\n  2. run /login and sign in with the other Google account\n  3. quit agy to return here; the new account is saved automatically\n\n'; exec "$0"`

const pollEvery = 3 * time.Second

// ---------------------------------------------------------------- model

type mode int

const (
	modeList mode = iota
	modeFilter
	modeLabel
	modeConfirmForget
	modeConfirmAdd
)

type (
	snapshotMsg struct {
		active    *agy.Credential
		activeErr error
		profiles  []agy.Profile
		err       error
		running   int
		autoSaved string
		healed    int
	}
	opMsg struct {
		text string
		err  error
	}
	tickMsg   struct{}
	clearMsg  int
	agyExited struct{ err error }
)

// saveNewSignIn reads the active login after the add-account agy run exits.
//
// Why the retry loop: running agy sessions refresh their own identity back
// into the single shared credential slot when their token expires. That
// overwrite can land after the user's /login but before agy exits, so the
// first read here can see the *previous* account even though the sign-in
// succeeded. The overwriting session just refreshed, so its next refresh is
// an hour out — polling briefly almost always recovers the new account.
func saveNewSignIn(s *agy.Store, prev string) (string, error) {
	deadline := time.Now().Add(30 * time.Second)
	for {
		c, err := s.SaveActive()
		if err != nil {
			return "", fmt.Errorf("no sign-in found after agy exited: %w", err)
		}
		if c.Email != prev {
			// Write-verify: the credential must actually be retrievable from the
			// store before we call the account added.
			if s.Saved(c.Email) {
				return "Added " + c.Email + ". It is now the active account.", nil
			}
			return "", fmt.Errorf("the sign-in of %s could not be saved to the keychain", c.Email)
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("still signed in as %s after 30s, so no account was added. If other agy sessions are running, one of them may have overwritten the sign-in — restart them and try again", c.Email)
		}
		time.Sleep(1500 * time.Millisecond)
	}
}

type model struct {
	store  *agy.Store
	agyBin string
	keys   keyMap
	help   help.Model
	spin   spinner.Model
	input  textinput.Model

	width, height int
	loaded        bool
	loading       bool
	execing       bool

	active    *agy.Credential
	activeErr error
	profiles  []agy.Profile
	running   int

	sel    int
	filter string
	mode   mode
	target string // account a prompt refers to

	busy      string
	status    string
	statusErr bool
	statusSeq int
	prevEmail string
}

// Run starts the TUI.
func Run(s *agy.Store) error {
	_, err := tea.NewProgram(newModel(s, "agy"), tea.WithAltScreen()).Run()
	return err
}

func newModel(s *agy.Store, agyBin string) *model {
	in := textinput.New()
	in.Prompt = ""
	in.CharLimit = 40
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot), spinner.WithStyle(sAccent))
	h := help.New()
	h.Styles.ShortKey = sMuted.Bold(true)
	h.Styles.FullKey = sMuted.Bold(true)
	h.Styles.ShortDesc, h.Styles.FullDesc = sMuted, sMuted
	h.Styles.ShortSeparator, h.Styles.FullSeparator = sRule, sRule
	return &model{store: s, agyBin: agyBin, keys: newKeys(), help: h, spin: sp, input: in, loading: true}
}

func (m *model) Init() tea.Cmd { return tea.Batch(m.loadCmd(), tick()) }

func tick() tea.Cmd { return tea.Tick(pollEvery, func(time.Time) tea.Msg { return tickMsg{} }) }

// loadCmd reads the active login and saved accounts. A signed-in account that
// is not saved yet (e.g. after /login in agy) is saved automatically.
func (m *model) loadCmd() tea.Cmd {
	s := m.store
	return func() tea.Msg {
		var snap snapshotMsg
		snap.active, snap.activeErr = s.Active()
		snap.profiles, snap.err = s.Profiles()
		if snap.err == nil && snap.active != nil {
			// Running agy sessions refresh their own identity in place and can
			// leave fallback token files disagreeing with the keychain login;
			// new sessions read those files and start under the wrong account.
			// The keychain is the source of truth, so realign the files.
			if healed, err := s.HealFileTargets(snap.active); err == nil {
				snap.healed = len(healed)
			}
			if !has(snap.profiles, snap.active.Email) {
				if c, err := s.SaveActive(); err != nil {
					snap.err = err
				} else {
					snap.autoSaved = c.Email
					snap.profiles, snap.err = s.Profiles()
				}
			}
		}
		snap.running = RunningAgy()
		return snap
	}
}

func (m *model) run(busy string, fn func() (string, error)) tea.Cmd {
	m.busy = busy
	return tea.Batch(m.spin.Tick, func() tea.Msg {
		text, err := fn()
		return opMsg{text, err}
	})
}

func (m *model) setStatus(s string, isErr bool) tea.Cmd {
	m.status, m.statusErr = s, isErr
	m.statusSeq++
	if isErr || s == "" {
		return nil
	}
	seq := m.statusSeq
	return tea.Tick(6*time.Second, func(time.Time) tea.Msg { return clearMsg(seq) })
}

func (m *model) visible() []agy.Profile {
	if m.filter == "" {
		return m.profiles
	}
	q := strings.ToLower(m.filter)
	var out []agy.Profile
	for _, p := range m.profiles {
		if strings.Contains(strings.ToLower(p.Email), q) || strings.Contains(strings.ToLower(p.Label), q) {
			out = append(out, p)
		}
	}
	return out
}

func (m *model) selected() (agy.Profile, bool) {
	vis := m.visible()
	if m.sel < 0 || m.sel >= len(vis) {
		return agy.Profile{}, false
	}
	return vis[m.sel], true
}

func (m *model) clampSel() {
	n := len(m.visible())
	m.sel = max(0, min(m.sel, n-1))
}

// clearFilter drops the filter and keeps the cursor on the same account.
func (m *model) clearFilter() {
	p, ok := m.selected()
	m.filter, m.sel = "", 0
	for i, q := range m.profiles {
		if ok && q.Email == p.Email {
			m.sel = i
		}
	}
}

func (m *model) isActive(email string) bool { return m.active != nil && m.active.Email == email }

func has(ps []agy.Profile, email string) bool {
	for _, p := range ps {
		if p.Email == email {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- update

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.help.Width = msg.Width - 2
		m.keys.narrow = msg.Width < 90
		return m, nil

	case snapshotMsg:
		m.loaded, m.loading = true, false
		m.active, m.activeErr, m.running = msg.active, msg.activeErr, msg.running
		if msg.err != nil {
			return m, m.setStatus(msg.err.Error(), true)
		}
		m.profiles = msg.profiles
		m.clampSel()
		var note string
		switch {
		case msg.autoSaved != "" && msg.healed > 0:
			note = fmt.Sprintf("Saved new sign-in %s · realigned %d stale token file(s)", msg.autoSaved, msg.healed)
		case msg.autoSaved != "":
			note = "Saved new sign-in " + msg.autoSaved
		case msg.healed > 0:
			note = fmt.Sprintf("Realigned %d stale token file(s) with the active login", msg.healed)
		}
		if note != "" && note != m.status { // skip duplicates from the 3s poll
			return m, m.setStatus(note, false)
		}
		return m, nil

	case tickMsg:
		if !m.loading && m.busy == "" && !m.execing {
			m.loading = true
			return m, tea.Batch(m.loadCmd(), tick())
		}
		return m, tick()

	case spinner.TickMsg:
		if m.busy == "" {
			return m, nil
		}
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd

	case opMsg:
		m.busy = ""
		m.loading = true
		return m, m.afterOp(msg)

	case clearMsg:
		if int(msg) == m.statusSeq {
			m.status = ""
		}
		return m, nil

	case agyExited:
		m.execing = false
		prev := m.prevEmail
		return m, m.run("Reading the new sign-in", func() (string, error) {
			return saveNewSignIn(m.store, prev)
		})

	case tea.KeyMsg:
		return m, m.onKey(msg)
	}
	return m, nil
}

func (m *model) afterOp(msg opMsg) tea.Cmd {
	if msg.err != nil {
		return tea.Batch(m.setStatus(msg.err.Error(), true), m.loadCmd())
	}
	return tea.Batch(m.setStatus(msg.text, false), m.loadCmd())
}

func (m *model) onKey(msg tea.KeyMsg) tea.Cmd {
	k := m.keys
	switch m.mode {
	case modeFilter:
		switch msg.String() {
		case "enter":
			m.mode = modeList
		case "esc":
			m.mode = modeList
			m.clearFilter()
		case "up", "down":
			m.move(msg)
		default:
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			m.filter, m.sel = m.input.Value(), 0
			return cmd
		}
		return nil

	case modeLabel:
		switch msg.String() {
		case "enter":
			email, label := m.target, strings.TrimSpace(m.input.Value())
			m.mode = modeList
			return m.run("Saving label", func() (string, error) {
				if err := m.store.SetLabel(email, label); err != nil {
					return "", err
				}
				if label == "" {
					return "Cleared label for " + email, nil
				}
				return "Labelled " + email + " as " + label, nil
			})
		case "esc":
			m.mode = modeList
		default:
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return cmd
		}
		return nil

	case modeConfirmForget:
		m.mode = modeList
		if msg.String() != "y" {
			return m.setStatus("Kept "+m.target, false)
		}
		email := m.target
		return m.run("Forgetting "+email, func() (string, error) {
			return "Forgot " + email, m.store.Remove(email)
		})

	case modeConfirmAdd:
		m.mode = modeList
		if msg.String() != "y" {
			return m.setStatus("", false)
		}
		m.prevEmail = ""
		if m.active != nil {
			if _, err := m.store.SaveActive(); err != nil {
				return m.setStatus(err.Error(), true)
			}
			m.prevEmail = m.active.Email
		}
		m.execing = true
		c := exec.Command("/bin/sh", "-c", addScript, m.agyBin)
		return tea.ExecProcess(c, func(err error) tea.Msg { return agyExited{err} })
	}

	// modeList
	switch {
	case key.Matches(msg, k.Quit):
		return tea.Quit
	case key.Matches(msg, k.Up, k.Down, k.Top, k.Bottom):
		m.move(msg)
		return nil
	case key.Matches(msg, k.Help):
		m.help.ShowAll = !m.help.ShowAll
		if m.help.ShowAll {
			m.keys.Help.SetHelp("?", "fewer keys")
		} else {
			m.keys.Help.SetHelp("?", "more keys")
		}
		return nil
	case key.Matches(msg, k.Clear):
		m.clearFilter()
		return nil
	case key.Matches(msg, k.Refresh):
		m.loading = true
		return tea.Batch(m.setStatus("Refreshed", false), m.loadCmd())
	case key.Matches(msg, k.Filter):
		m.mode = modeFilter
		m.input.SetValue(m.filter)
		m.input.Placeholder = "email or label"
		m.input.CursorEnd()
		return m.input.Focus()
	}

	if m.busy != "" { // one operation at a time
		return nil
	}
	p, ok := m.selected()
	switch {
	case key.Matches(msg, k.Quick):
		i, _ := strconv.Atoi(msg.String())
		vis := m.visible()
		if i < 1 || i > len(vis) {
			return m.setStatus(fmt.Sprintf("There is no account #%d", i), true)
		}
		m.sel = i - 1
		return m.switchTo(vis[i-1].Email)
	case key.Matches(msg, k.Switch) && ok:
		return m.switchTo(p.Email)
	case key.Matches(msg, k.Save):
		return m.run("Saving the current login", func() (string, error) {
			c, err := m.store.SaveActive()
			if err != nil {
				return "", err
			}
			return "Saved the current login of " + c.Email, nil
		})
	case key.Matches(msg, k.Add):
		m.mode = modeConfirmAdd
		return nil
	case key.Matches(msg, k.Label) && ok:
		m.mode, m.target = modeLabel, p.Email
		m.input.SetValue(p.Label)
		m.input.Placeholder = "e.g. work, personal"
		m.input.CursorEnd()
		return m.input.Focus()
	case key.Matches(msg, k.Forget) && ok:
		if m.isActive(p.Email) {
			return m.setStatus(p.Email+" is signed in now. Switch to another account before forgetting it.", true)
		}
		m.mode, m.target = modeConfirmForget, p.Email
		return nil
	}
	return nil
}

func (m *model) move(msg tea.KeyMsg) {
	k, n := m.keys, len(m.visible())
	switch {
	case key.Matches(msg, k.Up):
		m.sel--
	case key.Matches(msg, k.Down):
		m.sel++
	case key.Matches(msg, k.Top):
		m.sel = 0
	case key.Matches(msg, k.Bottom):
		m.sel = n - 1
	}
	m.clampSel()
}

func (m *model) switchTo(email string) tea.Cmd {
	if m.isActive(email) {
		return m.setStatus(email+" is already the active account", false)
	}
	return m.run("Switching to "+email, func() (string, error) {
		c, err := m.store.Use(email)
		if err != nil {
			return "", err
		}
		return "Switched to " + c.Email, nil
	})
}

// ---------------------------------------------------------------- view

func (m *model) View() string {
	if m.width == 0 {
		return ""
	}
	w := m.width - 2
	header := m.headerView(w)
	footer := m.footerView(w)
	bodyH := m.height - lipgloss.Height(header) - lipgloss.Height(footer) - 3
	var body string
	switch {
	case !m.loaded:
		body = sMuted.Render("Reading the Keychain…")
	case bodyH < 3:
		body = ""
	default:
		body = m.bodyView(w, bodyH)
	}
	page := lipgloss.JoinVertical(lipgloss.Left, header, "", body)
	gap := max(1, m.height-lipgloss.Height(page)-lipgloss.Height(footer)-1)
	out := "\n" + page + strings.Repeat("\n", gap) + footer
	return lipgloss.NewStyle().PaddingLeft(1).Render(out)
}

func (m *model) headerView(w int) string {
	left := sTitle.Render("agy accounts")
	right := ""
	if m.busy != "" {
		right = m.spin.View() + " " + sMuted.Render(m.busy+"…")
	}
	line1 := left + strings.Repeat(" ", max(1, w-lipgloss.Width(left)-lipgloss.Width(right))) + right

	var line2 string
	switch {
	case m.activeErr != nil:
		line2 = sBad.Render("Can't read agy's login: " + m.activeErr.Error())
	case !m.loaded:
		line2 = sMuted.Render("Signed in as …")
	case m.active == nil:
		line2 = sMuted.Render("Signed in as ") + sWarn.Render("nobody") + sMuted.Render(" · press n to sign in")
	default:
		line2 = sMuted.Render("Signed in as ") + sGood.Bold(true).Render(m.active.Email)
	}
	lines := []string{line1, ansi.Truncate(line2, w, "…")}
	if m.running > 0 {
		lines = append(lines, ansi.Truncate(sWarn.Render(fmt.Sprintf(
			"%d agy %s running · restart them to pick up a switch",
			m.running, plural(m.running, "session", "sessions"))), w, "…"))
	}
	return strings.Join(lines, "\n")
}

func (m *model) bodyView(w, h int) string {
	if w >= 88 {
		lw := min(60, w*11/20)
		dw := w - lw - 3
		list := lipgloss.NewStyle().Width(lw).Height(h).Render(strings.Join(clip(m.listLines(lw, h), h), "\n"))
		div := sRule.Render(strings.TrimSuffix(strings.Repeat(" │ \n", h), "\n"))
		detail := lipgloss.NewStyle().Width(dw).Height(h).Render(strings.Join(clip(m.detailLines(dw), h), "\n"))
		return lipgloss.JoinHorizontal(lipgloss.Top, list, div, detail)
	}
	// Narrow: the list keeps every row it can; the detail gets what is left.
	lh := min(h, len(m.visible())+2)
	if len(m.profiles) == 0 || len(m.visible()) == 0 {
		lh = min(h, 5)
	}
	detail := m.detailLines(w)
	if room := h - lh - 1; len(detail) > 0 && room >= 3 {
		rule := sRule.Render(strings.Repeat("─", w))
		return strings.Join(append(append(m.listLines(w, lh), rule), detail[:min(room, len(detail))]...), "\n")
	}
	return strings.Join(clip(m.listLines(w, h), h), "\n")
}

func clip(lines []string, h int) []string { return lines[:min(len(lines), max(0, h))] }

func (m *model) listLines(w, h int) []string {
	vis := m.visible()
	head := sBold.Render("Accounts") + sMuted.Render(fmt.Sprintf("  %d saved", len(m.profiles)))
	if m.filter != "" {
		head += sAccent.Render("  / " + m.filter)
	}
	lines := []string{head, ""}
	rows := h - 2
	switch {
	case len(m.profiles) == 0:
		return append(lines,
			sMuted.Render("No saved accounts yet."),
			sMuted.Render("Accounts you sign in to in agy are saved here"),
			sMuted.Render("automatically. Press n to add one via /login."))
	case len(vis) == 0:
		return append(lines, sMuted.Render(fmt.Sprintf("Nothing matches “%s”. Press esc to clear the filter.", m.filter)))
	}
	start := 0
	if m.sel >= rows {
		start = m.sel - rows + 1
	}
	for i := start; i < len(vis) && i < start+rows; i++ {
		lines = append(lines, m.row(vis[i], i, w))
	}
	return lines
}

func (m *model) row(p agy.Profile, i, w int) string {
	selected := i == m.sel
	st := func(s lipgloss.Style) lipgloss.Style {
		if selected {
			return s.Background(cSelBg)
		}
		return s
	}
	ptr, dot, num := st(sPlain).Render("  "), st(sPlain).Render("  "), st(sPlain).Render("  ")
	if selected {
		ptr = st(sAccent).Render("› ")
	}
	if m.isActive(p.Email) {
		dot = st(sGood).Render("● ")
	}
	if i < 9 {
		num = st(sMuted).Render(strconv.Itoa(i+1) + " ")
	}
	right := ""
	if w >= 52 {
		if p.LastUsed != "" {
			right = "used " + relTime(p.LastUsed)
		} else {
			right = "never used"
		}
	}
	avail := w - 6 - len(right) - 2
	emailSt := st(sPlain)
	if selected {
		emailSt = emailSt.Bold(true)
	}
	text := emailSt.Render(ansi.Truncate(p.Email, avail, "…"))
	if p.Label != "" && ansi.StringWidth(p.Email)+2 < avail {
		text += st(sPlain).Render("  ") + st(sMuted).Render(ansi.Truncate(p.Label, avail-ansi.StringWidth(p.Email)-2, "…"))
	}
	left := ptr + dot + num + text
	pad := max(1, w-lipgloss.Width(left)-ansi.StringWidth(right))
	return left + st(sPlain).Render(strings.Repeat(" ", pad)) + st(sMuted).Render(right)
}

func (m *model) detailLines(w int) []string {
	p, ok := m.selected()
	if !ok {
		return nil
	}
	kv := func(k, v string) string { return sKey.Render(k) + ansi.Truncate(v, w-11, "…") }
	label := sMuted.Render("No label · press e to add one")
	if p.Label != "" {
		label = p.Label
	}
	status := sMuted.Render("Saved · press enter to switch")
	if m.isActive(p.Email) {
		status = sGood.Render("Signed in now")
	}
	used := "never"
	if p.LastUsed != "" {
		used = relTime(p.LastUsed) + sMuted.Render("  "+p.LastUsed)
	}
	return []string{
		sBold.Render(ansi.Truncate(p.Email, w, "…")),
		ansi.Truncate(label, w, "…"),
		"",
		kv("Status", status),
		kv("Last used", used),
		kv("Saved", relTime(p.SavedAt)+sMuted.Render("  "+p.SavedAt)),
		kv("Sign-in", orDash(p.AuthMethod)),
		kv("Stored in", sMuted.Render("login Keychain, service "+m.store.Cfg.StoreService)),
	}
}

func (m *model) footerView(w int) string {
	var line string
	switch m.mode {
	case modeFilter:
		line = sAccent.Render("/ ") + m.input.View() + sMuted.Render("   enter keep · esc clear")
	case modeLabel:
		line = sMuted.Render("Label for "+m.target+": ") + m.input.View() + sMuted.Render("   enter save · esc cancel")
	case modeConfirmForget:
		line = sWarn.Render("Forget "+m.target+"?") + sMuted.Render("  y removes its saved login · other keys keep it")
	case modeConfirmAdd:
		line = sWarn.Render("Add an account via agy's /logout + /login?") + sMuted.Render("  y open agy · other keys cancel")
	default:
		switch {
		case m.status == "":
		case m.statusErr:
			line = sBad.Render(m.status)
		default:
			line = sGood.Render(m.status)
		}
	}
	return lipgloss.NewStyle().Width(w).Render(line) + "\n" + m.help.View(m.keys)
}

// ---------------------------------------------------------------- helpers

func relTime(stamp string) string {
	t, err := time.ParseInLocation(agy.TimeLayout, stamp, time.Local)
	if err != nil {
		return orDash(stamp)
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 48*time.Hour:
		return "yesterday"
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
	return t.Format("Jan 2")
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// RunningAgy counts live agy processes.
func RunningAgy() int {
	out, _ := exec.Command("pgrep", "-x", "agy").Output()
	return len(strings.Fields(string(out)))
}
