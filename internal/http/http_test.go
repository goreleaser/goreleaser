package http

import (
	"bytes"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/stretchr/testify/require"
)

func TestAssetOpen(t *testing.T) {
	tf := filepath.Join(t.TempDir(), "asset")
	require.NoError(t, os.WriteFile(tf, []byte("a"), 0o765))

	a, err := assetOpen("blah", &artifact.Artifact{
		Path: tf,
	})
	if err != nil {
		t.Fatalf("can not open asset: %v", err)
	}
	t.Cleanup(func() {
		require.NoError(t, a.ReadCloser.Close())
	})
	bs, err := io.ReadAll(a.ReadCloser)
	if err != nil {
		t.Fatalf("can not read asset: %v", err)
	}
	if string(bs) != "a" {
		t.Fatalf("unexpected read content")
	}
	_, err = assetOpen("blah", &artifact.Artifact{
		Path: "blah",
	})
	if err == nil {
		t.Fatalf("should fail on missing file")
	}
	_, err = assetOpen("blah", &artifact.Artifact{
		Path: t.TempDir(),
	})
	if err == nil {
		t.Fatalf("should fail on existing dir")
	}
}

func TestDefaults(t *testing.T) {
	type args struct {
		uploads []config.Upload
	}
	tests := []struct {
		name     string
		args     args
		wantErr  bool
		wantMode string
	}{
		{"set default", args{[]config.Upload{{Name: "a", Target: "http://"}}}, false, ModeArchive},
		{"keep value", args{[]config.Upload{{Name: "a", Target: "http://...", Mode: ModeBinary}}}, false, ModeBinary},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := Defaults(tt.args.uploads); (err != nil) != tt.wantErr {
				t.Errorf("Defaults() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantMode != tt.args.uploads[0].Mode {
				t.Errorf("Incorrect Defaults() mode %q , wanted %q", tt.args.uploads[0].Mode, tt.wantMode)
			}
		})
	}
}

