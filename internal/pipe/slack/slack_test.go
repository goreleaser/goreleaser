package slack

import (
	"bytes"
	stdctx "context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/gio"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/internal/yaml"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/slack-go/slack"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStringer(t *testing.T) {
	require.Equal(t, "slack", Pipe{}.String())
}

func TestDefault(t *testing.T) {
	ctx := testctx.Wrap(t.Context())
	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, defaultMessageTemplate, ctx.Config.Announce.Slack.MessageTemplate)
}

func TestAnnounceInvalidTemplate(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Announce: config.Announce{
			Slack: config.Slack{
				MessageTemplate: "{{ .Foo }",
			},
		},
	})

	testlib.RequireTemplateError(t, Pipe{}.Announce(ctx))
}

func TestAnnounceWithQuotes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("SLACK_WEBHOOK", srv.URL)
	t.Setenv("USER", "bot-mc-botyson")

	t.Run("with a plain message", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Announce: config.Announce{
				Slack: config.Slack{
					MessageTemplate: "{{ envOrDefault \"USER\" \"\" }}",
				},
			},
		})

		require.NoError(t, Pipe{}.Announce(ctx))
	})

	t.Run("with rich text", func(t *testing.T) {
		var project config.Project
		require.NoError(t, yaml.Unmarshal(goodRichSlackConfWithEnv(), &project))
		ctx := testctx.WrapWithCfg(t.Context(), project)
		blocks, attachments, err := parseAdvancedFormatting(ctx)
		require.NoError(t, err)
		assert.Len(t, blocks.BlockSet, 2)

		blocksBody, err := json.Marshal(blocks.BlockSet)
		require.NoError(t, err)

		assert.Contains(t, string(blocksBody), `The current user is bot-mc-botyson`)
		assert.Contains(t, string(blocksBody), `The current user is bot-mc-botyson\nnewline!`)

		assert.Len(t, attachments, 1)
		attachmentsBody, err := json.Marshal(attachments)
		require.NoError(t, err)
		assert.Contains(t, string(attachmentsBody), `The current user is bot-mc-botyson\n\nIncluding newlines\n`)
	})
}

func TestAnnounceCancelsPendingWebhook(t *testing.T) {
	releaseResponse := make(chan struct{})
	requestReceived := make(chan struct{})
	var receivedOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedOnce.Do(func() {
			close(requestReceived)
		})
		select {
		case <-releaseResponse:
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(releaseResponse)
		srv.Close()
	})
	t.Setenv("SLACK_WEBHOOK", srv.URL)

	parent, cancel := stdctx.WithCancel(t.Context())
	ctx := testctx.WrapWithCfg(parent, config.Project{
		Announce: config.Announce{
			Slack: config.Slack{
				MessageTemplate: "hello",
			},
		},
	})

	errCh := make(chan error, 1)
	go func() {
		errCh <- Pipe{}.Announce(ctx)
	}()

	select {
	case <-requestReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Slack webhook request")
	}

	cancel()

	select {
	case err := <-errCh:
		require.ErrorIs(t, err, stdctx.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Slack webhook cancellation")
	}
}

