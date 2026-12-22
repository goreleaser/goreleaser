package client

import (
	stdctx "context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"code.gitea.io/sdk/gitea"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type GetInstanceURLSuite struct {
	suite.Suite
}

func (s *GetInstanceURLSuite) TestWithScheme() {
	t := s.T()
	rootURL := "https://gitea.com"
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{
			API: rootURL + "/api/v1",
		},
	})

	result, err := getInstanceURL(ctx)
	require.NoError(t, err)
	require.Equal(t, rootURL, result)
}

func (s *GetInstanceURLSuite) TestWithSubpath() {
	t := s.T()
	rootURL := "https://gitea.com/forge"
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{
			API: rootURL + "/api/v1",
		},
	})

	result, err := getInstanceURL(ctx)
	require.NoError(t, err)
	require.Equal(t, rootURL, result)
}

func (s *GetInstanceURLSuite) TestWithSubpathTrailingSlash() {
	t := s.T()
	rootURL := "https://gitea.com/forge"
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{
			API: rootURL + "/api/v1/",
		},
	})

	result, err := getInstanceURL(ctx)
	require.NoError(t, err)
	require.Equal(t, rootURL, result)
}

func (s *GetInstanceURLSuite) TestParseError() {
	t := s.T()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{
			API: "://wrong.gitea.com",
		},
	})

	result, err := getInstanceURL(ctx)
	require.Error(t, err)
	require.Empty(t, result)
}

func (s *GetInstanceURLSuite) TestNoScheme() {
	t := s.T()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{
			API: "gitea.com",
		},
	})

	result, err := getInstanceURL(ctx)
	require.Error(t, err)
	require.Empty(t, result)
}

func (s *GetInstanceURLSuite) TestEmpty() {
	t := s.T()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{
			API: "",
		},
	})

	result, err := getInstanceURL(ctx)
	require.Error(t, err)
	require.Empty(t, result)
}

func (s *GetInstanceURLSuite) TestTemplate() {
	t := s.T()
	rootURL := "https://gitea.mycompany.com"
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Env: []string{
			fmt.Sprintf("GORELEASER_TEST_GITAEA_URLS_API=%s", rootURL),
		},
		GiteaURLs: config.GiteaURLs{
			API: "{{ .Env.GORELEASER_TEST_GITAEA_URLS_API }}",
		},
	})

	result, err := getInstanceURL(ctx)
	require.NoError(t, err)
	require.Equal(t, rootURL, result)
}

func (s *GetInstanceURLSuite) TestTemplateMissingValue() {
	t := s.T()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{
			API: "{{ .Env.GORELEASER_NOT_EXISTS }}",
		},
	})

	result, err := getInstanceURL(ctx)
	require.ErrorAs(t, err, &tmpl.Error{})
	require.Empty(t, result)
}

func (s *GetInstanceURLSuite) TestTemplateInvalid() {
	t := s.T()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{
			API: "{{.dddddddddd",
		},
	})

	result, err := getInstanceURL(ctx)
	require.Error(t, err)
	require.Empty(t, result)
}

func TestGetInstanceURLSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(GetInstanceURLSuite))
}

type GiteaReleasesTestSuite struct {
	suite.Suite
	srv          *httptest.Server
	handlers     map[string]http.HandlerFunc
	owner        string
	repoName     string
	tag          string
	client       *giteaClient
	releasesPath string
	title        string
	description  string
	ctx          *context.Context
	commit       string
	isDraft      bool
	isPrerelease bool
	releasePath  string
	releaseID    int64
}

// handle registers a handler for the given method and path. It replaces any
// previously registered handler for the same pair.
func (s *GiteaReleasesTestSuite) handle(method, path string, handler http.HandlerFunc) {
	s.handlers[method+" "+path] = handler
}

func (s *GiteaReleasesTestSuite) handleString(method, path string, status int, body string) {
	s.handle(method, path, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	})
}

func (s *GiteaReleasesTestSuite) handleJSON(method, path string, body any) {
	s.T().Helper()
	bts, err := json.Marshal(body)
	s.Require().NoError(err)
	s.handle(method, path, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bts)
	})
}

func (s *GiteaReleasesTestSuite) SetupTest() {
	s.handlers = map[string]http.HandlerFunc{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		handler, ok := s.handlers[r.Method+" "+r.URL.Path]
		if !ok {
			http.Error(w, "unexpected request: "+r.Method+" "+r.URL.Path, http.StatusNotImplemented)
			return
		}
		handler(w, r)
	}))
	s.owner = "owner"
	s.repoName = "repoName"
	s.releasesPath = fmt.Sprintf(
		"/api/v1/repos/%v/%v/releases",
		s.owner,
		s.repoName,
	)
	s.tag = "tag"
	s.title = "gitea_release_title"
	s.description = "gitea release description"
	s.commit = "some commit hash"
	s.isDraft = false
	s.isPrerelease = true
	s.ctx = testctx.WrapWithCfg(
		s.T().Context(),
		config.Project{
			ProjectName: "project",
			Release: config.Release{
				NameTemplate: "{{ .ProjectName }}_{{ .Version }}",
				Gitea: config.Repo{
					Owner: s.owner,
					Name:  s.repoName,
				},
				Draft: s.isDraft,
			},
		},
		testctx.WithVersion("6.6.6"),
		testctx.WithGitInfo(context.GitInfo{
			CurrentTag:  s.tag,
			Commit:      s.commit,
			ShortCommit: s.commit[0:2],
			URL:         "https://gitea.com/goreleaser/goreleaser.git",
		}),
		func(ctx *context.Context) {
			ctx.PreRelease = s.isPrerelease
		},
		testctx.WithSemver(6, 6, 6, ""),
	)

	s.releaseID = 666
	s.releasePath = fmt.Sprintf("%v/%v", s.releasesPath, s.releaseID)
	s.handleString(http.MethodGet, "/api/v1/version", http.StatusOK, `{"version":"1.12.0"}`)
	newClient, err := gitea.NewClient(s.srv.URL)
	s.Require().NoError(err)
	s.client = &giteaClient{client: newClient}
}

