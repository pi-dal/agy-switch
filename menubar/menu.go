//go:build darwin

package main

import (
	"regexp"
	"strings"

	"github.com/egoist/mygo"
)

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

func (b *bar) menu() *mygo.Menu {
	var items []*mygo.MenuItem
	if len(b.state.Accounts) > 1 {
		best := action("Switch to Best Quota", func() { b.switchTo("auto", false, true) })
		best.Disabled = b.busy()
		items = append(items, best)
	}
	if len(b.state.Accounts) > 0 {
		items = append(items, b.manage(b.state), mygo.Separator())
	}
	show := action("Show Full Emails", func() { b.fullEmails = !b.fullEmails; b.update() })
	show.Type, show.Checked = mygo.MenuItemCheckbox, b.fullEmails
	login := &mygo.MenuItem{Label: "Open at Login", Type: mygo.MenuItemCheckbox, Checked: mygo.App.OpenAtLogin(), Click: func(item *mygo.MenuItem, _ *mygo.Window) {
		if err := mygo.App.SetOpenAtLogin(item.Checked); err != nil {
			mygo.Dialog.Error("Couldn't change login setting", err.Error())
		}
	}}
	help := action("Help", func() { _ = mygo.Shell.OpenExternal("https://github.com/pi-dal/agy-switch#menu-bar-app") })
	quit := action("Quit "+name, mygo.App.Quit)
	quit.Disabled = b.busy()
	quit.Accelerator = "Cmd+Q"
	items = append(items, show, login, help, mygo.Separator(), quit)
	return mygo.NewMenu(items)
}
