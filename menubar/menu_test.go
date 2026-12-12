//go:build darwin

package main

import (
	"strings"
	"testing"
	"time"

	"github.com/pi-dal/agy-switch/internal/agy"
)

func TestAccountMenu(t *testing.T) {
	b := &bar{}
	p := agy.Profile{Email: "alice@example.com", Label: "Work", Usage: &agy.Usage{CheckedAt: time.Now(), Limits: []agy.Limit{{Group: "Gemini", Window: "5h", Remaining: 0.42}}}}
	items := b.accounts(p.Email, []agy.Profile{p, {Email: "personal@example.com"}})
	if !items[0].Checked || items[1].Checked || items[0].Label != "Work" || strings.Contains(items[0].Subtitle, "alice") {
		t.Fatal("active account or email masking is wrong")
	}
	if items[len(items)-2].Badge != "42%" || items[len(items)-1].Label != "Check Quota" {
		t.Fatal("expected cached reading and manual refresh")
	}
	if rows := b.accounts("", nil); len(rows) != 1 || !strings.Contains(rows[0].Subtitle, "agy login") {
		t.Fatal("missing native login guidance")
	}
}
