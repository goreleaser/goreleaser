package sign

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caarlos0/log"
	"github.com/stretchr/testify/assert"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/gio"
	"github.com/goreleaser/goreleaser/v2/internal/git"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/checksums"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/stretchr/testify/require"
)

var (
	originKeyring = "testdata/gnupg"
	keyring       string
)

const (
	user             = "nopass"
	passwordUser     = "password"
	passwordUserTmpl = "{{ .Env.GPG_PASSWORD }}"
	fakeGPGKeyID     = "23E7505E"
	// gpg cannot write a certificate, so the cases that ask for one use a
	// wrapper that calls gpg and writes the certificate itself.
	gpgAndCertificate = "testdata/gpg-and-certificate.sh"
)

func TestMain(m *testing.M) {
	if os.Getenv("GORELEASER_SIGN_TEST_HELPER") == "1" {
		os.Exit(runSignTestHelper())
	}

	keyring = filepath.Join(os.TempDir(), fmt.Sprintf("gorel_gpg_test.%d", rand.Int()))
	fmt.Println("copying", originKeyring, "to", keyring)
	if err := gio.Copy(originKeyring, keyring); err != nil {
		fmt.Printf("failed to copy %s to %s: %s", originKeyring, keyring, err)
		os.Exit(1)
	}

	m.Run()
	_ = os.RemoveAll(keyring)
}

func TestDescription(t *testing.T) {
	require.NotEmpty(t, Pipe{}.String())
}

func TestSignDefault(t *testing.T) {
	_ = testlib.Mktmp(t)
	testlib.GitInit(t)

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Signs: []config.Sign{{}},
	})

	setGpg(t, ctx, "") // force empty gpg.program

	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, "gpg", ctx.Config.Signs[0].Cmd)
	require.Equal(t, "${artifact}.sig", ctx.Config.Signs[0].Signature)
	require.Equal(t, []string{"--output", "$signature", "--detach-sig", "$artifact"}, ctx.Config.Signs[0].Args)
	require.Equal(t, "none", ctx.Config.Signs[0].Artifacts)
}

func TestDefaultGpgFromGitConfig(t *testing.T) {
	_ = testlib.Mktmp(t)
	testlib.GitInit(t)

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Signs: []config.Sign{{}},
	})

	setGpg(t, ctx, "not-really-gpg")

	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, "not-really-gpg", ctx.Config.Signs[0].Cmd)
}

func TestSignDisabled(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{Signs: []config.Sign{{Artifacts: "none"}}})
	err := Pipe{}.Run(ctx)
	require.EqualError(t, err, "artifact signing is disabled")
}

func TestSignDisabledDoesNotStopOthers(t *testing.T) {
	dist := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dist, "artifact1"), []byte("foo"), 0o644))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		Signs: []config.Sign{
			{ID: "disabled", Artifacts: "none"},
			{ID: "enabled", Artifacts: "all", Cmd: "false"},
		},
	})
	ctx.Parallelism = 1
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "artifact1",
		Path: filepath.Join(dist, "artifact1"),
		Type: artifact.UploadableArchive,
	})

	require.NoError(t, Pipe{}.Default(ctx))
	err := Pipe{}.Run(ctx)
	require.ErrorContains(t, err, "exit status 1")
}

func TestSignInvalidArtifacts(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{Signs: []config.Sign{{Artifacts: "foo"}}})
	err := Pipe{}.Run(ctx)
	require.EqualError(t, err, "invalid list of artifacts to sign: foo")
}