func TestCheckConfig(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "blah",
		Env:         []string{"TEST_A_SECRET=x"},
	})

	type args struct {
		ctx    *context.Context
		upload *config.Upload
		kind   string
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{"ok", args{ctx, &config.Upload{Name: "a", Target: "http://blabla", Username: "pepe", Mode: ModeArchive}, "test"}, false},
		{"ok password", args{ctx, &config.Upload{Name: "a", Target: "http://blabla", Username: "pepe", Password: "pass", Mode: ModeArchive}, "test"}, false},
		{"secret missing", args{ctx, &config.Upload{Name: "b", Target: "http://blabla", Username: "pepe", Mode: ModeArchive}, "test"}, true},
		{"target missing", args{ctx, &config.Upload{Name: "a", Username: "pepe", Mode: ModeArchive}, "test"}, true},
		{"name missing", args{ctx, &config.Upload{Target: "http://blabla", Username: "pepe", Mode: ModeArchive}, "test"}, true},
		{"username missing", args{ctx, &config.Upload{Name: "a", Target: "http://blabla", Mode: ModeArchive}, "test"}, true},
		{"username present", args{ctx, &config.Upload{Name: "a", Target: "http://blabla", Username: "pepe", Mode: ModeArchive}, "test"}, false},
		{"invalid username template", args{ctx, &config.Upload{Name: "a", Target: "http://blabla", Username: "{{ .pepe }}", Mode: ModeArchive}, "test"}, true},
		{"invalid password template", args{ctx, &config.Upload{Name: "a", Target: "http://blabla", Password: "{{ .pepe }}", Mode: ModeArchive}, "test"}, true},
		{"mode missing", args{ctx, &config.Upload{Name: "a", Target: "http://blabla", Username: "pepe"}, "test"}, true},
		{"mode invalid", args{ctx, &config.Upload{Name: "a", Target: "http://blabla", Username: "pepe", Mode: "blabla"}, "test"}, true},
		{"cert invalid", args{ctx, &config.Upload{Name: "a", Target: "http://blabla", Username: "pepe", Mode: ModeBinary, TrustedCerts: "bad cert!"}, "test"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := CheckConfig(tt.args.ctx, tt.args.upload, tt.args.kind); (err != nil) != tt.wantErr {
				t.Errorf("CheckConfig() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}

	delete(ctx.Env, "TEST_A_SECRET")

	tests = []struct {
		name    string
		args    args
		wantErr bool
	}{
		{"username missing", args{ctx, &config.Upload{Name: "a", Target: "http://blabla", Mode: ModeArchive}, "test"}, false},
		{"username present", args{ctx, &config.Upload{Name: "a", Target: "http://blabla", Username: "pepe", Mode: ModeArchive}, "test"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := CheckConfig(tt.args.ctx, tt.args.upload, tt.args.kind); (err != nil) != tt.wantErr {
				t.Errorf("CheckConfig() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

type check struct {
	path    string
	user    string
	pass    string
	content []byte
	headers map[string]string
}

func checks(checks ...check) func(rs []*http.Request) error {
	return func(rs []*http.Request) error {
		for _, r := range rs {
			found := false
			for _, c := range checks {
				if c.path == r.RequestURI {
					found = true
					err := doCheck(c, r)
					if err != nil {
						return err
					}
					break
				}
			}
			if !found {
				return fmt.Errorf("check not found for request %+v", r)
			}
		}
		if len(rs) != len(checks) {
			return fmt.Errorf("expected %d requests, got %d", len(checks), len(rs))
		}
		return nil
	}
}

func doCheck(c check, r *http.Request) error {
	contentLength := int64(len(c.content))
	if r.ContentLength != contentLength {
		return fmt.Errorf("request content-length header value %v unexpected, wanted %v", r.ContentLength, contentLength)
	}
	bs, err := io.ReadAll(r.Body)
	if err != nil {
		return fmt.Errorf("reading request body: %v", err)
	}
	if !bytes.Equal(bs, c.content) {
		return errors.New("content does not match")
	}
	if int64(len(bs)) != contentLength {
		return fmt.Errorf("request content length %v unexpected, wanted %v", int64(len(bs)), contentLength)
	}
	if r.RequestURI != c.path {
		return fmt.Errorf("bad request uri %q, expecting %q", r.RequestURI, c.path)
	}
	if u, p, ok := r.BasicAuth(); !ok || u != c.user || p != c.pass {
		return fmt.Errorf("bad basic auth credentials: %s/%s", u, p)
	}
	for k, v := range c.headers {
		if r.Header.Get(k) != v {
			return fmt.Errorf("bad header value for %s: expected %s, got %s", k, v, r.Header.Get(k))
		}
	}
	return nil
}

func TestUpload(t *testing.T) {
	content := []byte("blah!")
	requests := []*http.Request{}
	var m sync.Mutex
	mux := http.NewServeMux()
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bs, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintf(w, "reading request body: %v", err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(bs))
		m.Lock()
		requests = append(requests, r)
		m.Unlock()
		w.WriteHeader(http.StatusCreated)
		w.Header().Set("Location", r.URL.RequestURI())
	}))
	var is2xx ResponseChecker = func(r *http.Response) error {
		if r.StatusCode/100 == 2 {
			return nil
		}
		return fmt.Errorf("unexpected http status code: %v", r.StatusCode)
	}
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "blah",
		Env: []string{
			"TEST_A_SECRET=x",
			"TEST_A_USERNAME=u2",
		},
	}, testctx.WithVersion("2.1.0"))

	folder := t.TempDir()
	for _, a := range []struct {
		ext, format string
		typ         artifact.Type
	}{
		{"", "", artifact.DockerImage},
		{".deb", "", artifact.LinuxPackage},
		{".bin", "", artifact.Binary},
		{".tar", "tar", artifact.UploadableArchive},
		{".tar.gz", "tar.gz", artifact.UploadableSourceArchive},
		{".ubi", "", artifact.UploadableBinary},
		{".sum", "", artifact.Checksum},
		{".meta", "", artifact.Metadata},
		{".sig", "", artifact.Signature},
		{".pem", "", artifact.Certificate},
	} {
		file := filepath.Join(folder, "a"+a.ext)
		require.NoError(t, os.WriteFile(file, content, 0o644))
		extra := map[string]any{
			artifact.ExtraID: "foo",
		}
		if a.format != "" {
			extra[artifact.ExtraFormat] = a.format
		} else if a.ext != "" {
			extra[artifact.ExtraExt] = a.ext
		}
		ctx.Artifacts.Add(&artifact.Artifact{
			Name:   "a" + a.ext,
			Goos:   "linux",
			Goarch: "amd64",
			Path:   file,
			Type:   a.typ,
			Extra:  extra,
		})
	}

	tests := []struct {
		name         string
		tryPlain     bool
		tryTLS       bool
		wantErrPlain bool
		wantErrTLS   bool
		setup        func(*httptest.Server) (*context.Context, config.Upload)
		check        func(r []*http.Request) error
	}{
		{
			"wrong-mode", true, true, true, true,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:         "wrong-mode",
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username:     "u1",
					TrustedCerts: cert(s),
				}
			},
			checks(),
		},
		{
			"username-from-env", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:         ModeArchive,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}/",
					TrustedCerts: cert(s),
				}
			},
			checks(
				check{"/blah/2.1.0/a.deb", "u2", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.tar", "u2", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.tar.gz", "u2", "x", content, map[string]string{}},
			),
		},
		{
			"post", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Method:       http.MethodPost,
					Mode:         ModeArchive,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username:     "u1",
					TrustedCerts: cert(s),
				}
			},
			checks(
				check{"/blah/2.1.0/a.deb", "u1", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.tar", "u1", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.tar.gz", "u1", "x", content, map[string]string{}},
			),
		},
		{
			"archive", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:         ModeArchive,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username:     "u1",
					TrustedCerts: cert(s),
				}
			},
			checks(
				check{"/blah/2.1.0/a.deb", "u1", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.tar", "u1", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.tar.gz", "u1", "x", content, map[string]string{}},
			),
		},
		{
			"archive_with_os_tmpl", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:         ModeArchive,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}/{{.Os}}/{{.Arch}}",
					Username:     "u1",
					TrustedCerts: cert(s),
				}
			},
			checks(
				check{"/blah/2.1.0/linux/amd64/a.deb", "u1", "x", content, map[string]string{}},
				check{"/blah/2.1.0/linux/amd64/a.tar", "u1", "x", content, map[string]string{}},
				check{"/blah/2.1.0/linux/amd64/a.tar.gz", "u1", "x", content, map[string]string{}},
			),
		},
		{
			"archive_with_ids", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:         ModeArchive,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username:     "u1",
					TrustedCerts: cert(s),
					IDs:          []string{"foo"},
				}
			},
			checks(
				check{"/blah/2.1.0/a.deb", "u1", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.tar", "u1", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.tar.gz", "u1", "x", content, map[string]string{}},
			),
		},
		{
			"binary", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:         ModeBinary,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username:     "u2",
					TrustedCerts: cert(s),
				}
			},
			checks(check{"/blah/2.1.0/a.ubi", "u2", "x", content, map[string]string{}}),
		},
		{
			"binary_with_os_tmpl", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:         ModeBinary,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}/{{.Os}}/{{.Arch}}",
					Username:     "u2",
					TrustedCerts: cert(s),
				}
			},
			checks(check{"/blah/2.1.0/linux/amd64/a.ubi", "u2", "x", content, map[string]string{}}),
		},
		{
			"binary_with_ids", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:         ModeBinary,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username:     "u2",
					TrustedCerts: cert(s),
					IDs:          []string{"foo"},
				}
			},
			checks(check{"/blah/2.1.0/a.ubi", "u2", "x", content, map[string]string{}}),
		},
		{
			"binary-add-ending-bar", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:         ModeBinary,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}",
					Username:     "u2",
					TrustedCerts: cert(s),
				}
			},
			checks(check{"/blah/2.1.0/a.ubi", "u2", "x", content, map[string]string{}}),
		},
		{
			"archive-with-checksum-and-signature", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:         ModeArchive,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username:     "u3",
					Checksum:     true,
					Signature:    true,
					TrustedCerts: cert(s),
				}
			},
			checks(
				check{"/blah/2.1.0/a.deb", "u3", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.tar", "u3", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.tar.gz", "u3", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.sum", "u3", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.sig", "u3", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.pem", "u3", "x", content, map[string]string{}},
			),
		},
		{
			"metadata", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:         ModeArchive,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username:     "u3",
					Meta:         true,
					TrustedCerts: cert(s),
				}
			},
			checks(
				check{"/blah/2.1.0/a.deb", "u3", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.tar", "u3", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.tar.gz", "u3", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.meta", "u3", "x", content, map[string]string{}},
			),
		},
		{
			"bad-template", true, true, true, true,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:         ModeBinary,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectNameXXX}}/{{.VersionXXX}}/",
					Username:     "u3",
					Checksum:     true,
					Signature:    true,
					TrustedCerts: cert(s),
				}
			},
			checks(),
		},
		{
			"failed-request", true, true, true, true,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				certs := cert(s)
				s.Close()
				return ctx, config.Upload{
					Mode:         ModeBinary,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username:     "u3",
					Checksum:     true,
					Signature:    true,
					TrustedCerts: certs,
				}
			},
			checks(),
		},
		{
			"broken-cert", false, true, false, true,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:         ModeBinary,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username:     "u3",
					Checksum:     false,
					Signature:    false,
					TrustedCerts: "bad certs!",
				}
			},
			checks(),
		},
		{
			"checksumheader", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:           ModeBinary,
					Name:           "a",
					Target:         s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username:       "u2",
					ChecksumHeader: "-x-sha256",
					TrustedCerts:   cert(s),
				}
			},
			checks(check{"/blah/2.1.0/a.ubi", "u2", "x", content, map[string]string{"-x-sha256": "e37a649e5b4e9dd25672f22470f7ac0e5a902c2e02b54f9adc8ce791383d7514"}}),
		},
		{
			"custom-headers", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:     ModeBinary,
					Name:     "a",
					Target:   s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username: "u2",
					CustomHeaders: map[string]string{
						"x-custom-header-name": "custom-header-value",
					},
					TrustedCerts: cert(s),
				}
			},
			checks(check{"/blah/2.1.0/a.ubi", "u2", "x", content, map[string]string{"x-custom-header-name": "custom-header-value"}}),
		},
		{
			"custom-headers-with-template", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:     ModeBinary,
					Name:     "a",
					Target:   s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username: "u2",
					CustomHeaders: map[string]string{
						"x-project-name": "{{ .ProjectName }}",
					},
					TrustedCerts: cert(s),
				}
			},
			checks(check{"/blah/2.1.0/a.ubi", "u2", "x", content, map[string]string{"x-project-name": "blah"}}),
		},
		{
			"invalid-template-in-custom-headers", true, true, true, true,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:     ModeBinary,
					Name:     "a",
					Target:   s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username: "u2",
					CustomHeaders: map[string]string{
						"x-custom-header-name": "{{ .Env.NONEXISTINGVARIABLE and some bad expressions }}",
					},
					TrustedCerts: cert(s),
				}
			},
			checks(),
		},
		{
			"extra files", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:           ModeArchive,
					Name:           "a",
					Target:         s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username:       "u3",
					TrustedCerts:   cert(s),
					ExtraFilesOnly: true,
					ExtraFiles: []config.ExtraFile{
						{
							Glob: "testdata/*.txt",
						},
					},
				}
			},
			checks(
				check{"/blah/2.1.0/foo.txt", "u3", "x", content, map[string]string{}},
			),
		},
		{
			"filtering-by-ext", true, true, false, false,
			func(s *httptest.Server) (*context.Context, config.Upload) {
				return ctx, config.Upload{
					Mode:         ModeArchive,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username:     "u3",
					TrustedCerts: cert(s),
					Exts:         []string{"deb", "rpm", "tar.gz"},
				}
			},
			checks(
				check{"/blah/2.1.0/a.deb", "u3", "x", content, map[string]string{}},
				check{"/blah/2.1.0/a.tar.gz", "u3", "x", content, map[string]string{}},
			),
		},
		{
			name: "given a server with ClientAuth = RequireAnyClientCert, " +
				"and an Upload with ClientX509Cert and ClientX509Key set, " +
				"then the response should pass",
			tryTLS: true,
			setup: func(s *httptest.Server) (*context.Context, config.Upload) {
				s.TLS.ClientAuth = tls.RequireAnyClientCert
				return ctx, config.Upload{
					Mode:           ModeArchive,
					Name:           "a",
					Target:         s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username:       "u3",
					TrustedCerts:   cert(s),
					ClientX509Cert: "testcert.pem",
					ClientX509Key:  "testkey.pem",
					Exts:           []string{"deb", "rpm"},
				}
			},
			check: checks(
				check{"/blah/2.1.0/a.deb", "u3", "x", content, map[string]string{}},
			),
		},
		{
			name: "given a server with ClientAuth = RequireAnyClientCert, " +
				"and an Upload without either ClientX509Cert or ClientX509Key set, " +
				"then the response should fail",
			tryTLS: true,
			setup: func(s *httptest.Server) (*context.Context, config.Upload) {
				s.TLS.ClientAuth = tls.RequireAnyClientCert
				return ctx, config.Upload{
					Mode:         ModeArchive,
					Name:         "a",
					Target:       s.URL + "/{{.ProjectName}}/{{.Version}}/",
					Username:     "u3",
					TrustedCerts: cert(s),
					Exts:         []string{"deb", "rpm"},
				}
			},
			wantErrTLS: true,
			check:      checks(),
		},
	}

	uploadAndCheck := func(t *testing.T, setup func(*httptest.Server) (*context.Context, config.Upload), wantErrPlain, wantErrTLS bool, check func(r []*http.Request) error, srv *httptest.Server) {
		t.Helper()
		requests = nil
		ctx, upload := setup(srv)
		wantErr := wantErrPlain
		if srv.Certificate() != nil {
			wantErr = wantErrTLS
		}
		if err := Upload(ctx, []config.Upload{upload}, "test", is2xx); (err != nil) != wantErr {
			t.Errorf("Upload() error = %v, wantErr %v", err, wantErr)
		}
		if err := check(requests); err != nil {
			t.Errorf("Upload() request invalid. Error: %v", err)
		}
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.tryPlain {
				t.Run(tt.name, func(t *testing.T) {
					srv := httptest.NewServer(mux)
					defer srv.Close()
					uploadAndCheck(t, tt.setup, tt.wantErrPlain, tt.wantErrTLS, tt.check, srv)
				})
			}
			if tt.tryTLS {
				t.Run(tt.name+"-tls", func(t *testing.T) {
					srv := httptest.NewUnstartedServer(mux)
					srv.StartTLS()
					defer srv.Close()
					uploadAndCheck(t, tt.setup, tt.wantErrPlain, tt.wantErrTLS, tt.check, srv)
				})
			}
		})
	}
}

