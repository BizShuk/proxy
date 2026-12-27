package embedding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bizshuk/proxy/model"
	"github.com/bizshuk/proxy/svc/media"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testImage(t *testing.T) *media.Image {
	t.Helper()
	picture := image.NewRGBA(image.Rect(0, 0, 2, 1))
	picture.Set(0, 0, color.RGBA{R: 1, G: 2, B: 3, A: 255})
	picture.Set(1, 0, color.RGBA{R: 4, G: 5, B: 6, A: 255})
	var buffer bytes.Buffer
	require.NoError(t, png.Encode(&buffer, picture))
	img, err := media.NewImage(buffer.Bytes())
	require.NoError(t, err)
	return img
}

func requireCode(t *testing.T, err error, status int, code string) *model.ProxyError {
	t.Helper()
	var proxyErr *model.ProxyError
	require.True(t, errors.As(err, &proxyErr), "%v", err)
	assert.Equal(t, code, proxyErr.Code)
	assert.Equal(t, status, proxyErr.StatusCode())
	return proxyErr
}

func textItem(text string) Item {
	return Item{Modality: MODALITY_TEXT, Parts: []Part{{Text: text}}}
}

func imageItem(img *media.Image) Item {
	return Item{Modality: MODALITY_IMAGE, Parts: []Part{{Image: img}}}
}

func TestGatewayRejectsWhatAModelCannotServe(t *testing.T) {
	gateway := NewGateway(NewBGEM3(), NewPersonViT(nil), NewGemini(""))
	text, img := textItem("a"), imageItem(&media.Image{})
	sevenImages := []Item{img, img, img, img, img, img, img}

	cases := []struct {
		name    string
		model   string
		items   []Item
		options Options
		status  int
		code    string
	}{
		{"unknown model", "nope", []Item{text}, Options{}, 400, model.CODE_UNKNOWN_MODEL},
		{"empty input", BGE_M3_MODEL, nil, Options{}, 400, model.CODE_INVALID_REQUEST},
		{"image on bge-m3", BGE_M3_MODEL, []Item{img}, Options{}, 400, model.CODE_UNSUPPORTED_MODALITY},
		{"text on personvit", PERSONVIT_MODEL, []Item{text}, Options{}, 400, model.CODE_UNSUPPORTED_MODALITY},
		{"empty parts", GEMINI_EMBEDDING_MODEL, []Item{{Modality: MODALITY_PARTS}}, Options{}, 400, model.CODE_INVALID_REQUEST},
		{"seven images", GEMINI_EMBEDDING_MODEL, sevenImages, Options{}, 413, model.CODE_PAYLOAD_TOO_LARGE},
		{"sparse", BGE_M3_MODEL, []Item{text}, Options{ReturnSparse: true}, 400, CODE_UNSUPPORTED_OPTION},
		{"resized fixed model", BGE_M3_MODEL, []Item{text}, Options{Dimensions: 512}, 400, CODE_INVALID_DIMENSIONS},
		{"too few dimensions", GEMINI_EMBEDDING_MODEL, []Item{text}, Options{Dimensions: 127}, 400, CODE_INVALID_DIMENSIONS},
		{"too many dimensions", GEMINI_EMBEDDING_MODEL, []Item{text}, Options{Dimensions: 3073}, 400, CODE_INVALID_DIMENSIONS},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := gateway.Embed(context.Background(), testCase.model, testCase.items, testCase.options)
			requireCode(t, err, testCase.status, testCase.code)
		})
	}

	_, err := gateway.Check(BGE_M3_MODEL, []Item{text}, Options{Dimensions: BGE_M3_DIMENSIONS})
	assert.NoError(t, err)
	_, err = gateway.Embed(context.Background(), GEMINI_EMBEDDING_MODEL, []Item{text}, Options{})
	requireCode(t, err, 503, model.CODE_MODEL_NOT_READY)
	_, err = gateway.Embed(context.Background(), PERSONVIT_MODEL, []Item{img}, Options{})
	requireCode(t, err, 503, model.CODE_MODEL_NOT_READY)
}

func TestBGEM3EmbedsAndMapsFailures(t *testing.T) {
	status, reply := 200, `{"embeddings":[[3,4],[0,2]],"prompt_eval_count":7}`
	var sent map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, OLLAMA_PATH_EMBED, r.URL.Path)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&sent))
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	backend := &BGEM3{baseURL: server.URL, client: newHTTPClient()}
	gateway := NewGateway(backend)
	items := []Item{textItem("a"), textItem("b")}

	result, err := gateway.Embed(context.Background(), BGE_M3_MODEL, items, Options{Normalize: true})
	require.NoError(t, err)
	assert.Equal(t, [][]float32{{0.6, 0.8}, {0, 1}}, result.Vectors)
	assert.Equal(t, 7, result.InputTokens)
	assert.Equal(t, []any{"a", "b"}, sent["input"])
	assert.Equal(t, false, sent["truncate"])

	result, err = gateway.Embed(context.Background(), BGE_M3_MODEL, items, Options{})
	require.NoError(t, err)
	assert.Equal(t, []float32{3, 4}, result.Vectors[0])

	reply = `{"embeddings":[[1]]}`
	_, err = gateway.Embed(context.Background(), BGE_M3_MODEL, items, Options{})
	requireCode(t, err, 502, model.CODE_UPSTREAM_ERROR)

	reply = `{"error":"input too long"}`
	for upstream, want := range map[int]struct {
		status int
		code   string
	}{
		400: {400, model.CODE_INVALID_REQUEST}, 404: {503, model.CODE_MODEL_NOT_READY}, 500: {502, model.CODE_UPSTREAM_ERROR},
	} {
		status = upstream
		_, err = gateway.Embed(context.Background(), BGE_M3_MODEL, items, Options{})
		requireCode(t, err, want.status, want.code)
	}

	server.Close()
	_, err = gateway.Embed(context.Background(), BGE_M3_MODEL, items, Options{})
	requireCode(t, err, 502, model.CODE_UPSTREAM_ERROR)
	assert.Equal(t, "unreachable", backend.Status(context.Background()))
}

