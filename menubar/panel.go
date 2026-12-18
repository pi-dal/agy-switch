//go:build darwin

package main

import (
	_ "embed"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const (
	panelWidth = 388
	rowHeight  = 20
	cardGap    = 10
)

//go:embed assets/AppIcon.svg
var logo []byte

var (
	appIcon     = ui.MustParseSVG(logo)
	refreshIcon = ui.MustParseSVG([]byte(`<svg viewBox="0 0 24 24"><path fill="none" stroke="black" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" d="M13 2l4 4-4 4M17 6h-5a8 8 0 1 0 8 8"/></svg>`))
	moreIcon    = ui.MustParseSVG([]byte(`<svg viewBox="0 0 24 24"><circle cx="4" cy="12" r="2"/><circle cx="12" cy="12" r="2"/><circle cx="20" cy="12" r="2"/></svg>`))
)

func cardHeight(p account) int {
	if p.Usage == nil || len(p.Usage.Limits) == 0 {
		return 60
	}
	return 72 + len(p.Usage.Limits)*rowHeight
}

func (b *bar) height() int {
	// Header, footer, padding and gaps outside the scroll area.
	h := 98 - cardGap
	if b.problem() != nil {
		h += 54
	}
	if b.active() == nil && b.statusErr == nil {
		h += 46
	}
	for _, p := range b.state.Accounts {
		h += cardHeight(p) + cardGap
	}
	return min(max(h, 126), 576)
}

func (b *bar) refresh() {
	if b.active() == nil {
		b.perform("status")
	} else {
		b.perform("usage")
	}
}

func (b *bar) view(c *ui.Context) {
	t := stationery(c)
	c.After(time.Minute) // Update relative times while visible, without polling the CLI.
	c.OnShortcut(ui.Super, ui.KeyR, b.refresh)
	c.OnShortcut(ui.Super, ui.KeyQ, func() {
		if !b.busy() {
			mygo.App.Quit()
		}
	})
	ui.Column(c).Fill().Draw(gridPaper).Padding(12, 12, 10, 12).Gap(10).Children(func() {
		b.header(c)
		if err := b.problem(); err != nil {
			msg := b.errorText(err)
			ui.Row(c).Height(44).Shrink(0).AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Text(c, msg).MaxLines(3).Grow(1).MinWidth(0).FontSize(12).TextColor(t.Danger).Tooltip(msg)
				if b.statusErr == nil {
					ui.Button(c, "Dismiss").OnClick(func() { b.actionErr = nil; b.update() })
				}
			})
		}
		ui.Scroll(c).Grow(1).MinHeight(0).Gap(cardGap).Children(func() {
			if b.statusErr == nil && b.active() == nil {
				switch {
				case b.state.Accounts == nil:
					ui.Spinner(c).Size(16, 16).AlignSelf(ui.Center)
				case b.state.Active == "":
					ui.Text(c, "Run agy login in Terminal to sign in.").FontSize(12).Height(36)
				default:
					ui.Row(c).Height(36).AlignItems(ui.Center).Gap(6).Children(func() {
						ui.Text(c, b.email(b.state.Active)).SingleLine().Grow(1).MinWidth(0).FontSize(12)
						ui.Button(c, "Save Current Account").Disabled(b.busy()).OnClick(func() { b.perform("save") })
					})
				}
			}
			counts := map[string]int{}
			for _, p := range b.state.Accounts {
				counts[b.email(p.Email)]++
			}
			for i, p := range b.state.Accounts {
				email := b.email(p.Email)
				if counts[email] > 1 {
					email = fmt.Sprintf("%d. %s", i+1, email)
				}
				b.card(c, p, email)
			}
		})
		footer := "Switching restarts Herdr agy sessions when idle."
		footerColor := t.TextMuted
		if note := b.activeNotice(time.Now()); note != "" {
			footer = note
			footerColor = t.Accent
		}
		ui.Row(c).Height(16).Shrink(0).Gap(6).AlignItems(ui.Center).PaddingX(3).Children(func() {
			ui.Icon(c, fishIcon).Size(16, 16).TextColor(t.Accent)
			ui.Text(c, footer).SingleLine().Grow(1).MinWidth(0).FontSize(11).TextColor(footerColor).Tooltip(footer)
		})
	})
}

