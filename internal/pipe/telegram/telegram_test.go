package telegram

import (
	"bytes"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/gio"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestStringer(t *testing.T) {
	require.Equal(t, "telegram", Pipe{}.String())
}

func TestDefault(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context())
		require.NoError(t, Pipe{}.Default(ctx))
		require.Equal(t, defaultMessageTemplate, ctx.Config.Announce.Telegram.MessageTemplate)
		require.Equal(t, parseModeMarkdown, ctx.Config.Announce.Telegram.ParseMode)
	})
	t.Run("markdownv2 parsemode", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context())
		ctx.Config.Announce.Telegram.ParseMode = parseModeMarkdown
		require.NoError(t, Pipe{}.Default(ctx))
		require.Equal(t, parseModeMarkdown, ctx.Config.Announce.Telegram.ParseMode)
	})
	t.Run("html parsemode", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context())
		ctx.Config.Announce.Telegram.ParseMode = parseModeHTML
		require.NoError(t, Pipe{}.Default(ctx))
		require.Equal(t, parseModeHTML, ctx.Config.Announce.Telegram.ParseMode)
	})
}

func TestAnnounceInvalidTemplate(t *testing.T) {
	t.Setenv("TELEGRAM_TOKEN", "")
	t.Run("message", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Announce: config.Announce{
				Telegram: config.Telegram{
					MessageTemplate: "{{ .Foo }",
				},
			},
		})

		testlib.RequireTemplateError(t, Pipe{}.Announce(ctx))
	})
	t.Run("chatid", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Announce: config.Announce{
				Telegram: config.Telegram{
					MessageTemplate: "test",
					ChatID:          "{{ .Foo }",
				},
			},
		})

		testlib.RequireTemplateError(t, Pipe{}.Announce(ctx))
	})

	t.Run("message thread id not int", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Env: []string{"MESSAGE_THREAD_ID=test"},
			Announce: config.Announce{
				Telegram: config.Telegram{
					MessageTemplate: "test",
					ChatID:          "10",
					MessageThreadID: "{{ .Env.MESSAGE_THREAD_ID }}",
				},
			},
		})
		require.EqualError(t, Pipe{}.Announce(ctx), "strconv.ParseInt: parsing \"test\": invalid syntax")
	})
}

func TestAnnounceMissingEnv(t *testing.T) {
	t.Setenv("TELEGRAM_TOKEN", "")
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Env: []string{"CHAT_ID=10"},
		Announce: config.Announce{
			Telegram: config.Telegram{
				ChatID: "{{ .Env.CHAT_ID }}",
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.EqualError(t, Pipe{}.Announce(ctx), `env: environment variable "TELEGRAM_TOKEN" should not be empty`)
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
				Telegram: config.Telegram{
					Enabled: "true",
				},
			},
		})

		skip, err := Pipe{}.Skip(ctx)
		require.NoError(t, err)
		require.False(t, skip)
	})
}

func TestGetMessageDetails(t *testing.T) {
	t.Run("default message template", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(),
			config.Project{
				ProjectName: "foo",
				Announce: config.Announce{
					Telegram: config.Telegram{
						ChatID: "1230212",
					},
				},
			},
			testctx.WithCurrentTag("v1.0.0"))

		require.NoError(t, Pipe{}.Default(ctx))
		args, err := getMessageDetails(ctx)
		require.NoError(t, err)
		require.Equal(t, "1230212", args["chat_id"])
		require.Equal(t, "foo v1\\.0\\.0 is out\\! Check it out at ", args["text"])
	})

	t.Run("default message template html", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(),
			config.Project{
				ProjectName: "my_app<b>&",
				Announce: config.Announce{
					Telegram: config.Telegram{
						ChatID:    "1230212",
						ParseMode: parseModeHTML,
					},
				},
			},
			testctx.WithCurrentTag("v1.0.0"))

		require.NoError(t, Pipe{}.Default(ctx))
		require.Equal(t, defaultHTMLTemplate, ctx.Config.Announce.Telegram.MessageTemplate)
		args, err := getMessageDetails(ctx)
		require.NoError(t, err)
		require.Equal(t, "my_app&lt;b&gt;&amp; v1.0.0 is out! Check it out at ", args["text"])
	})

	t.Run("custom message template html is kept", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(),
			config.Project{
				Announce: config.Announce{
					Telegram: config.Telegram{
						ParseMode:       parseModeHTML,
						MessageTemplate: "<b>hi</b>",
					},
				},
			})
		require.NoError(t, Pipe{}.Default(ctx))
		require.Equal(t, "<b>hi</b>", ctx.Config.Announce.Telegram.MessageTemplate)
	})
}

type resetTransport struct{}

func (resetTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("read tcp 10.0.0.1:1234->10.0.0.2:443: read: connection reset by peer")
}

func TestAnnounceDoesNotLeakSecretURLOnNetworkError(t *testing.T) {
	const secret = "synthetic-telegram-bot-token"
	t.Setenv("TELEGRAM_TOKEN", "123456:"+secret)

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
		Announce:    config.Announce{Telegram: config.Telegram{ChatID: "123"}},
	})
	require.NoError(t, Pipe{}.Default(ctx))

	err := Pipe{}.Announce(ctx)
	require.Error(t, err)
	require.Contains(t, err.Error(), "connection reset by peer")
	require.Contains(t, logs.String(), "retrying")
	require.NotContains(t, logs.String(), secret)
	require.NotContains(t, err.Error(), secret)
}
