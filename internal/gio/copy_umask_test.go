//go:build !windows

package gio

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// A newly created destination must keep the mode OpenFile gives it,
// i.e. the requested mode masked by the process umask, instead of
// being chmod'ed to the full requested mode.
func TestCopyNewFileRespectsUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)

	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	dst := filepath.Join(tmp, "dst")
	require.NoError(t, os.WriteFile(src, []byte("contents"), 0o644))

	require.NoError(t, CopyWithMode(src, dst, 0o644))

	info, err := os.Stat(dst)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

// Overwriting an existing destination whose mode already matches
// must not Chmod it: the writer may have permission to write the
// file (e.g. via group write) without permission to change its mode.
func TestCopyOverwriteSameMode(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	dst := filepath.Join(tmp, "dst")
	require.NoError(t, os.WriteFile(src, []byte("new contents"), 0o644))
	require.NoError(t, os.WriteFile(dst, []byte("old contents"), 0o775))
	require.NoError(t, os.Chmod(dst, 0o775))

	require.NoError(t, CopyWithMode(src, dst, 0o775))

	contents, err := os.ReadFile(dst)
	require.NoError(t, err)
	require.Equal(t, "new contents", string(contents))
	info, err := os.Stat(dst)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o775), info.Mode().Perm())
}
