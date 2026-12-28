// Package targz implements the Archive interface providing tar.gz archiving
// and compression.
package targz

import (
	"io"
	"runtime"

	"github.com/goreleaser/goreleaser/v2/pkg/archive/tar"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	gzip "github.com/klauspost/pgzip"
)

const (
	// Changing the block size changes the resulting archive bytes.
	blockSize = 1 << 20
	// Archives are already created in parallel, and each block in flight holds
	// its own buffers and compressor, so this bounds memory usage.
	maxBlocks = 4
)

// Archive as tar.gz.
type Archive struct {
	gw *gzip.Writer
	tw *tar.Archive
}

// New tar.gz archive.
func New(target io.Writer) Archive {
	gw := newWriter(target)
	tw := tar.New(gw)
	return Archive{
		gw: gw,
		tw: &tw,
	}
}

func newWriter(target io.Writer) *gzip.Writer {
	// the errors will be nil since the compression level, block size, and
	// number of blocks are valid
	gw, _ := gzip.NewWriterLevel(target, gzip.BestCompression)
	_ = gw.SetConcurrency(blockSize, min(maxBlocks, runtime.GOMAXPROCS(0)))
	return gw
}

// Copy creates a new tar.gz with the contents of the given tar.gz.
func Copy(source io.Reader, target io.Writer) (Archive, error) {
	gw := newWriter(target)
	srcgz, err := gzip.NewReader(source)
	if err != nil {
		return Archive{}, err
	}
	defer srcgz.Close()
	tw, err := tar.Copy(srcgz, gw)
	a := Archive{
		gw: gw,
		tw: &tw,
	}
	if err != nil {
		_ = a.Close()
	}
	return a, err
}

// Close all closeables.
func (a Archive) Close() error {
	twErr := a.tw.Close()
	// always close the gzip writer, otherwise its goroutine leaks.
	gwErr := a.gw.Close()
	if twErr != nil {
		return twErr
	}
	return gwErr
}

// Add file to the archive.
func (a Archive) Add(f config.File) error {
	return a.tw.Add(f)
}
