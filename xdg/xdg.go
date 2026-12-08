// Package xdg is where a local tool keeps its files: config, data and state
// directories after the XDG base directory spec, on macOS too, so a CLI's
// files live where its users look rather than in ~/Library.
package xdg

import (
	"os"
	"path/filepath"
)

// ConfigDir is $XDG_CONFIG_HOME/<app>, or ~/.config/<app>.
func ConfigDir(app string) string { return dir("XDG_CONFIG_HOME", ".config", app) }

// DataDir is $XDG_DATA_HOME/<app>, or ~/.local/share/<app>.
func DataDir(app string) string { return dir("XDG_DATA_HOME", filepath.Join(".local", "share"), app) }

// StateDir is $XDG_STATE_HOME/<app>, or ~/.local/state/<app>.
func StateDir(app string) string { return dir("XDG_STATE_HOME", filepath.Join(".local", "state"), app) }

// dir honours the variable only when it is absolute, as the spec requires: a
// relative value would put the files wherever the tool happens to run. With
// no home directory either, the files go under the temp directory.
func dir(env, underHome, app string) string {
	if base := os.Getenv(env); filepath.IsAbs(base) {
		return filepath.Join(base, app)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), app)
	}
	return filepath.Join(home, underHome, app)
}

// Where a config was found, as FindConfig reports it.
const (
	FromFlag    = "flag"
	FromEnv     = "env"
	FromWorkDir = "working directory"
	FromUser    = "user config"
	FromDefault = "default" // nothing exists yet; the user config path
)

// FindConfig picks a tool's config: the flag value, then the envVar
// variable, then ./<app>.yaml, then <app>.yaml in ConfigDir. It reports which
// one it took. When no file exists, it returns the user config path, where a
// new config belongs. A ./<app>.yaml wins over the user's own config, so a
// tool run inside a repository someone else wrote loads theirs: show source
// to the user.
func FindConfig(app, envVar, flagValue string) (path, source string) {
	if flagValue != "" {
		return flagValue, FromFlag
	}
	if envVar != "" {
		if v := os.Getenv(envVar); v != "" {
			return v, FromEnv
		}
	}
	local := app + ".yaml"
	if _, err := os.Stat(local); err == nil {
		return local, FromWorkDir
	}
	user := filepath.Join(ConfigDir(app), app+".yaml")
	if _, err := os.Stat(user); err == nil {
		return user, FromUser
	}
	return user, FromDefault
}
