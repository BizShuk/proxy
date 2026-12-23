package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"testing"

	authmodel "github.com/bizshuk/auth/model"
	"github.com/bizshuk/proxy/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func miniMaxEditMultipart(t *testing.T, fields map[string]string, images ...[]byte) (string, []byte) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for key, value := range fields {
		require.NoError(t, writer.WriteField(key, value))
	}
	for _, image := range images {
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", `form-data; name="image"; filename="portrait.png"`)
		header.Set("Content-Type", "image/png")
		part, err := writer.CreatePart(header)
		require.NoError(t, err)
		_, err = part.Write(image)
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	return writer.FormDataContentType(), body.Bytes()
}

func TestEncodeMiniMaxImageEditBuildsJSONWithDataURIs(t *testing.T) {
	contentType, body := miniMaxEditMultipart(t, map[string]string{
		"model": "MiniMax-H3-Image", "prompt": "Change only the outfit.",
		"quality": "medium", "output_format": "jpeg",
	}, []byte("png-bytes"))

	encoded, err := encodeMiniMaxImageEdit(model.RequestEnvelope{ContentType: contentType, Body: body})

	require.NoError(t, err)
	assert.Equal(t, "application/json", encoded.ContentType)
	assert.JSONEq(t, `{
		"model": "MiniMax-H3-Image",
		"prompt": "Change only the outfit.",
		"images": [{"image_url": "data:image/png;base64,cG5nLWJ5dGVz"}],
		"area": "1K",
		"output_format": "jpeg",
		"response_format": "b64_json"
	}`, string(encoded.Body))
}

func TestEncodeMiniMaxImageEditKeepsExplicitSize(t *testing.T) {
	contentType, body := miniMaxEditMultipart(t, map[string]string{
		"model": "MiniMax-H3-Image", "prompt": "p", "size": "1024x768",
	}, []byte("img"))

	encoded, err := encodeMiniMaxImageEdit(model.RequestEnvelope{ContentType: contentType, Body: body})

	require.NoError(t, err)
	var request map[string]any
	require.NoError(t, json.Unmarshal(encoded.Body, &request))
	assert.Equal(t, "1024x768", request["size"])
	assert.NotContains(t, request, "area")
}

func TestEncodeMiniMaxImageEditRejectsMissingImage(t *testing.T) {
	contentType, body := miniMaxEditMultipart(t, map[string]string{"model": "MiniMax-H3-Image", "prompt": "p"})

	_, err := encodeMiniMaxImageEdit(model.RequestEnvelope{ContentType: contentType, Body: body})

	var proxyErr *model.ProxyError
	require.ErrorAs(t, err, &proxyErr)
	assert.Equal(t, http.StatusBadRequest, proxyErr.Status)
}

func TestClientEditImageSendsMiniMaxJSONWithBearer(t *testing.T) {
	var gotContentType, gotAuthorization, gotAPIKey, gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotContentType = r.Header.Get("Content-Type")
		gotAuthorization = r.Header.Get("Authorization")
		gotAPIKey = r.Header.Get("x-api-key")
		gotPath = r.URL.Path
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"b64_json":"aW1n"}]}`)
	}))
	defer server.Close()

	contentType, body := miniMaxEditMultipart(t, map[string]string{"model": "MiniMax-H3-Image", "prompt": "p"}, []byte("img"))
	profile := defaultProfile(t, "minimax")
	profile.ImageEditBaseURL = server.URL
	client, err := NewClient(server.Client(), timeoutConfig())
	require.NoError(t, err)

	response, err := client.EditImage(context.Background(), profile, &authmodel.Credential{
		Provider: "minimax", Kind: authmodel.KIND_API_KEY, APIKey: "minimax-key",
	}, model.RequestEnvelope{Model: "MiniMax-H3-Image", ContentType: contentType, Body: body})
	require.NoError(t, err)
	defer response.Body.Close()

	assert.Equal(t, "/v1/images/edits", gotPath)
	assert.Equal(t, "application/json", gotContentType)
	assert.Equal(t, "Bearer minimax-key", gotAuthorization)
	assert.Empty(t, gotAPIKey)
}
