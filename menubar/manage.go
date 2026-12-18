//go:build darwin

package main

import (
	"fmt"
	"strings"

	"github.com/ebitengine/purego/objc"
	"github.com/egoist/mygo"
)

func (b *bar) manage(s snapshot) *mygo.MenuItem {
	manage := &mygo.MenuItem{Label: "Manage Accounts", Disabled: b.busy()}
	for i, p := range s.Accounts {
		email := p.Email
		currentLabel := p.Label
		title := fmt.Sprintf("%d. %s", i+1, b.email(email))
		if currentLabel != "" {
			title += " · " + currentLabel
		}
		switchOnly := action("Switch Without Restarting Sessions", func() {
			b.switchTo(email, true, false)
		})
		switchOnly.Disabled = email == s.Active || b.busy()
		edit := action("Edit Label…", func() {
			if label, ok := promptLabel(title, currentLabel); ok && label != currentLabel {
				b.perform("label", email, label)
			}
		})
		forget := action("Forget Account…", func() {
			result, err := mygo.Dialog.Message(mygo.MessageOptions{
				Type: mygo.MessageWarning, Title: name, Message: "Forget " + title + "?",
				Detail:  "This removes the saved login and quota history from both the menu and the CLI. You can sign in again with agy login.",
				Buttons: []string{"Cancel", "Forget"}, DestructiveButtons: []int{1},
			})
			if err == nil && result.Button == 1 {
				b.perform("rm", email)
			}
		})
		forget.Disabled = email == s.Active
		manage.Submenu = append(manage.Submenu, &mygo.MenuItem{
			Label:   title,
			Submenu: []*mygo.MenuItem{switchOnly, mygo.Separator(), edit, forget},
		})
	}
	return manage
}

// MyGo's message dialog has no text input. Use an AppKit accessory field
// for the label, keeping the app windowless outside the modal prompt.
func promptLabel(title, current string) (string, bool) {
	sel := objc.RegisterName
	str := func(s string) objc.ID {
		return objc.ID(objc.GetClass("NSString")).Send(sel("stringWithUTF8String:"), s)
	}
	alert := objc.ID(objc.GetClass("NSAlert")).Send(sel("new"))
	defer alert.Send(sel("release"))
	alert.Send(sel("setMessageText:"), str("Edit Label"))
	alert.Send(sel("setInformativeText:"), str(title+"\nLeave the label blank to clear it."))
	alert.Send(sel("addButtonWithTitle:"), str("Save"))
	alert.Send(sel("addButtonWithTitle:"), str("Cancel"))
	field := objc.ID(objc.GetClass("NSTextField")).Send(sel("textFieldWithString:"), str(current))
	field.Send(sel("setFrameSize:"), struct{ W, H float64 }{300, 24})
	alert.Send(sel("setAccessoryView:"), field)
	alert.Send(sel("window")).Send(sel("setInitialFirstResponder:"), field)
	if alert.Send(sel("runModal")) != 1000 {
		return "", false
	}
	value := objc.Send[string](field.Send(sel("stringValue")), sel("UTF8String"))
	return strings.TrimSpace(value), true
}
