package decision

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bizshuk/agentsdk/provider"
	"github.com/bizshuk/proxy/model"
	"github.com/bizshuk/proxy/svc/media"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeUpstream struct {
	*httptest.Server
	status int
	reply  string
	path   string
	key    string
	body   map[string]any
}

func newFakeUpstream(t *testing.T, reply string) *fakeUpstream {
	t.Helper()
	fake := &fakeUpstream{status: http.StatusOK, reply: reply}
	fake.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.path, fake.key = r.URL.Path, r.Header.Get("x-goog-api-key")
		if r.Method == http.MethodPost {
			fake.body = nil
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&fake.body))
		}
		w.WriteHeader(fake.status)
		_, _ = io.WriteString(w, fake.reply)
	}))
	t.Cleanup(fake.Close)
	return fake
}

func requireCode(t *testing.T, err error, status int, code string) {
	t.Helper()
	var proxyErr *model.ProxyError
	require.True(t, errors.As(err, &proxyErr), "%v", err)
	assert.Equal(t, code, proxyErr.Code, proxyErr.Message)
	assert.Equal(t, status, proxyErr.StatusCode())
}

func ask(key string) map[string]provider.Question {
	return map[string]provider.Question{key: {Type: provider.QUESTION_TYPE_NOUL, Instructions: "Is it broken?"}}
}

const ANSWER = `{"answers":{"q":{"type":"noul","noul":0.9}},"usage":{"input_tokens":7,"total_input_tokens":7}}`

func TestLayaModelNamesSelectTheCheckpoint(t *testing.T) {
	upstream := newFakeUpstream(t, ANSWER)
	gateway, err := NewGateway(Config{LayaBaseURL: upstream.URL + "/"})
	require.NoError(t, err)

	result, err := gateway.Decide(context.Background(), "laya", Input{Text: "x"}, ask("q"))
	require.NoError(t, err)
	assert.Equal(t, "/v1/systemone", upstream.path)
	assert.NotContains(t, upstream.body, "model", "the server routes by language")
	assert.Equal(t, 0.9, result.Answers["q"].Noul)
	assert.Equal(t, int64(7), result.Usage.InputTokens)

	_, err = gateway.Decide(context.Background(), "laya-fin", Input{Text: "x"}, ask("q"))
	require.NoError(t, err)
	assert.Equal(t, "fin", upstream.body["model"])
}

func TestGeminiReceivesKeyTextAndImage(t *testing.T) {
	upstream := newFakeUpstream(t, ANSWER)
	gateway, err := newGateway(Config{GeminiAPIKey: "gemini-key"}, upstream.URL)
	require.NoError(t, err)

	_, err = gateway.Decide(context.Background(), GEMINI_MODEL,
		Input{Text: "x", Images: []*media.Image{{MIME: "image/png", Data: []byte("png")}}}, ask("q"))
	require.NoError(t, err)
	assert.Equal(t, "gemini-key", upstream.key)
	assert.Equal(t, "gemini-decision-2", upstream.body["model"])
	blocks := upstream.body["input"].([]any)
	require.Len(t, blocks, 2)
	assert.Equal(t, map[string]any{"type": "image", "mime_type": "image/png", "data": "cG5n"}, blocks[1])
}

func TestTimeoutIsNotReportedAsUnreachable(t *testing.T) {
	upstream := newFakeUpstream(t, ANSWER)
	gateway, err := NewGateway(Config{LayaBaseURL: upstream.URL})
	require.NoError(t, err)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	_, err = gateway.Decide(ctx, "laya", Input{Text: "x"}, ask("q"))
	requireCode(t, err, 502, model.CODE_UPSTREAM_ERROR)
	assert.ErrorContains(t, err, "timed out")
}

func TestDecideErrors(t *testing.T) {
	upstream := newFakeUpstream(t, ANSWER)
	gateway, err := NewGateway(Config{LayaBaseURL: upstream.URL})
	require.NoError(t, err)
	ctx, text := context.Background(), Input{Text: "x"}

	_, err = gateway.Decide(ctx, "nope", text, ask("q"))
	requireCode(t, err, 400, model.CODE_UNKNOWN_MODEL)
	_, err = gateway.Decide(ctx, "laya", Input{Images: []*media.Image{{}}}, ask("q"))
	requireCode(t, err, 400, model.CODE_UNSUPPORTED_MODALITY)
	_, err = gateway.Decide(ctx, "laya", Input{}, ask("q"))
	requireCode(t, err, 400, model.CODE_INVALID_REQUEST)
	_, err = gateway.Decide(ctx, "laya", text, nil)
	requireCode(t, err, 400, model.CODE_INVALID_REQUEST)
	_, err = gateway.Decide(ctx, GEMINI_MODEL, text, ask("q"))
	requireCode(t, err, 503, model.CODE_MODEL_NOT_READY)
	_, err = gateway.Decide(ctx, "laya", text, ask("unanswered"))
	requireCode(t, err, 502, model.CODE_UPSTREAM_ERROR)

	upstream.reply = `{"detail":"nope"}`
	for status, want := range map[int]struct {
		status int
		code   string
	}{
		400: {400, model.CODE_INVALID_REQUEST}, 422: {400, model.CODE_INVALID_REQUEST},
		429: {429, model.CODE_RATE_LIMITED}, 401: {502, model.CODE_UPSTREAM_ERROR}, 500: {502, model.CODE_UPSTREAM_ERROR},
	} {
		upstream.status = status
		_, err = gateway.Decide(ctx, "laya", text, ask("q"))
		requireCode(t, err, want.status, want.code)
	}

	upstream.status = http.StatusOK
	assert.Equal(t, map[string]string{"laya": "ready", GEMINI_MODEL: "not_configured"}, gateway.Health(ctx))
	upstream.Close()
	_, err = gateway.Decide(ctx, "laya", text, ask("q"))
	requireCode(t, err, 502, model.CODE_UPSTREAM_ERROR)
	assert.Equal(t, "unreachable", gateway.Health(ctx)["laya"])
}