func (b *bar) header(c *ui.Context) {
	t := c.Theme()
	n := len(b.state.Accounts)
	sub := fmt.Sprintf("%d accounts", n)
	if n == 1 {
		sub = "1 account"
	}
	switch {
	case b.command == "usage":
		sub = "Checking current quota…"
	case b.command == "use" && b.target == "auto":
		sub = "Checking quota & switching…"
	case b.command == "use":
		sub = "Switching account…"
	case b.statusErr != nil:
		sub = "Accounts unavailable"
	case b.state.Accounts == nil:
		sub = "Loading…"
	case b.state.Active == "":
		sub += " · Signed out"
	case b.active() != nil:
		sub += " · Quota remaining"
	}
	ui.Row(c).Height(40).Shrink(0).Gap(5).AlignItems(ui.Center).Children(func() {
		ui.Image(c, appIcon).Size(44, 44)
		ui.Column(c).Grow(1).Children(func() {
			ui.Text(c, "Agy Switch").Font("Georgia, serif").FontSize(18).FontWeight(700).LetterSpacing(-0.35)
			ui.Text(c, sub).FontSize(11).TextColor(t.TextMuted)
		})
		tip := "Reload accounts"
		if b.active() != nil {
			tip = "Check current quota"
		}
		loading := b.command == "usage" || (b.command == "use" && b.target == "auto")
		iconButton(c, refreshIcon, tip, b.busy(), loading, b.refresh)
		iconButton(c, moreIcon, "More", false, false, func() { b.menu().Popup(b.panel) })
	})
}

func iconButton(c *ui.Context, icon *ui.SVG, label string, disabled, loading bool, click func()) {
	btn := ui.ButtonBase(c).Size(26, 26).Radius(7).Label(label).Tooltip(label).Disabled(disabled).OnClick(click)
	if btn.Hovered() && !disabled {
		btn.Background(c.Theme().SurfaceHover)
	}
	btn.Children(func() {
		if loading {
			ui.Spinner(c).Size(15, 15)
		} else {
			ui.Icon(c, icon).Size(17, 17).TextColor(c.Theme().TextMuted)
		}
	})
}

func (b *bar) card(c *ui.Context, p account, email string) {
	t := c.Theme()
	active, pending := b.state.Active == p.Email, b.target == p.Email
	label, detail := p.Label, email
	if label == "" {
		label, detail = email, ""
	}
	checked, tip := "No cached quota", ""
	if p.Usage != nil && len(p.Usage.Limits) > 0 {
		checked = readingAge(p.Usage.CheckedAt)
		tip = "Checked " + p.Usage.CheckedAt.Local().Format("Jan 2, 15:04")
	}
	card := ui.Column(c).Key(p.Email).Height(float32(cardHeight(p))).Shrink(0).Radius(7).Padding(11).Gap(12)
	bg, edge := t.Surface, t.Border
	if active {
		bg, edge = t.Selection, t.Danger
	} else if pending {
		edge = t.Accent
	} else if !b.busy() {
		card.Cursor(ui.CursorPointer).OnClick(func() { b.switchTo(p.Email, true, true) })
		if card.Hovered() {
			bg, edge = t.SurfaceHover, t.Accent
		}
	}
	a := ui.Animation{Duration: 160 * time.Millisecond}
	card.Background(card.AnimateColor("fill", bg, a)).Border(1, card.AnimateColor("edge", edge, a)).Children(func() {
		ui.Row(c).Height(36).Gap(9).AlignItems(ui.Center).Children(func() {
			ui.Avatar(c, label, nil).Size(32, 32).Radius(16).Font("Georgia, serif").Background(avatarColor(p.Email))
			ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
				ui.Text(c, label).FontWeight(650).FontSize(13).SingleLine().Tooltip(label)
				ui.Row(c).Gap(4).FontSize(11).TextColor(t.TextMuted).Children(func() {
					if detail != "" {
						ui.Text(c, detail).SingleLine().Shrink(1).MinWidth(0).Tooltip(detail)
						ui.Text(c, "·").Shrink(0)
					}
					ui.Text(c, checked).Shrink(0).Tooltip(tip)
				})
			})
			switch {
			case active:
				ui.Text(c, "In use").FontWeight(650).FontSize(11).LetterSpacing(.45).TextColor(t.Danger).
					Border(1.25, t.Danger).Radius(3).Padding(3, 8).Rotate(-4)
			case pending:
				ui.Text(c, "Switching…").FontSize(11).FontWeight(550).TextColor(t.Accent)
			default:
				btn := ui.ButtonBase(c).Label("Switch to " + label).Height(24).PaddingX(10).Radius(5).Disabled(b.busy()).OnClick(func() { b.switchTo(p.Email, true, true) })
				btn.Border(1, t.Accent).TextColor(t.Accent)
				if btn.Hovered() && !b.busy() {
					btn.Background(t.Accent).TextColor(t.AccentText)
				}
				btn.Children(func() { ui.Text(c, "Switch").FontSize(12).FontWeight(550) })
			}
		})
		if p.Usage != nil {
			ui.Column(c).Draw(dottedRule).Children(func() {
				prev := ""
				for _, l := range p.Usage.Limits {
					quotaRow(c, l, l.Group != prev)
					prev = l.Group
				}
			})
		}
	})
}