func TestSignArtifacts(t *testing.T) {
	testlib.SkipIfWindows(t, "tries to use /usr/bin/gpg-agent")
	stdin := passwordUser
	tmplStdin := passwordUserTmpl
	tests := []struct {
		desc             string
		ctx              *context.Context
		signaturePaths   []string
		signatureNames   []string
		certificateNames []string
		expectedErrMsg   string
		expectedErrIs    error
		expectedErrAs    any
		user             string
	}{
		{
			desc:          "sign cmd not found",
			expectedErrIs: exec.ErrNotFound,
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "all",
						Cmd:       "not-a-valid-cmd",
					},
				},
			}),
		},
		{
			desc:           "sign errors",
			expectedErrMsg: "exit status 1",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "all",
						Cmd:       "false",
					},
				},
			}),
		},
		{
			desc:          "invalid certificate template",
			expectedErrAs: &tmpl.Error{},
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts:   "all",
						Cmd:         "exit",
						Certificate: "{{ .blah }}",
					},
				},
			}),
		},
		{
			desc:          "invalid signature template",
			expectedErrAs: &tmpl.Error{},
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "all",
						Cmd:       "exit",
						Signature: "{{ .blah }}",
					},
				},
			}),
		},
		{
			desc:          "invalid args template",
			expectedErrAs: &tmpl.Error{},
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "all",
						Cmd:       "exit",
						Args:      []string{"${FOO}-{{ .foo }{{}}{"},
					},
				},
				Env: []string{
					"FOO=BAR",
				},
			}),
		},
		{
			desc:          "invalid env template",
			expectedErrAs: &tmpl.Error{},
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "all",
						Cmd:       "exit",
						Env:       []string{"A={{ .blah }}"},
					},
				},
			}),
		},
		{
			desc: "sign all artifacts",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "all",
					},
				},
			}),

			signaturePaths: []string{"artifact1.sig", "artifact2.sig", "artifact3.sig", "checksum.sig", "checksum2.sig", "linux_amd64/artifact4.sig", "artifact5.tar.gz.sig", "artifact5.tar.gz.sbom.sig", "package1.deb.sig"},
			signatureNames: []string{"artifact1.sig", "artifact2.sig", "artifact3_1.0.0_linux_amd64.sig", "checksum.sig", "checksum2.sig", "artifact4_1.0.0_linux_amd64.sig", "artifact5.tar.gz.sig", "artifact5.tar.gz.sbom.sig", "package1.deb.sig"},
		},
		{
			desc: "sign archives",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "archive",
					},
				},
			}),

			signaturePaths: []string{"artifact1.sig", "artifact2.sig"},
			signatureNames: []string{"artifact1.sig", "artifact2.sig"},
		},
		{
			desc: "sign packages",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "package",
					},
				},
			}),

			signaturePaths: []string{"package1.deb.sig"},
			signatureNames: []string{"package1.deb.sig"},
		},
		{
			desc: "sign binaries",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "binary",
					},
				},
			}),

			signaturePaths: []string{"artifact3.sig", "linux_amd64/artifact4.sig"},
			signatureNames: []string{"artifact3_1.0.0_linux_amd64.sig", "artifact4_1.0.0_linux_amd64.sig"},
		},
		{
			desc: "multiple sign configs",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Env: []string{
					"GPG_KEY_ID=" + fakeGPGKeyID,
				},
				Signs: []config.Sign{
					{
						ID:        "s1",
						Artifacts: "checksum",
					},
					{
						ID:        "s2",
						Artifacts: "archive",
						Signature: "${artifact}.{{ .Env.GPG_KEY_ID }}.sig",
					},
				},
			}),

			signaturePaths: []string{
				"artifact1." + fakeGPGKeyID + ".sig",
				"artifact2." + fakeGPGKeyID + ".sig",
				"checksum.sig",
				"checksum2.sig",
			},
			signatureNames: []string{
				"artifact1." + fakeGPGKeyID + ".sig",
				"artifact2." + fakeGPGKeyID + ".sig",
				"checksum.sig",
				"checksum2.sig",
			},
		},
		{
			desc: "sign filtered artifacts",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "all",
						IDs:       []string{"foo"},
					},
				},
			}),

			signaturePaths: []string{"artifact1.sig", "artifact3.sig", "checksum.sig", "checksum2.sig", "artifact5.tar.gz.sig", "package1.deb.sig"},
			signatureNames: []string{"artifact1.sig", "artifact3_1.0.0_linux_amd64.sig", "checksum.sig", "checksum2.sig", "artifact5.tar.gz.sig", "package1.deb.sig"},
		},
		{
			desc: "sign only checksums",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "checksum",
					},
				},
			}),

			signaturePaths: []string{"checksum.sig", "checksum2.sig"},
			signatureNames: []string{"checksum.sig", "checksum2.sig"},
		},
		{
			desc: "sign only filtered checksums",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "checksum",
						IDs:       []string{"foo"},
					},
				},
			}),

			signaturePaths: []string{"checksum.sig", "checksum2.sig"},
			signatureNames: []string{"checksum.sig", "checksum2.sig"},
		},
		{
			desc: "sign only source",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "source",
					},
				},
			}),

			signaturePaths: []string{"artifact5.tar.gz.sig"},
			signatureNames: []string{"artifact5.tar.gz.sig"},
		},
		{
			desc: "sign only source filter by id",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "source",
						IDs:       []string{"should-not-be-used"},
					},
				},
			}),

			signaturePaths: []string{"artifact5.tar.gz.sig"},
			signatureNames: []string{"artifact5.tar.gz.sig"},
		},
		{
			desc: "sign only sbom",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "sbom",
					},
				},
			}),

			signaturePaths: []string{"artifact5.tar.gz.sbom.sig"},
			signatureNames: []string{"artifact5.tar.gz.sbom.sig"},
		},
		{
			desc: "sign all artifacts with env",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "all",
						Args: []string{
							"-u",
							"${TEST_USER}",
							"--output",
							"${signature}",
							"--detach-sign",
							"${artifact}",
						},
					},
				},
				Env: []string{
					fmt.Sprintf("TEST_USER=%s", user),
				},
			}),

			signaturePaths: []string{"artifact1.sig", "artifact2.sig", "artifact3.sig", "checksum.sig", "checksum2.sig", "linux_amd64/artifact4.sig", "artifact5.tar.gz.sig", "artifact5.tar.gz.sbom.sig", "package1.deb.sig"},
			signatureNames: []string{"artifact1.sig", "artifact2.sig", "artifact3_1.0.0_linux_amd64.sig", "checksum.sig", "checksum2.sig", "artifact4_1.0.0_linux_amd64.sig", "artifact5.tar.gz.sig", "artifact5.tar.gz.sbom.sig", "package1.deb.sig"},
		},
		{
			desc: "sign all artifacts with template",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "all",
						Args: []string{
							"-u",
							"{{ .Env.SOME_TEST_USER }}",
							"--output",
							"${signature}",
							"--detach-sign",
							"${artifact}",
						},
					},
				},
				Env: []string{
					fmt.Sprintf("SOME_TEST_USER=%s", user),
				},
			}),

			signaturePaths: []string{"artifact1.sig", "artifact2.sig", "artifact3.sig", "checksum.sig", "checksum2.sig", "linux_amd64/artifact4.sig", "artifact5.tar.gz.sig", "artifact5.tar.gz.sbom.sig", "package1.deb.sig"},
			signatureNames: []string{"artifact1.sig", "artifact2.sig", "artifact3_1.0.0_linux_amd64.sig", "checksum.sig", "checksum2.sig", "artifact4_1.0.0_linux_amd64.sig", "artifact5.tar.gz.sig", "artifact5.tar.gz.sbom.sig", "package1.deb.sig"},
		},
		{
			desc: "sign binaries with password from stdin",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "binary",
						Args: []string{
							"-u",
							passwordUser,
							"--batch",
							"--pinentry-mode",
							"loopback",
							"--passphrase-fd",
							"0",
							"--output",
							"${signature}",
							"--detach-sign",
							"${artifact}",
						},
						Stdin: &stdin,
					},
				},
			}),

			signaturePaths: []string{"artifact3.sig", "linux_amd64/artifact4.sig"},
			signatureNames: []string{"artifact3_1.0.0_linux_amd64.sig", "artifact4_1.0.0_linux_amd64.sig"},
			user:           passwordUser,
		},
		{
			desc: "sign binaries with password from templated stdin",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Env: []string{"GPG_PASSWORD=" + stdin},
				Signs: []config.Sign{
					{
						Artifacts: "binary",
						Args: []string{
							"-u",
							passwordUser,
							"--batch",
							"--pinentry-mode",
							"loopback",
							"--passphrase-fd",
							"0",
							"--output",
							"${signature}",
							"--detach-sign",
							"${artifact}",
						},
						Stdin: &tmplStdin,
					},
				},
			}),

			signaturePaths: []string{"artifact3.sig", "linux_amd64/artifact4.sig"},
			signatureNames: []string{"artifact3_1.0.0_linux_amd64.sig", "artifact4_1.0.0_linux_amd64.sig"},
			user:           passwordUser,
		},
		{
			desc: "sign binaries with password from stdin_file",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "binary",
						Args: []string{
							"-u",
							passwordUser,
							"--batch",
							"--pinentry-mode",
							"loopback",
							"--passphrase-fd",
							"0",
							"--output",
							"${signature}",
							"--detach-sign",
							"${artifact}",
						},
						StdinFile: filepath.Join(keyring, passwordUser),
					},
				},
			}),

			signaturePaths: []string{"artifact3.sig", "linux_amd64/artifact4.sig"},
			signatureNames: []string{"artifact3_1.0.0_linux_amd64.sig", "artifact4_1.0.0_linux_amd64.sig"},
			user:           passwordUser,
		},
		{
			desc: "missing stdin_file",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "all",
						Args: []string{
							"--batch",
							"--pinentry-mode",
							"loopback",
							"--passphrase-fd",
							"0",
						},
						StdinFile: "/tmp/non-existing-file",
					},
				},
			}),

			expectedErrIs: os.ErrNotExist,
		},
		{
			desc: "sign creating certificate",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Cmd:         gpgAndCertificate,
						Certificate: "${artifact}.pem",
						Artifacts:   "checksum",
					},
				},
			}),

			signaturePaths:   []string{"checksum.sig", "checksum2.sig"},
			signatureNames:   []string{"checksum.sig", "checksum2.sig"},
			certificateNames: []string{"checksum.pem", "checksum2.pem"},
		},
		{
			desc: "sign all artifacts with env and certificate",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Cmd:         gpgAndCertificate,
						Env:         []string{"NOT_HONK=honk", "HONK={{ .Env.NOT_HONK }}"},
						Certificate: `{{ trimsuffix (trimsuffix .Env.artifact ".tar.gz") ".deb" }}_${HONK}.pem`,
						Artifacts:   "all",
					},
				},
			}),

			signaturePaths:   []string{"artifact1.sig", "artifact2.sig", "artifact3.sig", "checksum.sig", "checksum2.sig", "linux_amd64/artifact4.sig", "artifact5.tar.gz.sig", "artifact5.tar.gz.sbom.sig", "package1.deb.sig"},
			signatureNames:   []string{"artifact1.sig", "artifact2.sig", "artifact3_1.0.0_linux_amd64.sig", "checksum.sig", "checksum2.sig", "artifact4_1.0.0_linux_amd64.sig", "artifact5.tar.gz.sig", "artifact5.tar.gz.sbom.sig", "package1.deb.sig"},
			certificateNames: []string{"artifact1_honk.pem", "artifact2_honk.pem", "artifact3_1.0.0_linux_amd64_honk.pem", "checksum_honk.pem", "checksum2_honk.pem", "artifact4_1.0.0_linux_amd64_honk.pem", "artifact5_honk.pem", "artifact5.tar.gz.sbom_honk.pem", "package1_honk.pem"},
		},
		{
			desc: "sign with templated output true",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "all",
						Output:    "true",
					},
				},
			}),

			signaturePaths: []string{"artifact1.sig", "artifact2.sig", "artifact3.sig", "checksum.sig", "checksum2.sig", "linux_amd64/artifact4.sig", "artifact5.tar.gz.sig", "artifact5.tar.gz.sbom.sig", "package1.deb.sig"},
			signatureNames: []string{"artifact1.sig", "artifact2.sig", "artifact3_1.0.0_linux_amd64.sig", "checksum.sig", "checksum2.sig", "artifact4_1.0.0_linux_amd64.sig", "artifact5.tar.gz.sig", "artifact5.tar.gz.sbom.sig", "package1.deb.sig"},
		},
		{
			desc: "sign with templated output false",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "all",
						Output:    "false",
					},
				},
			}),

			signaturePaths: []string{"artifact1.sig", "artifact2.sig", "artifact3.sig", "checksum.sig", "checksum2.sig", "linux_amd64/artifact4.sig", "artifact5.tar.gz.sig", "artifact5.tar.gz.sbom.sig", "package1.deb.sig"},
			signatureNames: []string{"artifact1.sig", "artifact2.sig", "artifact3_1.0.0_linux_amd64.sig", "checksum.sig", "checksum2.sig", "artifact4_1.0.0_linux_amd64.sig", "artifact5.tar.gz.sig", "artifact5.tar.gz.sbom.sig", "package1.deb.sig"},
		},
		{
			desc:          "sign with invalid output template",
			expectedErrAs: &tmpl.Error{},
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Signs: []config.Sign{
					{
						Artifacts: "all",
						Output:    "{{ .blah }}",
					},
				},
			}),
		},
	}

	for _, test := range tests {
		if test.user == "" {
			test.user = user
		}

		t.Run(test.desc, func(t *testing.T) {
			testlib.CheckPath(t, "gpg")
			testSign(
				t,
				test.ctx,
				test.certificateNames,
				test.signaturePaths,
				test.signatureNames,
				test.user,
				test.expectedErrMsg,
				test.expectedErrIs,
				test.expectedErrAs,
			)
		})
	}
}

