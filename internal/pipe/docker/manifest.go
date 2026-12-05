package docker

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/agnivade/levenshtein"
	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/deprecate"
	"github.com/goreleaser/goreleaser/v2/internal/ids"
	"github.com/goreleaser/goreleaser/v2/internal/logext"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/retryx"
	"github.com/goreleaser/goreleaser/v2/internal/semerrgroup"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/summary"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

// ManifestPipe is an implementation for the docker manifest feature,
// allowing to publish multi-arch docker images.
//
// Deprecated: use docker v2.
type ManifestPipe struct{}

func (ManifestPipe) String() string { return "docker manifests" }

func (ManifestPipe) Skip(ctx *context.Context) bool {
	return len(ctx.Config.DockerManifests) == 0 || skips.Any(ctx, skips.Docker)
}

func (ManifestPipe) Dependencies(ctx *context.Context) []string {
	var cmds []string
	for _, s := range ctx.Config.DockerManifests {
		switch s.Use {
		case useDocker, useBuildx:
			cmds = append(cmds, "docker")
			// TODO: check buildx
		}
	}
	return cmds
}

// Default sets the pipe defaults.
func (ManifestPipe) Default(ctx *context.Context) error {
	var warnOnce sync.Once
	ids := ids.New("docker_manifests")
	for i := range ctx.Config.DockerManifests {
		// TODO: properly deprecate this.
		warnOnce.Do(func() {
			log.Warn(
				logext.Keyword("dockers") +
					logext.Warning(" and ") +
					logext.Keyword("docker_manifests") +
					logext.Warning(" are being phased out and will eventually be replaced by ") +
					logext.Keyword("dockers_v2") +
					logext.Warning(", check ") +
					logext.URL("https://goreleaser.com/deprecations#dockers") +
					logext.Warning(" for more info"),
			)
		})
		manifest := &ctx.Config.DockerManifests[i]
		if manifest.ID != "" {
			ids.Inc(manifest.ID)
		}
		if manifest.Use == "" {
			manifest.Use = useDocker
		}

		if manifest.Retry.Attempts > 0 ||
			manifest.Retry.MaxDelay > 0 ||
			manifest.Retry.Delay > 0 {
			deprecate.Notice(ctx, "docker_manifests.retry")
		}
		manifest.Retry.Attempts = cmp.Or(manifest.Retry.Attempts, ctx.Config.Retry.Attempts)
		manifest.Retry.Delay = cmp.Or(manifest.Retry.Delay, ctx.Config.Retry.Delay)
		manifest.Retry.MaxDelay = cmp.Or(manifest.Retry.MaxDelay, ctx.Config.Retry.MaxDelay)

		if err := validateManifester(manifest.Use); err != nil {
			return err
		}
	}
	return ids.Validate()
}

// Publish the docker manifests.
func (ManifestPipe) Publish(ctx *context.Context) error {
	g := semerrgroup.NewSkipAware(semerrgroup.New(1))
	for _, manifest := range ctx.Config.DockerManifests {
		g.Go(func() error {
			skip, err := tmpl.New(ctx).Apply(manifest.SkipPush)
			if err != nil {
				return err
			}
			if strings.TrimSpace(skip) == "true" {
				return pipe.Skip("docker_manifest.skip_push is set")
			}

			if strings.TrimSpace(skip) == "auto" && ctx.Semver.Prerelease != "" {
				return pipe.Skip("prerelease detected with 'auto' push, skipping docker manifest")
			}

			name, err := manifestName(ctx, manifest)
			if err != nil {
				return err
			}

			images, err := manifestImages(ctx, manifest)
			if err != nil {
				return err
			}

			manifester := manifesters[manifest.Use]
			if err := retryx.Do(
				ctx,
				manifest.Retry,
				func() error {
					log.WithField("manifest", name).
						WithField("images", images).
						Info("creating manifest")
					return manifester.Create(ctx, name, images, manifest.CreateFlags)
				},
				isRetriableManifestCreate,
			); err != nil {
				return err
			}
			art := &artifact.Artifact{
				Type:  artifact.DockerManifest,
				Name:  name,
				Path:  name,
				Extra: map[string]any{},
			}
			if manifest.ID != "" {
				art.Extra[artifact.ExtraID] = manifest.ID
			}

			digest, err := retryx.DoWithData(
				ctx,
				manifest.Retry,
				func() (string, error) {
					log.WithField("manifest", name).Info("pushing manifest")
					return manifester.Push(ctx, name, manifest.PushFlags)
				},
				isRetriablePush,
			)
			if err != nil {
				return err
			}

			log.WithField("image", name).
				WithField("digest", digest).
				Info("artifact pushed")
			summary.Appendf("Pushed Docker manifest `%s`", name)

			art.Extra[artifact.ExtraDigest] = digest
			ctx.Artifacts.Add(art)
			return nil
		})
	}
	return g.Wait()
}

func validateManifester(use string) error {
	if _, ok := manifesters[use]; ok {
		return nil
	}
	return fmt.Errorf("docker manifest: invalid use: %s, valid options are %v", use, slices.Sorted(maps.Keys(manifesters)))
}

func manifestName(ctx *context.Context, manifest config.DockerManifest) (string, error) {
	name, err := tmpl.New(ctx).Apply(manifest.NameTemplate)
	if err != nil {
		return name, err
	}
	if strings.TrimSpace(name) == "" {
		return name, pipe.Skip("manifest name is empty")
	}
	return name, nil
}

func manifestImages(ctx *context.Context, manifest config.DockerManifest) ([]string, error) {
	artifacts := ctx.Artifacts.Filter(artifact.ByType(artifact.DockerImage)).List()
	imgs := make([]string, 0, len(manifest.ImageTemplates))
	for _, img := range manifest.ImageTemplates {
		str, err := tmpl.New(ctx).Apply(img)
		if err != nil {
			return []string{}, err
		}

		if str != "" {
			imgs = append(imgs, withDigest(str, artifacts))
		}
	}
	if strings.TrimSpace(strings.Join(imgs, "")) == "" {
		return imgs, pipe.Skip("manifest has no images")
	}
	return imgs, nil
}

func withDigest(name string, images []*artifact.Artifact) string {
	for _, art := range images {
		if art.Name == name {
			if digest := artifact.ExtraOr(*art, artifact.ExtraDigest, ""); digest != "" {
				return name + "@" + digest
			}
			log.Warnf("unknown digest for %q, using insecure mode", name)
			return name
		}
	}

	suggestion := ""
	suggestionDistance := math.MaxInt
	for _, img := range images {
		if d := levenshtein.ComputeDistance(name, img.Name); d < suggestionDistance {
			suggestion = img.Name
			suggestionDistance = d
		}
	}

	log.Warnf("could not find %q, did you mean %q?", name, suggestion)
	return name
}

func isRetriableManifestCreate(err error) bool {
	if e, ok := errors.AsType[cmdError](err); ok {
		return e.retriableManifest
	}
	return strings.Contains(err.Error(), "manifest verification failed for digest")
}