func (s *GiteaReleasesTestSuite) TearDownTest() {
	s.srv.Close()
}

type GetExistingReleaseSuite struct {
	GiteaReleasesTestSuite
}

func (s *GetExistingReleaseSuite) TestNoReleases() {
	t := s.T()
	s.handleString(http.MethodGet, s.releasesPath, http.StatusOK, "[]")

	release, err := s.client.getExistingRelease(s.ctx, s.owner, s.repoName, s.tag)
	require.Nil(t, release)
	require.NoError(t, err)
}

func (s *GetExistingReleaseSuite) TestNoRepo() {
	t := s.T()
	s.handleString(http.MethodGet, s.releasesPath, http.StatusInternalServerError, "")

	release, err := s.client.getExistingRelease(s.ctx, s.owner, s.repoName, s.tag)
	require.Nil(t, release)
	require.Error(t, err)
}

func (s *GetExistingReleaseSuite) TestReleaseExists() {
	t := s.T()
	release := gitea.Release{TagName: s.tag}
	s.handleJSON(http.MethodGet, s.releasesPath, []gitea.Release{release})

	result, err := s.client.getExistingRelease(s.ctx, s.owner, s.repoName, s.tag)
	require.NotNil(t, result)
	require.Equal(t, *result, release)
	require.NoError(t, err)
}

func (s *GetExistingReleaseSuite) TestReleaseExistsOnFallbackSecondPage() {
	t := s.T()
	release := gitea.Release{TagName: s.tag}
	s.handle(http.MethodGet, s.releasesPath, func(w http.ResponseWriter, r *http.Request) {
		var releases []gitea.Release
		switch r.URL.Query().Get("page") {
		case "", "1":
			releases = []gitea.Release{{TagName: "older-tag"}}
		case "2":
			releases = []gitea.Release{release}
		default:
			releases = []gitea.Release{}
		}
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.NewEncoder(w).Encode(releases))
	})

	result, err := s.client.getExistingRelease(s.ctx, s.owner, s.repoName, s.tag)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, release, *result)
}

func TestGiteaGetExistingReleaseSuite(t *testing.T) {
	suite.Run(t, new(GetExistingReleaseSuite))
}

func TestGiteaGetExistingReleaseByTag(t *testing.T) {
	listed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		switch r.URL.Path {
		case "/api/v1/version":
			fmt.Fprint(w, `{"version":"1.22.0"}`)
		case "/api/v1/repos/owner/repo/releases/tags/v1.0.0":
			fmt.Fprint(w, `{"id":123,"tag_name":"v1.0.0"}`)
		case "/api/v1/repos/owner/repo/releases":
			listed = true
			http.Error(w, "unexpected release list", http.StatusInternalServerError)
		default:
			http.Error(w, "unexpected "+r.URL.Path, http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{API: srv.URL},
	})
	client, err := newGitea(ctx, "giteatoken")
	require.NoError(t, err)

	release, err := client.getExistingRelease(ctx, "owner", "repo", "v1.0.0")
	require.NoError(t, err)
	require.False(t, listed)
	require.NotNil(t, release)
	require.EqualValues(t, 123, release.ID)
}

// Gitea routes on the escaped path and unescapes the path parameter, so the
// `%2F` the SDK writes for a tag containing a slash still matches the
// single-segment by-tag route. No release listing is needed.
func TestGiteaGetExistingReleaseBySlashTag(t *testing.T) {
	listed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		switch r.URL.EscapedPath() {
		case "/api/v1/version":
			fmt.Fprint(w, `{"version":"1.22.0"}`)
		case "/api/v1/repos/owner/repo/releases/tags/release%2F1.2.3":
			fmt.Fprint(w, `{"id":123,"tag_name":"release/1.2.3"}`)
		case "/api/v1/repos/owner/repo/releases":
			listed = true
			http.Error(w, "unexpected release list", http.StatusInternalServerError)
		default:
			http.Error(w, "unexpected "+r.URL.EscapedPath(), http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{API: srv.URL},
	})
	client, err := newGitea(ctx, "giteatoken")
	require.NoError(t, err)

	release, err := client.getExistingRelease(ctx, "owner", "repo", "release/1.2.3")
	require.NoError(t, err)
	require.False(t, listed)
	require.NotNil(t, release)
	require.EqualValues(t, 123, release.ID)
}

type GiteacreateReleaseSuite struct {
	GiteaReleasesTestSuite
}

func (s *GiteacreateReleaseSuite) TestSuccess() {
	t := s.T()
	expectedRelease := gitea.Release{
		TagName:      s.tag,
		Target:       s.commit,
		Note:         s.description,
		IsDraft:      s.isDraft,
		IsPrerelease: s.isPrerelease,
	}
	s.handleJSON(http.MethodPost, s.releasesPath, &expectedRelease)

	release, err := s.client.createRelease(s.ctx, s.title, s.description)
	require.NoError(t, err)
	require.NotNil(t, release)
	require.Equal(t, expectedRelease, *release)
}

