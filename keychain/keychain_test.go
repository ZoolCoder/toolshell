package keychain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fake points the package at a script that plays security.
func fake(t *testing.T, script string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "security")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := security
	security = path
	t.Cleanup(func() { security = old })
}

func TestGetTrimsOnlyTheNewlineSecurityAdds(t *testing.T) {
	fake(t, `[ "$1 $2 $3 $4 $5 $6" = "find-generic-password -s svc -a me -w" ] || exit 9
printf ' s3cret \n'`)
	got, err := Get(context.Background(), "svc", "me", 0)
	if err != nil || got != " s3cret " {
		t.Fatalf("Get = %q, %v", got, err)
	}
}

func TestGetNotFound(t *testing.T) {
	fake(t, `echo "security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain." >&2; exit 44`)
	if _, err := Get(context.Background(), "svc", "me", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing item: %v", err)
	}
}

func TestGetReportsOtherFailures(t *testing.T) {
	fake(t, `echo "User interaction is not allowed." >&2; exit 36`)
	_, err := Get(context.Background(), "svc", "me", 0)
	if err == nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "User interaction is not allowed.") {
		t.Fatalf("locked keychain: %v", err)
	}
}

func TestGetTimesOut(t *testing.T) {
	fake(t, `exec sleep 10`)
	start := time.Now()
	_, err := Get(context.Background(), "svc", "me", 100*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("hung lookup: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("timeout took %v", time.Since(start))
	}
}

func TestGetNeedsServiceAndAccount(t *testing.T) {
	fake(t, `exit 0`)
	if _, err := Get(context.Background(), "", "me", 0); err == nil {
		t.Fatal("empty service accepted")
	}
}
