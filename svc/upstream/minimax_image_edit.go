package upstream

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	"github.com/bizshuk/proxy/model"
)

// MINIMAX_IMAGE_EDIT_MAX_IMAGES is MiniMax's reference-image limit per edit.
const MINIMAX_IMAGE_EDIT_MAX_IMAGES = 16

type minimaxImageEditImage struct {
	ImageURL string `json:"image_url"`
}

type minimaxImageEditRequest struct {
	Model          string                  `json:"model"`
	Prompt         string                  `json:"prompt"`
	Images         []minimaxImageEditImage `json:"images"`
	N              int                     `json:"n,omitempty"`
	Size           string                  `json:"size,omitempty"`
	Area           string                  `json:"area,omitempty"`
	OutputFormat   string                  `json:"output_format,omitempty"`
	ResponseFormat string                  `json:"response_format"`
}

// encodeMiniMaxImageEdit turns an OpenAI multipart image edit into MiniMax's
// JSON edit request: each uploaded image becomes a data URI reference. Fields
// MiniMax has no equivalent for (quality, background, ...) are dropped, and the
// response defaults to b64_json because OpenAI image edits return base64.
// Without an explicit WIDTHxHEIGHT the output keeps the input aspect ratio at
// MiniMax's 1K area, matching OpenAI's ~1024px default instead of MiniMax's
// full-resolution output.
func encodeMiniMaxImageEdit(envelope model.RequestEnvelope) (model.RequestEnvelope, error) {
	mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(envelope.ContentType))
	if err != nil || !strings.EqualFold(mediaType, "multipart/form-data") || params["boundary"] == "" {
		return envelope, invalidMiniMaxImageEdit(fmt.Errorf("content type must be multipart/form-data with a boundary"))
	}

	request := minimaxImageEditRequest{ResponseFormat: "b64_json"}
	reader := multipart.NewReader(bytes.NewReader(envelope.Body), params["boundary"])
	for {
		part, nextErr := reader.NextPart()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return envelope, invalidMiniMaxImageEdit(fmt.Errorf("read multipart form: %w", nextErr))
		}

		value, readErr := io.ReadAll(part)
		if readErr != nil {
			return envelope, invalidMiniMaxImageEdit(fmt.Errorf("read %s: %w", part.FormName(), readErr))
		}

		switch part.FormName() {
		case "model":
			request.Model = strings.TrimSpace(string(value))
		case "prompt":
			request.Prompt = string(value)
		case "image", "image[]":
			if len(value) == 0 {
				continue
			}
			mimeType := strings.TrimSpace(part.Header.Get("Content-Type"))
			if !strings.HasPrefix(mimeType, "image/") {
				mimeType = http.DetectContentType(value)
			}
			request.Images = append(request.Images, minimaxImageEditImage{
				ImageURL: "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(value),
			})
		case "n":
			n, convErr := strconv.Atoi(strings.TrimSpace(string(value)))
			if convErr != nil {
				return envelope, invalidMiniMaxImageEdit(fmt.Errorf("n must be an integer"))
			}
			request.N = n
		case "size":
			request.Size = strings.TrimSpace(string(value))
		case "output_format":
			request.OutputFormat = strings.TrimSpace(string(value))
		case "response_format":
			request.ResponseFormat = strings.TrimSpace(string(value))
		}
	}

	if request.Size == "" || strings.EqualFold(request.Size, "auto") {
		request.Size = ""
		request.Area = "1K"
	}

	if len(request.Images) == 0 || len(request.Images) > MINIMAX_IMAGE_EDIT_MAX_IMAGES {
		return envelope, invalidMiniMaxImageEdit(fmt.Errorf("image count must be 1-%d", MINIMAX_IMAGE_EDIT_MAX_IMAGES))
	}

	body, err := json.Marshal(request)
	if err != nil {
		return envelope, fmt.Errorf("encode MiniMax image edit: %w", err)
	}
	envelope.ContentType = "application/json"
	envelope.Body = body
	return envelope, nil
}

func invalidMiniMaxImageEdit(cause error) *model.ProxyError {
	return &model.ProxyError{
		Kind:    model.ERROR_INVALID_REQUEST,
		Status:  http.StatusBadRequest,
		Code:    "invalid_request",
		Message: "invalid image edit request for MiniMax",
		Cause:   cause,
	}
}
