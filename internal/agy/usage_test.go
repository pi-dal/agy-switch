//go:build darwin

package agy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func usageJSON(remaining float64, reset time.Time) []byte {
	bucket := map[string]any{
		"window":             "5h",
		"remaining_fraction": remaining,
	}
	if !reset.IsZero() {
		bucket["reset_time"] = reset.UTC().Format(time.RFC3339)
	}
	b, _ := json.Marshal(map[string]any{
		"status": "SUCCESS",
		"command": map[string]any{
			"data": map[string]any{
				"groups": []map[string]any{
					{
						"name":    "Claude / Pro",
						"buckets": []map[string]any{bucket},
					},
				},
			},
		},
	})
	return b
}

func TestUsageExhaustedEffectiveLowestAndNextReset(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	past := now.Add(-5 * time.Minute)
	soon := now.Add(15 * time.Minute)
	later := now.Add(45 * time.Minute)

	var nilUsage *Usage
	if nilUsage.Exhausted(now) {
		t.Fatal("nil Usage must not be exhausted")
	}
	if v, ok := nilUsage.EffectiveLowest(now); ok || v != 0 {
		t.Fatalf("nil EffectiveLowest = (%v, %v), want (0, false)", v, ok)
	}
	if r := nilUsage.NextReset(now); !r.IsZero() {
		t.Fatalf("nil NextReset = %v, want zero", r)
	}

	empty := &Usage{}
	if empty.Exhausted(now) {
		t.Fatal("empty Usage must not be exhausted")
	}
	if _, ok := empty.EffectiveLowest(now); ok {
		t.Fatal("empty EffectiveLowest ok = true, want false")
	}

	// Threshold boundary: 0.01 with future reset is exhausted.
	atThresh := &Usage{Limits: []Limit{{Group: "G", Window: "5h", Remaining: ExhaustedThreshold, Reset: soon}}}
	if !atThresh.Exhausted(now) {
		t.Fatal("0.01 remaining before reset must be exhausted")
	}
	if v, ok := atThresh.EffectiveLowest(now); !ok || v != ExhaustedThreshold {
		t.Fatalf("EffectiveLowest = (%v, %v), want (0.01, true)", v, ok)
	}
	if r := atThresh.NextReset(now); !r.Equal(soon) {
		t.Fatalf("NextReset = %v, want %v", r, soon)
	}

	// Zero reset time with 0 remaining: still exhausted, NextReset is zero.
	noReset := &Usage{Limits: []Limit{{Group: "G", Window: "5h", Remaining: 0}}}
	if !noReset.Exhausted(now) {
		t.Fatal("0 remaining with zero Reset must be exhausted")
	}
	if v, ok := noReset.EffectiveLowest(now); !ok || v != 0 {
		t.Fatalf("noReset EffectiveLowest = (%v, %v), want (0, true)", v, ok)
	}
	if r := noReset.NextReset(now); !r.IsZero() {
		t.Fatalf("noReset NextReset = %v, want zero", r)
	}

	// Expired reset (at now and before now): treated as reset to 1.0, not exhausted.
	expired := &Usage{Limits: []Limit{
		{Group: "G", Window: "5h", Remaining: 0, Reset: past},
		{Group: "G", Window: "7d", Remaining: 0, Reset: now},
	}}
	if expired.Exhausted(now) {
		t.Fatal("limits whose reset time has passed must not be exhausted")
	}
	if v, ok := expired.EffectiveLowest(now); !ok || v != 1.0 {
		t.Fatalf("expired EffectiveLowest = (%v, %v), want (1.0, true)", v, ok)
	}
	if r := expired.NextReset(now); !r.IsZero() {
		t.Fatalf("expired NextReset = %v, want zero", r)
	}

	// Mixed limits: NextReset ignores non-exhausted limit with earlier reset.
	mixed := &Usage{Limits: []Limit{
		{Group: "A", Window: "5h", Remaining: 0.4, Reset: now.Add(5 * time.Minute)},
		{Group: "B", Window: "5h", Remaining: 0.0, Reset: later},
		{Group: "C", Window: "7d", Remaining: 0.005, Reset: soon},
		{Group: "D", Window: "5h", Remaining: 0.0, Reset: past},
	}}
	if !mixed.Exhausted(now) {
		t.Fatal("mixed with active exhausted limits must be exhausted")
	}
	if v, ok := mixed.EffectiveLowest(now); !ok || v != 0.0 {
		t.Fatalf("mixed EffectiveLowest = (%v, %v), want (0.0, true)", v, ok)
	}
	if r := mixed.NextReset(now); !r.Equal(soon) {
		t.Fatalf("mixed NextReset = %v, want %v", r, soon)
	}
}