func (s *GiteacreateReleaseSuite) TestError() {
	t := s.T()
	s.handleString(http.MethodPost, s.releasesPath, http.StatusBadRequest, "")

	release, err := s.client.createRelease(s.ctx, s.title, s.description)
	require.Error(t, err)
	require.Nil(t, release)
}

func TestGiteacreateReleaseSuite(t *testing.T) {
	suite.Run(t, new(GiteacreateReleaseSuite))
}

type GiteaupdateReleaseSuite struct {
	GiteaReleasesTestSuite
}

func (s *GiteaupdateReleaseSuite) TestSuccess() {
	t := s.T()
	expectedRelease := gitea.Release{
		TagName:      s.tag,
		Target:       s.commit,
		Note:         s.description,
		IsDraft:      s.isDraft,
		IsPrerelease: s.isPrerelease,
	}
	s.handleJSON(http.MethodPatch, s.releasePath, &expectedRelease)

	release, err := s.client.updateRelease(s.ctx, s.title, s.description, s.releaseID)
	require.NoError(t, err)
	require.NotNil(t, release)
}

func (s *GiteaupdateReleaseSuite) TestError() {
	t := s.T()
	s.handleString(http.MethodPatch, s.releasePath, http.StatusBadRequest, "")

	release, err := s.client.updateRelease(s.ctx, s.title, s.description, s.releaseID)
	require.Error(t, err)
	require.Nil(t, release)
}

func (s *GiteaupdateReleaseSuite) TestGiteaCreateFile() {
	t := s.T()
	filePath := fmt.Sprintf("/api/v1/repos/%s/%s/contents/%s", s.owner, s.repoName, "file.txt")
	projectPath := fmt.Sprintf("/api/v1/repos/%s/%s", s.owner, s.repoName)

	s.handleString(http.MethodGet, filePath, http.StatusNotFound, "")
	s.handleString(http.MethodGet, projectPath, http.StatusOK, "")
	s.handleString(http.MethodPost, filePath, http.StatusCreated, `{
  "content": {
    "name": "test.file",
    "path": "test.file",
    "sha": "3b18e512dba79e4c8300dd08aeb37f8e728b8dad",
    "type": "file",
    "size": 12,
    "encoding": "base64",
    "content": "aGVsbG8gd29ybGQK"
  }
}`)

	author := config.CommitAuthor{Name: s.owner}
	repo := Repo{Owner: s.owner, Name: s.repoName}
	content := []byte("hello world")
	path := "file.txt"
	message := "add hello world"
	err := s.client.CreateFile(s.ctx, author, repo, content, path, message)
	require.NoError(t, err)
}

func TestGiteaupdateReleaseSuite(t *testing.T) {
	suite.Run(t, new(GiteaupdateReleaseSuite))
}

type GiteaCreateReleaseSuite struct {
	GiteaReleasesTestSuite
}

func (s *GiteaCreateReleaseSuite) TestTemplateError() {
	t := s.T()
	s.ctx.Config.Release.NameTemplate = "{{ .NoKeyLikeThat }}"

	releaseID, err := s.client.CreateRelease(s.ctx, s.description)
	require.Empty(t, releaseID)
	require.Error(t, err)
}

func (s *GiteaCreateReleaseSuite) TestErrorGettingExistingRelease() {
	t := s.T()
	s.handleString(http.MethodGet, s.releasesPath, http.StatusNotFound, "")

	releaseID, err := s.client.CreateRelease(s.ctx, s.description)
	require.Empty(t, releaseID)
	require.Error(t, err)
}

func (s *GiteaCreateReleaseSuite) TestErrorUpdatingRelease() {
	t := s.T()
	expectedRelease := gitea.Release{TagName: s.tag}
	s.handleJSON(http.MethodGet, s.releasesPath, []gitea.Release{expectedRelease})
	s.handleString(http.MethodPatch, s.releasePath, http.StatusBadRequest, "")

	releaseID, err := s.client.CreateRelease(s.ctx, s.description)
	require.Empty(t, releaseID)
	require.Error(t, err)
}

func (s *GiteaCreateReleaseSuite) TestSuccessUpdatingRelease() {
	t := s.T()
	expectedRelease := gitea.Release{
		ID:           666,
		TagName:      s.tag,
		Target:       s.commit,
		Note:         s.description,
		IsDraft:      s.isDraft,
		IsPrerelease: s.isPrerelease,
	}
	s.handleJSON(http.MethodGet, s.releasesPath, []gitea.Release{expectedRelease})
	s.handleJSON(http.MethodPatch, s.releasePath, &expectedRelease)

	newDescription := "NewDescription"
	releaseID, err := s.client.CreateRelease(s.ctx, newDescription)
	require.Equal(t, fmt.Sprint(expectedRelease.ID), releaseID)
	require.NoError(t, err)
}

func (s *GiteaCreateReleaseSuite) TestErrorCreatingRelease() {
	t := s.T()
	s.handleString(http.MethodGet, s.releasesPath, http.StatusOK, "[]")
	s.handleString(http.MethodPost, s.releasesPath, http.StatusBadRequest, "")

	releaseID, err := s.client.CreateRelease(s.ctx, s.description)
	require.Empty(t, releaseID)
	require.Error(t, err)
}

func (s *GiteaCreateReleaseSuite) TestSuccessCreatingRelease() {
	t := s.T()
	s.handleString(http.MethodGet, s.releasesPath, http.StatusOK, "[]")
	expectedRelease := gitea.Release{
		ID:           666,
		TagName:      s.tag,
		Target:       s.commit,
		Note:         s.description,
		IsDraft:      s.isDraft,
		IsPrerelease: s.isPrerelease,
	}
	s.handleJSON(http.MethodPost, s.releasesPath, &expectedRelease)

	releaseID, err := s.client.CreateRelease(s.ctx, s.description)
	require.Equal(t, fmt.Sprint(expectedRelease.ID), releaseID)
	require.NoError(t, err)
}

