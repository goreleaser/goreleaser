// Package archive provides tar.gz and zip archiving
package archive

import (
	"fmt"
	"io"
	"os"

	"github.com/goreleaser/goreleaser/v2/pkg/archive/gzip"
	"github.com/goreleaser/goreleaser/v2/pkg/archive/tar"
	"github.com/goreleaser/goreleaser/v2/pkg/archive/targz"
	"github.com/goreleaser/goreleaser/v2/pkg/archive/tarxz"
	"github.com/goreleaser/goreleaser/v2/pkg/archive/tarzst"
	"github.com/goreleaser/goreleaser/v2/pkg/archive/xz"
	"github.com/goreleaser/goreleaser/v2/pkg/archive/zip"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
)

// Archive represents a compression archive files from disk can be written to.
type Archive interface {
	Close() error
	Add(f config.File) error
}

// New creates an archive with the given configuration.
func New(w io.Writer, format string, cfg config.Archive) (Archive, error) {
	switch format {
	case "tar.gz", "tgz":
		return targz.New(w), nil
	case "tar":
		return tar.New(w), nil
	case "gz":
		return gzip.New(w), nil
	case "tar.xz", "txz":
		return tarxz.New(w), nil
	case "tar.zst", "tzst":
		return tarzst.New(w, cfg.Zstd)
	case "zip":
		return zip.New(w), nil
	case "xz":
		return xz.New(w), nil
	}
	return nil, fmt.Errorf("invalid archive format: %s", format)
}

// Valid reports whether format is one New can create. The archive pipe also
// accepts "binary" and "none", which it handles itself.
func Valid(format string) bool {
	switch format {
	case "tar.gz", "tgz", "tar", "gz", "tar.xz", "txz", "tar.zst", "tzst", "zip", "xz":
		return true
	}
	return false
}

// Copy copies the source archive into a new one, which can be appended at.
// Source needs to be in the specified format.
func Copy(r *os.File, w io.Writer, format string) (Archive, error) {
	switch format {
	case "tar.gz", "tgz":
		return targz.Copy(r, w)
	case "tar":
		return tar.Copy(r, w)
	case "zip":
		return zip.Copy(r, w)
	}
	return nil, fmt.Errorf("invalid archive format: %s", format)
}
