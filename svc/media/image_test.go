package media

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bizshuk/proxy/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func requireInvalidImage(t *testing.T, err error) {
	t.Helper()
	var proxyErr *model.ProxyError
	require.True(t, errors.As(err, &proxyErr), "%v", err)
	assert.Equal(t, model.CODE_INVALID_IMAGE, proxyErr.Code)
	assert.Equal(t, http.StatusBadRequest, proxyErr.StatusCode())
}

func TestImageSources(t *testing.T) {
	_, err := ImageFromBase64("data:image/jpeg,notbase64")
	requireInvalidImage(t, err)
	_, err = ImageFromBase64("aGVsbG8=")
	requireInvalidImage(t, err)

	hit := false
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer server.Close()
	_, err = ImageFromURL(context.Background(), server.URL)
	requireInvalidImage(t, err)
	assert.False(t, hit, "a loopback url must not be fetched")
}