func cert(srv *httptest.Server) string {
	if srv == nil || srv.Certificate() == nil {
		return ""
	}
	block := &pem.Block{
		Type:  "CERTIFICATE",
		Bytes: srv.Certificate().Raw,
	}
	return string(pem.EncodeToMemory(block))
}

func TestManyUploads(t *testing.T) {
	var uploaded atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		uploaded.Store(true)
	}))
	t.Cleanup(srv.Close)

	tmpFile := filepath.Join(t.TempDir(), "checksums.txt")
	require.NoError(t, os.WriteFile(tmpFile, []byte("a"), 0o644))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "blah",
		Env:         []string{"FOO=1"},
		Uploads: []config.Upload{
			{
				Name: "skip1",
				Skip: "true",
			},
			{
				Name:     "real",
				Mode:     "archive",
				Checksum: true,
				Target:   srv.URL,
			},
			{
				Name: "skip1",
				Skip: `{{ eq .Env.FOO "1" }}`,
			},
		},
	}, testctx.WithVersion("2.1.0"))

	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "checksums.txt",
		Path: tmpFile,
		Type: artifact.Checksum,
	})
	err := Upload(ctx, ctx.Config.Uploads, "test", func(*http.Response) error { return nil })
	require.Error(t, err)
	require.True(t, pipe.IsSkip(err), err)
	require.True(t, uploaded.Load(), "should have uploaded")
}

