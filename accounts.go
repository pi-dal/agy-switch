package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/pi-dal/agy-switch/internal/agy"
)

// status returns only public metadata. Never marshal an agy.Credential.
type accountRow struct {
	Number int    `json:"number"`
	Email  string `json:"email"`
	Active bool   `json:"active"`
	agy.Profile
}

type accountStatus struct {
	API      int          `json:"api_version"`
	Active   string       `json:"active"`
	Accounts []accountRow `json:"accounts"`
}

func listAccounts(w io.Writer, s *agy.Store, status, asJSON bool) error {
	active, err := s.Active()
	if err != nil {
		return err
	}
	ps, err := s.Profiles()
	if err != nil {
		return err
	}
	result := accountStatus{API: 1, Accounts: make([]accountRow, 0, len(ps))}
	if active != nil {
		result.Active = active.Email
	}
	if status && !asJSON {
		if active == nil {
			fmt.Fprintln(w, "signed out")
		} else {
			fmt.Fprintln(w, "signed in as", result.Active)
		}
	}
	for i, p := range ps {
		row := accountRow{i + 1, p.Email, result.Active == p.Email, p}
		if asJSON {
			result.Accounts = append(result.Accounts, row)
			continue
		}
		mark := " "
		if row.Active {
			mark = "*"
		}
		used := p.LastUsed
		if used == "" {
			used = "-"
		}
		fmt.Fprintf(w, "%s %d  %s\t%s\tlast used %s\n", mark, row.Number, p.Email, p.Label, used)
	}
	if !asJSON {
		return nil
	}
	if status {
		return json.NewEncoder(w).Encode(result)
	}
	return json.NewEncoder(w).Encode(result.Accounts)
}

func usageReport(w io.Writer, s *agy.Store, cached, asJSON bool) error {
	type report struct {
		Email string     `json:"email"`
		Usage *agy.Usage `json:"usage"`
	}
	rows := []report{}
	if cached {
		ps, err := s.Profiles()
		if err != nil {
			return err
		}
		for _, p := range ps {
			rows = append(rows, report{p.Email, p.Usage})
		}
	} else {
		email, u, err := s.RefreshUsage()
		if err != nil {
			return err
		}
		rows = append(rows, report{email, u})
	}
	if asJSON {
		return json.NewEncoder(w).Encode(rows)
	}
	for _, r := range rows {
		if r.Usage == nil {
			fmt.Fprintln(w, r.Email, " · no quota cached")
			continue
		}
		fmt.Fprintln(w, r.Email, " · checked", r.Usage.CheckedAt.Local().Format(agy.TimeLayout))
		for _, l := range r.Usage.Limits {
			reset := ""
			if !l.Reset.IsZero() {
				reset = " · reset " + l.Reset.Local().Format(agy.TimeLayout)
			}
			fmt.Fprintf(w, "  %-24s %-7s %3.0f%% remaining%s\n", l.Group, l.Window, l.Remaining*100, reset)
		}
	}
	return nil
}
