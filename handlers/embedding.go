package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bizshuk/proxy/model"
	"github.com/bizshuk/proxy/svc/embedding"
	"github.com/bizshuk/proxy/svc/media"
	"github.com/gin-gonic/gin"
)

const maxEmbeddingFieldBytes = 1 << 10

type embeddingInput struct {
	Type  embedding.Modality `json:"type"`
	Text  string             `json:"text"`
	Data  string             `json:"data"`
	URL   string             `json:"url"`
	Parts []embeddingInput   `json:"parts"`
}

type embeddingOptions struct {
	Dimensions   *int  `json:"dimensions"`
	Normalize    *bool `json:"normalize"`
	ReturnSparse bool  `json:"return_sparse"`
}

type embeddingRequest struct {
	Model   string           `json:"model"`
	Input   []embeddingInput `json:"input"`
	Options embeddingOptions `json:"options"`
}

type embeddingData struct {
	Index     int       `json:"index"`
	Embedding []float32 `json:"embedding"`
}

type embeddingUsage struct {
	InputTokens int   `json:"input_tokens"`
	ImageCount  int   `json:"image_count"`
	LatencyMs   int64 `json:"latency_ms"`
}

type embeddingResponse struct {
	Object  string          `json:"object"`
	Model   string          `json:"model"`
	Runtime string          `json:"runtime"`
	Data    []embeddingData `json:"data"`
	Usage   embeddingUsage  `json:"usage"`
}

// HandleEmbeddings embeds a JSON batch: one vector per input item.
func (h *Handler) HandleEmbeddings() gin.HandlerFunc {
	return func(c *gin.Context) {
		startedAt := time.Now()
		body, err := h.readRequestBody(c)
		if err != nil {
			writeGatewayError(c, "embedding", "", err)
			return
		}
		var request embeddingRequest
		if err := json.Unmarshal(body, &request); err != nil {
			writeGatewayError(c, "embedding", "", model.NewRequestError(model.CODE_INVALID_REQUEST, "request body is not valid JSON for this endpoint.", err))
			return
		}
		options, err := request.Options.resolve()
		if err != nil {
			writeGatewayError(c, "embedding", request.Model, err)
			return
		}
		shape, err := embeddingShape(request.Input)
		if err != nil {
			writeGatewayError(c, "embedding", request.Model, err)
			return
		}
		// Capabilities come first, so a request the model cannot serve never
		// makes the proxy download anything.
		if _, err := h.embeddings.Check(request.Model, shape, options); err != nil {
			writeGatewayError(c, "embedding", request.Model, err)
			return
		}
		items, err := loadEmbeddingItems(c.Request.Context(), request.Input)
		if err != nil {
			writeGatewayError(c, "embedding", request.Model, err)
			return
		}
		h.serveEmbedding(c, startedAt, request.Model, items, options)
	}
}

// HandleEmbeddingUpload embeds multipart image files: one vector per file.
func (h *Handler) HandleEmbeddingUpload() gin.HandlerFunc {
	return func(c *gin.Context) {
		startedAt := time.Now()
		body, err := h.readRequestBody(c)
		if err != nil {
			writeGatewayError(c, "embedding", "", err)
			return
		}
		modelID, items, options, err := decodeEmbeddingUpload(c.GetHeader("Content-Type"), body)
		if err != nil {
			writeGatewayError(c, "embedding", modelID, err)
			return
		}
		h.serveEmbedding(c, startedAt, modelID, items, options)
	}
}

func (h *Handler) serveEmbedding(c *gin.Context, startedAt time.Time, modelID string, items []embedding.Item, options embedding.Options) {
	info, err := h.embeddings.Check(modelID, items, options)
	if err != nil {
		writeGatewayError(c, "embedding", modelID, err)
		return
	}
	result, err := h.embeddings.Embed(c.Request.Context(), modelID, items, options)
	if err != nil {
		writeGatewayError(c, "embedding", modelID, err)
		return
	}
	data := make([]embeddingData, len(result.Vectors))
	for index, vector := range result.Vectors {
		data[index] = embeddingData{Index: index, Embedding: vector}
	}
	usage := embeddingUsage{
		InputTokens: result.InputTokens,
		ImageCount:  embedding.CountImages(items),
		LatencyMs:   time.Since(startedAt).Milliseconds(),
	}
	slog.LogAttrs(c.Request.Context(), slog.LevelInfo, "proxy embedding completed",
		slog.String("request_id", requestID(c.GetHeader("x-request-id"))),
		slog.String("model", modelID),
		slog.String("runtime", info.Runtime),
		slog.Int("inputs", len(items)),
		slog.Int("images", usage.ImageCount),
		slog.Int("input_tokens", usage.InputTokens),
		slog.Int64("duration_ms", usage.LatencyMs),
	)
	c.JSON(http.StatusOK, embeddingResponse{
		Object: "list", Model: modelID, Runtime: info.Runtime, Data: data, Usage: usage,
	})
}