func TestUploadSourceRPM(t *testing.T) {
	var requests atomic.Int64
	// roomy on purpose: an unexpected extra upload must fail the request
	// count, not block the handler and hang the test.
	requestURIs := make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		requestURIs <- r.URL.RequestURI()
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	sourceRPM := filepath.Join(dir, "pkg.src.rpm")
	require.NoError(t, os.WriteFile(sourceRPM, []byte("rpm"), 0o644))
	binaryRPM := filepath.Join(dir, "pkg.x86_64.rpm")
	require.NoError(t, os.WriteFile(binaryRPM, []byte("rpm"), 0o644))

	ctx := testctx.Wrap(t.Context())
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "pkg.src.rpm",
		Path: sourceRPM,
		Type: artifact.SourceRPM,
		Extra: map[string]any{
			artifact.ExtraExt:    ".src.rpm",
			artifact.ExtraFormat: "src.rpm",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "pkg.x86_64.rpm",
		Path: binaryRPM,
		Type: artifact.LinuxPackage,
		Extra: map[string]any{
			artifact.ExtraExt: ".rpm",
		},
	})

	require.NoError(t, Upload(ctx, []config.Upload{{
		Name:   "source-rpm",
		Mode:   ModeArchive,
		Target: srv.URL + "/uploads/",
		Exts:   []string{"src.rpm"},
	}}, "test", func(*http.Response) error { return nil }))
	require.Equal(t, int64(1), requests.Load())
	require.Equal(t, "/uploads/pkg.src.rpm", <-requestURIs)
}