func TestGiteaCreateReleaseSuite(t *testing.T) {
	suite.Run(t, new(GiteaCreateReleaseSuite))
}

type GiteaUploadSuite struct {
	GiteaReleasesTestSuite
	artifact               *artifact.Artifact
	releaseAttachmentsPath string
}

func (s *GiteaUploadSuite) SetupTest() {
	t := s.T()
	s.GiteaReleasesTestSuite.SetupTest()
	file, err := os.CreateTemp(t.TempDir(), "gitea_test_tempfile")
	require.NoError(t, err)
	require.NotNil(t, file)
	_ = file.Close()
	s.artifact = &artifact.Artifact{Name: "ArtifactName", Path: file.Name()}
	s.releaseAttachmentsPath = fmt.Sprintf("%v/assets", s.releasePath)
}

func (s *GiteaUploadSuite) TearDownTest() {
	s.GiteaReleasesTestSuite.TearDownTest()
}

func (s *GiteaUploadSuite) TestErrorParsingReleaseID() {
	t := s.T()
	err := s.client.Upload(s.ctx, "notint", s.artifact)
	require.EqualError(t, err, "strconv.ParseInt: parsing \"notint\": invalid syntax")
}

func (s *GiteaUploadSuite) TestErrorCreatingReleaseAttachment() {
	t := s.T()
	s.handleString(http.MethodPost, s.releaseAttachmentsPath, http.StatusBadRequest, "")

	err := s.client.Upload(s.ctx, fmt.Sprint(s.releaseID), s.artifact)
	require.ErrorContains(t, err, "unknown API error: 400")
}

func (s *GiteaUploadSuite) TestSuccess() {
	t := s.T()
	s.handleJSON(http.MethodPost, s.releaseAttachmentsPath, &gitea.Attachment{})

	err := s.client.Upload(s.ctx, fmt.Sprint(s.releaseID), s.artifact)
	require.NoError(t, err)
}

func TestGiteaUploadSuite(t *testing.T) {
	suite.Run(t, new(GiteaUploadSuite))
}

// GiteaReplaceAssetsSuite uploads into an existing release that already has
// assets: Gitea accepts several assets with the same name, so the client must
// find them itself.
type GiteaReplaceAssetsSuite struct {
	GiteaReleasesTestSuite
	mu       sync.Mutex
	requests []string
	deleted  int
}

