//go:build darwin

package agy

import "testing"

func TestResolveOtherMatchesNext(t *testing.T) {
	s, kc := newMemStore(t)
	carol := "carol@example.com"
	for _, email := range []string{alice, bob, carol} {
		must(t, kc.Set("gemini", "antigravity", blob(email, "tok-"+email)))
		_, err := s.SaveActive()
		must(t, err)
	}

	// Signed out -> first sorted account (alice).
	must(t, kc.Delete("gemini", "antigravity"))
	for _, sel := range []string{"next", "other", " OTHER "} {
		got, err := s.Resolve(sel)
		must(t, err)
		if got != alice {
			t.Fatalf("Resolve(%q) signed out = %q, want %q", sel, got, alice)
		}
	}

	// Active alice -> bob; active carol -> wraps to alice.
	must(t, kc.Set("gemini", "antigravity", blob(alice, "a1")))
	got, err := s.Resolve("other")
	must(t, err)
	if got != bob {
		t.Fatalf("Resolve(other) from alice = %q, want %q", got, bob)
	}

	must(t, kc.Set("gemini", "antigravity", blob(carol, "c1")))
	got, err = s.Resolve("OTHER")
	must(t, err)
	if got != alice {
		t.Fatalf("Resolve(OTHER) from carol = %q, want %q", got, alice)
	}
}

func TestSetLabelRejectsReservedAndWhitespace(t *testing.T) {
	s, kc := newMemStore(t)
	for _, email := range []string{alice, bob} {
		must(t, kc.Set("gemini", "antigravity", blob(email, "tok-"+email)))
		_, err := s.SaveActive()
		must(t, err)
	}

	invalid := []string{
		"next", "NEXT",
		"other", "Other",
		"auto", "AUTO",
		"1", "42",
		"foo@bar",
		"my work",
		"line\nbreak",
		"tab\there",
	}
	for _, lbl := range invalid {
		if err := s.SetLabel(alice, lbl); err == nil {
			t.Errorf("SetLabel(%q) succeeded, want rejection", lbl)
		}
	}

	must(t, s.SetLabel(alice, "primary"))
	if err := s.SetLabel(bob, "PRIMARY"); err == nil {
		t.Fatal("duplicate case-insensitive label must be rejected")
	}
	must(t, s.SetLabel(alice, ""))
}
