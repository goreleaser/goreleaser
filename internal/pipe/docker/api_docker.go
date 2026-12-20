package docker

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/goreleaser/goreleaser/v2/internal/redact"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

func init() {
	registerManifester(useDocker, dockerManifester{})

	registerImager(useDocker, dockerImager{})
	registerImager(useBuildx, dockerImager{
		buildx: true,
	})
}

type dockerManifester struct{}

func (m dockerManifester) Create(ctx *context.Context, manifest string, images, flags []string) error {
	_ = runCommand(ctx, ".", "docker", "manifest", "rm", manifest)

	args := []string{"manifest", "create", manifest}
	args = append(args, images...)
	args = append(args, flags...)

	if err := runCommand(ctx, ".", "docker", args...); err != nil {
		env := slices.Concat(os.Environ(), ctx.Env.Strings())
		return fmt.Errorf("failed to create %s: %w", redact.String(manifest, env), err)
	}
	return nil
}

func (m dockerManifester) Push(ctx *context.Context, manifest string, flags []string) (string, error) {
	args := []string{"manifest", "push", manifest}
	args = append(args, flags...)
	env := slices.Concat(os.Environ(), ctx.Env.Strings())
	bts, err := runCommandWithOutput(ctx, ".", "docker", args...)
	if err != nil {
		return "", fmt.Errorf("failed to push %s: %w", redact.String(manifest, env), err)
	}
	digest := dockerDigestPattern.FindString(string(bts))
	if digest == "" {
		return "", fmt.Errorf("failed to find docker digest in docker push output: %s", redact.String(string(bts), env))
	}
	return digest, nil
}

type dockerImager struct {
	buildx bool
}

var dockerDigestPattern = regexp.MustCompile("sha256:[a-z0-9]{64}")

func (i dockerImager) Push(ctx *context.Context, image string, flags []string) (string, error) {
	args := append([]string{"push"}, flags...)
	args = append(args, image)
	env := slices.Concat(os.Environ(), ctx.Env.Strings())
	bts, err := runCommandWithOutput(ctx, ".", "docker", args...)
	if err != nil {
		return "", fmt.Errorf("failed to push %s: %w", redact.String(image, env), err)
	}
	digest := dockerDigestPattern.FindString(string(bts))
	if digest == "" {
		return "", fmt.Errorf("failed to find docker digest in docker push output: %s", redact.String(string(bts), env))
	}
	return digest, nil
}

func (i dockerImager) Build(ctx *context.Context, root string, images, flags []string) error {
	if err := runCommand(ctx, root, "docker", i.buildCommand(images, flags)...); err != nil {
		env := slices.Concat(os.Environ(), ctx.Env.Strings())
		return fmt.Errorf("failed to build %s: %w", redact.String(images[0], env), err)
	}
	return nil
}

func (i dockerImager) buildCommand(images, flags []string) []string {
	base := []string{"build", "."}
	if i.buildx {
		base = []string{"buildx", "build", ".", "--load"}
	}
	for _, image := range images {
		base = append(base, "-t", image)
	}
	base = append(base, ensureProvenanceAndSBOM(flags)...)
	return base
}

var dockerSupportsProvenanceFlags = sync.OnceValue(func() bool {
	out, _ := exec.Command("docker", "build", "--help").CombinedOutput() //nolint:gosec
	return strings.Contains(string(out), "--provenance") && strings.Contains(string(out), "--sbom")
})

func ensureProvenanceAndSBOM(flags []string) []string {
	if !dockerSupportsProvenanceFlags() {
		return flags
	}
	if !containsFlag(flags, "--provenance") {
		flags = append(flags, "--provenance=false")
	}
	if !containsFlag(flags, "--sbom") {
		flags = append(flags, "--sbom=false")
	}
	return flags
}

func containsFlag(flags []string, flag string) bool {
	return slices.ContainsFunc(flags, func(s string) bool {
		return strings.Contains(s, flag)
	})
}