func TestUploadSourceRPMWithUnrelatedIDs(t *testing.T) {
	var requests atomic.Int64
	// roomy on purpose: an unexpected extra upload must fail the request
	// count, not block the handler and hang the test.
	requestURIs := make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		requestURIs <- r.URL.RequestURI()
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)

	sourceRPM := filepath.Join(t.TempDir(), "pkg.src.rpm")
	require.NoError(t, os.WriteFile(sourceRPM, []byte("rpm"), 0o644))

	ctx := testctx.Wrap(t.Context())
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "pkg.src.rpm",
		Path: sourceRPM,
		Type: artifact.SourceRPM,
		Extra: map[string]any{
			artifact.ExtraExt:    ".src.rpm",
			artifact.ExtraFormat: "src.rpm",
		},
	})

	// source RPMs carry no ID, so an `ids` filter must not drop them.
	require.NoError(t, Upload(ctx, []config.Upload{{
		Name:   "source-rpm",
		Mode:   ModeArchive,
		Target: srv.URL + "/uploads/",
		Exts:   []string{"src.rpm"},
		IDs:    []string{"other"},
	}}, "test", func(*http.Response) error { return nil }))
	require.Equal(t, int64(1), requests.Load())
	require.Equal(t, "/uploads/pkg.src.rpm", <-requestURIs)
}

