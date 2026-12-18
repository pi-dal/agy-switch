package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// ExhaustedThreshold is the remaining fraction at or below which a quota bucket is treated as out of quota.
const ExhaustedThreshold = 0.01

// Cache only the display fields, never the entire response or diagnostic text.
type Usage struct {
	CheckedAt time.Time `json:"checked_at"`
	Limits    []Limit   `json:"limits"`
}

type Limit struct {
	Group     string    `json:"group"`
	Window    string    `json:"window"`
	Remaining float64   `json:"remaining_fraction"`
	Reset     time.Time `json:"reset_time,omitzero"`
}

// Exhausted reports whether at least one unreset quota bucket is at or below ExhaustedThreshold.
func (u *Usage) Exhausted(now time.Time) bool {
	if u == nil {
		return false
	}
	for _, l := range u.Limits {
		if l.Remaining <= ExhaustedThreshold && (l.Reset.IsZero() || now.Before(l.Reset)) {
			return true
		}
	}
	return false
}

// EffectiveLowest returns the lowest effective remaining fraction across buckets,
// treating buckets whose reset time has passed as 1.0.
func (u *Usage) EffectiveLowest(now time.Time) (float64, bool) {
	if u == nil || len(u.Limits) == 0 {
		return 0, false
	}
	low := 1.0
	for i, l := range u.Limits {
		eff := l.Remaining
		if !l.Reset.IsZero() && !now.Before(l.Reset) {
			eff = 1.0
		}
		if i == 0 || eff < low {
			low = eff
		}
	}
	return low, true
}

// NextReset returns the earliest future reset time among exhausted buckets, or zero if none.
func (u *Usage) NextReset(now time.Time) time.Time {
	if u == nil {
		return time.Time{}
	}
	var earliest time.Time
	for _, l := range u.Limits {
		if l.Remaining <= ExhaustedThreshold && !l.Reset.IsZero() && now.Before(l.Reset) {
			if earliest.IsZero() || l.Reset.Before(earliest) {
				earliest = l.Reset
			}
		}
	}
	return earliest
}

func parseUsage(data []byte) (*Usage, error) {
	var reply struct {
		Status  string
		Command struct {
			Data struct {
				Groups []struct {
					Name    string
					Buckets []struct {
						Window    string
						Remaining *float64  `json:"remaining_fraction"`
						Reset     time.Time `json:"reset_time"`
					}
				}
			}
		}
	}
	invalid := errors.New("unexpected agy usage --json response")
	if json.Unmarshal(data, &reply) != nil || (reply.Status != "" && reply.Status != "SUCCESS") {
		return nil, invalid
	}
	u := &Usage{CheckedAt: time.Now()}
	for _, g := range reply.Command.Data.Groups {
		for _, b := range g.Buckets {
			if g.Name == "" || b.Window == "" || b.Remaining == nil || *b.Remaining < 0 || *b.Remaining > 1 {
				return nil, invalid
			}
			if b.Reset.Unix() == 0 {
				b.Reset = time.Time{}
			}
			u.Limits = append(u.Limits, Limit{g.Name, b.Window, *b.Remaining, b.Reset})
		}
	}
	if len(u.Limits) == 0 {
		return nil, invalid
	}
	return u, nil
}

func (s *Store) usageAccount() (string, error) {
	c, err := s.Active()
	if err != nil {
		return "", err
	}
	if c == nil {
		return "", errors.New("agy is not signed in")
	}
	for _, email := range s.FileTargetEmails() {
		if email != c.Email {
			return "", errors.New("conflicting agy logins, use an account before checking quota")
		}
	}
	return c.Email, nil
}

// RefreshUsage never switches accounts. Check the active identity on both
// sides of the official command, which can itself refresh the credential.
func (s *Store) RefreshUsage() (string, *Usage, error) {
	email, err := s.usageAccount()
	if err != nil {
		return "", nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out []byte
	if s.UsageCmd != nil {
		out, err = s.UsageCmd(ctx)
	} else {
		out, err = exec.CommandContext(ctx, "agy", "usage", "--json").Output()
	}
	if err != nil {
		return "", nil, fmt.Errorf("agy usage --json failed: %w", err)
	}
	u, err := parseUsage(out)
	if err != nil {
		return "", nil, err
	}
	unlock, err := s.lock()
	if err != nil {
		return "", nil, err
	}
	defer unlock()
	now, err := s.usageAccount()
	if err != nil {
		return "", nil, err
	}
	if now != email {
		return "", nil, errors.New("login changed during quota check, discarded response")
	}
	idx, err := s.load()
	if err != nil {
		return "", nil, err
	}
	if p, ok := idx.Profiles[email]; ok {
		p.Usage = u
		idx.Profiles[email] = p
		if err := s.dump(idx); err != nil {
			return "", nil, err
		}
	}
	return email, u, nil
}

// Candidates returns saved profiles other than excludeEmail ordered for automatic failover.
func (s *Store) Candidates(excludeEmail string, now time.Time) ([]Profile, error) {
	ps, err := s.Profiles()
	if err != nil {
		return nil, err
	}
	out := make([]Profile, 0, len(ps))
	for _, p := range ps {
		if !strings.EqualFold(p.Email, excludeEmail) {
			out = append(out, p)
		}
	}
	eff := func(u *Usage) float64 {
		if v, ok := u.EffectiveLowest(now); ok {
			return v
		}
		return 0.5
	}
	exhausted := func(p Profile) bool {
		return p.Usage != nil && p.Usage.Exhausted(now)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		xa, xb := exhausted(a), exhausted(b)
		if xa != xb {
			return !xa
		}
		if !xa {
			ea, eb := eff(a.Usage), eff(b.Usage)
			if ea != eb {
				return ea > eb
			}
			return a.Email < b.Email
		}
		ra, rb := a.Usage.NextReset(now), b.Usage.NextReset(now)
		if !ra.IsZero() && !rb.IsZero() {
			if !ra.Equal(rb) {
				return ra.Before(rb)
			}
			return a.Email < b.Email
		}
		if !ra.IsZero() != !rb.IsZero() {
			return !ra.IsZero()
		}
		return a.Email < b.Email
	})
	return out, nil
}

// SwitchAuto switches to the best saved account other than excludeEmail that has live remaining quota.
func (s *Store) SwitchAuto(excludeEmail string) (string, *Usage, error) {
	cs, err := s.Candidates(excludeEmail, time.Now())
	if err != nil {
		return "", nil, err
	}
	if len(cs) == 0 {
		return "", nil, errors.New("no other saved accounts available")
	}
	var (
		earliest time.Time
		lastErr  error
	)
	for _, p := range cs {
		if _, err := s.Use(p.Email); err != nil {
			lastErr = err
			continue
		}
		email, u, err := s.RefreshUsage()
		if err != nil {
			lastErr = err
			continue
		}
		now := time.Now()
		if !u.Exhausted(now) {
			return email, u, nil
		}
		if r := u.NextReset(now); !r.IsZero() && (earliest.IsZero() || r.Before(earliest)) {
			earliest = r
		}
	}
	if lastErr == nil {
		if !earliest.IsZero() {
			return "", nil, fmt.Errorf("all saved accounts are out of quota (earliest reset %s)", earliest.Local().Format(TimeLayout))
		}
		return "", nil, errors.New("all saved accounts are out of quota")
	}
	return "", nil, fmt.Errorf("no saved account with available quota: %w", lastErr)
}