func TestSignRedactsSecrets(t *testing.T) {
	const secret = "sign-secret-token-123456"
	dir := t.TempDir()
	artPath := filepath.Join(dir, "artifact.bin")
	require.NoError(t, os.WriteFile(artPath, []byte("bin"), 0o644))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dir,
		Env:  []string{"SIGN_API_TOKEN=" + secret},
	})

	var logs bytes.Buffer
	previous := log.Log
	log.Log = log.New(&logs)
	log.SetLevel(log.DebugLevel)
	t.Cleanup(func() { log.Log = previous })

	_, err := signone(ctx, config.Sign{
		Cmd:       "missing-signer-" + secret,
		Args:      []string{"--token=" + secret},
		Signature: "${artifact}.sig",
	}, &artifact.Artifact{
		Name: "artifact.bin",
		Path: artPath,
	})
	require.Error(t, err)
	require.NotContains(t, err.Error(), secret)
	require.Contains(t, err.Error(), "$SIGN_API_TOKEN")
	require.NotContains(t, logs.String(), secret)
	require.Contains(t, logs.String(), "$SIGN_API_TOKEN")
}

func testSign(
	tb testing.TB,
	ctx *context.Context,
	certificateNames, signaturePaths, signatureNames []string,
	user, expectedErrMsg string,
	expectedErrIs error,
	expectedErrAs any,
) {
	tb.Helper()
	tmpdir := tb.TempDir()

	ctx.Config.Dist = tmpdir

	// create some fake artifacts
	artifacts := []string{"artifact1", "artifact2", "artifact3", "checksum", "checksum2", "package1.deb"}
	require.NoError(tb, os.Mkdir(filepath.Join(tmpdir, "linux_amd64"), os.ModePerm))
	for _, f := range artifacts {
		file := filepath.Join(tmpdir, f)
		require.NoError(tb, os.WriteFile(file, []byte("foo"), 0o644))
	}
	require.NoError(tb, os.WriteFile(filepath.Join(tmpdir, "linux_amd64", "artifact4"), []byte("foo"), 0o644))
	artifacts = append(artifacts, "linux_amd64/artifact4")
	require.NoError(tb, os.WriteFile(filepath.Join(tmpdir, "artifact5.tar.gz"), []byte("foo"), 0o644))
	artifacts = append(artifacts, "artifact5.tar.gz")
	require.NoError(tb, os.WriteFile(filepath.Join(tmpdir, "artifact5.tar.gz.sbom"), []byte("sbom(foo)"), 0o644))
	artifacts = append(artifacts, "artifact5.tar.gz.sbom")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "artifact1",
		Path: filepath.Join(tmpdir, "artifact1"),
		Type: artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID: "foo",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "artifact2",
		Path: filepath.Join(tmpdir, "artifact2"),
		Type: artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID: "foo3",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "artifact3_1.0.0_linux_amd64",
		Path: filepath.Join(tmpdir, "artifact3"),
		Type: artifact.UploadableBinary,
		Extra: map[string]any{
			artifact.ExtraID: "foo",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "checksum",
		Path: filepath.Join(tmpdir, "checksum"),
		Type: artifact.Checksum,
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "checksum2",
		Path: filepath.Join(tmpdir, "checksum2"),
		Type: artifact.Checksum,
		Extra: map[string]any{
			"Refresh": func() error {
				file := filepath.Join(tmpdir, "checksum2")
				return os.WriteFile(file, []byte("foo"), 0o644)
			},
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "artifact4_1.0.0_linux_amd64",
		Path: filepath.Join(tmpdir, "linux_amd64", "artifact4"),
		Type: artifact.UploadableBinary,
		Extra: map[string]any{
			artifact.ExtraID: "foo3",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "artifact5.tar.gz",
		Path: filepath.Join(tmpdir, "artifact5.tar.gz"),
		Type: artifact.UploadableSourceArchive,
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "artifact5.tar.gz.sbom",
		Path: filepath.Join(tmpdir, "artifact5.tar.gz.sbom"),
		Type: artifact.SBOM,
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "package1.deb",
		Path: filepath.Join(tmpdir, "package1.deb"),
		Type: artifact.LinuxPackage,
		Extra: map[string]any{
			artifact.ExtraID: "foo",
		},
	})

	// configure the pipeline
	// make sure we are using the test keyring
	for i := range ctx.Config.Signs {
		if ctx.Config.Signs[i].Cmd == "" {
			ctx.Config.Signs[i].Cmd = "gpg"
		}
	}
	require.NoError(tb, Pipe{}.Default(ctx))
	for i := range ctx.Config.Signs {
		ctx.Config.Signs[i].Args = append(
			[]string{"--homedir", keyring},
			ctx.Config.Signs[i].Args...,
		)
	}

	err := Pipe{}.Run(ctx)

	// run the pipeline
	if expectedErrMsg != "" {
		require.ErrorContains(tb, err, expectedErrMsg)
		return
	}

	if expectedErrIs != nil {
		require.ErrorIs(tb, err, expectedErrIs)
		return
	}

	if expectedErrAs != nil {
		require.ErrorAs(tb, err, expectedErrAs)
		return
	}

	require.NoError(tb, err)

	// ensure all artifacts have an ID
	for _, arti := range ctx.Artifacts.Filter(
		artifact.Or(
			artifact.ByType(artifact.Signature),
			artifact.ByType(artifact.Certificate),
		),
	).List() {
		require.NotEmptyf(tb, arti.ID(), ".Extra.ID on %s", arti.Path)
	}

	certificates := ctx.Artifacts.Filter(artifact.ByType(artifact.Certificate)).List()
	certNames := []string{}
	for _, cert := range certificates {
		certNames = append(certNames, cert.Name)
		require.True(tb, strings.HasPrefix(cert.Path, ctx.Config.Dist))
	}

	assert.ElementsMatch(tb, certificateNames, certNames)

	// verify that only the artifacts and the signatures are in the dist dir
	gotFiles := []string{}

	require.NoError(
		tb, filepath.Walk(tmpdir,
			func(path string, info os.FileInfo, err error) error {
				if err != nil {
					return err
				}
				if info.IsDir() {
					return nil
				}
				relPath, err := filepath.Rel(tmpdir, path)
				if err != nil {
					return err
				}
				gotFiles = append(gotFiles, relPath)
				return nil
			}),
	)

	wantFiles := append(artifacts, signaturePaths...)
	for _, cert := range certificates {
		rel, err := filepath.Rel(tmpdir, cert.Path)
		require.NoError(tb, err)
		wantFiles = append(wantFiles, rel)
	}
	require.ElementsMatch(tb, wantFiles, gotFiles)

	// verify the signatures
	for _, sig := range signaturePaths {
		verifySignature(tb, ctx, sig, user)
	}

	var signArtifacts []string
	for _, sig := range ctx.Artifacts.Filter(artifact.ByType(artifact.Signature)).List() {
		signArtifacts = append(signArtifacts, sig.Name)
	}
	// check signature is an artifact
	require.ElementsMatch(tb, signArtifacts, signatureNames)
}

func verifySignature(tb testing.TB, ctx *context.Context, sig string, user string) {
	tb.Helper()
	artifact := strings.TrimSuffix(sig, filepath.Ext(sig))
	artifact = strings.TrimSuffix(artifact, "."+fakeGPGKeyID)

	// verify signature was made with key for user 'nopass'
	cmd := exec.CommandContext(tb.Context(), "gpg", "--homedir", keyring, "--verify", filepath.Join(ctx.Config.Dist, sig), filepath.Join(ctx.Config.Dist, artifact))
	out, err := cmd.CombinedOutput()
	require.NoError(tb, err, string(out))

	// check if the signature matches the user we expect to do this properly we
	// might need to have either separate keyrings or export the key from the
	// keyring before we do the verification. For now we punt and look in the
	// output.
	if !bytes.Contains(out, []byte(user)) {
		tb.Fatalf("%s: signature is not from %s: %s", sig, user, string(out))
	}
}

func TestSeveralSignsWithTheSameID(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Signs: []config.Sign{
			{
				ID: "a",
			},
			{
				ID: "a",
			},
		},
	})

	require.EqualError(t, Pipe{}.Default(ctx), "found 2 signs with the ID 'a', please fix your config")
}