func TestCandidatesOrdering(t *testing.T) {
	s, kc := newMemStore(t)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	type seed struct {
		email string
		usage *Usage
	}
	seeds := []seed{
		{"excluded@example.com", &Usage{Limits: []Limit{{Group: "G", Window: "5h", Remaining: 1.0, Reset: now.Add(time.Hour)}}}},
		{"exh-noreset-b@example.com", &Usage{Limits: []Limit{{Group: "G", Window: "5h", Remaining: 0}}}},
		{"exh-noreset-a@example.com", &Usage{Limits: []Limit{{Group: "G", Window: "5h", Remaining: 0}}}},
		{"exh-later-b@example.com", &Usage{Limits: []Limit{{Group: "G", Window: "5h", Remaining: 0, Reset: now.Add(30 * time.Minute)}}}},
		{"exh-later-a@example.com", &Usage{Limits: []Limit{{Group: "G", Window: "5h", Remaining: 0, Reset: now.Add(30 * time.Minute)}}}},
		{"exh-10m@example.com", &Usage{Limits: []Limit{{Group: "G", Window: "5h", Remaining: 0, Reset: now.Add(10 * time.Minute)}}}},
		{"exh-5m@example.com", &Usage{Limits: []Limit{{Group: "G", Window: "5h", Remaining: 0, Reset: now.Add(5 * time.Minute)}}}},
		{"low@example.com", &Usage{Limits: []Limit{{Group: "G", Window: "5h", Remaining: 0.2, Reset: now.Add(time.Hour)}}}},
		{"unknown-b@example.com", nil},
		{"unknown-a@example.com", nil},
		{"high-80@example.com", &Usage{Limits: []Limit{{Group: "G", Window: "5h", Remaining: 0.8, Reset: now.Add(time.Hour)}}}},
		{"high-95@example.com", &Usage{Limits: []Limit{{Group: "G", Window: "5h", Remaining: 0.95, Reset: now.Add(time.Hour)}}}},
		{"expired@example.com", &Usage{Limits: []Limit{{Group: "G", Window: "5h", Remaining: 0, Reset: now.Add(-time.Minute)}}}},
	}

	idx := &index{Profiles: map[string]Profile{}}
	for _, sd := range seeds {
		must(t, kc.Set("agy-switch", sd.email, blob(sd.email, "tok")))
		idx.Profiles[sd.email] = Profile{
			AuthMethod: "consumer",
			SavedAt:    "2026-12-18 10:00",
			Usage:      sd.usage,
		}
	}
	must(t, s.dump(idx))

	cs, err := s.Candidates("EXCLUDED@EXAMPLE.COM", now)
	must(t, err)
	var got []string
	for _, c := range cs {
		got = append(got, c.Email)
	}
	want := []string{
		"expired@example.com",
		"high-95@example.com",
		"high-80@example.com",
		"unknown-a@example.com",
		"unknown-b@example.com",
		"low@example.com",
		"exh-5m@example.com",
		"exh-10m@example.com",
		"exh-later-a@example.com",
		"exh-later-b@example.com",
		"exh-noreset-a@example.com",
		"exh-noreset-b@example.com",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Candidates =\n  %v\nwant\n  %v", got, want)
	}
}