func (options embeddingOptions) resolve() (embedding.Options, error) {
	resolved := embedding.Options{Normalize: true, ReturnSparse: options.ReturnSparse}
	if options.Normalize != nil {
		resolved.Normalize = *options.Normalize
	}
	if options.Dimensions != nil {
		if *options.Dimensions <= 0 {
			return resolved, model.NewRequestError(embedding.CODE_INVALID_DIMENSIONS, "dimensions must be positive.", nil)
		}
		resolved.Dimensions = *options.Dimensions
	}
	return resolved, nil
}

// embeddingShape validates the input structure without decoding any image.
func embeddingShape(inputs []embeddingInput) ([]embedding.Item, error) {
	items := make([]embedding.Item, len(inputs))
	for index, input := range inputs {
		sources := []embeddingInput{input}
		if input.Type == embedding.MODALITY_PARTS {
			sources = input.Parts
		}
		parts := make([]embedding.Part, len(sources))
		for partIndex, source := range sources {
			switch source.Type {
			case embedding.MODALITY_TEXT:
				if strings.TrimSpace(source.Text) == "" {
					return nil, model.NewRequestError(model.CODE_INVALID_REQUEST, fmt.Sprintf("input[%d] has blank text.", index), nil)
				}
				parts[partIndex].Text = source.Text
			case embedding.MODALITY_IMAGE:
				if (source.Data == "") == (source.URL == "") {
					return nil, model.NewRequestError(model.CODE_INVALID_REQUEST, fmt.Sprintf("input[%d] image needs exactly one of data or url.", index), nil)
				}
				parts[partIndex].Image = &media.Image{}
			default:
				return nil, model.NewRequestError(model.CODE_INVALID_REQUEST, fmt.Sprintf("input[%d] has unsupported type '%s'.", index, source.Type), nil)
			}
		}
		items[index] = embedding.Item{Modality: input.Type, Parts: parts}
	}
	return items, nil
}

func loadEmbeddingItems(ctx context.Context, inputs []embeddingInput) ([]embedding.Item, error) {
	items, err := embeddingShape(inputs)
	if err != nil {
		return nil, err
	}
	for index, input := range inputs {
		sources := []embeddingInput{input}
		if input.Type == embedding.MODALITY_PARTS {
			sources = input.Parts
		}
		for partIndex, source := range sources {
			if source.Type != embedding.MODALITY_IMAGE {
				continue
			}
			image, err := loadImage(ctx, source.Data, source.URL)
			if err != nil {
				return nil, err
			}
			items[index].Parts[partIndex].Image = image
		}
	}
	return items, nil
}

func decodeEmbeddingUpload(contentType string, body []byte) (string, []embedding.Item, embedding.Options, error) {
	options := embedding.Options{Normalize: true}
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return "", nil, options, model.NewRequestError(model.CODE_INVALID_REQUEST, "content type must be multipart/form-data.", err)
	}
	modelID := ""
	var items []embedding.Item
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			return modelID, items, options, nil
		}
		if err != nil {
			return modelID, nil, options, model.NewRequestError(model.CODE_INVALID_REQUEST, "multipart body is malformed.", err)
		}
		if part.FormName() == "files" {
			data, err := io.ReadAll(part)
			if err != nil {
				return modelID, nil, options, model.NewRequestError(model.CODE_INVALID_REQUEST, "multipart body is malformed.", err)
			}
			image, err := media.NewImage(data)
			if err != nil {
				return modelID, nil, options, err
			}
			items = append(items, embedding.Item{Modality: embedding.MODALITY_IMAGE, Parts: []embedding.Part{{Image: image}}})
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(part, maxEmbeddingFieldBytes))
		if err != nil {
			return modelID, nil, options, model.NewRequestError(model.CODE_INVALID_REQUEST, "multipart body is malformed.", err)
		}
		value := strings.TrimSpace(string(raw))
		switch part.FormName() {
		case "model":
			modelID = value
		case "normalize":
			if options.Normalize, err = strconv.ParseBool(value); err != nil {
				return modelID, nil, options, model.NewRequestError(model.CODE_INVALID_REQUEST, "normalize must be true or false.", err)
			}
		case "dimensions":
			dimensions, err := strconv.Atoi(value)
			if err != nil {
				return modelID, nil, options, model.NewRequestError(model.CODE_INVALID_REQUEST, "dimensions must be an integer.", err)
			}
			resolved, err := embeddingOptions{Dimensions: &dimensions}.resolve()
			if err != nil {
				return modelID, nil, options, err
			}
			options.Dimensions = resolved.Dimensions
		default:
			return modelID, nil, options, model.NewRequestError(model.CODE_INVALID_REQUEST, fmt.Sprintf("unknown form field '%s'.", part.FormName()), nil)
		}
	}
}