func TestSkip(t *testing.T) {
	t.Run("skip", func(t *testing.T) {
		require.True(t, Pipe{}.Skip(testctx.Wrap(t.Context())))
	})

	t.Run("skip sign", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context(), testctx.Skip(skips.Sign))
		require.True(t, Pipe{}.Skip(ctx))
	})

	t.Run("dont skip", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Signs: []config.Sign{
				{},
			},
		})

		require.False(t, Pipe{}.Skip(ctx))
	})
}

func TestDependencies(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Signs: []config.Sign{
			{Cmd: "cosign"},
			{Cmd: "gpg2"},
		},
	})

	require.Equal(t, []string{"cosign", "gpg2"}, Pipe{}.Dependencies(ctx))
}

func TestSignerWroteNothing(t *testing.T) {
	// TODO(v3): this should fail, and the artifact should not be recorded.
	sign := func(tb testing.TB, dist string, cfg config.Sign) (*context.Context, string) {
		tb.Helper()
		require.NoError(tb, os.WriteFile(filepath.Join(dist, "checksums.txt"), []byte("foo"), 0o644))
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist:  dist,
			Signs: []config.Sign{cfg},
		})
		ctx.Artifacts.Add(&artifact.Artifact{
			Name: "checksums.txt",
			Path: filepath.Join(dist, "checksums.txt"),
			Type: artifact.Checksum,
		})
		require.NoError(tb, Pipe{}.Default(ctx))

		var logs bytes.Buffer
		log.Log = log.New(&logs)
		tb.Cleanup(func() { log.Log = log.New(os.Stderr) })

		require.NoError(tb, Pipe{}.Run(ctx))
		return ctx, logs.String()
	}

	t.Run("signature", func(t *testing.T) {
		dist := t.TempDir()
		cmd, args := shell("echo ${signature}")
		ctx, logs := sign(t, dist, config.Sign{
			Artifacts: "checksum",
			Cmd:       cmd,
			Args:      args,
		})
		// the artifact path is slashed by Artifacts.Add, and the signature
		// name is templated from it.
		require.Contains(t, logs, "the signer did not write "+filepath.ToSlash(filepath.Join(dist, "checksums.txt.sig")))
		require.Contains(t, logs, "this will be an error in v3")
		require.Len(t, ctx.Artifacts.Filter(artifact.ByType(artifact.Signature)).List(), 1)
	})

	t.Run("certificate", func(t *testing.T) {
		dist := t.TempDir()
		cmd, args := shell("echo signed > ${signature}")
		_, logs := sign(t, dist, config.Sign{
			Artifacts:   "checksum",
			Cmd:         cmd,
			Args:        args,
			Certificate: "${artifact}.pem",
		})
		require.Contains(t, logs, "the signer did not write "+filepath.ToSlash(filepath.Join(dist, "checksums.txt.pem")))
		require.NotContains(t, logs, "the signer did not write "+filepath.ToSlash(filepath.Join(dist, "checksums.txt.sig")))
	})

	t.Run("signs in place", func(t *testing.T) {
		dist := t.TempDir()
		cmd, args := shell("echo signed >> ${artifact}")
		_, logs := sign(t, dist, config.Sign{
			Artifacts: "checksum",
			Cmd:       cmd,
			Args:      args,
		})
		// it warns, but signing in place must keep working until v3.
		require.Contains(t, logs, "the signer did not write")
	})
}

