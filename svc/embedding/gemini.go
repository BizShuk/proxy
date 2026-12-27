package embedding

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	sdkgoogle "github.com/bizshuk/agentsdk/provider/google"
	"github.com/bizshuk/proxy/model"
)

const (
	GEMINI_EMBEDDING_MODEL = "gemini-embedding-2"
	GEMINI_API_KEY_ENV     = "GEMINI_API_KEY"
	GEMINI_MAX_IMAGES      = 6

	// agentsdk has no embedding surface yet; this path moves there when it does.
	GEMINI_PATH_BATCH_EMBED = "/models/" + GEMINI_EMBEDDING_MODEL + ":batchEmbedContents"
)

// Gemini embeds text and images through the Gemini API.
type Gemini struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

// NewGemini accepts an empty key: the model is then listed but not ready.
func NewGemini(apiKey string) *Gemini {
	return &Gemini{baseURL: sdkgoogle.DefaultDecisionBaseURL, apiKey: strings.TrimSpace(apiKey), client: newHTTPClient()}
}

func (g *Gemini) Info() ModelInfo {
	return ModelInfo{
		ID: GEMINI_EMBEDDING_MODEL, Object: "model", Runtime: RUNTIME_CLOUD,
		Modalities:    []Modality{MODALITY_TEXT, MODALITY_IMAGE, MODALITY_PARTS},
		MaxDimensions: 3072, minDimensions: 128, maxImages: GEMINI_MAX_IMAGES,
	}
}

type geminiBlob struct {
	MIMEType string `json:"mimeType"`
	Data     []byte `json:"data"`
}

type geminiPart struct {
	Text       string      `json:"text,omitempty"`
	InlineData *geminiBlob `json:"inlineData,omitempty"`
}

type geminiContent struct {
	Parts []geminiPart `json:"parts"`
}

type geminiConfig struct {
	OutputDimensionality int  `json:"outputDimensionality,omitempty"`
	AutoTruncate         bool `json:"autoTruncate"`
}

type geminiRequest struct {
	Model   string        `json:"model"`
	Content geminiContent `json:"content"`
	Config  geminiConfig  `json:"embedContentConfig"`
}

// Embed sends one batch entry per item: Gemini merges all parts of an entry
// into a single vector.
func (g *Gemini) Embed(ctx context.Context, items []Item, dimensions int) (Result, error) {
	if g.apiKey == "" {
		return Result{}, model.NewNotReadyError(GEMINI_API_KEY_ENV+" is not set.", nil)
	}
	requests := make([]geminiRequest, len(items))
	for index, item := range items {
		parts := make([]geminiPart, len(item.Parts))
		for partIndex, part := range item.Parts {
			if part.Image != nil {
				parts[partIndex].InlineData = &geminiBlob{MIMEType: part.Image.MIME, Data: part.Image.Data}
				continue
			}
			parts[partIndex].Text = part.Text
		}
		requests[index] = geminiRequest{
			Model:   "models/" + GEMINI_EMBEDDING_MODEL,
			Content: geminiContent{Parts: parts},
			Config:  geminiConfig{OutputDimensionality: dimensions},
		}
	}
	status, body, err := postJSON(ctx, g.client, g.baseURL+GEMINI_PATH_BATCH_EMBED,
		http.Header{"X-Goog-Api-Key": {g.apiKey}}, map[string]any{"requests": requests})
	if err != nil {
		return Result{}, model.NewUpstreamError("Gemini API is unreachable.", err)
	}
	var response struct {
		Embeddings []struct {
			Values []float32 `json:"values"`
		} `json:"embeddings"`
		UsageMetadata struct {
			PromptTokenCount int `json:"promptTokenCount"`
		} `json:"usageMetadata"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	decodeErr := json.Unmarshal(body, &response)
	switch {
	case status == http.StatusBadRequest:
		return Result{}, model.NewRequestError(model.CODE_INVALID_REQUEST, "Gemini rejected the request: "+response.Error.Message, nil)
	case status == http.StatusTooManyRequests:
		return Result{}, model.NewRateLimitError("Gemini rate limit: " + response.Error.Message)
	case status != http.StatusOK:
		return Result{}, model.NewUpstreamError(fmt.Sprintf("Gemini returned HTTP %d: %s", status, response.Error.Message), decodeErr)
	case decodeErr != nil:
		return Result{}, model.NewUpstreamError("Gemini returned invalid JSON.", decodeErr)
	}
	vectors := make([][]float32, len(response.Embeddings))
	for index, embedding := range response.Embeddings {
		vectors[index] = embedding.Values
	}
	return Result{Vectors: vectors, InputTokens: response.UsageMetadata.PromptTokenCount}, nil
}

// Status only reports whether a key is set; a real probe would be billed.
func (g *Gemini) Status(context.Context) string {
	if g.apiKey == "" {
		return "not_configured"
	}
	return "configured"
}

func (g *Gemini) Close() {}
