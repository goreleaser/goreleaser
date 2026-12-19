// Package checksums provides a Pipe that creates .checksums files for
// each artifact.
package checksums

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/extrafiles"
	"github.com/goreleaser/goreleaser/v2/internal/semerrgroup"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

var (
	errNoArtifacts = errors.New("there are no artifacts to checksum")
	lock           sync.Mutex
)

// Pipe for checksums.
type Pipe struct{}

func (Pipe) String() string                 { return "calculating checksums" }
func (Pipe) Skip(ctx *context.Context) bool { return ctx.Config.Checksum.Disable }

// Default sets the pipe defaults.
func (Pipe) Default(ctx *context.Context) error {
	cs := &ctx.Config.Checksum
	if cs.Algorithm == "" {
		cs.Algorithm = "sha256"
	}
	if cs.NameTemplate == "" {
		if cs.Split {
			cs.NameTemplate = "{{ .ArtifactName }}.{{ .Algorithm }}"
		} else {
			cs.NameTemplate = "{{ .ProjectName }}_{{ .Version }}_checksums.txt"
		}
	}
	return nil
}

// Run the pipe.
func (Pipe) Run(ctx *context.Context) error {
	if ctx.Config.Checksum.Split {
		return splitChecksum(ctx)
	}

	return singleChecksum(ctx)
}

func splitChecksum(ctx *context.Context) (err error) {
	artifactList, err := buildArtifactList(ctx)
	if err != nil {
		if errors.Is(err, errNoArtifacts) {
			return nil
		}
		return err
	}

	// A reservation must never create a missing input, even for a later artifact.
	for _, art := range artifactList {
		if _, err := os.Stat(art.Path); err != nil {
			return err
		}
	}

	// Let the filesystem detect aliases before writing any digests.
	type destination struct {
		name string
		path string
		mode os.FileMode
	}
	outputs := make([]destination, 0, len(artifactList))
	defer func() {
		if err == nil {
			return
		}
		for _, out := range outputs {
			if removeErr := os.Remove(out.path); removeErr != nil {
				err = errors.Join(err, removeErr)
			}
		}
	}()

	for _, art := range artifactList {
		filename, err := tmpl.New(ctx).
			WithArtifact(art).
			WithExtraFields(tmpl.Fields{
				"Algorithm": ctx.Config.Checksum.Algorithm,
			}).
			Apply(ctx.Config.Checksum.NameTemplate)
		if err != nil {
			return fmt.Errorf("name template: %w", err)
		}
		path := filepath.Join(ctx.Config.Dist, filename)
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("checksum path %q already exists, check checksum.name_template: %w", path, err)
		}
		if err != nil {
			return err
		}
		mode, modeErr := prepareReservation(file)
		outputs = append(outputs, destination{name: filename, path: path, mode: mode})
		if err := errors.Join(modeErr, file.Close()); err != nil {
			return err
		}
	}

	for i, out := range outputs {
		art := artifactList[i]
		check, err := art.Checksum(ctx.Config.Checksum.Algorithm)
		if err != nil {
			return fmt.Errorf("%s: %w", art.Path, err)
		}
		file, err := os.OpenFile(out.path, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		_, writeErr := file.WriteString(check)
		var modeErr error
		if out.mode&0o200 == 0 {
			modeErr = file.Chmod(out.mode)
		}
		closeErr := file.Close()
		if err := errors.Join(writeErr, modeErr, closeErr); err != nil {
			return err
		}
	}

	for i, out := range outputs {
		art := artifactList[i]
		filename, path := out.name, out.path
		ctx.Artifacts.Add(&artifact.Artifact{
			Type: artifact.Checksum,
			Path: path,
			Name: filename,
			Extra: map[string]any{
				artifact.ExtraChecksumOf: art.Path,
				artifact.ExtraRefresh: func() error {
					log.WithField("file", filename).Debug("refreshing checksums")
					return refreshOne(ctx, *art, path)
				},
			},
		})
	}
	return nil
}

// A restrictive umask can prevent reopening a reservation for writing.
// Return the original permissions so the writer can restore them.
func prepareReservation(file *os.File) (os.FileMode, error) {
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	mode := info.Mode().Perm()
	if mode&0o200 == 0 {
		return mode, file.Chmod(mode | 0o200)
	}
	return mode, nil
}

func singleChecksum(ctx *context.Context) error {
	filename, err := tmpl.New(ctx).Apply(ctx.Config.Checksum.NameTemplate)
	if err != nil {
		return err
	}
	filepath := filepath.Join(ctx.Config.Dist, filename)
	if err := refreshAll(ctx, filepath); err != nil {
		if errors.Is(err, errNoArtifacts) {
			return nil
		}
		return err
	}
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.Checksum,
		Path: filepath,
		Name: filename,
		Extra: map[string]any{
			artifact.ExtraRefresh: func() error {
				log.WithField("file", filename).Debug("refreshing checksums")
				return refreshAll(ctx, filepath)
			},
		},
	})
	return nil
}

func refreshOne(ctx *context.Context, art artifact.Artifact, path string) error {
	check, err := art.Checksum(ctx.Config.Checksum.Algorithm)
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(check), 0o644)
}

func refreshAll(ctx *context.Context, filepath string) error {
	lock.Lock()
	defer lock.Unlock()

	artifactList, err := buildArtifactList(ctx)
	if err != nil {
		return err
	}

	g := semerrgroup.New(ctx.Parallelism)
	sumLines := make([]string, len(artifactList))
	for i, artifact := range artifactList {
		g.Go(func() error {
			sumLine, err := checksums(ctx.Config.Checksum.Algorithm, artifact)
			if err != nil {
				return err
			}
			sumLines[i] = sumLine
			return nil
		})
	}

	err = g.Wait()
	if err != nil {
		return err
	}

	file, err := os.OpenFile(
		filepath,
		os.O_APPEND|os.O_WRONLY|os.O_CREATE|os.O_TRUNC,
		0o644,
	)
	if err != nil {
		return err
	}
	defer file.Close()

	// sort to ensure the signature is deterministic downstream
	slices.SortFunc(sumLines, func(a, b string) int {
		// sort by the filename of a checksum line ("{checksum}  {filename}\n")
		_, nameA, okA := strings.Cut(a, "  ")
		_, nameB, okB := strings.Cut(b, "  ")
		if !okA {
			nameA = a
		}
		if !okB {
			nameB = b
		}
		return cmp.Compare(nameA, nameB)
	})
	_, err = file.WriteString(strings.Join(sumLines, ""))
	return err
}

func buildArtifactList(ctx *context.Context) ([]*artifact.Artifact, error) {
	filter := artifact.And(
		artifact.ByTypes(artifact.ReleaseUploadableTypes()...),
		artifact.Not(artifact.ByTypes(artifact.Checksum, artifact.Signature, artifact.Certificate)),
		artifact.ByIDs(ctx.Config.Checksum.IDs...),
	)
	artifactList := ctx.Artifacts.Filter(filter).List()

	extraFiles, err := extrafiles.Find(ctx, ctx.Config.Checksum.ExtraFiles)
	if err != nil {
		return nil, err
	}

	for name, path := range extraFiles {
		artifactList = append(artifactList, &artifact.Artifact{
			Name: name,
			Path: path,
			Type: artifact.UploadableFile,
		})
	}

	if len(artifactList) == 0 {
		return nil, errNoArtifacts
	}
	return artifactList, nil
}

func checksums(algorithm string, a *artifact.Artifact) (string, error) {
	log.WithField("file", a.Name).Debug("checksumming")
	sha, err := a.Checksum(algorithm)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("%v  %v\n", sha, a.Name), nil
}
