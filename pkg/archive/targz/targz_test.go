package targz

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestTarGzFile(t *testing.T) {
	tmp := t.TempDir()
	f, err := os.Create(filepath.Join(tmp, "test.tar.gz"))
	require.NoError(t, err)
	defer f.Close()
	archive := New(f)
	defer archive.Close()

	require.Error(t, archive.Add(config.File{
		Source:      "../testdata/nope.txt",
		Destination: "nope.txt",
	}))
	require.NoError(t, archive.Add(config.File{
		Source:      "../testdata/foo.txt",
		Destination: "foo.txt",
	}))
	require.NoError(t, archive.Add(config.File{
		Source:      "../testdata/sub1",
		Destination: "sub1",
	}))
	require.NoError(t, archive.Add(config.File{
		Source:      "../testdata/sub1/bar.txt",
		Destination: "sub1/bar.txt",
	}))
	require.NoError(t, archive.Add(config.File{
		Source:      "../testdata/sub1/executable",
		Destination: "sub1/executable",
	}))
	require.NoError(t, archive.Add(config.File{
		Source:      "../testdata/sub1/sub2",
		Destination: "sub1/sub2",
	}))
	require.NoError(t, archive.Add(config.File{
		Source:      "../testdata/sub1/sub2/subfoo.txt",
		Destination: "sub1/sub2/subfoo.txt",
	}))
	require.NoError(t, archive.Add(config.File{
		Source:      "../testdata/regular.txt",
		Destination: "regular.txt",
	}))
	require.NoError(t, archive.Add(config.File{
		Source:      "../testdata/link.txt",
		Destination: "link.txt",
	}))

	require.NoError(t, archive.Close())
	require.Error(t, archive.Add(config.File{
		Source:      "tar.go",
		Destination: "tar.go",
	}))
	require.NoError(t, f.Close())

	f, err = os.Open(f.Name())
	require.NoError(t, err)
	defer f.Close()

	info, err := f.Stat()
	require.NoError(t, err)
	require.Lessf(t, info.Size(), int64(500), "archived file should be smaller than %d", info.Size())

	gzf, err := gzip.NewReader(f)
	require.NoError(t, err)
	defer gzf.Close()

	var paths []string
	r := tar.NewReader(gzf)
	for {
		next, err := r.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		paths = append(paths, next.Name)
		if testlib.IsWindows() {
			// both of the following checks don't work on windows.
			continue
		}
		if next.Name == "sub1/executable" {
			require.NotEqualf(
				t,
				0, next.FileInfo().Mode()&0o111,
				"expected executable perms, got %s",
				next.FileInfo().Mode().String(),
			)
		}
		if next.Name == "link.txt" {
			require.Equal(t, "regular.txt", next.Linkname)
		}
	}
	require.Equal(t, []string{
		"foo.txt",
		"sub1",
		"sub1/bar.txt",
		"sub1/executable",
		"sub1/sub2",
		"sub1/sub2/subfoo.txt",
		"regular.txt",
		"link.txt",
	}, paths)
}

func TestTarGzFileInfo(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	f, err := os.Create(filepath.Join(t.TempDir(), "test.tar.gz"))
	require.NoError(t, err)
	defer f.Close()
	archive := New(f)
	defer archive.Close()

	require.NoError(t, archive.Add(config.File{
		Source:      "../testdata/foo.txt",
		Destination: "nope.txt",
		Info: config.FileInfo{
			Mode:        0o755,
			Owner:       "carlos",
			Group:       "root",
			ParsedMTime: now,
		},
	}))

	require.NoError(t, archive.Close())
	require.NoError(t, f.Close())

	f, err = os.Open(f.Name())
	require.NoError(t, err)
	defer f.Close()

	gzf, err := gzip.NewReader(f)
	require.NoError(t, err)
	defer gzf.Close()

	var found int
	r := tar.NewReader(gzf)
	for {
		next, err := r.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)

		found++
		require.Equal(t, "nope.txt", next.Name)
		require.Equal(t, now, next.ModTime)
		require.Equal(t, fs.FileMode(0o755), next.FileInfo().Mode())
		require.Equal(t, "carlos", next.Uname)
		require.Equal(t, 0, next.Uid)
		require.Equal(t, "root", next.Gname)
		require.Equal(t, 0, next.Gid)
	}
	require.Equal(t, 1, found)
}