func (s *GiteaReplaceAssetsSuite) SetupTest() {
	s.GiteaReleasesTestSuite.SetupTest()
	s.requests = nil
	s.deleted = http.StatusNoContent
	s.handleJSON(http.MethodGet, s.releasesPath, []gitea.Release{{
		ID:      s.releaseID,
		TagName: s.tag,
		Attachments: []*gitea.Attachment{
			{ID: 1, Name: "app.tar.gz"},
			{ID: 2, Name: "app.tar.gz"},
			{ID: 3, Name: "checksums.txt"},
		},
	}})
	s.handleJSON(http.MethodPatch, s.releasePath, &gitea.Release{ID: s.releaseID, TagName: s.tag})
	s.handle(http.MethodPost, s.releasePath+"/assets", func(w http.ResponseWriter, r *http.Request) {
		_, header, err := r.FormFile("attachment")
		if !s.NoError(err) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.record("upload " + header.Filename)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"id":4,"name":%q}`, header.Filename)
	})
	for _, id := range []int{1, 2, 3} {
		s.handle(http.MethodDelete, fmt.Sprintf("%s/assets/%d", s.releasePath, id), func(w http.ResponseWriter, _ *http.Request) {
			s.record(fmt.Sprintf("delete %d", id))
			w.WriteHeader(s.deleted)
		})
	}

	releaseID, err := s.client.CreateRelease(s.ctx, s.description)
	s.Require().NoError(err)
	s.Require().Equal(fmt.Sprint(s.releaseID), releaseID)
}

func (s *GiteaReplaceAssetsSuite) record(request string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, request)
}

func (s *GiteaReplaceAssetsSuite) upload(name string) error {
	s.T().Helper()
	path := filepath.Join(s.T().TempDir(), name)
	s.Require().NoError(os.WriteFile(path, []byte("new "+name), 0o644))
	return s.client.Upload(s.ctx, fmt.Sprint(s.releaseID), &artifact.Artifact{Name: name, Path: path})
}

func (s *GiteaReplaceAssetsSuite) TestRefusesDuplicateByDefault() {
	err := s.upload("app.tar.gz")
	s.Require().EqualError(err, `release already has an asset named "app.tar.gz", delete it or set release.replace_existing_artifacts`)
	s.Require().Empty(s.requests)
}

func (s *GiteaReplaceAssetsSuite) TestUploadsNewName() {
	s.Require().NoError(s.upload("app.zip"))
	s.Require().Equal([]string{"upload app.zip"}, s.requests)
}

func (s *GiteaReplaceAssetsSuite) TestReplacesAfterUploading() {
	s.ctx.Config.Release.ReplaceExistingArtifacts = true
	s.Require().NoError(s.upload("app.tar.gz"))
	s.Require().Equal([]string{"upload app.tar.gz", "delete 1", "delete 2"}, s.requests)
}

func (s *GiteaReplaceAssetsSuite) TestReplaceIgnoresAlreadyDeletedAsset() {
	s.ctx.Config.Release.ReplaceExistingArtifacts = true
	s.deleted = http.StatusNotFound
	s.Require().NoError(s.upload("checksums.txt"))
	s.Require().Equal([]string{"upload checksums.txt", "delete 3"}, s.requests)
}

func (s *GiteaReplaceAssetsSuite) TestReplaceDeleteError() {
	s.ctx.Config.Release.ReplaceExistingArtifacts = true
	s.deleted = http.StatusForbidden
	err := s.upload("checksums.txt")
	s.Require().ErrorContains(err, `uploaded "checksums.txt", but could not delete the asset it replaces`)
	s.Require().Equal([]string{"upload checksums.txt", "delete 3"}, s.requests)
}

func (s *GiteaReplaceAssetsSuite) TestRefusesSameNameTwiceInOneRun() {
	s.ctx.Config.Release.ReplaceExistingArtifacts = true
	s.Require().NoError(s.upload("app.zip"))
	err := s.upload("app.zip")
	s.Require().EqualError(err, `another artifact is also named "app.zip", only one of them can be uploaded`)
	s.Require().Equal([]string{"upload app.zip"}, s.requests)
}

func (s *GiteaReplaceAssetsSuite) TestKeepsPreviousAssetWhenUploadFails() {
	s.ctx.Config.Release.ReplaceExistingArtifacts = true
	s.handleString(http.MethodPost, s.releasePath+"/assets", http.StatusBadRequest, "")
	s.Require().Error(s.upload("app.tar.gz"))
	s.Require().Empty(s.requests)
}

func TestGiteaReplaceAssetsSuite(t *testing.T) {
	suite.Run(t, new(GiteaReplaceAssetsSuite))
}

func TestGiteaReleaseURLTemplate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name            string
		downloadURL     string
		wantDownloadURL string
		wantErr         bool
	}{
		{
			name:            "string_url",
			downloadURL:     "https://gitea.com",
			wantDownloadURL: "https://gitea.com/owner/name/releases/download/{{ urlPathEscape .Tag }}/{{ .ArtifactName }}",
		},
		{
			name:            "download_url_template",
			downloadURL:     "{{ .Env.GORELEASER_TEST_GITEA_URLS_DOWNLOAD }}",
			wantDownloadURL: "https://gitea.mycompany.com/owner/name/releases/download/{{ urlPathEscape .Tag }}/{{ .ArtifactName }}",
		},
		{
			name:        "download_url_template_invalid_value",
			downloadURL: "{{ .Env.GORELEASER_NOT_EXISTS }}",
			wantErr:     true,
		},
		{
			name:        "download_url_template_invalid",
			downloadURL: "{{.dddddddddd",
			wantErr:     true,
		},
	}

	srv := fakeGitea(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Env: []string{
					"GORELEASER_TEST_GITEA_URLS_DOWNLOAD=https://gitea.mycompany.com",
				},
				GiteaURLs: config.GiteaURLs{
					API:      srv.URL,
					Download: tt.downloadURL,
				},
				Release: config.Release{
					Gitea: config.Repo{
						Owner: "owner",
						Name:  "name",
					},
				},
			})

			client, err := newGitea(ctx, ctx.Token)
			require.NoError(t, err)

			urlTpl, err := client.ReleaseURLTemplate(ctx)
			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			require.Equal(t, tt.wantDownloadURL, urlTpl)
		})
	}
}

func TestGiteaGetDefaultBranch(t *testing.T) {
	t.Parallel()
	totalRequests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		totalRequests++
		defer r.Body.Close()

		if strings.HasSuffix(r.URL.Path, "api/v1/version") {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "{\"version\":\"1.12.0\"}")
		} else {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "{}")
		}
	}))
	defer srv.Close()

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{
			API: srv.URL,
		},
	})

	client, err := newGitea(ctx, "test-token")
	require.NoError(t, err)
	repo := Repo{
		Owner:  "someone",
		Name:   "something",
		Branch: "somebranch",
	}

	_, err = client.getDefaultBranch(ctx, repo)
	require.NoError(t, err)
	require.Equal(t, 2, totalRequests)
}

func TestGiteaGetDefaultBranchErr(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		if strings.HasSuffix(r.URL.Path, "api/v1/version") {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "{\"version\":\"1.12.0\"}")
		} else {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, "{}")
		}
	}))
	defer srv.Close()

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{
			API: srv.URL,
		},
	})

	client, err := newGitea(ctx, "test-token")
	require.NoError(t, err)
	repo := Repo{
		Owner:  "someone",
		Name:   "something",
		Branch: "somebranch",
	}

	_, err = client.getDefaultBranch(ctx, repo)
	require.Error(t, err)
}

func TestGiteaCanRelease(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{"push allowed", http.StatusOK, `{"permissions":{"push":true}}`, ""},
		{"push denied", http.StatusOK, `{"permissions":{"push":false}}`, "push permission"},
		{"permissions absent", http.StatusOK, `{}`, ""},
		{"api error", http.StatusNotFound, `{}`, "could not check release permissions"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer r.Body.Close()
				if strings.HasSuffix(r.URL.Path, "api/v1/version") {
					w.WriteHeader(http.StatusOK)
					fmt.Fprint(w, `{"version":"1.22.0"}`)
					return
				}
				if r.URL.Path == "/api/v1/repos/someone/something" {
					w.WriteHeader(tt.status)
					fmt.Fprint(w, tt.body)
					return
				}
				t.Errorf("unhandled request: %s %s", r.Method, r.URL.Path)
			}))
			defer srv.Close()

			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				GiteaURLs: config.GiteaURLs{API: srv.URL},
				Release: config.Release{
					Gitea: config.Repo{Owner: "someone", Name: "something"},
				},
			})

			client, err := newGitea(ctx, "test-token")
			require.NoError(t, err)

			err = client.CanRelease(ctx)
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}
		})
	}
}

func TestGiteaChangelog(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		if strings.HasSuffix(r.URL.Path, "api/v1/version") {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "{\"version\":\"1.22.0\"}")
		}
		if r.URL.Path == "/api/v1/repos/someone/something/compare/v1.0.0...v1.1.0" {
			bts, err := json.Marshal(gitea.Compare{
				TotalCommits: 1,
				Commits: []*gitea.Commit{
					{
						CommitMeta: &gitea.CommitMeta{
							SHA: "2efbc15d0904f5f966355967a4eedd61a8006660",
						},
						RepoCommit: &gitea.RepoCommit{
							Message: "chore: commit without author",
						},
					},
					{
						CommitMeta: &gitea.CommitMeta{
							SHA: "c8488dc825debca26ade35aefca234b142a515c9",
						},
						Author: &gitea.User{
							UserName: "johndoe",
							FullName: "John Doe",
							Email:    "nope@nope.nope",
						},
						RepoCommit: &gitea.RepoCommit{
							Message: "feat: impl something\n\nnsome other lines",
							Author: &gitea.CommitUser{
								Name:  "John Doe",
								Email: "nope@nope.nope",
							},
						},
					},
				},
			})
			assert.NoError(t, err)
			_, err = w.Write(bts)
			assert.NoError(t, err)
		}
	}))
	defer srv.Close()

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{
			API: srv.URL,
		},
	})

	client, err := newGitea(ctx, "test-token")
	require.NoError(t, err)
	repo := Repo{
		Owner:  "someone",
		Name:   "something",
		Branch: "somebranch",
	}

	result, err := client.Changelog(ctx, repo, "v1.0.0", "v1.1.0")
	require.NoError(t, err)
	require.Equal(t, []ChangelogItem{
		{
			SHA:     "2efbc15d0904f5f966355967a4eedd61a8006660",
			Message: "chore: commit without author",
		},
		{
			SHA:     "c8488dc825debca26ade35aefca234b142a515c9",
			Message: "feat: impl something",
			Authors: []Author{{
				Username: "johndoe",
				Name:     "John Doe",
				Email:    "nope@nope.nope",
			}},
			AuthorUsername: "johndoe",
			AuthorName:     "John Doe",
			AuthorEmail:    "nope@nope.nope",
		},
	}, result)
}

func TestGiteatGetInstanceURL(t *testing.T) {
	t.Parallel()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{
			API: "http://our.internal.gitea.media/api/v1",
		},
	})

	url, err := getInstanceURL(ctx)
	require.NoError(t, err)
	require.Equal(t, "http://our.internal.gitea.media", url)
}

func TestGiteaGetInstanceURLTemplateError(t *testing.T) {
	t.Parallel()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{GiteaURLs: config.GiteaURLs{API: "{{ .NoKeyLikeThat }}"}})
	_, err := getInstanceURL(ctx)
	require.Error(t, err)
}

func TestGiteaGetInstanceURLEmpty(t *testing.T) {
	t.Parallel()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{GiteaURLs: config.GiteaURLs{API: ""}})
	_, err := getInstanceURL(ctx)
	require.Error(t, err)
}

func TestGiteaNewGiteaInstanceURLError(t *testing.T) {
	t.Parallel()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{GiteaURLs: config.GiteaURLs{API: "{{ .NoKeyLikeThat }}"}})
	_, err := newGitea(ctx, "giteatoken")
	require.Error(t, err)
}

func TestGiteaNewGiteaPreservesSubpath(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		if r.URL.Path != "/forge/api/v1/version" {
			http.Error(w, "unexpected "+r.URL.Path, http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `{"version":"1.22.0"}`)
	}))
	t.Cleanup(srv.Close)

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{API: srv.URL + "/forge/api/v1"},
	})
	_, err := newGitea(ctx, "giteatoken")
	require.NoError(t, err)
}

func TestGiteaVersionRequestUsesReleaseContext(t *testing.T) {
	entered := make(chan struct{}, 1)
	releaseResponse := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		if r.URL.Path != "/api/v1/version" {
			http.Error(w, "unexpected "+r.URL.Path, http.StatusInternalServerError)
			return
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		<-releaseResponse
		fmt.Fprint(w, `{"version":"1.22.0"}`)
	}))
	t.Cleanup(srv.Close)

	baseCtx, cancel := stdctx.WithCancel(t.Context())
	ctx := testctx.WrapWithCfg(baseCtx, config.Project{
		GiteaURLs: config.GiteaURLs{API: srv.URL},
	})

	done := make(chan error, 1)
	go func() {
		_, err := newGitea(ctx, "giteatoken")
		done <- err
	}()

	select {
	case <-entered:
	case <-time.After(time.Second):
		close(releaseResponse)
		t.Fatal("timed out waiting for Gitea version request")
	}

	cancel()
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(time.Second):
		close(releaseResponse)
		t.Fatalf("Gitea version request did not return after cancellation: %v", <-done)
	}
	close(releaseResponse)
}

func TestGiteaChangelogRequestUsesReleaseContext(t *testing.T) {
	entered := make(chan struct{}, 1)
	releaseResponse := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		switch r.URL.Path {
		case "/api/v1/version":
			fmt.Fprint(w, `{"version":"1.22.0"}`)
		case "/api/v1/repos/someone/something/compare/v1.0.0...v1.1.0":
			select {
			case entered <- struct{}{}:
			default:
			}
			<-releaseResponse
			fmt.Fprint(w, `{"commits":[]}`)
		default:
			http.Error(w, "unexpected "+r.URL.Path, http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)

	baseCtx, cancel := stdctx.WithCancel(t.Context())
	ctx := testctx.WrapWithCfg(baseCtx, config.Project{
		GiteaURLs: config.GiteaURLs{API: srv.URL},
	})
	client, err := newGitea(ctx, "giteatoken")
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		_, err := client.Changelog(ctx, Repo{Owner: "someone", Name: "something"}, "v1.0.0", "v1.1.0")
		done <- err
	}()

	select {
	case <-entered:
	case <-time.After(time.Second):
		close(releaseResponse)
		t.Fatal("timed out waiting for Gitea compare request")
	}

	cancel()
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(time.Second):
		close(releaseResponse)
		t.Fatalf("Gitea compare request did not return after cancellation: %v", <-done)
	}
	close(releaseResponse)
}

func TestGiteaCreateFileNewFile(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		switch {
		case r.URL.Path == "/api/v1/version":
			fmt.Fprint(w, `{"version":"1.12.0"}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/repos/owner/repo/contents/") && r.Method == http.MethodGet:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"not found"}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/repos/owner/repo/contents/") && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"content":{"name":"test.rb","path":"test.rb"}}`)
		default:
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "{}")
		}
	}))
	t.Cleanup(srv.Close)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{GiteaURLs: config.GiteaURLs{API: srv.URL}})
	client, err := newGitea(ctx, "giteatoken")
	require.NoError(t, err)
	err = client.CreateFile(ctx, config.CommitAuthor{Name: "user", Email: "u@e.com"}, Repo{Owner: "owner", Name: "repo", Branch: "main"}, []byte("content"), "test.rb", "add test")
	require.NoError(t, err)
}

func TestGiteaCreateFileUpdateExisting(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		switch {
		case r.URL.Path == "/api/v1/version":
			fmt.Fprint(w, `{"version":"1.12.0"}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/repos/owner/repo/contents/") && r.Method == http.MethodGet:
			fmt.Fprint(w, `{"name":"test.rb","path":"test.rb","sha":"abc123","type":"file","content":"Y29udGVudA=="}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/repos/owner/repo/contents/") && r.Method == http.MethodPut:
			fmt.Fprint(w, `{"content":{"name":"test.rb","path":"test.rb"}}`)
		default:
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "{}")
		}
	}))
	t.Cleanup(srv.Close)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{GiteaURLs: config.GiteaURLs{API: srv.URL}})
	client, err := newGitea(ctx, "giteatoken")
	require.NoError(t, err)
	err = client.CreateFile(ctx, config.CommitAuthor{Name: "user", Email: "u@e.com"}, Repo{Owner: "owner", Name: "repo", Branch: "main"}, []byte("new content"), "test.rb", "update test")
	require.NoError(t, err)
}

func TestGiteaCreateFileGetContentsError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		switch {
		case r.URL.Path == "/api/v1/version":
			fmt.Fprint(w, `{"version":"1.12.0"}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/repos/owner/repo/contents/"):
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":"server error"}`)
		default:
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "{}")
		}
	}))
	t.Cleanup(srv.Close)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{GiteaURLs: config.GiteaURLs{API: srv.URL}})
	client, err := newGitea(ctx, "giteatoken")
	require.NoError(t, err)
	err = client.CreateFile(ctx, config.CommitAuthor{Name: "user", Email: "u@e.com"}, Repo{Owner: "owner", Name: "repo", Branch: "main"}, []byte("content"), "test.rb", "add test")
	require.Error(t, err)
}