func TestSignAllExcludesSignaturesAndCertificates(t *testing.T) {
	tmpdir := t.TempDir()

	cmd, args := shell("echo signed > ${signature}")
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: tmpdir,
		Signs: []config.Sign{
			{
				Cmd:       cmd,
				Args:      args,
				Artifacts: "all",
				Signature: "${artifact}.newsig",
			},
		},
	})

	require.NoError(t, os.WriteFile(filepath.Join(tmpdir, "archive.tar.gz"), []byte("foo"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(tmpdir, "checksums.txt"), []byte("foo"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(tmpdir, "checksums.txt.sig"), []byte("foo"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(tmpdir, "checksums.txt.pem"), []byte("foo"), 0o644))

	ctx.Artifacts.Add(&artifact.Artifact{
		Name:  "archive.tar.gz",
		Path:  filepath.Join(tmpdir, "archive.tar.gz"),
		Type:  artifact.UploadableArchive,
		Extra: map[string]any{artifact.ExtraID: "default"},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "checksums.txt",
		Path: filepath.Join(tmpdir, "checksums.txt"),
		Type: artifact.Checksum,
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:  "checksums.txt.sig",
		Path:  filepath.Join(tmpdir, "checksums.txt.sig"),
		Type:  artifact.Signature,
		Extra: map[string]any{artifact.ExtraID: "default"},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:  "checksums.txt.pem",
		Path:  filepath.Join(tmpdir, "checksums.txt.pem"),
		Type:  artifact.Certificate,
		Extra: map[string]any{artifact.ExtraID: "default"},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Run(ctx))

	// Collect only newly-created signatures (identified by the ".newsig"
	// suffix configured above).
	var signed []string
	for _, a := range ctx.Artifacts.Filter(artifact.ByType(artifact.Signature)).List() {
		if strings.HasSuffix(a.Name, ".newsig") {
			signed = append(signed, a.Name)
		}
	}

	// Only the archive and checksum should be signed.  Pre-existing
	// signatures and certificates must be excluded — this is the fix for
	// #6508: signing .sig/.pem files causes checksums.txt to include its
	// own signature, breaking verification.
	require.ElementsMatch(t, []string{
		"archive.tar.gz.newsig",
		"checksums.txt.newsig",
	}, signed)
}

func TestTemplateEnvS(t *testing.T) {
	ctx := testctx.Wrap(t.Context(), testctx.WithEnv(map[string]string{
		"KEY_ID": "abc123",
		"FOO":    "ctx",
	}))

	got, err := templateEnvS(ctx, []string{
		"SIGN_KEY={{ .Env.KEY_ID }}",
		"FOO=sign",
		"BAR={{ .Env.SIGN_KEY }}-{{ .Env.FOO }}",
	})
	require.NoError(t, err)
	require.Equal(t, []string{
		"SIGN_KEY=abc123",
		"FOO=sign",
		"BAR=abc123-sign",
	}, got)
	require.Equal(t, "ctx", ctx.Env["FOO"])
}

func TestSignRedactsMultilineStdinTemplateError(t *testing.T) {
	tmpdir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tmpdir, "checksums.txt"), []byte("foo"), 0o644))

	secret := "line1\nline2"
	stdin := "${SIGN_PRIVATE_KEY} {{ .Invalid }}"
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: tmpdir,
		Signs: []config.Sign{
			{
				Artifacts: "checksum",
				Cmd:       "true",
				Stdin:     &stdin,
			},
		},
	}, testctx.WithEnv(map[string]string{
		"SIGN_PRIVATE_KEY": secret,
	}))
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "checksums.txt",
		Path: filepath.Join(tmpdir, "checksums.txt"),
		Type: artifact.Checksum,
	})
	require.NoError(t, Pipe{}.Default(ctx))

	err := Pipe{}.Run(ctx)
	require.Error(t, err)
	testlib.RequireTemplateError(t, err)
	require.NotContains(t, err.Error(), secret)
	require.NotContains(t, err.Error(), `line1\nline2`)
	require.Contains(t, err.Error(), "$SIGN_PRIVATE_KEY")
}

