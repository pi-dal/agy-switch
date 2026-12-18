//go:build darwin

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

// Only the CLI's public JSON shape belongs in the menu bar app.
type snapshot struct {
	API      int       `json:"api_version"`
	Active   string    `json:"active"`
	Accounts []account `json:"accounts"`
}

type account struct {
	Email string   `json:"email"`
	Label string   `json:"label"`
	Usage *reading `json:"usage"`
}

type useResult struct {
	Email     string `json:"email"`
	Restarted int    `json:"restarted"`
	Queued    int    `json:"queued"`
}

type reading struct {
	CheckedAt time.Time `json:"checked_at"`
	Limits    []limit   `json:"limits"`
}

type limit struct {
	Group     string    `json:"group"`
	Window    string    `json:"window"`
	Remaining float64   `json:"remaining_fraction"`
	Reset     time.Time `json:"reset_time"`
}

var (
	upgradeCLI    = errors.New("Requires agy-switch 0.4.0 or later. Run brew upgrade pi-dal/tap/agy-switch.")
	upgradeCLI050 = errors.New("Requires agy-switch 0.5.0 or later. Run brew upgrade pi-dal/tap/agy-switch.")
)

func runCLI(timeout time.Duration, command string, need050 bool, argv ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agy-switch", argv...)
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("agy-switch %s timed out. Reopen the menu to check the current account.", command)
		}
		if errors.Is(err, exec.ErrNotFound) {
			return nil, errors.New("Run brew install pi-dal/tap/agy-switch in Terminal.")
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			var reply struct {
				Error struct{ Code, Message string }
			}
			if json.Unmarshal(exit.Stderr, &reply) == nil && reply.Error.Message != "" {
				if reply.Error.Code == "agy_missing" {
					return nil, errors.New("Install Antigravity CLI to check quota.")
				}
				if need050 && reply.Error.Code == "invalid_arguments" {
					return nil, upgradeCLI050
				}
				return nil, errors.New(reply.Error.Message)
			}
			// Older versions print the entire help text on an unknown command.
			if command == "status" {
				return nil, upgradeCLI
			}
		}
		return nil, fmt.Errorf("agy-switch %s failed: %w", command, err)
	}
	return out, nil
}

// Invoke the executable directly. Never interpret an address or label as shell syntax.
func callCLI(result any, command string, args ...string) error {
	timeout := 10 * time.Second
	if command == "usage" {
		timeout = 35 * time.Second
	}
	argv := []string{command, "--json"}
	if len(args) > 0 {
		argv = append(argv, "--exact", "--")
		argv = append(argv, args...)
	}
	out, err := runCLI(timeout, command, false, argv...)
	if err != nil {
		return err
	}
	if result != nil {
		if json.Unmarshal(out, result) != nil {
			return upgradeCLI
		}
		return nil
	}
	if command == "usage" {
		var rows []account
		if json.Unmarshal(out, &rows) == nil && len(rows) == 1 && rows[0].Usage != nil {
			return nil
		}
	} else {
		var row account
		if json.Unmarshal(out, &row) == nil && row.Email != "" && (len(args) == 0 || row.Email == args[0]) {
			return nil
		}
	}
	return fmt.Errorf("unexpected response from agy-switch %s", command)
}

func switchAccount(selector string, exact, restart bool) (useResult, error) {
	timeout := 15 * time.Second
	if !exact {
		timeout = 35 * time.Second
	}
	argv := []string{"use", "--json"}
	if !restart {
		argv = append(argv, "--no-restart")
	}
	if exact {
		argv = append(argv, "--exact")
	}
	argv = append(argv, "--", selector)
	out, err := runCLI(timeout, "use", !exact || !restart, argv...)
	if err != nil {
		return useResult{}, err
	}
	var res useResult
	if json.Unmarshal(out, &res) != nil || res.Email == "" || (exact && res.Email != selector) {
		return useResult{}, fmt.Errorf("unexpected response from agy-switch use")
	}
	return res, nil
}

func readStatus() (snapshot, error) {
	var s snapshot
	if err := callCLI(&s, "status"); err != nil {
		return snapshot{}, err
	}
	if s.API != 1 || s.Accounts == nil {
		return snapshot{}, upgradeCLI
	}
	return s, nil
}