func TestGiteaCreateFileUpdateError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		switch {
		case r.URL.Path == "/api/v1/version":
			fmt.Fprint(w, `{"version":"1.12.0"}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/repos/owner/repo/contents/") && r.Method == http.MethodGet:
			fmt.Fprint(w, `{"name":"test.rb","path":"test.rb","sha":"abc123","type":"file","content":"Y29udGVudA=="}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/repos/owner/repo/contents/") && r.Method == http.MethodPut:
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":"server error"}`)
		default:
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "{}")
		}
	}))
	t.Cleanup(srv.Close)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{GiteaURLs: config.GiteaURLs{API: srv.URL}})
	client, err := newGitea(ctx, "giteatoken")
	require.NoError(t, err)
	err = client.CreateFile(ctx, config.CommitAuthor{Name: "user", Email: "u@e.com"}, Repo{Owner: "owner", Name: "repo", Branch: "main"}, []byte("updated"), "test.rb", "update test")
	require.Error(t, err)
}

func TestGiteaCreateFileCreateError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		switch {
		case r.URL.Path == "/api/v1/version":
			fmt.Fprint(w, `{"version":"1.12.0"}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/repos/owner/repo/contents/") && r.Method == http.MethodGet:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"not found"}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/repos/owner/repo/contents/") && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":"server error"}`)
		default:
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "{}")
		}
	}))
	t.Cleanup(srv.Close)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{GiteaURLs: config.GiteaURLs{API: srv.URL}})
	client, err := newGitea(ctx, "giteatoken")
	require.NoError(t, err)
	err = client.CreateFile(ctx, config.CommitAuthor{Name: "user", Email: "u@e.com"}, Repo{Owner: "owner", Name: "repo", Branch: "main"}, []byte("content"), "test.rb", "add test")
	require.Error(t, err)
}

