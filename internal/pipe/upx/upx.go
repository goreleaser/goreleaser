// Package upx compresses binaries using upx.
package upx

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/caarlos0/log"
	"github.com/docker/go-units"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/builders/base"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/semerrgroup"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

type Pipe struct{}

func (Pipe) String() string                         { return "upx" }
func (Pipe) Skip(ctx *context.Context) bool         { return len(ctx.Config.UPXs) == 0 }
func (Pipe) Dependencies(*context.Context) []string { return []string{"upx"} }

func (Pipe) Default(ctx *context.Context) error {
	for i := range ctx.Config.UPXs {
		upx := &ctx.Config.UPXs[i]
		if upx.Binary == "" {
			upx.Binary = "upx"
		}
	}
	return nil
}

type compressJob struct {
	upx config.UPX
	bin *artifact.Artifact
}

type compressResult struct {
	preRuntime    artifact.LinuxRuntime
	packedSHA256  string
	packed        bool
	alreadyPacked bool
}

func (Pipe) Run(ctx *context.Context) error {
	g := semerrgroup.New(ctx.Parallelism)
	skips := pipe.SkipMemento{}
	var jobs []compressJob
	pathCount := make(map[string]int)

	for _, upx := range ctx.Config.UPXs {
		enabled, err := tmpl.New(ctx).Bool(upx.Enabled)
		if err != nil {
			return err
		}
		if !enabled {
			skips.Remember(pipe.Skip("upx is not enabled"))
			continue
		}
		if _, err := exec.LookPath(upx.Binary); err != nil {
			skips.Remember(pipe.Skipf("%s not found in PATH", upx.Binary))
			continue
		}
		for _, bin := range findBinaries(ctx, upx) {
			jobs = append(jobs, compressJob{upx: upx, bin: bin})
			pathCount[filepath.Clean(bin.Path)]++
		}
	}

	results := make([]compressResult, len(jobs))
	for i, job := range jobs {
		track := isTrackableLinuxBinary(job.bin) && pathCount[filepath.Clean(job.bin.Path)] == 1
		g.Go(func() error {
			res, err := compressOne(ctx, job.upx, job.bin, track)
			results[i] = res
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}

	for i, job := range jobs {
		if !isTrackableLinuxBinary(job.bin) {
			continue
		}
		if pathCount[filepath.Clean(job.bin.Path)] > 1 {
			if job.bin.LinuxExecutable != nil {
				job.bin.LinuxExecutable.HasPackedProof = false
				job.bin.LinuxExecutable.PackedSHA256 = ""
				job.bin.LinuxExecutable.PackedRuntime = artifact.LinuxRuntime{}
			}
			continue
		}
		res := results[i]
		if !res.packed && !res.alreadyPacked {
			continue
		}
		if job.bin.LinuxExecutable == nil {
			job.bin.LinuxExecutable = &artifact.LinuxExecutable{}
		}
		if res.alreadyPacked {
			job.bin.LinuxExecutable.HasPackedProof = false
			job.bin.LinuxExecutable.PackedSHA256 = ""
			job.bin.LinuxExecutable.PackedRuntime = artifact.LinuxRuntime{}
			job.bin.LinuxExecutable.OpaquePacked = true
			continue
		}
		job.bin.LinuxExecutable.HasPackedProof = true
		job.bin.LinuxExecutable.PackedSHA256 = res.packedSHA256
		job.bin.LinuxExecutable.PackedRuntime = res.preRuntime
		job.bin.LinuxExecutable.OpaquePacked = false
	}
	return skips.Evaluate()
}

func compressOne(ctx *context.Context, upx config.UPX, bin *artifact.Artifact, track bool) (compressResult, error) {
	var res compressResult
	if track {
		res.preRuntime = base.InspectLinuxRuntime(bin.Path)
	}

	sizeBefore := sizeOf(bin.Path)
	args := []string{
		"--quiet",
	}
	switch upx.Compress {
	case "best":
		args = append(args, "--best")
	case "":
	default:
		args = append(args, "-"+upx.Compress)
	}
	if upx.LZMA {
		args = append(args, "--lzma")
	}
	if upx.Brute {
		args = append(args, "--brute")
	}
	args = append(args, bin.Path)
	out, err := exec.CommandContext(ctx, upx.Binary, args...).CombinedOutput()
	if err != nil {
		for _, ke := range knownExceptions {
			if strings.Contains(string(out), ke) {
				if track && ke == "AlreadyPackedException" {
					res.alreadyPacked = true
				}
				log.WithField("binary", bin.Path).
					WithField("exception", ke).
					Warn("could not pack")
				return res, nil
			}
		}
		return compressResult{}, fmt.Errorf("could not pack %s: %w: %s", bin.Path, err, string(out))
	}

	if track {
		if digest, derr := base.FileSHA256(bin.Path); derr == nil {
			res.packedSHA256 = digest
			res.packed = true
		}
	}

	sizeAfter := sizeOf(bin.Path)

	log.
		WithField("before", units.HumanSize(float64(sizeBefore))).
		WithField("after", units.HumanSize(float64(sizeAfter))).
		WithField("ratio", fmt.Sprintf("%d%%", (sizeAfter*100)/sizeBefore)).
		WithField("binary", bin.Path).
		Info("packed")

	return res, nil
}

func isTrackableLinuxBinary(bin *artifact.Artifact) bool {
	if bin == nil || bin.Type != artifact.Binary || bin.Goos != "linux" {
		return false
	}
	switch artifact.ExtraOr(*bin, artifact.ExtraBuilder, "") {
	case "go", "node", "rust", "zig", "bun", "deno":
		return true
	default:
		return false
	}
}

var knownExceptions = []string{
	"CantPackException",
	"AlreadyPackedException",
	"NotCompressibleException",
	"UnknownExecutableFormatException",
	"IOException",
}

func findBinaries(ctx *context.Context, upx config.UPX) []*artifact.Artifact {
	filters := []artifact.Filter{
		artifact.ByTypes(
			artifact.Binary,
			artifact.UniversalBinary,
		),
		artifact.ByGooses(upx.Goos...),
		artifact.ByGoarches(upx.Goarch...),
		artifact.ByGoarms(upx.Goarm...),
		artifact.ByGoamd64s(upx.Goamd64...),
		artifact.ByIDs(upx.IDs...),
	}
	return ctx.Artifacts.Filter(artifact.And(filters...)).List()
}

func sizeOf(name string) int64 {
	st, err := os.Stat(name)
	if err != nil {
		return 0
	}
	return st.Size()
}