func setGpg(tb testing.TB, ctx *context.Context, p string) {
	tb.Helper()
	_, err := git.Run(ctx, "config", "--local", "--add", "gpg.program", p)
	require.NoError(tb, err)
}

// shell returns the cmd and args to run the given script line, handling
// windows.
func shell(script string) (string, []string) {
	if testlib.IsWindows() {
		return "cmd.exe", []string{"/c", script}
	}
	return "sh", []string{"-c", script}
}

// copyFile returns the cmd and args to copy src to dst, handling windows.
func copyFile(src, dst string) (string, []string) {
	if testlib.IsWindows() {
		return "cmd.exe", []string{"/c", "copy " + src + " " + dst}
	}
	return "cp", []string{src, dst}
}

// ls lists the names in dir, for failure messages.
func ls(tb testing.TB, dir string) []string {
	tb.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{err.Error()}
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func runSignTestHelper() int {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "expected artifact and signature args")
		return 1
	}
	artPath := os.Args[1]
	sigPath := os.Args[2]
	callback := os.Getenv("SIGN_HELPER_CALLBACK")

	notify := func(action string) error {
		if callback == "" {
			return nil
		}
		resp, err := http.Get(callback + "/" + action)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s returned %s", action, resp.Status)
		}
		return nil
	}

	if err := notify("enter"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() {
		_ = notify("leave")
	}()

	payload := "ok"
	if expect := os.Getenv("SIGN_HELPER_EXPECT_CONTENT"); expect != "" {
		bts, err := os.ReadFile(artPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if string(bts) != expect {
			fmt.Fprintf(os.Stderr, "unexpected content %q, want %q\n", string(bts), expect)
			return 1
		}
		payload = string(bts)
	} else if os.Getenv("SIGN_HELPER_READ_CONTENT") == "1" {
		bts, err := os.ReadFile(artPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if len(bts) == 0 {
			fmt.Fprintf(os.Stderr, "empty artifact content for %s\n", artPath)
			return 1
		}
		payload = string(bts)
	}

	if sigPath != "" {
		if err := os.WriteFile(sigPath, []byte("signed:"+payload), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return 0
}

type signTracker struct {
	mu           sync.Mutex
	inFlight     int
	maxInFlight  int
	entered      int
	barrierCount int
	hold         time.Duration
	signalCh     chan struct{}
	signalClosed bool
	stopCh       chan struct{}
}

func newSignTracker(tb testing.TB, hold time.Duration, barrierCount int) (*signTracker, string) {
	tb.Helper()
	tr := &signTracker{
		barrierCount: barrierCount,
		hold:         hold,
		signalCh:     make(chan struct{}),
		stopCh:       make(chan struct{}),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/enter":
			if !tr.enter(r.Context().Done()) {
				http.Error(w, "timed out waiting for concurrent signer", http.StatusRequestTimeout)
				return
			}
		case "/leave":
			tr.leave()
		}
		w.WriteHeader(http.StatusOK)
	}))
	tb.Cleanup(srv.Close)
	tb.Cleanup(func() { close(tr.stopCh) })
	return tr, srv.URL
}

func (tr *signTracker) enter(done <-chan struct{}) bool {
	tr.mu.Lock()
	tr.inFlight++
	tr.maxInFlight = max(tr.maxInFlight, tr.inFlight)
	tr.entered++
	shouldSignal := (tr.barrierCount > 0 && tr.entered >= tr.barrierCount) ||
		(tr.barrierCount == 0 && tr.inFlight > 1)
	if shouldSignal && !tr.signalClosed {
		tr.signalClosed = true
		close(tr.signalCh)
	}
	tr.mu.Unlock()

	select {
	case <-tr.signalCh:
		return true
	case <-done:
		tr.leave()
		return false
	case <-tr.stopCh:
		tr.leave()
		return false
	case <-time.After(tr.hold):
		if tr.barrierCount > 0 {
			tr.leave()
			return false
		}
		return true
	}
}

func (tr *signTracker) leave() {
	tr.mu.Lock()
	tr.inFlight--
	tr.mu.Unlock()
}

func (tr *signTracker) stats() (entered, maxInFlight int) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.entered, tr.maxInFlight
}

func TestArtifactLockKey(t *testing.T) {
	cwd, err := os.Getwd()
	require.NoError(t, err)

	t.Run("normalizes equivalent filesystem paths", func(t *testing.T) {
		want := artifactLockKey(&artifact.Artifact{
			Name: "checksums.txt",
			Path: filepath.Join(cwd, "dist", "checksums.txt"),
			Type: artifact.UploadableArchive,
		})
		for _, p := range []string{
			"dist/checksums.txt",
			"./dist/checksums.txt",
			"dist/./checksums.txt",
		} {
			got := artifactLockKey(&artifact.Artifact{
				Name: "checksums.txt",
				Path: p,
				Type: artifact.UploadableArchive,
			})
			require.Equal(t, want, got)
		}
		if testlib.IsWindows() {
			for _, p := range []string{
				"DIST/Checksums.TXT",
				`dist\checksums.txt`,
			} {
				got := artifactLockKey(&artifact.Artifact{
					Name: "checksums.txt",
					Path: p,
					Type: artifact.UploadableArchive,
				})
				require.Equal(t, want, got)
			}
		}
	})

	t.Run("falls back to name when path is empty", func(t *testing.T) {
		got := artifactLockKey(&artifact.Artifact{
			Name: "fallback-name",
			Type: artifact.UploadableArchive,
		})
		require.Equal(t, "fallback-name", got)
	})

	t.Run("keeps docker image refs verbatim", func(t *testing.T) {
		const ref = "ghcr.io/example/app:1.0.0"
		for _, typ := range []artifact.Type{
			artifact.DockerImage,
			artifact.DockerManifest,
			artifact.DockerImageV2,
		} {
			require.Equal(t, ref, artifactLockKey(&artifact.Artifact{
				Name: ref,
				Path: ref,
				Type: typ,
			}))
		}
	})
}

func TestSignArtifactHoldsLockWhileSigning(t *testing.T) {
	var locker pathLocker
	art := &artifact.Artifact{Name: "foo", Path: "foo", Type: artifact.Binary}
	mu := locker.pathMutex(artifactLockKey(art))

	t.Cleanup(func() { signOne = signone })
	signOne = func(*context.Context, config.Sign, *artifact.Artifact) ([]*artifact.Artifact, error) {
		require.False(t, mu.TryLock(), "artifact lock must be held while signing")
		return nil, nil
	}

	_, err := signArtifact(testctx.Wrap(t.Context()), config.Sign{}, art, &locker)
	require.NoError(t, err)
	require.True(t, mu.TryLock(), "artifact lock must be released after signing")
}