func TestGiteaCreateFileDefaultBranchFallback(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		switch {
		case r.URL.Path == "/api/v1/version":
			fmt.Fprint(w, `{"version":"1.12.0"}`)
		case r.URL.Path == "/api/v1/repos/owner/repo" && r.Method == http.MethodGet:
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":"server error"}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/repos/owner/repo/contents/") && r.Method == http.MethodGet:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"not found"}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/repos/owner/repo/contents/") && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"content":{"name":"test.rb","path":"test.rb"}}`)
		default:
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "{}")
		}
	}))
	t.Cleanup(srv.Close)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{GiteaURLs: config.GiteaURLs{API: srv.URL}})
	client, err := newGitea(ctx, "giteatoken")
	require.NoError(t, err)
	err = client.CreateFile(ctx, config.CommitAuthor{Name: "user", Email: "u@e.com"}, Repo{Owner: "owner", Name: "repo"}, []byte("content"), "test.rb", "add test")
	require.NoError(t, err)
}

func TestGiteaCreateFileDefaultBranchError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		if r.URL.Path == "/api/v1/version" {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"version":"1.12.0"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/repos/someone/something") && r.Method == http.MethodGet {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":"server error"}`)
			return
		}
		if strings.Contains(r.URL.Path, "/contents/newfile.txt") {
			if r.Method == http.MethodGet {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusCreated)
				fmt.Fprint(w, `{"content":{"name":"newfile.txt","path":"newfile.txt","sha":"abc123"}}`)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "{}")
	}))
	t.Cleanup(srv.Close)

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{API: srv.URL},
	})
	client, err := newGitea(ctx, "giteatoken")
	require.NoError(t, err)

	// No branch specified, getDefaultBranch will fail, falls back to server default
	repo := Repo{Owner: "someone", Name: "something"}
	err = client.CreateFile(ctx, config.CommitAuthor{Name: "test", Email: "test@test.com"}, repo, []byte("content"), "newfile.txt", "test commit")
	require.NoError(t, err)
}

func TestGiteaCloseMilestoneSuccess(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		if r.URL.Path == "/api/v1/version" {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"version":"1.12.0"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/milestones") && r.Method == http.MethodGet {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `[{"id":1,"title":"v1.0.0","state":"open"}]`)
			return
		}
		if strings.Contains(r.URL.Path, "/milestones/") && r.Method == http.MethodPatch {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"id":1,"title":"v1.0.0","state":"closed"}`)
			return
		}
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "{}")
	}))
	t.Cleanup(srv.Close)

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{API: srv.URL},
	})
	client, err := newGitea(ctx, "giteatoken")
	require.NoError(t, err)

	repo := Repo{Owner: "someone", Name: "something"}
	err = client.CloseMilestone(ctx, repo, "v1.0.0")
	require.NoError(t, err)
}