func TestUploadMSIX(t *testing.T) {
	// roomy on purpose: an unexpected extra upload must fail the length
	// check, not block the handler and hang the test.
	requestURIs := make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestURIs <- r.URL.RequestURI()
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)

	msix := filepath.Join(t.TempDir(), "pkg.msix")
	require.NoError(t, os.WriteFile(msix, []byte("msix"), 0o644))

	ctx := testctx.Wrap(t.Context())
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "pkg.msix",
		Path: msix,
		Type: artifact.MSIX,
		Extra: map[string]any{
			artifact.ExtraID:     "default",
			artifact.ExtraExt:    ".msix",
			artifact.ExtraFormat: "msix",
		},
	})

	require.NoError(t, Upload(ctx, []config.Upload{{
		Name:   "msix",
		Mode:   ModeArchive,
		Target: srv.URL + "/uploads/",
		Exts:   []string{"msix"},
		IDs:    []string{"default"},
	}}, "test", func(*http.Response) error { return nil }))
	require.Len(t, requestURIs, 1)
	require.Equal(t, "/uploads/pkg.msix", <-requestURIs)
}

func TestUploadArtifactNameTargetURL(t *testing.T) {
	for name, tt := range map[string]struct {
		target             string
		artifact           string
		customArtifactName bool
		want               string
	}{
		"target with query": {
			target:   "/files?token=abc",
			artifact: "notes.txt",
			want:     "/files/notes.txt?token=abc",
		},
		"filename with fragment": {
			target:   "/files/",
			artifact: "notes#draft.txt",
			want:     "/files/notes%23draft.txt",
		},
		"filename with query": {
			target:   "/files/",
			artifact: "notes?draft.txt",
			want:     "/files/notes%3Fdraft.txt",
		},
		"filename with percent": {
			target:   "/files/",
			artifact: "notes%.txt",
			want:     "/files/notes%25.txt",
		},
		"escaped path with query": {
			target:   "/projects/foo%2Fbar/files?token=abc",
			artifact: "notes#draft.txt",
			want:     "/projects/foo%2Fbar/files/notes%23draft.txt?token=abc",
		},
		"artifact name with directory": {
			target:   "/files/",
			artifact: "sub/dir/notes.txt",
			want:     "/files/sub/dir/notes.txt",
		},
		"artifact name with directory and special chars": {
			target:   "/files/",
			artifact: "sub dir/notes#draft.txt",
			want:     "/files/sub%20dir/notes%23draft.txt",
		},
		"artifact name with matrix parameters": {
			target:   "/files/",
			artifact: "a;b,c.txt",
			want:     "/files/a;b,c.txt",
		},
		"custom artifact name": {
			target:             "/files/notes.txt?token=abc",
			artifact:           "ignored#draft.txt",
			customArtifactName: true,
			want:               "/files/notes.txt?token=abc",
		},
	} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int64
			// roomy on purpose: an unexpected extra upload must fail the
			// request count, not block the handler and hang the test.
			requestURIs := make(chan string, 10)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				requestURIs <- r.URL.RequestURI()
				w.WriteHeader(http.StatusCreated)
			}))
			t.Cleanup(srv.Close)

			path := filepath.Join(t.TempDir(), "asset")
			require.NoError(t, os.WriteFile(path, []byte("asset"), 0o644))

			ctx := testctx.Wrap(t.Context())
			ctx.Artifacts.Add(&artifact.Artifact{
				Name: tt.artifact,
				Path: path,
				Type: artifact.UploadableArchive,
			})

			require.NoError(t, Upload(ctx, []config.Upload{{
				Name:               "target-url",
				Mode:               ModeArchive,
				Target:             srv.URL + tt.target,
				CustomArtifactName: tt.customArtifactName,
			}}, "test", func(*http.Response) error { return nil }))
			require.Equal(t, int64(1), requests.Load(), "the artifact must have been uploaded")
			require.Equal(t, tt.want, <-requestURIs)
		})
	}
}

