// Package keychain reads a generic password from the macOS login Keychain
// through the security command.
package keychain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// DefaultTimeout bounds one lookup. A locked Keychain or an access prompt
// nobody answers would otherwise hang the tool.
const DefaultTimeout = time.Minute

// ErrNotFound is returned when the Keychain holds no such item.
var ErrNotFound = errors.New("keychain: no such item")

// security is the absolute path, so a program named security earlier on
// PATH cannot answer for the Keychain.
var security = "/usr/bin/security"

// notFound is the exit status security gives for a missing item.
const notFound = 44

// Get returns the password stored for service and account. Only the one
// newline security adds is trimmed; any other whitespace is part of the
// value. A timeout of 0 means DefaultTimeout.
func Get(ctx context.Context, service, account string, timeout time.Duration) (string, error) {
	if service == "" || account == "" {
		return "", errors.New("keychain: service and account are required")
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, security, "find-generic-password", "-s", service, "-a", account, "-w")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", fmt.Errorf("keychain: %s %s: %w", service, account, ctx.Err())
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == notFound {
		return "", ErrNotFound
	}
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("keychain: %s %s: %w: %s", service, account, err, msg)
		}
		return "", fmt.Errorf("keychain: %s %s: %w", service, account, err)
	}
	return strings.TrimSuffix(stdout.String(), "\n"), nil
}
