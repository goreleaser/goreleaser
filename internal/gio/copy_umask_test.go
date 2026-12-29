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
