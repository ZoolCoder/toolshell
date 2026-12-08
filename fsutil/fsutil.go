// Package fsutil holds the file helpers a local tool needs to keep its
// files whole.
package fsutil

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// WriteFile replaces the file at path with data atomically: it writes a
// sibling temporary file, syncs it and renames it over path. A reader sees the
// old file or the new one, never half of either, and a failed write leaves
// the old file as it was.
//
// The file ends with mode perm, whether or not it existed, so an existing
// file's mode can narrow or widen. When path is a symlink, the file it points
// to is replaced and the link stays; a dangling link is refused.
func WriteFile(path string, data []byte, perm fs.FileMode) error {
	target, err := resolve(path)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".*.tmp")
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), target); err != nil {
		return err
	}
	done = true
	// Sync the directory too, so the rename survives a crash.
	if dir, err := os.Open(filepath.Dir(target)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

// resolve follows a symlink at path to the file it names, so the rename
// replaces that file instead of the link. A path that does not exist yet is
// its own target; a link to a file that does not exist is refused, since it
// could point anywhere.
func resolve(path string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return path, nil
	}
	target, err := filepath.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("fsutil: %s is a symlink to a file that does not exist", path)
	}
	return target, err
}
