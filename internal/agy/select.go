package agy

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// Resolve uses the same one-based ordering as list. Never guess on a tie,
// including duplicate labels from older versions.
func (s *Store) Resolve(selector string) (string, error) {
	ps, err := s.Profiles()
	if err != nil {
		return "", err
	}
	q := strings.ToLower(strings.TrimSpace(selector))
	if q == "" || len(ps) == 0 {
		return "", fmt.Errorf("no saved account matches %q", selector)
	}
	if n, err := strconv.Atoi(q); err == nil {
		if n < 1 || n > len(ps) {
			return "", fmt.Errorf("account number must be between 1 and %d", len(ps))
		}
		return ps[n-1].Email, nil
	}
	if q == "next" || q == "other" {
		c, err := s.Active()
		if err != nil {
			return "", err
		}
		for i, p := range ps {
			if c != nil && p.Email == c.Email {
				return ps[(i+1)%len(ps)].Email, nil
			}
		}
		return ps[0].Email, nil
	}
	var exact, prefix []string
	for _, p := range ps {
		email, label := strings.ToLower(p.Email), strings.ToLower(p.Label)
		if q == email || q == label {
			exact = append(exact, p.Email)
		} else if strings.HasPrefix(email, q) || strings.HasPrefix(label, q) {
			prefix = append(prefix, p.Email)
		}
	}
	if len(exact) == 0 {
		exact = prefix
	}
	switch len(exact) {
	case 0:
		return "", fmt.Errorf("no saved account matches %q", selector)
	case 1:
		return exact[0], nil
	default:
		return "", fmt.Errorf("%q matches multiple accounts, use a list number or full email", selector)
	}
}

func checkLabel(idx *index, email, label string) error {
	if label == "" {
		return nil
	}
	if _, err := strconv.Atoi(label); err == nil ||
		strings.EqualFold(label, "next") ||
		strings.EqualFold(label, "other") ||
		strings.EqualFold(label, "auto") ||
		strings.ContainsRune(label, '@') ||
		strings.IndexFunc(label, unicode.IsSpace) >= 0 {
		return fmt.Errorf("choose a label other than a number, email, next, other or auto")
	}
	for other, p := range idx.Profiles {
		if other != email && strings.EqualFold(p.Label, label) {
			return fmt.Errorf("label %q is already used by %s", label, other)
		}
	}
	return nil
}
