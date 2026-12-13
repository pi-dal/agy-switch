//go:build darwin

package main

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

func info(label, subtitle string) *mygo.MenuItem {
	return &mygo.MenuItem{Label: label, Subtitle: subtitle, Disabled: true}
}

func action(label string, fn func()) *mygo.MenuItem {
	return &mygo.MenuItem{Label: label, Click: func(*mygo.MenuItem, *mygo.Window) { fn() }}
}

func (b *bar) email(address string) string {
	local, domain, ok := strings.Cut(address, "@")
	if b.fullEmails || !ok {
		return address
	}
	r := []rune(local)
	if len(r) <= 1 {
		return "•••@" + domain
	}
	if len(r) <= 3 {
		return string(r[0]) + "•••@" + domain
	}
	return string(r[:2]) + "•••" + string(r[len(r)-1:]) + "@" + domain
}

var addressPattern = regexp.MustCompile(`[^\s/()<>:,]+@[^\s/()<>:,]+`)

func (b *bar) errorText(err error) string {
	return addressPattern.ReplaceAllStringFunc(err.Error(), b.email)
}

func (b *bar) menu(state snapshot, err error) *mygo.Menu {
	var items []*mygo.MenuItem
	if b.status != "" {
		if b.busy {
			items = append(items, info(b.status, ""))
		} else {
			items = append(items, info("Last action failed", b.status))
			b.status = ""
			b.tray.SetTitle("")
			b.tray.SetToolTip(name)
		}
		items = append(items, mygo.Separator())
	}
	if err != nil {
		items = append(items, info("Accounts unavailable", b.errorText(err)))
	} else {
		items = append(items, b.accounts(state.Active, state.Accounts)...)
		if len(state.Accounts) > 0 {
			items = append(items, b.manage(state))
		}
	}
	items = append(items, mygo.Separator())
	show := action("Show Full Emails", func() { b.fullEmails = !b.fullEmails })
	show.Type, show.Checked = mygo.MenuItemCheckbox, b.fullEmails
	login := &mygo.MenuItem{Label: "Open at Login", Type: mygo.MenuItemCheckbox, Checked: mygo.App.OpenAtLogin(), Click: func(item *mygo.MenuItem, _ *mygo.Window) {
		if err := mygo.App.SetOpenAtLogin(item.Checked); err != nil {
			mygo.Dialog.Error("Couldn't change login setting", err.Error())
		}
	}}
	help := action("Help", func() { _ = mygo.Shell.OpenExternal("https://github.com/pi-dal/agy-switch#menu-bar-app") })
	quit := action("Quit "+name, mygo.App.Quit)
	quit.Disabled = b.busy
	quit.Accelerator = "Cmd+Q"
	items = append(items, show, login, help, mygo.Separator(), quit)
	return mygo.NewMenu(items)
}

func (b *bar) accounts(current string, profiles []account) []*mygo.MenuItem {
	var items []*mygo.MenuItem
	var saved bool
	var usage *reading
	if current == "" {
		items = append(items, info("Signed out", "Run agy login in Terminal to sign in."))
	}
	// If two masked addresses look alike, show their CLI list numbers.
	counts := make(map[string]int)
	for _, p := range profiles {
		counts[b.email(p.Email)]++
	}
	for i, p := range profiles {
		label, detail := b.email(p.Email), ""
		if counts[label] > 1 {
			label = fmt.Sprintf("%d. %s", i+1, label)
		}
		if p.Label != "" {
			label, detail = p.Label, label
		}
		selected := p.Email == current
		if selected {
			saved = true
			usage = p.Usage
		}
		row := action(label, func() {
			if selected {
				return
			}
			b.perform("Switching account", "Switched", "use", p.Email)
		})
		row.Type, row.Checked, row.Subtitle = mygo.MenuItemRadio, selected, detail
		row.Disabled = b.busy
		if p.Usage != nil {
			row.ToolTip = quotaText(p.Usage)
		}
		items = append(items, row)
	}
	if current != "" && !saved {
		item := action("Save Current Account", func() {
			b.perform("Saving account", "Saved", "save")
		})
		item.Subtitle = b.email(current)
		item.Disabled = b.busy
		items = append(items, item)
	}
	if len(profiles) > 0 {
		items = append(items, info("Switching applies to new agy sessions", ""))
	}
	if saved {
		items = append(items, mygo.Separator())
		if usage != nil {
			items = append(items, info("Remaining quota", "Checked "+usage.CheckedAt.Local().Format("Jan 2, 15:04")))
			for _, limit := range usage.Limits {
				row := info(limit.Group+" · "+limit.Window, "")
				row.Badge = fmt.Sprintf("%.0f%%", 100*limit.Remaining)
				if !limit.Reset.IsZero() {
					row.ToolTip = "Reset · " + limit.Reset.Local().Format("Jan 2, 15:04")
				}
				items = append(items, row)
			}
		}
		check := action("Check Quota", func() {
			b.perform("Checking quota", "Updated", "usage")
		})
		check.Disabled = b.busy
		items = append(items, check)
	}
	return items
}

func quotaText(u *reading) string {
	lines := []string{"Remaining at " + u.CheckedAt.Local().Format(time.DateTime)}
	for _, l := range u.Limits {
		lines = append(lines, fmt.Sprintf("%s · %s · %.0f%%", l.Group, l.Window, l.Remaining*100))
	}
	return strings.Join(lines, "\n")
}
