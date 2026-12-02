package agy

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Keychain is the minimal secret store used by Store.
type Keychain interface {
	Get(service, account string) (value string, ok bool, err error)
	Set(service, account, value string) error
	Delete(service, account string) error
}

const securityBin = "/usr/bin/security"

// errSecItemNotFound exit status of /usr/bin/security.
const notFound = 44

// SecurityCLI talks to the login Keychain through /usr/bin/security, exactly
// like go-keyring's darwin backend, so items stay in the "apple-tool:"
// partition that agy itself uses and no access prompts appear.
type SecurityCLI struct{}

func (SecurityCLI) Get(service, account string) (string, bool, error) {
	out, err := exec.Command(securityBin, "find-generic-password", "-s", service, "-a", account, "-w").Output()
	if code := exitCode(err); code == notFound {
		return "", false, nil
	} else if err != nil {
		return "", false, fmt.Errorf("keychain read %s/%s: %s", service, account, stderr(err))
	}
	return strings.TrimRight(string(out), "\r\n"), true, nil
}

// Set writes via `security -i` on stdin so the secret never appears in argv.
func (SecurityCLI) Set(service, account, value string) error {
	for _, p := range []string{service, account, value} {
		if strings.ContainsAny(p, "\"\\\n\r") {
			return errors.New("refusing to write keychain value containing quotes or newlines")
		}
	}
	line := fmt.Sprintf("add-generic-password -U -s \"%s\" -a \"%s\" -w \"%s\"\n", service, account, value)
	if len(line) >= 4096 { // `security -i` truncates input lines at 4096 bytes
		return fmt.Errorf("credential too large for security -i (%d bytes)", len(line))
	}
	cmd := exec.Command(securityBin, "-i")
	cmd.Stdin = strings.NewReader(line)
	out, err := cmd.CombinedOutput()
	if err != nil || strings.Contains(strings.ToLower(string(out)), "error") {
		return fmt.Errorf("keychain write %s/%s: %s", service, account, strings.TrimSpace(string(out)))
	}
	return nil
}

func (SecurityCLI) Delete(service, account string) error {
	err := exec.Command(securityBin, "delete-generic-password", "-s", service, "-a", account).Run()
	if err != nil && exitCode(err) != notFound {
		return fmt.Errorf("keychain delete %s/%s: %s", service, account, stderr(err))
	}
	return nil
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return 0
}

func stderr(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		return strings.TrimSpace(string(ee.Stderr))
	}
	return err.Error()
}
