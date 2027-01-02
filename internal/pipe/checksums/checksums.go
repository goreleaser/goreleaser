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
	// The pipe is skipped when checksums are disabled, and a disabled pipe
	// never reads the algorithm, so a stale value there must not fail.
	if !cs.Disable && !artifact.ValidChecksumAlgorithm(cs.Algorithm) {
		return fmt.Errorf("invalid checksum algorithm: %s", cs.Algorithm)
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

func splitChecksum(ctx *context.Context) error {
	artifactList, err := buildArtifactList(ctx)
	if err != nil {
		if errors.Is(err, errNoArtifacts) {
			return nil
		}
		return err
	}

	filenames := make([]string, len(artifactList))
	for i, art := range artifactList {
		filename, err := tmpl.New(ctx).
			WithArtifact(art).
			WithExtraFields(tmpl.Fields{
				"Algorithm": ctx.Config.Checksum.Algorithm,
			}).
			Apply(ctx.Config.Checksum.NameTemplate)
		if err != nil {
			return fmt.Errorf("name template: %w", err)
		}
		filenames[i] = filename
	}

	keys := checksumKeys(artifactList, filenames)
	for i, art := range artifactList {
		filename := filenames[i]
		filepath := filepath.Join(ctx.Config.Dist, filename)
		if err := writeOne(ctx, *art, filepath, os.O_EXCL); err != nil {
			if errors.Is(err, os.ErrExist) {
				return fmt.Errorf("checksum path %q already exists, check checksum.name_template: %w", filepath, err)
			}
			return fmt.Errorf("%s: %w", art.Path, err)
		}
		ctx.Artifacts.Add(&artifact.Artifact{
			Type: artifact.Checksum,
			Path: filepath,
			Name: filename,
			Extra: map[string]any{
				artifact.ExtraChecksumOf: keys[i],
				artifact.ExtraRefresh: func() error {
					log.WithField("file", filename).Debug("refreshing checksums")
					return writeOne(ctx, *art, filepath, os.O_TRUNC)
				},
			},
		})
	}
	return nil
}

// checksumKeys returns the ExtraChecksumOf key of each split checksum: the
// artifact name if it is unique, else the checksum file name (also unique).
// A file name that matches another artifact's name gets a numeric suffix, so
// every digest keeps its own key.
func checksumKeys(arts []*artifact.Artifact, filenames []string) []string {
	count := map[string]int{}
	for _, art := range arts {
		count[art.Name]++
	}
	keys := make([]string, len(arts))
	used := map[string]bool{}
	var clashes []int
	for i, art := range arts {
		switch {
		case count[art.Name] == 1:
			keys[i] = art.Name
		case count[filenames[i]] == 1:
			clashes = append(clashes, i)
			continue
		default:
			keys[i] = filenames[i]
		}
		used[keys[i]] = true
	}
	// sorted, so the suffixes don't depend on the artifact order
	slices.SortFunc(clashes, func(a, b int) int {
		return cmp.Compare(filenames[a], filenames[b])
	})
	for _, i := range clashes {
		key := filenames[i]
		for n := 2; used[key]; n++ {
			key = fmt.Sprintf("%s-%d", filenames[i], n)
		}
		keys[i] = key
		used[key] = true
	}
	return keys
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

func writeOne(ctx *context.Context, art artifact.Artifact, path string, flags int) error {
	check, err := art.Checksum(ctx.Config.Checksum.Algorithm)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|flags, 0o644)
	if err != nil {
		return err
	}
	_, err = file.WriteString(check)
	return errors.Join(err, file.Close())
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