func TestSwitchAutoOrdersEqualTierAndSkipsExhausted(t *testing.T) {
	s, kc := newMemStore(t)
	carol := "carol@example.com"
	dave := "dave@example.com"
	must(t, os.WriteFile(s.Cfg.FileTargets[0], payload(alice, "a1"), 0o600))

	for _, email := range []string{alice, bob, carol, dave} {
		must(t, kc.Set("gemini", "antigravity", blob(email, "tok-"+email)))
		_, err := s.SaveActive()
		must(t, err)
	}
	must(t, s.SetLabel(carol, "team"))

	// Seed cached quota so dave (0.9) is tried ahead of bob (unknown=0.5) and carol (unknown=0.5).
	future := time.Now().Add(2 * time.Hour)
	idx, err := s.load()
	must(t, err)
	dp := idx.Profiles[dave]
	dp.Usage = &Usage{Limits: []Limit{{Group: "G", Window: "5h", Remaining: 0.9, Reset: future}}}
	idx.Profiles[dave] = dp
	must(t, s.dump(idx))

	_, err = s.Use(alice)
	must(t, err)

	var checked []string
	s.UsageCmd = func(ctx context.Context) ([]byte, error) {
		act, err := s.Active()
		if err != nil || act == nil {
			return nil, errors.New("no active login")
		}
		checked = append(checked, act.Email)
		if act.Email == dave || act.Email == bob {
			return usageJSON(0.0, future), nil
		}
		return usageJSON(0.75, future), nil
	}

	chosen, u, err := s.SwitchAuto(alice)
	must(t, err)
	if chosen != carol || u == nil || len(u.Limits) != 1 || u.Limits[0].Remaining != 0.75 {
		t.Fatalf("SwitchAuto = (%q, %+v), want (%q, 0.75)", chosen, u, carol)
	}
	if !reflect.DeepEqual(checked, []string{dave, bob, carol}) {
		t.Fatalf("checked order = %v, want [%s %s %s]", checked, dave, bob, carol)
	}
	ok, err := s.ActiveMatches(carol)
	must(t, err)
	if !ok {
		t.Fatal("active login and fallback file must both match carol")
	}
	ps, err := s.Profiles()
	must(t, err)
	if ps[2].Label != "team" {
		t.Fatalf("carol Label lost after Use + RefreshUsage: %+v", ps[2])
	}
}

func TestSwitchAutoErrorCases(t *testing.T) {
	t.Run("no other saved accounts", func(t *testing.T) {
		s, kc := newMemStore(t)
		must(t, kc.Set("gemini", "antigravity", blob(alice, "a1")))
		_, err := s.SaveActive()
		must(t, err)

		_, _, err = s.SwitchAuto(alice)
		if err == nil || !strings.Contains(err.Error(), "no other saved accounts available") {
			t.Fatalf("err = %v, want 'no other saved accounts available'", err)
		}
	})

	t.Run("all accounts exhausted reports earliest reset", func(t *testing.T) {
		s, kc := newMemStore(t)
		carol := "carol@example.com"
		for _, email := range []string{alice, bob, carol} {
			must(t, kc.Set("gemini", "antigravity", blob(email, "tok-"+email)))
			_, err := s.SaveActive()
			must(t, err)
		}
		_, err := s.Use(alice)
		must(t, err)

		bobReset := time.Now().Add(90 * time.Minute).Truncate(time.Minute)
		carolReset := time.Now().Add(25 * time.Minute).Truncate(time.Minute)
		s.UsageCmd = func(ctx context.Context) ([]byte, error) {
			act, _ := s.Active()
			if act.Email == bob {
				return usageJSON(0.0, bobReset), nil
			}
			return usageJSON(0.005, carolReset), nil
		}

		_, _, err = s.SwitchAuto(alice)
		wantReset := carolReset.Local().Format(TimeLayout)
		if err == nil || !strings.Contains(err.Error(), "all saved accounts are out of quota") || !strings.Contains(err.Error(), wantReset) {
			t.Fatalf("err = %v, want out-of-quota message containing %q", err, wantReset)
		}
	})

	t.Run("recovers from transient usage error or surfaces last error", func(t *testing.T) {
		s, kc := newMemStore(t)
		carol := "carol@example.com"
		for _, email := range []string{alice, bob, carol} {
			must(t, kc.Set("gemini", "antigravity", blob(email, "tok-"+email)))
			_, err := s.SaveActive()
			must(t, err)
		}
		_, err := s.Use(alice)
		must(t, err)

		future := time.Now().Add(time.Hour)
		s.UsageCmd = func(ctx context.Context) ([]byte, error) {
			act, _ := s.Active()
			if act.Email == bob {
				return nil, errors.New("backend 503")
			}
			return usageJSON(0.5, future), nil
		}
		chosen, _, err := s.SwitchAuto(alice)
		must(t, err)
		if chosen != carol {
			t.Fatalf("chosen = %q, want %q", chosen, carol)
		}

		// When every candidate errors, surface the last error.
		s.UsageCmd = func(ctx context.Context) ([]byte, error) {
			return nil, errors.New("quota endpoint unreachable")
		}
		_, _, err = s.SwitchAuto(carol)
		if err == nil || !strings.Contains(err.Error(), "quota endpoint unreachable") {
			t.Fatalf("err = %v, want 'quota endpoint unreachable'", err)
		}
	})
}