func TestSignConcurrency(t *testing.T) {
	helperBin, err := os.Executable()
	require.NoError(t, err)

	helperEnv := func(callback, expect string) []string {
		env := []string{"GORELEASER_SIGN_TEST_HELPER=1"}
		if callback != "" {
			env = append(env, "SIGN_HELPER_CALLBACK="+callback)
		}
		if expect != "" {
			env = append(env, "SIGN_HELPER_EXPECT_CONTENT="+expect)
		}
		return env
	}

	t.Run("overlapping signs serialize refresh and signing", func(t *testing.T) {
		const payload = "checksum-v1\n"
		dist := t.TempDir()
		checksumPath := filepath.Join(dist, "checksums.txt")
		// Seed stale content so signing fails unless pre-sign Refresh ran first.
		require.NoError(t, os.WriteFile(checksumPath, []byte("stale\n"), 0o644))

		tr, callback := newSignTracker(t, 100*time.Millisecond, 0)
		env := helperEnv(callback, payload)

		var refreshes atomic.Int32
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Signs: []config.Sign{
				{
					ID:        "s1",
					Artifacts: "checksum",
					Signature: "${artifact}.s1.sig",
					Cmd:       helperBin,
					Args:      []string{"$artifact", "$signature"},
					Env:       env,
				},
				{
					ID:        "s2",
					Artifacts: "checksum",
					Signature: "${artifact}.s2.sig",
					Cmd:       helperBin,
					Args:      []string{"$artifact", "$signature"},
					Env:       env,
				},
			},
		})
		ctx.Parallelism = 2
		ctx.Artifacts.Add(&artifact.Artifact{
			Name: "checksums.txt",
			Path: checksumPath,
			Type: artifact.Checksum,
			Extra: map[string]any{
				artifact.ExtraRefresh: func() error {
					// Simulate checksums.go opening the file with O_TRUNC
					// before writing the refreshed checksums back out.
					if err := os.WriteFile(checksumPath, nil, 0o644); err != nil {
						return err
					}
					if refreshes.Add(1) <= 2 && tr.enter(ctx.Done()) {
						defer tr.leave()
					}
					return os.WriteFile(checksumPath, []byte(payload), 0o644)
				},
			},
		})

		require.NoError(t, Pipe{}.Default(ctx))
		require.NoError(t, Pipe{}.Run(ctx))

		entered, maxInFlight := tr.stats()
		require.Equal(t, 4, entered)
		require.Equal(t, 1, maxInFlight)
		require.Equal(t, int32(3), refreshes.Load())

		for _, suffix := range []string{".s1.sig", ".s2.sig"} {
			got, err := os.ReadFile(checksumPath + suffix)
			require.NoError(t, err)
			require.Equal(t, "signed:"+payload, string(got))
		}
	})

	t.Run("disjoint artifacts still run concurrently", func(t *testing.T) {
		dist := t.TempDir()
		for _, name := range []string{"a1.tar.gz", "a2.tar.gz"} {
			require.NoError(t, os.WriteFile(filepath.Join(dist, name), []byte(name), 0o644))
		}

		tr, callback := newSignTracker(t, 10*time.Second, 2)
		env := helperEnv(callback, "")

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Signs: []config.Sign{
				{
					ID:        "s1",
					IDs:       []string{"a1"},
					Artifacts: "archive",
					Signature: "${artifact}.sig",
					Cmd:       helperBin,
					Args:      []string{"$artifact", "$signature"},
					Env:       env,
				},
				{
					ID:        "s2",
					IDs:       []string{"a2"},
					Artifacts: "archive",
					Signature: "${artifact}.sig",
					Cmd:       helperBin,
					Args:      []string{"$artifact", "$signature"},
					Env:       env,
				},
			},
		})
		ctx.Parallelism = 2
		ctx.Artifacts.Add(&artifact.Artifact{
			Name:  "a1.tar.gz",
			Path:  filepath.Join(dist, "a1.tar.gz"),
			Type:  artifact.UploadableArchive,
			Extra: map[string]any{artifact.ExtraID: "a1"},
		})
		ctx.Artifacts.Add(&artifact.Artifact{
			Name:  "a2.tar.gz",
			Path:  filepath.Join(dist, "a2.tar.gz"),
			Type:  artifact.UploadableArchive,
			Extra: map[string]any{artifact.ExtraID: "a2"},
		})

		require.NoError(t, Pipe{}.Default(ctx))
		require.NoError(t, Pipe{}.Run(ctx))

		entered, maxInFlight := tr.stats()
		require.Equal(t, 2, entered)
		require.Equal(t, 2, maxInFlight)
	})

	t.Run("checksum refresh excludes concurrent non-checksum signing", func(t *testing.T) {
		const checksumPayload = "checksum-v1\n"
		dist := t.TempDir()
		checksumPath := filepath.Join(dist, "checksums.txt")
		archivePath := filepath.Join(dist, "a1.tar.gz")
		require.NoError(t, os.WriteFile(checksumPath, []byte("stale\n"), 0o644))
		require.NoError(t, os.WriteFile(archivePath, []byte("archive-data"), 0o644))

		tr, callback := newSignTracker(t, 100*time.Millisecond, 0)
		var refreshes atomic.Int32

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Signs: []config.Sign{
				{
					ID:        "checksum",
					Artifacts: "checksum",
					Signature: "${artifact}.sig",
					Cmd:       helperBin,
					Args:      []string{"$artifact", "$signature"},
					Env:       helperEnv("", checksumPayload),
				},
				{
					ID:        "archive",
					IDs:       []string{"a1"},
					Artifacts: "archive",
					Signature: "${artifact}.sig",
					Cmd:       helperBin,
					Args:      []string{"$artifact", "$signature"},
					Env:       helperEnv(callback, "archive-data"),
				},
			},
		})
		ctx.Parallelism = 2
		ctx.Artifacts.Add(&artifact.Artifact{
			Name:  "a1.tar.gz",
			Path:  archivePath,
			Type:  artifact.UploadableArchive,
			Extra: map[string]any{artifact.ExtraID: "a1"},
		})
		ctx.Artifacts.Add(&artifact.Artifact{
			Name: "checksums.txt",
			Path: checksumPath,
			Type: artifact.Checksum,
			Extra: map[string]any{
				artifact.ExtraRefresh: func() error {
					if refreshes.Add(1) == 1 && tr.enter(ctx.Done()) {
						defer tr.leave()
					}
					return os.WriteFile(checksumPath, []byte(checksumPayload), 0o644)
				},
			},
		})

		require.NoError(t, Pipe{}.Default(ctx))
		require.NoError(t, Pipe{}.Run(ctx))

		entered, maxInFlight := tr.stats()
		require.Equal(t, 2, entered)
		require.Equal(t, 1, maxInFlight)
		require.Equal(t, int32(2), refreshes.Load())
		require.FileExists(t, checksumPath+".sig")
		require.FileExists(t, archivePath+".sig")
	})

	t.Run("real checksum pipe refresh does not race with concurrent signers", func(t *testing.T) {
		for _, split := range []bool{false, true} {
			name := "single"
			if split {
				name = "split"
			}
			t.Run(name, func(t *testing.T) {
				dist := t.TempDir()
				for _, f := range []string{"a1.tar.gz", "a2.tar.gz"} {
					require.NoError(t, os.WriteFile(filepath.Join(dist, f), []byte("data-"+f), 0o644))
				}

				env := append(helperEnv("", ""), "SIGN_HELPER_READ_CONTENT=1")
				ctx := testctx.WrapWithCfg(t.Context(), config.Project{
					ProjectName: "proj",
					Dist:        dist,
					Checksum:    config.Checksum{Split: split},
					Signs: []config.Sign{
						{
							ID:        "checksum",
							Artifacts: "checksum",
							Signature: "${artifact}.cs.sig",
							Cmd:       helperBin,
							Args:      []string{"$artifact", "$signature"},
							Env:       env,
						},
						{
							ID:        "archive",
							IDs:       []string{"a1", "a2"},
							Artifacts: "archive",
							Signature: "${artifact}.ar.sig",
							Cmd:       helperBin,
							Args:      []string{"$artifact", "$signature"},
							Env:       env,
						},
						{
							ID:        "all",
							Artifacts: "all",
							Signature: "${artifact}.all.sig",
							Cmd:       helperBin,
							Args:      []string{"$artifact", "$signature"},
							Env:       env,
						},
					},
				}, testctx.WithVersion("1.0.0"))
				ctx.Parallelism = 4
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:  "a1.tar.gz",
					Path:  filepath.Join(dist, "a1.tar.gz"),
					Type:  artifact.UploadableArchive,
					Extra: map[string]any{artifact.ExtraID: "a1"},
				})
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:  "a2.tar.gz",
					Path:  filepath.Join(dist, "a2.tar.gz"),
					Type:  artifact.UploadableArchive,
					Extra: map[string]any{artifact.ExtraID: "a2"},
				})

				require.NoError(t, checksums.Pipe{}.Default(ctx))
				require.NoError(t, checksums.Pipe{}.Run(ctx))
				require.NoError(t, Pipe{}.Default(ctx))
				require.NoError(t, Pipe{}.Run(ctx))

				sigs := ctx.Artifacts.Filter(artifact.ByType(artifact.Signature)).List()
				wantSigs := 6 // 1 checksum * 2 (cs+all) + 2 archives * 2 (ar+all)
				if split {
					wantSigs = 8 // 2 checksums * 2 (cs+all) + 2 archives * 2 (ar+all)
				}
				require.Len(t, sigs, wantSigs)

				for _, cs := range ctx.Artifacts.Filter(artifact.ByType(artifact.Checksum)).List() {
					wantContent, err := os.ReadFile(cs.Path)
					require.NoError(t, err)
					require.NotEmpty(t, wantContent)
					for _, suffix := range []string{".cs.sig", ".all.sig"} {
						gotSig, err := os.ReadFile(cs.Path + suffix)
						require.NoError(t, err)
						require.Equal(t, "signed:"+string(wantContent), string(gotSig))
					}
				}
			})
		}
	})

	t.Run("binary pipe serializes overlapping signs", func(t *testing.T) {
		dist := t.TempDir()
		binPath := filepath.Join(dist, "app")
		require.NoError(t, os.WriteFile(binPath, []byte("bin"), 0o644))

		tr, callback := newSignTracker(t, 100*time.Millisecond, 0)
		env := helperEnv(callback, "bin")

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			BinarySigns: []config.BinarySign{
				{
					ID:        "b1",
					Artifacts: "binary",
					Signature: "${artifact}.b1.sig",
					Cmd:       helperBin,
					Args:      []string{"$artifact", "$signature"},
					Env:       env,
				},
				{
					ID:        "b2",
					Artifacts: "binary",
					Signature: "${artifact}.b2.sig",
					Cmd:       helperBin,
					Args:      []string{"$artifact", "$signature"},
					Env:       env,
				},
			},
		})
		ctx.Parallelism = 2
		ctx.Artifacts.Add(&artifact.Artifact{
			Name: "app",
			Path: binPath,
			Type: artifact.Binary,
		})

		require.NoError(t, BinaryPipe{}.Default(ctx))
		require.NoError(t, BinaryPipe{}.Run(ctx))

		entered, maxInFlight := tr.stats()
		require.Equal(t, 2, entered)
		require.Equal(t, 1, maxInFlight)
		for _, suffix := range []string{".b1.sig", ".b2.sig"} {
			got, err := os.ReadFile(binPath + suffix)
			require.NoError(t, err)
			require.Equal(t, "signed:bin", string(got))
		}
	})

	t.Run("docker pipe serializes overlapping signs", func(t *testing.T) {
		dist := t.TempDir()
		tr, callback := newSignTracker(t, 100*time.Millisecond, 0)
		env := helperEnv(callback, "")

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			DockerSigns: []config.Sign{
				{
					ID:        "d1",
					Artifacts: "images",
					Signature: "d1_${artifactID}.sig",
					Cmd:       helperBin,
					Args:      []string{"$artifact", "$signature"},
					Env:       env,
				},
				{
					ID:        "d2",
					Artifacts: "images",
					Signature: "d2_${artifactID}.sig",
					Cmd:       helperBin,
					Args:      []string{"$artifact", "$signature"},
					Env:       env,
				},
			},
		})
		ctx.Parallelism = 2
		ctx.Artifacts.Add(&artifact.Artifact{
			Name:  "ghcr.io/example/app:1.0.0",
			Path:  "ghcr.io/example/app:1.0.0",
			Type:  artifact.DockerImage,
			Extra: map[string]any{artifact.ExtraID: "img1"},
		})

		require.NoError(t, DockerPipe{}.Default(ctx))
		require.NoError(t, DockerPipe{}.Publish(ctx))

		entered, maxInFlight := tr.stats()
		require.Equal(t, 2, entered)
		require.Equal(t, 1, maxInFlight)
		for _, name := range []string{"d1_img1.sig", "d2_img1.sig"} {
			require.FileExists(t, filepath.Join(dist, name))
		}
	})
}
