package handlers

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bizshuk/proxy/svc/embedding"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeEmbedder struct {
	items      []embedding.Item
	dimensions int
}

func (f *fakeEmbedder) Info() embedding.ModelInfo {
	return embedding.ModelInfo{
		ID: "fake", Object: "model", Runtime: embedding.RUNTIME_LOCAL, MaxDimensions: 2,
		Modalities: []embedding.Modality{embedding.MODALITY_TEXT, embedding.MODALITY_IMAGE, embedding.MODALITY_PARTS},
	}
}

func (f *fakeEmbedder) Embed(_ context.Context, items []embedding.Item, dimensions int) (embedding.Result, error) {
	f.items, f.dimensions = items, dimensions
	vectors := make([][]float32, len(items))
	for index := range vectors {
		vectors[index] = []float32{3, 4}
	}
	return embedding.Result{Vectors: vectors, InputTokens: 5}, nil
}

func (f *fakeEmbedder) Status(context.Context) string { return "ready" }
func (f *fakeEmbedder) Close()                        {}

func embeddingEngine(fake *fakeEmbedder) *gin.Engine {
	handler := &Handler{embeddings: embedding.NewGateway(fake), maxBodyBytes: 1 << 16}
	engine := gin.New()
	engine.POST("/v1/embeddings", handler.HandleEmbeddings())
	engine.POST("/v1/embeddings/upload", handler.HandleEmbeddingUpload())
	return engine
}

func pngBytes(t *testing.T) []byte {
	t.Helper()
	var buffer bytes.Buffer
	require.NoError(t, png.Encode(&buffer, image.NewRGBA(image.Rect(0, 0, 4, 4))))
	return buffer.Bytes()
}

func post(engine *gin.Engine, path, contentType string, body []byte) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	request.Header.Set("Content-Type", contentType)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	return response
}

func TestHandleEmbeddingsReturnsOneVectorPerItem(t *testing.T) {
	fake := &fakeEmbedder{}
	encoded := base64.StdEncoding.EncodeToString(pngBytes(t))
	response := post(embeddingEngine(fake), "/v1/embeddings", "application/json", []byte(`{"model":"fake","input":[
		{"type":"text","text":"hi"},
		{"type":"image","data":"data:image/png;base64,`+encoded+`"},
		{"type":"parts","parts":[{"type":"text","text":"q"},{"type":"image","data":"`+encoded+`"}]}],
		"options":{"dimensions":2}}`))

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var body embeddingResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	assert.Equal(t, "list", body.Object)
	assert.Equal(t, "local", body.Runtime)
	require.Len(t, body.Data, 3)
	assert.Equal(t, 2, body.Data[2].Index)
	assert.Equal(t, []float32{0.6, 0.8}, body.Data[0].Embedding)
	assert.Equal(t, 5, body.Usage.InputTokens)
	assert.Equal(t, 2, body.Usage.ImageCount)
	assert.NotContains(t, response.Body.String(), "sparse_weights")
	assert.Equal(t, 2, fake.dimensions)
	require.Len(t, fake.items[2].Parts, 2)
	assert.Equal(t, "image/png", fake.items[2].Parts[1].Image.MIME)
}

func TestHandleEmbeddingsErrors(t *testing.T) {
	cases := map[string]struct {
		body   string
		status int
		code   string
	}{
		"malformed":       {`{`, 400, "INVALID_REQUEST"},
		"unknown model":   {`{"model":"x","input":[{"type":"text","text":"a"}]}`, 400, "UNKNOWN_MODEL"},
		"unknown type":    {`{"model":"fake","input":[{"type":"audio"}]}`, 400, "INVALID_REQUEST"},
		"nested parts":    {`{"model":"fake","input":[{"type":"parts","parts":[{"type":"parts"}]}]}`, 400, "INVALID_REQUEST"},
		"blank text":      {`{"model":"fake","input":[{"type":"text","text":" "}]}`, 400, "INVALID_REQUEST"},
		"no image source": {`{"model":"fake","input":[{"type":"image"}]}`, 400, "INVALID_REQUEST"},
		"zero dimensions": {`{"model":"fake","input":[{"type":"text","text":"a"}],"options":{"dimensions":0}}`, 400, "INVALID_DIMENSIONS"},
		"bad image":       {`{"model":"fake","input":[{"type":"image","data":"aGk="}]}`, 400, "INVALID_IMAGE"},
		"body too large":  {strings.Repeat(" ", 1<<16+1), 413, "PAYLOAD_TOO_LARGE"},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			response := post(embeddingEngine(&fakeEmbedder{}), "/v1/embeddings", "application/json", []byte(testCase.body))
			assert.Equal(t, testCase.status, response.Code)
			assert.Contains(t, response.Body.String(), `"code":"`+testCase.code+`"`)
		})
	}
}

func TestHandleEmbeddingUpload(t *testing.T) {
	build := func(fields map[string]string, files int) (string, []byte) {
		var buffer bytes.Buffer
		writer := multipart.NewWriter(&buffer)
		for name, value := range fields {
			require.NoError(t, writer.WriteField(name, value))
		}
		for range files {
			part, err := writer.CreateFormFile("files", "crop.png")
			require.NoError(t, err)
			_, err = part.Write(pngBytes(t))
			require.NoError(t, err)
		}
		require.NoError(t, writer.Close())
		return writer.FormDataContentType(), buffer.Bytes()
	}

	contentType, body := build(map[string]string{"model": "fake", "normalize": "false"}, 2)
	response := post(embeddingEngine(&fakeEmbedder{}), "/v1/embeddings/upload", contentType, body)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var decoded embeddingResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &decoded))
	require.Len(t, decoded.Data, 2)
	assert.Equal(t, []float32{3, 4}, decoded.Data[1].Embedding)
	assert.Equal(t, 2, decoded.Usage.ImageCount)

	contentType, body = build(map[string]string{"model": "fake"}, 0)
	assert.Equal(t, 400, post(embeddingEngine(&fakeEmbedder{}), "/v1/embeddings/upload", contentType, body).Code)
	contentType, body = build(map[string]string{"model": "fake", "typo": "1"}, 1)
	assert.Equal(t, 400, post(embeddingEngine(&fakeEmbedder{}), "/v1/embeddings/upload", contentType, body).Code)
	assert.Equal(t, 400, post(embeddingEngine(&fakeEmbedder{}), "/v1/embeddings/upload", "application/json", []byte(`{}`)).Code)
}