// largeFile is larger than the block size, so it takes multiple blocks.
func largeFile(tb testing.TB) (string, []byte) {
	tb.Helper()
	var content bytes.Buffer
	for i := range 200_000 {
		fmt.Fprintln(&content, i*i)
	}
	path := filepath.Join(tb.TempDir(), "large.txt")
	require.NoError(tb, os.WriteFile(path, content.Bytes(), 0o644))
	return path, content.Bytes()
}

var errDiskFull = errors.New("disk full")

// failingWriter accepts only the gzip header.
type failingWriter struct{ wrote bool }

func (w *failingWriter) Write(p []byte) (int, error) {
	if w.wrote {
		return 0, errDiskFull
	}
	w.wrote = true
	return len(p), nil
}

// synctest fails the tests below if any goroutine is left running.

func TestCloseAfterWriteError(t *testing.T) {
	source, _ := largeFile(t)
	synctest.Test(t, func(t *testing.T) {
		archive := New(&failingWriter{})
		// the write error might only surface on close.
		_ = archive.Add(config.File{
			Source:      source,
			Destination: "large.txt",
		})
		synctest.Wait()
		require.ErrorIs(t, archive.Close(), errDiskFull)
	})
}

func TestCopyWriteError(t *testing.T) {
	// many more blocks than can be queued, so the write error surfaces while
	// still copying. Zeroes are fast to compress.
	path := filepath.Join(t.TempDir(), "zeroes")
	require.NoError(t, os.WriteFile(path, make([]byte, 16*blockSize), 0o644))
	var source bytes.Buffer
	archive := New(&source)
	require.NoError(t, archive.Add(config.File{
		Source:      path,
		Destination: "zeroes",
	}))
	require.NoError(t, archive.Close())

	synctest.Test(t, func(t *testing.T) {
		_, err := Copy(&source, &failingWriter{})
		require.ErrorIs(t, err, errDiskFull)
	})
}

func TestTarGzReproducibleAcrossCPUs(t *testing.T) {
	source, content := largeFile(t)

	create := func(procs int) []byte {
		defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(procs))
		var out bytes.Buffer
		archive := New(&out)
		require.NoError(t, archive.Add(config.File{
			Source:      source,
			Destination: "large.txt",
		}))
		require.NoError(t, archive.Close())
		return out.Bytes()
	}

	single := create(1)
	require.True(t, bytes.Equal(single, create(8)), "archive should not depend on the number of CPUs")

	gzf, err := gzip.NewReader(bytes.NewReader(single))
	require.NoError(t, err)
	defer gzf.Close()
	r := tar.NewReader(gzf)
	_, err = r.Next()
	require.NoError(t, err)
	got, err := io.ReadAll(r)
	require.NoError(t, err)
	require.True(t, bytes.Equal(content, got), "content should round-trip")
}

func TestCopyInvalidTar(t *testing.T) {
	for _, tt := range []struct {
		name string
		data []byte
		err  error
	}{
		{"plain text", []byte("not a tar archive"), io.ErrUnexpectedEOF},
		{"invalid header", bytes.Repeat([]byte{'x'}, 512), tar.ErrHeader},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var source bytes.Buffer
			gw := gzip.NewWriter(&source)
			_, err := gw.Write(tt.data)
			require.NoError(t, err)
			require.NoError(t, gw.Close())

			a, err := Copy(&source, io.Discard)
			require.ErrorIs(t, err, tt.err)
			require.NoError(t, a.Close())
		})
	}
}
