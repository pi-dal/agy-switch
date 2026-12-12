package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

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
	out, err := exec.CommandContext(ctx, "agy", "usage", "--json").Output()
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