func TestAnnounceMissingEnv(t *testing.T) {
	t.Setenv("SLACK_WEBHOOK", "")
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Announce: config.Announce{
			Slack: config.Slack{},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.EqualError(t, Pipe{}.Announce(ctx), `env: environment variable "SLACK_WEBHOOK" should not be empty`)
}

type resetTransport struct{}

func (resetTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("read tcp 10.0.0.1:1234->10.0.0.2:443: read: connection reset by peer")
}

func TestAnnounceDoesNotLeakSecretURLOnNetworkError(t *testing.T) {
	const secret = "synthetic-slack-webhook-secret"
	t.Setenv("SLACK_WEBHOOK", "https://hooks.slack.com/services/T000/B000/"+secret)

	prevTransport := http.DefaultTransport
	http.DefaultTransport = resetTransport{}
	t.Cleanup(func() { http.DefaultTransport = prevTransport })

	var logs bytes.Buffer
	prevLog := log.Log
	log.Log = log.New(gio.Safe(&logs))
	log.SetLevel(log.DebugLevel)
	t.Cleanup(func() { log.Log = prevLog })

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foo",
		Retry:       config.Retry{Attempts: 2, Delay: time.Millisecond, MaxDelay: time.Millisecond},
		Announce:    config.Announce{Slack: config.Slack{}},
	})
	require.NoError(t, Pipe{}.Default(ctx))

	err := Pipe{}.Announce(ctx)
	require.Error(t, err)
	require.Contains(t, err.Error(), "connection reset by peer")
	require.Contains(t, logs.String(), "retrying")
	require.NotContains(t, logs.String(), secret)
	require.NotContains(t, err.Error(), secret)
}

