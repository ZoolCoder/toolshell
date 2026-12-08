package xdg

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDirsHonourAbsoluteXDGOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "/cfg")
	t.Setenv("XDG_DATA_HOME", "relative/data")
	t.Setenv("XDG_STATE_HOME", "")
	for _, c := range []struct{ got, want string }{
		{ConfigDir("demo"), "/cfg/demo"},
		{DataDir("demo"), filepath.Join(home, ".local", "share", "demo")},
		{StateDir("demo"), filepath.Join(home, ".local", "state", "demo")},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func TestFindConfigOrder(t *testing.T) {
	home := t.TempDir()
	work := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("DEMO_CONFIG", "")
	t.Chdir(work)

	user := filepath.Join(home, ".config", "demo", "demo.yaml")
	check := func(wantPath, wantSource string, flag string) {
		t.Helper()
		path, source := FindConfig("demo", "DEMO_CONFIG", flag)
		if path != wantPath || source != wantSource {
			t.Fatalf("FindConfig = %q %q, want %q %q", path, source, wantPath, wantSource)
		}
	}
	check(user, FromDefault, "")

	if err := os.MkdirAll(filepath.Dir(user), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(user, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	check(user, FromUser, "")

	if err := os.WriteFile("demo.yaml", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	check("demo.yaml", FromWorkDir, "")

	t.Setenv("DEMO_CONFIG", "/etc/demo.yaml")
	check("/etc/demo.yaml", FromEnv, "")
	check("-", FromFlag, "-")
}