func TestUploadReusesHTTPClient(t *testing.T) {
	var mu sync.Mutex
	addrs := map[string]struct{}{}
	attempts := map[string]int{}
	var total atomic.Int64

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		addrs[r.RemoteAddr] = struct{}{}
		attempts[r.URL.Path]++
		n := attempts[r.URL.Path]
		mu.Unlock()
		total.Add(1)
		if r.TLS == nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if u, p, ok := r.BasicAuth(); !ok || u != "u1" || p != "s3cr3t" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/blah/2.1.0/retry.bin" && n == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.StartTLS()
	t.Cleanup(srv.Close)

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "blah",
		Retry:       config.Retry{Attempts: 5},
	}, testctx.WithVersion("2.1.0"))
	ctx.Parallelism = 1

	folder := t.TempDir()
	for _, name := range []string{"a.bin", "b.bin", "retry.bin"} {
		path := filepath.Join(folder, name)
		require.NoError(t, os.WriteFile(path, []byte("data-"+name), 0o644))
		ctx.Artifacts.Add(&artifact.Artifact{
			Name: name,
			Path: path,
			Type: artifact.UploadableBinary,
		})
	}

	upload := config.Upload{
		Name:         "reuse",
		Mode:         ModeBinary,
		Target:       srv.URL + "/{{.ProjectName}}/{{.Version}}/",
		Username:     "u1",
		Password:     "s3cr3t",
		TrustedCerts: cert(srv),
	}
	is2xx := func(r *http.Response) error {
		if r.StatusCode/100 == 2 {
			return nil
		}
		return fmt.Errorf("unexpected http status code: %v", r.StatusCode)
	}
	require.NoError(t, Upload(ctx, []config.Upload{upload}, "test", is2xx))
	require.Equal(t, int64(4), total.Load(), "expected 3 artifacts plus one retry")
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 2, attempts["/blah/2.1.0/retry.bin"], "retryable artifact should have been attempted twice")
	require.Len(t, addrs, 1, "expected a single reused connection, got %v", addrs)
}