func TestAnnounceDoesNotLeakMalformedWebhookURL(t *testing.T) {
	tests := []struct {
		name        string
		webhook     string
		secret      string
		wantContain string
	}{
		{
			name:        "unparsable url",
			webhook:     "://hooks.slack.com/services/T000/B000/synthetic-slack-malformed-secret",
			secret:      "synthetic-slack-malformed-secret",
			wantContain: `parse "$SLACK_WEBHOOK"`,
		},
		{
			name:        "opaque url",
			webhook:     "https:hooks.slack.com/services/T000/B000/synthetic-slack-opaque-secret",
			secret:      "synthetic-slack-opaque-secret",
			wantContain: `"$SLACK_WEBHOOK"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SLACK_WEBHOOK", tc.webhook)

			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				ProjectName: "foo",
				Retry:       config.Retry{Attempts: 1},
				Announce:    config.Announce{Slack: config.Slack{}},
			})
			require.NoError(t, Pipe{}.Default(ctx))

			err := Pipe{}.Announce(ctx)
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.wantContain)
			require.NotContains(t, err.Error(), tc.secret)
		})
	}
}

func TestSkip(t *testing.T) {
	t.Run("skip", func(t *testing.T) {
		skip, err := Pipe{}.Skip(testctx.Wrap(t.Context()))
		require.NoError(t, err)
		require.True(t, skip)
	})

	t.Run("dont skip", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Announce: config.Announce{
				Slack: config.Slack{
					Enabled: "true",
				},
			},
		})

		skip, err := Pipe{}.Skip(ctx)
		require.NoError(t, err)
		require.False(t, skip)
	})
}

const testVersion = "v1.2.3"

func TestParseRichText(t *testing.T) {
	t.Parallel()

	t.Run("parse only - full slack config with blocks and attachments", func(t *testing.T) {
		t.Parallel()
		var project config.Project
		require.NoError(t, yaml.Unmarshal(goodRichSlackConf(), &project))
		ctx := testctx.WrapWithCfg(t.Context(), project, testctx.WithVersion(testVersion))
		blocks, attachments, err := parseAdvancedFormatting(ctx)
		require.NoError(t, err)
		require.Len(t, blocks.BlockSet, 4)
		require.Len(t, attachments, 2)
	})

	t.Run("parse only - slack config with bad blocks", func(t *testing.T) {
		t.Parallel()
		var project config.Project
		require.NoError(t, yaml.Unmarshal(badBlocksSlackConf(), &project))
		ctx := testctx.WrapWithCfg(t.Context(), project, testctx.WithVersion(testVersion))
		_, _, err := parseAdvancedFormatting(ctx)
		require.ErrorContains(t, err, "json")
	})

	t.Run("parse only - slack config with bad attachments", func(t *testing.T) {
		t.Parallel()
		var project config.Project
		require.NoError(t, yaml.Unmarshal(badAttachmentsSlackConf(), &project))
		ctx := testctx.WrapWithCfg(t.Context(), project, testctx.WithVersion(testVersion))
		_, _, err := parseAdvancedFormatting(ctx)
		require.ErrorContains(t, err, "json")
	})
}

func TestParseRichTextPreservesQuotesAndRenderedNewlines(t *testing.T) {
	t.Parallel()

	const conf = `
version: 2
announce:
  slack:
    enabled: true
    message_template: fallback
    blocks:
      - type: section
        text:
          type: plain_text
          text: 'Release "stable"'
      - type: section
        text:
          type: plain_text
          text: '{{ .ReleaseNotes }}'
    attachments:
      - text: 'Release "stable"'
      - text: '{{ .ReleaseNotes }}'
`
	project, err := config.LoadReader(bytes.NewBufferString(conf))
	require.NoError(t, err)
	ctx := testctx.WrapWithCfg(t.Context(), project)
	ctx.ReleaseNotes = "line \"one\"\nline two"

	blocks, attachments, err := parseAdvancedFormatting(ctx)
	require.NoError(t, err)
	require.Len(t, blocks.BlockSet, 2)
	require.Len(t, attachments, 2)

	section, ok := blocks.BlockSet[0].(*slack.SectionBlock)
	require.True(t, ok)
	require.Equal(t, `Release "stable"`, section.Text.Text)

	section, ok = blocks.BlockSet[1].(*slack.SectionBlock)
	require.True(t, ok)
	require.Equal(t, "line \"one\"\nline two", section.Text.Text)

	require.Equal(t, `Release "stable"`, attachments[0].Text)
	require.Equal(t, "line \"one\"\nline two", attachments[1].Text)
}

func TestRichText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("SLACK_WEBHOOK", srv.URL)

	t.Run("e2e - full slack config with blocks and attachments", func(t *testing.T) {
		t.SkipNow() // requires a valid webhook for integration testing
		var project config.Project
		require.NoError(t, yaml.Unmarshal(goodRichSlackConf(), &project))
		ctx := testctx.WrapWithCfg(t.Context(), project, testctx.WithVersion(testVersion))
		require.NoError(t, Pipe{}.Announce(ctx))
	})

	t.Run("slack config with bad blocks", func(t *testing.T) {
		var project config.Project
		require.NoError(t, yaml.Unmarshal(badBlocksSlackConf(), &project))
		ctx := testctx.WrapWithCfg(t.Context(), project, testctx.WithVersion(testVersion))
		err := Pipe{}.Announce(ctx)
		require.ErrorContains(t, err, "json")
	})
}

func TestUnmarshal(t *testing.T) {
	t.Parallel()

	t.Run("happy unmarshal", func(t *testing.T) {
		t.Parallel()
		ctx := testctx.Wrap(t.Context(), testctx.WithVersion(testVersion))
		var blocks slack.Blocks
		require.NoError(t, unmarshal(ctx, []any{map[string]any{"type": "divider"}}, &blocks))
	})

	t.Run("unmarshal fails on MarshalJSON", func(t *testing.T) {
		t.Parallel()
		ctx := testctx.Wrap(t.Context(), testctx.WithVersion(testVersion))
		var blocks slack.Blocks
		require.Error(t, unmarshal(ctx, []any{map[string]any{"type": func() {}}}, &blocks))
	})

	t.Run("unmarshal happy to resolve template", func(t *testing.T) {
		t.Parallel()
		var project config.Project
		require.NoError(t, yaml.Unmarshal(goodTemplateSlackConf(), &project))
		ctx := testctx.WrapWithCfg(t.Context(), project, testctx.WithVersion(testVersion))
		var blocks slack.Blocks
		require.NoError(t, unmarshal(ctx, ctx.Config.Announce.Slack.Blocks, &blocks))
		require.Len(t, blocks.BlockSet, 1)
		header, ok := blocks.BlockSet[0].(*slack.HeaderBlock)
		require.True(t, ok)
		require.Contains(t, header.Text.Text, testVersion)
	})

	t.Run("unmarshal fails on resolve template", func(t *testing.T) {
		t.Parallel()
		var project config.Project
		require.NoError(t, yaml.Unmarshal(badTemplateSlackConf(), &project))
		ctx := testctx.WrapWithCfg(t.Context(), project, testctx.WithVersion(testVersion))
		var blocks slack.Blocks
		require.Error(t, unmarshal(ctx, ctx.Config.Announce.Slack.Blocks, &blocks))
	})
}

func goodRichSlackConf() []byte {
	const conf = `
project_name: test
announce:
  slack:
    enabled: true
    message_template: fallback
    channel: my_channel
    blocks:
      - type: header
        text:
          type: plain_text
          text: '{{ .Version }}'
      - type: section
        text:
          type: mrkdwn
          text: |
            Heading
            =======

			# Other Heading

            *Bold*
			_italic_
            ~Strikethrough~

            ## Heading 2
            ### Heading 3
			* List item 1
			* List item 2

			- List item 3
			- List item 4

			[link](https://example.com)
			<https://example.com|link>

			:)

			:star:

	  - type: divider
	  - type: section
        text:
          type: mrkdwn
          text: |
            my release
    attachments:
        -
          title: Release artifacts
          color: '#2eb886'
		  text: |
            *Helm chart packages*
        - fallback: full changelog
          color: '#2eb886'
          title: Full Change Log
          text: |
            * this link
            * that link
`

	buf := bytes.NewBufferString(conf)

	return bytes.ReplaceAll(buf.Bytes(), []byte("\t"), []byte("    "))
}

func badBlocksSlackConf() []byte {
	const conf = `
project_name: test
announce:
  slack:
    enabled: true
    message_template: fallback
    channel: my_channel
    blocks:
      - type: header
		text: invalid  # <- wrong type for Slack API
`

	buf := bytes.NewBufferString(conf)

	return bytes.ReplaceAll(buf.Bytes(), []byte("\t"), []byte("    "))
}

func badAttachmentsSlackConf() []byte {
	const conf = `
project_name: test
announce:
  slack:
    enabled: true
    message_template: fallback
    channel: my_channel
    attachments:
        -
          title:
		   - Release artifacts
		   - wrong # <- title is not an array
          color: '#2eb886'
		  text: |
            *Helm chart packages*
`

	buf := bytes.NewBufferString(conf)

	return bytes.ReplaceAll(buf.Bytes(), []byte("\t"), []byte("    "))
}

func goodTemplateSlackConf() []byte {
	const conf = `
project_name: test
announce:
  slack:
    enabled: true
	message_template: '{{ .Version }}'
    channel: my_channel
    blocks:
      - type: header
        text:
          type: plain_text
          text: '{{ .Version }}'
`

	buf := bytes.NewBufferString(conf)

	return bytes.ReplaceAll(buf.Bytes(), []byte("\t"), []byte("    "))
}

func badTemplateSlackConf() []byte {
	const conf = `
project_name: test
announce:
  slack:
    enabled: true
	message_template: fallback
    channel: my_channel
    blocks:
      - type: header
        text:
          type: plain_text
		  text: '{{ .Wrong }}'
`

	buf := bytes.NewBufferString(conf)

	return bytes.ReplaceAll(buf.Bytes(), []byte("\t"), []byte("    "))
}

func goodRichSlackConfWithEnv() []byte {
	const conf = `
project_name: test
announce:
  slack:
    enabled: true
    blocks:
      - type: header
        text:
          type: plain_text
          text: 'The current user is {{ envOrDefault "USER" "" }}'
      - type: header
        text:
          type: plain_text
          text: "The current user is {{ envOrDefault \"USER\" \"\" }}\nnewline!"
    attachments:
        -
          title: Release artifacts
          color: '#2eb886'
		  text: |
            The current user is {{ envOrDefault "USER" "" }}

			Including newlines
`

	buf := bytes.NewBufferString(conf)

	return bytes.ReplaceAll(buf.Bytes(), []byte("\t"), []byte("    "))
}
