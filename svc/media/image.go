// Package media loads caller-supplied images for the model endpoints.
package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"strings"

	"github.com/bizshuk/proxy/model"
	"github.com/bizshuk/securitysdk/svc/ssrf"
	_ "golang.org/x/image/webp"
)

const (
	MAX_IMAGE_BYTES  = 20 << 20
	MAX_IMAGE_PIXELS = 50_000_000
)

// Image is one validated input image. MIME is sniffed from Data, never trusted
// from the client.
type Image struct {
	MIME string
	Data []byte
}

// NewImage checks that data is a decodable JPEG, PNG or WebP of a sane size.
func NewImage(data []byte) (*Image, error) {
	if len(data) > MAX_IMAGE_BYTES {
		return nil, model.NewRequestError(model.CODE_INVALID_IMAGE, fmt.Sprintf("image exceeds %d MB.", MAX_IMAGE_BYTES>>20), nil)
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, model.NewRequestError(model.CODE_INVALID_IMAGE, "image must be JPEG, PNG or WebP.", err)
	}
	if config.Width <= 0 || config.Height <= 0 || config.Width > MAX_IMAGE_PIXELS/config.Height {
		return nil, model.NewRequestError(model.CODE_INVALID_IMAGE, fmt.Sprintf("image exceeds %d pixels.", MAX_IMAGE_PIXELS), nil)
	}
	return &Image{MIME: "image/" + format, Data: data}, nil
}

// ImageFromBase64 reads a base64 data URI, or bare base64.
func ImageFromBase64(value string) (*Image, error) {
	if strings.HasPrefix(value, "data:") {
		header, payload, found := strings.Cut(value, ",")
		if !found || !strings.HasSuffix(header, ";base64") {
			return nil, model.NewRequestError(model.CODE_INVALID_IMAGE, "image data must be a base64 data URI.", nil)
		}
		value = payload
	}
	data, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, model.NewRequestError(model.CODE_INVALID_IMAGE, "image data is not valid base64.", err)
	}
	return NewImage(data)
}

// ImageFromURL downloads a public image. Private and loopback hosts are refused.
func ImageFromURL(ctx context.Context, rawURL string) (*Image, error) {
	response, err := ssrf.Policy{}.Get(ctx, rawURL)
	if err != nil {
		return nil, model.NewRequestError(model.CODE_INVALID_IMAGE, "image url cannot be fetched.", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, model.NewRequestError(model.CODE_INVALID_IMAGE, fmt.Sprintf("image url returned HTTP %d.", response.StatusCode), nil)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, MAX_IMAGE_BYTES+1))
	if err != nil {
		return nil, model.NewRequestError(model.CODE_INVALID_IMAGE, "image url cannot be read.", err)
	}
	return NewImage(data)
}

// BGR decodes the image to packed 8-bit BGR rows.
func (img *Image) BGR() (pixels []byte, width, height int, err error) {
	decoded, _, err := image.Decode(bytes.NewReader(img.Data))
	if err != nil {
		return nil, 0, 0, model.NewRequestError(model.CODE_INVALID_IMAGE, "image cannot be decoded.", err)
	}
	bounds := decoded.Bounds()
	width, height = bounds.Dx(), bounds.Dy()
	pixels = make([]byte, 0, width*height*3)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b, _ := decoded.At(x, y).RGBA()
			pixels = append(pixels, byte(b>>8), byte(g>>8), byte(r>>8))
		}
	}
	return pixels, width, height, nil
}