func TestUploadClosesOwnedConnections(t *testing.T) {
	for _, status := range []int{http.StatusCreated, http.StatusBadRequest} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			states := make(chan http.ConnState, 2)
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.WriteHeader(status)
			}))
			srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateIdle || state == http.StateClosed {
					states <- state
				}
			}
			srv.StartTLS()
			t.Cleanup(srv.Close)

			path := filepath.Join(t.TempDir(), "asset.bin")
			require.NoError(t, os.WriteFile(path, []byte("asset"), 0o644))
			ctx := testctx.Wrap(t.Context())
			ctx.Artifacts.Add(&artifact.Artifact{
				Name: "asset.bin",
				Path: path,
				Type: artifact.UploadableBinary,
			})
			err := Upload(ctx, []config.Upload{{
				Name:         "cleanup",
				Mode:         ModeBinary,
				Target:       srv.URL,
				TrustedCerts: cert(srv),
			}}, "test", func(r *http.Response) error {
				if r.StatusCode != http.StatusCreated {
					return fmt.Errorf("unexpected http status code: %d", r.StatusCode)
				}
				return nil
			})
			if status == http.StatusCreated {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "unexpected http status code: 400")
			}
			for _, want := range []http.ConnState{http.StateIdle, http.StateClosed} {
				select {
				case got := <-states:
					require.Equal(t, want, got)
				case <-time.After(5 * time.Second):
					t.Fatalf("connection did not reach %s after Upload returned", want)
				}
			}
		})
	}
}

func TestGetHTTPClientIsolation(t *testing.T) {
	plain, err := getHTTPClient(&config.Upload{})
	require.NoError(t, err)
	require.Same(t, http.DefaultClient, plain, "plain config should use the default client")

	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(srv.Close)

	custom1, err := getHTTPClient(&config.Upload{TrustedCerts: cert(srv)})
	require.NoError(t, err)
	require.NotSame(t, http.DefaultClient, custom1, "custom TLS config must not use the default client")

	custom2, err := getHTTPClient(&config.Upload{TrustedCerts: cert(srv)})
	require.NoError(t, err)
	require.NotSame(t, custom1, custom2, "each client construction should be isolated")

	cc, err := getHTTPClient(&config.Upload{
		ClientX509Cert: "testcert.pem",
		ClientX509Key:  "testkey.pem",
	})
	require.NoError(t, err)
	require.NotSame(t, http.DefaultClient, cc, "client cert config must not use the default client")
}
