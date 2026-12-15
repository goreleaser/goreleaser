package bottle

import (
	"archive/tar"
	"compress/gzip"
	"debug/macho"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"time"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/commitauthor"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

const (
	extraConfig = "HomebrewBottleConfig"
	extraTag    = "BottleTag"

	// defaultMacOS matches the oldest macOS supported by current Go
	// toolchains. Homebrew pours a bottle on its tagged release and newer.
	defaultMacOS = "monterey"

	// baselineGoarm64 is Go's default GOARM64. Bottle tags carry no CPU
	// feature level, so Homebrew pours an arm64 bottle on any ARM64 CPU:
	// only a baseline binary is safe to put in one.
	baselineGoarm64 = "v8.0"
)

// ErrNoBinaries happens when no darwin/linux binaries match a config.
var ErrNoBinaries = errors.New("no darwin or linux binaries found")

// Archive builds bottles out of the release binaries. It runs before
// checksums, so bottles are checksummed, signed and uploaded like any other
// release artifact.
type Archive struct{}

func (Archive) String() string { return "homebrew bottles" }

func (Archive) Skip(ctx *context.Context) bool {
	return skips.Any(ctx, skips.Homebrew) || len(ctx.Config.HomebrewBottles) == 0
}

func (Archive) Default(ctx *context.Context) error {
	for i := range ctx.Config.HomebrewBottles {
		cfg := &ctx.Config.HomebrewBottles[i]
		cfg.CommitAuthor = commitauthor.Default(cfg.CommitAuthor)
		if cfg.CommitMessageTemplate == "" {
			cfg.CommitMessageTemplate = "Brew formula update for {{ .ProjectName }} version {{ .Tag }}"
		}
		if cfg.Name == "" {
			cfg.Name = ctx.Config.ProjectName
		}
		if cfg.Directory == "" {
			cfg.Directory = "Formula"
		}
		if cfg.Goamd64 == "" {
			cfg.Goamd64 = "v1"
		}
		if cfg.Bottles.MacOS == "" {
			cfg.Bottles.MacOS = defaultMacOS
		}
	}
	return nil
}

func (Archive) Run(ctx *context.Context) error {
	for i := range ctx.Config.HomebrewBottles {
		cfg := &ctx.Config.HomebrewBottles[i]
		name, err := tmpl.New(ctx).Apply(cfg.Name)
		if err != nil {
			return err
		}
		cfg.Name = name
		if err := buildBottles(ctx, *cfg); err != nil {
			return err
		}
	}
	return nil
}

// binaries returns the binaries of cfg grouped by bottle tag.
func binaries(ctx *context.Context, cfg config.HomebrewBottle) (map[string][]*artifact.Artifact, error) {
	filters := []artifact.Filter{
		artifact.ByTypes(artifact.Binary, artifact.UniversalBinary),
		artifact.Or(artifact.ByGoos("darwin"), artifact.ByGoos("linux")),
		artifact.Or(
			artifact.And(artifact.ByGoarch("amd64"), artifact.ByGoamd64(cfg.Goamd64)),
			artifact.And(artifact.ByGoarch("arm64"), byGoarm64(baselineGoarm64)),
			artifact.ByGoarch("all"),
		),
		artifact.OnlyReplacingUnibins,
	}
	if len(cfg.IDs) > 0 {
		filters = append(filters, artifact.ByIDs(cfg.IDs...))
	}

	byTag := map[string][]*artifact.Artifact{}
	for _, art := range ctx.Artifacts.Filter(artifact.And(filters...)).List() {
		tags := tagsFor(art.Goos, art.Goarch, cfg.Bottles.MacOS)
		if art.Type == artifact.UniversalBinary {
			var err error
			if tags, err = universalTags(art.Path, cfg.Bottles.MacOS); err != nil {
				return nil, err
			}
		}
		for _, tag := range tags {
			byTag[tag] = append(byTag[tag], art)
		}
	}
	if len(byTag) == 0 {
		return nil, ErrNoBinaries
	}
	return byTag, nil
}

// byGoarm64 filters by GOARM64, treating missing metadata as the baseline.
func byGoarm64(s string) artifact.Filter {
	return func(a *artifact.Artifact) bool {
		return s == a.Goarm64 || (a.Goarm64 == "" && s == baselineGoarm64)
	}
}

// tagsFor maps a GOOS/GOARCH pair to Homebrew bottle tags. A universal
// binary (darwin/all) is tagged by universalTags instead.
func tagsFor(goos, goarch, macos string) []string {
	switch goos + "/" + goarch {
	case "darwin/arm64":
		return []string{"arm64_" + macos}
	case "darwin/amd64":
		return []string{macos}
	case "linux/arm64":
		return []string{"arm64_linux"}
	case "linux/amd64":
		return []string{"x86_64_linux"}
	}
	return nil
}

// universalTags returns the macOS bottle tags for the slices a universal
// binary actually holds, read from its fat header. The artifact says only
// darwin/all, whatever went into it: a universal binary built from an
// arm64-only build has no Intel slice, and Homebrew on Intel would pour it.
func universalTags(path, macos string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var hdr [2]uint32
	if err := binary.Read(f, binary.BigEndian, &hdr); err != nil || hdr[0] != macho.MagicFat {
		return nil, fmt.Errorf("%s is not a universal binary", path)
	}
	var tags []string
	for range hdr[1] {
		// cputype, cpusubtype, offset, size, align
		var arch [5]uint32
		if err := binary.Read(f, binary.BigEndian, &arch); err != nil {
			return nil, fmt.Errorf("%s: could not read fat header: %w", path, err)
		}
		switch macho.Cpu(arch[0]) {
		case macho.CpuArm64:
			tags = append(tags, "arm64_"+macos)
		case macho.CpuAmd64:
			tags = append(tags, macos)
		}
	}
	slices.Sort(tags)
	return slices.Compact(tags), nil
}

// bottleFilename is the asset name Homebrew downloads from a non-GitHub
// Packages root_url: "<name>-<version>.<tag>.bottle.tar.gz".
func bottleFilename(name, version, tag string) string {
	return fmt.Sprintf("%s-%s.%s.bottle.tar.gz", name, version, tag)
}

func buildBottles(ctx *context.Context, cfg config.HomebrewBottle) error {
	byTag, err := binaries(ctx, cfg)
	if err != nil {
		return err
	}

	files := make([]config.HomebrewBottleFile, 0, len(cfg.Bottles.Files))
	for _, f := range cfg.Bottles.Files {
		src, err := tmpl.New(ctx).Apply(f.Src)
		if err != nil {
			return err
		}
		files = append(files, config.HomebrewBottleFile{Src: src, Dst: f.Dst})
	}

	dir := filepath.Join(ctx.Config.Dist, "homebrew_bottles")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	for _, tag := range slices.Sorted(maps.Keys(byTag)) {
		filename := bottleFilename(cfg.Name, ctx.Version, tag)
		dst := filepath.Join(dir, filename)
		log.WithField("bottle", dst).Info("creating")
		if err := writeBottle(dst, cfg.Name, ctx.Version, ctx.Git.CommitDate, byTag[tag], files); err != nil {
			return fmt.Errorf("could not create %s: %w", filename, err)
		}
		ctx.Artifacts.Add(&artifact.Artifact{
			Type: artifact.HomebrewBottle,
			Name: filename,
			Path: dst,
			Extra: map[string]any{
				artifact.ExtraID: cfg.Name,
				extraTag:         tag,
				extraConfig:      cfg,
			},
		})
	}
	return nil
}

// writeBottle writes a bottle tarball laid out as Homebrew expects:
// <name>/<version>/bin/<binary>, plus any extra files under the keg.
func writeBottle(dst, name, version string, mtime time.Time, bins []*artifact.Artifact, files []config.HomebrewBottleFile) (err error) {
	keg := path.Join(name, version)

	type entry struct{ src, dst string }
	var entries []entry
	for _, bin := range bins {
		entries = append(entries, entry{bin.Path, path.Join(keg, "bin", bin.Name)})
	}
	for _, file := range files {
		entries = append(entries, entry{file.Src, path.Join(keg, path.Clean(file.Dst))})
	}
	paths := map[string]string{}
	for _, e := range entries {
		if other, ok := paths[e.dst]; ok {
			return fmt.Errorf("%s and %s would both be installed at %s", other, e.src, e.dst)
		}
		paths[e.dst] = e.src
	}

	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()

	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)

	seen := map[string]bool{}
	for _, e := range entries {
		for d := path.Dir(e.dst); d != "." && !seen[d]; d = path.Dir(d) {
			seen[d] = true
		}
	}
	for _, d := range slices.Sorted(maps.Keys(seen)) {
		if err := tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeDir,
			Name:     d + "/",
			Mode:     0o755,
			ModTime:  mtime,
		}); err != nil {
			return err
		}
	}
	for _, e := range entries {
		if err := addFile(tw, e.src, e.dst, mtime); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gw.Close()
}

func addFile(tw *tar.Writer, src, dst string, mtime time.Time) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	mode := int64(0o644)
	if info.Mode()&0o111 != 0 || path.Base(path.Dir(dst)) == "bin" {
		mode = 0o755
	}
	if err := tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     dst,
		Mode:     mode,
		Size:     info.Size(),
		ModTime:  mtime,
	}); err != nil {
		return err
	}
	_, err = io.Copy(tw, in)
	return err
}