func TestGiteaCloseMilestoneNotFound(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		if r.URL.Path == "/api/v1/version" {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"version":"1.12.0"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/milestones") && r.Method == http.MethodGet {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `[{"id":1,"title":"v1.0.0","state":"open"}]`)
			return
		}
		if strings.Contains(r.URL.Path, "/milestones/") && r.Method == http.MethodPatch {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"milestone not found"}`)
			return
		}
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "{}")
	}))
	t.Cleanup(srv.Close)

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{API: srv.URL},
	})
	client, err := newGitea(ctx, "giteatoken")
	require.NoError(t, err)

	repo := Repo{Owner: "someone", Name: "something"}
	err = client.CloseMilestone(ctx, repo, "v1.0.0")
	require.ErrorAs(t, err, &ErrNoMilestoneFound{})
}

func TestGiteaPublishRelease(t *testing.T) {
	t.Parallel()
	client := &giteaClient{}
	ctx := testctx.Wrap(t.Context())
	require.NoError(t, client.PublishRelease(ctx, "123"))
}

func TestGiteaChangelogUsesGitAuthorWhenAccountIsEmpty(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		if strings.HasSuffix(r.URL.Path, "api/v1/version") {
			fmt.Fprint(w, `{"version":"1.22.0"}`)
		}
		if r.URL.Path == "/api/v1/repos/someone/something/compare/v1.0.0...v1.1.0" {
			bts, err := json.Marshal(gitea.Compare{
				TotalCommits: 1,
				Commits: []*gitea.Commit{
					{
						CommitMeta: &gitea.CommitMeta{
							SHA: "c8488dc825debca26ade35aefca234b142a515c9",
						},
						// A Gitea user with no display name and a hidden email,
						// which the API returns as an empty name and email.
						Author: &gitea.User{
							UserName: "janedoe",
						},
						RepoCommit: &gitea.RepoCommit{
							Message: "fix: impl something",
							Author: &gitea.CommitUser{
								Name:  "Jane Doe",
								Email: "jane@example.com",
							},
						},
					},
				},
			})
			assert.NoError(t, err)
			_, err = w.Write(bts)
			assert.NoError(t, err)
		}
	}))
	defer srv.Close()

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		GiteaURLs: config.GiteaURLs{
			API: srv.URL,
		},
	})

	client, err := newGitea(ctx, "test-token")
	require.NoError(t, err)
	repo := Repo{
		Owner:  "someone",
		Name:   "something",
		Branch: "somebranch",
	}

	result, err := client.Changelog(ctx, repo, "v1.0.0", "v1.1.0")
	require.NoError(t, err)
	require.Equal(t, []ChangelogItem{
		{
			SHA:     "c8488dc825debca26ade35aefca234b142a515c9",
			Message: "fix: impl something",
			Authors: []Author{{
				Username: "janedoe",
				Name:     "Jane Doe",
				Email:    "jane@example.com",
			}},
			AuthorUsername: "janedoe",
			AuthorName:     "Jane Doe",
			AuthorEmail:    "jane@example.com",
		},
	}, result)
}
