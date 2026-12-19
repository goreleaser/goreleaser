//go:build linux || darwin

package checksums

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/stretchr/testify/require"
)

// Isolate process-wide settings from other tests.
func inSubprocess(t *testing.T) bool {
	t.Helper()
	const helper = "GORELEASER_CHECKSUM_TEST"
	if os.Getenv(helper) == t.Name() {
		return true
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), helper+"="+t.Name())
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	return false
}

func TestPipeSplitReadOnlyUmask(t *testing.T) {
	if !inSubprocess(t) {
		return
	}

	dir := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:     dir,
		Checksum: config.Checksum{Split: true},
	})
	const name = "app.zip"
	path := filepath.Join(dir, name)
	data := []byte("archive")
	require.NoError(t, os.WriteFile(path, data, 0o644))
	ctx.Artifacts.Add(&artifact.Artifact{Type: artifact.UploadableArchive, Name: name, Path: path})
	require.NoError(t, Pipe{}.Default(ctx))

	old := syscall.Umask(0o222)
	defer syscall.Umask(old)
	require.NoError(t, Pipe{}.Run(ctx))

	sum := path + ".sha256"
	info, err := os.Stat(sum)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o444), info.Mode().Perm())
	got, err := os.ReadFile(sum)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(data)), string(got))
}

func TestPipeSplitLowFileLimit(t *testing.T) {
	if !inSubprocess(t) {
		return
	}

	var limit syscall.Rlimit
	require.NoError(t, syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit))
	limit.Cur = min(limit.Cur, 32)
	require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit))

	dir := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:     dir,
		Checksum: config.Checksum{Split: true},
	})
	const count = 64
	for i := range count {
		name := fmt.Sprintf("app-%d.zip", i)
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(name), 0o644))
		ctx.Artifacts.Add(&artifact.Artifact{Type: artifact.UploadableArchive, Name: name, Path: path})
	}

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Run(ctx))
	checks := ctx.Artifacts.Filter(artifact.ByType(artifact.Checksum)).List()
	require.Len(t, checks, count)
	for i := range count {
		name := fmt.Sprintf("app-%d.zip", i)
		data, err := os.ReadFile(filepath.Join(dir, name+".sha256"))
		require.NoError(t, err)
		require.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(name))), string(data))
	}
}