func TestGeminiSendsOneEntryPerItem(t *testing.T) {
	status, reply := 200, `{"embeddings":[{"values":[1,0]},{"values":[0,1]}],"usageMetadata":{"promptTokenCount":260}}`
	var sent struct {
		Requests []geminiRequest `json:"requests"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, GEMINI_PATH_BATCH_EMBED, r.URL.Path)
		assert.Equal(t, "gemini-key", r.Header.Get("x-goog-api-key"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&sent))
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	defer server.Close()
	backend := &Gemini{baseURL: server.URL, apiKey: "gemini-key", client: newHTTPClient()}
	img := testImage(t)
	items := []Item{textItem("hello"), {Modality: MODALITY_PARTS, Parts: []Part{{Text: "blue"}, {Image: img}}}}

	result, err := backend.Embed(context.Background(), items, 768)
	require.NoError(t, err)
	assert.Equal(t, [][]float32{{1, 0}, {0, 1}}, result.Vectors)
	assert.Equal(t, 260, result.InputTokens)
	require.Len(t, sent.Requests, 2)
	assert.Equal(t, 768, sent.Requests[0].Config.OutputDimensionality)
	require.Len(t, sent.Requests[1].Content.Parts, 2)
	assert.Equal(t, "image/png", sent.Requests[1].Content.Parts[1].InlineData.MIMEType)
	assert.Equal(t, img.Data, sent.Requests[1].Content.Parts[1].InlineData.Data)

	reply = `{"error":{"message":"quota"}}`
	for upstream, want := range map[int]int{400: 400, 403: 502, 429: 429, 500: 502} {
		status = upstream
		_, err = backend.Embed(context.Background(), items, 0)
		var proxyErr *model.ProxyError
		require.True(t, errors.As(err, &proxyErr))
		assert.Equal(t, want, proxyErr.StatusCode())
		assert.Contains(t, proxyErr.Message, "quota")
	}
}

// FAKE_SIDECAR speaks the reid_embed.py socket protocol and echoes the first
// pixel, which pins both the framing and the BGR channel order.
const FAKE_SIDECAR = `
import json, socket, struct, sys, time
path = sys.argv[sys.argv.index("--socket") + 1]
server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
server.bind(path); server.listen(1)
time.sleep(0.2)
print("ready", flush=True)
def read(conn, size):
    data = b""
    while len(data) < size:
        chunk = conn.recv(size - len(data))
        if not chunk: raise EOFError
        data += chunk
    return data
while True:
    conn, _ = server.accept()
    try:
        while True:
            meta = json.loads(read(conn, struct.unpack("<I", read(conn, 4))[0]))
            raw = read(conn, meta["byte_len"])
            body = json.dumps({"ok": meta["frame_idx"] < 2, "embedding": list(raw[:3])}).encode()
            conn.sendall(struct.pack("<I", len(body)) + body)
    except EOFError:
        conn.close()
`

func TestPersonViTLoadsOnFirstRequestThenServes(t *testing.T) {
	script := filepath.Join(t.TempDir(), "sidecar.py")
	require.NoError(t, os.WriteFile(script, []byte(FAKE_SIDECAR), 0o600))
	backend := NewPersonViT([]string{"python3", script})
	defer backend.Close()
	item := imageItem(testImage(t))
	assert.Equal(t, "idle", backend.Status(context.Background()))

	_, err := backend.Embed(context.Background(), []Item{item}, 0)
	proxyErr := requireCode(t, err, 503, model.CODE_MODEL_NOT_READY)
	assert.Equal(t, PERSONVIT_RETRY_AFTER, proxyErr.RetryAfter)
	require.Eventually(t, func() bool { return backend.Status(context.Background()) == "ready" }, 10*time.Second, 20*time.Millisecond)

	result, err := backend.Embed(context.Background(), []Item{item, item}, 0)
	require.NoError(t, err)
	assert.Equal(t, [][]float32{{3, 2, 1}, {3, 2, 1}}, result.Vectors)

	_, err = backend.Embed(context.Background(), []Item{item, item, item}, 0)
	requireCode(t, err, 400, model.CODE_INVALID_IMAGE)

	backend.Close()
	assert.Equal(t, "closed", backend.Status(context.Background()))
	assert.NoFileExists(t, backend.socket)
	_, err = backend.Embed(context.Background(), []Item{item}, 0)
	requireCode(t, err, 503, model.CODE_MODEL_NOT_READY)
}

func TestPersonViTRestartsAfterACrash(t *testing.T) {
	backend := NewPersonViT([]string{"false"})
	defer backend.Close()
	_, err := backend.Embed(context.Background(), []Item{imageItem(testImage(t))}, 0)
	requireCode(t, err, 503, model.CODE_MODEL_NOT_READY)
	require.Eventually(t, func() bool { return backend.Status(context.Background()) == "idle" }, 5*time.Second, 10*time.Millisecond)
}