func avatarColor(email string) ui.Color {
	palette := [...]string{"#6b5677", "#526c51", "#a04b36", "#32546e", "#76593c"}
	var hash uint32
	for _, r := range email {
		hash = hash*31 + uint32(r)
	}
	return ui.Hex(palette[int(hash)%len(palette)])
}

func readingAge(at time.Time) string {
	d := time.Since(at)
	switch {
	case d < time.Minute:
		return "Just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return at.Local().Format("Jan 2")
	}
}

func quotaRow(c *ui.Context, l limit, first bool) {
	t := c.Theme()
	now := time.Now()
	group := strings.TrimSuffix(strings.TrimSuffix(l.Group, " Models"), " models")
	group = strings.ReplaceAll(group, "Claude and GPT", "Claude/GPT")
	if !first {
		group = ""
	}
	window := l.Window
	switch strings.ToLower(window) {
	case "weekly", "week", "7d":
		window = "Week"
	case "5h", "5 hours", "five_hour":
		window = "5h"
	}
	resetPassed := limitResetPassed(l, now)
	color := t.Success
	switch {
	case resetPassed:
		color = t.TextMuted
	case l.Remaining < .2:
		color = t.Danger
	case l.Remaining < .5:
		color = t.Warning
	}
	ui.Row(c).Height(rowHeight).AlignItems(ui.Center).Gap(5).FontSize(11).FontFeatures("tnum").Children(func() {
		ui.Text(c, group).Width(72).FontWeight(550).SingleLine().Tooltip(l.Group)
		ui.Text(c, window).Width(32).TextColor(t.TextMuted).SingleLine().Tooltip(l.Window)
		ui.Box(c).Grow(1).Height(7).Radius(2).Background(t.Border).Children(func() {
			ui.Box(c).Height(7).WidthPercent(float32(l.Remaining * 100)).Background(color).Radius(2)
		})
		pct := ui.Textf(c, "%.0f%%", l.Remaining*100).Width(35).FontWeight(600).TextAlign(ui.End)
		if resetPassed {
			pct.TextColor(t.TextMuted)
		}
		reset := ui.Text(c, resetLabel(l.Reset)).Width(51).TextAlign(ui.End).TextColor(t.TextMuted).SingleLine()
		if !l.Reset.IsZero() {
			if resetPassed {
				reset.Tooltip("Window reset " + l.Reset.Local().Format("Jan 2, 15:04") + " · check quota to refresh")
			} else {
				reset.Tooltip("Resets " + l.Reset.Local().Format("Jan 2, 15:04"))
			}
		}
	})
}

func resetLabel(reset time.Time) string {
	if reset.IsZero() {
		return ""
	}
	d := time.Until(reset)
	if d <= 0 {
		return "Reset"
	}
	if d >= 24*time.Hour {
		return fmt.Sprintf("%dd %dh", int(d.Hours())/24, int(d.Hours())%24)
	}
	if d >= time.Hour {
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dm", max(1, int(d.Minutes())))
}
