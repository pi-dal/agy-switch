package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/pi-dal/agy-switch/internal/agy"
)

func listAccounts(s *agy.Store, asJSON bool) error {
	active, err := s.Active()
	if err != nil {
		return err
	}
	ps, err := s.Profiles()
	if err != nil {
		return err
	}
	type row struct {
		Number int    `json:"number"`
		Email  string `json:"email"`
		Active bool   `json:"active"`
		agy.Profile
	}
	rows := make([]row, 0, len(ps))
	for i, p := range ps {
		r := row{i + 1, p.Email, active != nil && active.Email == p.Email, p}
		if asJSON {
			rows = append(rows, r)
			continue
		}
		mark := " "
		if r.Active {
			mark = "*"
		}
		used := p.LastUsed
		if used == "" {
			used = "-"
		}
		fmt.Printf("%s %d  %s\t%s\tlast used %s\n", mark, r.Number, p.Email, p.Label, used)
	}
	if asJSON {
		return json.NewEncoder(os.Stdout).Encode(rows)
	}
	return nil
}

func usageReport(s *agy.Store, cached, asJSON bool) error {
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
		return json.NewEncoder(os.Stdout).Encode(rows)
	}
	for _, r := range rows {
		if r.Usage == nil {
			fmt.Println(r.Email, " · no quota cached")
			continue
		}
		fmt.Println(r.Email, " · checked", r.Usage.CheckedAt.Local().Format(agy.TimeLayout))
		for _, l := range r.Usage.Limits {
			reset := ""
			if !l.Reset.IsZero() {
				reset = " · reset " + l.Reset.Local().Format(agy.TimeLayout)
			}
			fmt.Printf("  %-24s %-7s %3.0f%% remaining%s\n", l.Group, l.Window, l.Remaining*100, reset)
		}
	}
	return nil
}
