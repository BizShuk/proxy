package embedding

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	sdkollama "github.com/bizshuk/agentsdk/provider/ollama"
	"github.com/bizshuk/proxy/model"
)

const (
	BGE_M3_MODEL      = "bge-m3"
	BGE_M3_DIMENSIONS = 1024
	BGE_M3_MAX_TOKENS = 8192

	// Ollama's native API sits beside the OpenAI-compatible /v1 root that
	// agentsdk declares. Only the native one can refuse to truncate.
	OLLAMA_PATH_EMBED = "/api/embed"
	OLLAMA_PATH_SHOW  = "/api/show"

	HEALTH_TIMEOUT = time.Second
)

// BGEM3 embeds text through a local Ollama. Ollama returns dense vectors only,
// so the model's sparse weights are not available here.
type BGEM3 struct {
	baseURL string
	client  *http.Client
}

// NewBGEM3 uses the default local Ollama address.
func NewBGEM3() *BGEM3 {
	return &BGEM3{baseURL: strings.TrimSuffix(sdkollama.DefaultBaseURL, "/v1"), client: newHTTPClient()}
}

func (b *BGEM3) Info() ModelInfo {
	return ModelInfo{
		ID: BGE_M3_MODEL, Object: "model", Runtime: RUNTIME_LOCAL,
		Modalities: []Modality{MODALITY_TEXT}, MaxDimensions: BGE_M3_DIMENSIONS,
	}
}

func (b *BGEM3) Embed(ctx context.Context, items []Item, _ int) (Result, error) {
	texts := make([]string, len(items))
	for index, item := range items {
		texts[index] = item.Parts[0].Text
	}
	status, body, err := postJSON(ctx, b.client, b.baseURL+OLLAMA_PATH_EMBED, nil, map[string]any{
		"model": BGE_M3_MODEL, "input": texts, "truncate": false,
		"options": map[string]any{"num_ctx": BGE_M3_MAX_TOKENS},
	})
	if err != nil {
		return Result{}, model.NewUpstreamError("Ollama is unreachable.", err)
	}
	var response struct {
		Embeddings      [][]float32 `json:"embeddings"`
		PromptEvalCount int         `json:"prompt_eval_count"`
		Error           string      `json:"error"`
	}
	decodeErr := json.Unmarshal(body, &response)
	switch {
	case status == http.StatusNotFound:
		return Result{}, model.NewNotReadyError("bge-m3 is not installed in Ollama; run 'ollama pull bge-m3'.", nil)
	case status == http.StatusBadRequest:
		return Result{}, model.NewRequestError(model.CODE_INVALID_REQUEST, "Ollama rejected the input: "+response.Error, nil)
	case status != http.StatusOK:
		return Result{}, model.NewUpstreamError("Ollama failed: "+response.Error, decodeErr)
	case decodeErr != nil:
		return Result{}, model.NewUpstreamError("Ollama returned invalid JSON.", decodeErr)
	}
	return Result{Vectors: response.Embeddings, InputTokens: response.PromptEvalCount}, nil
}

func (b *BGEM3) Status(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, HEALTH_TIMEOUT)
	defer cancel()
	status, _, err := postJSON(ctx, b.client, b.baseURL+OLLAMA_PATH_SHOW, nil, map[string]string{"model": BGE_M3_MODEL})
	switch {
	case err != nil:
		return "unreachable"
	case status == http.StatusOK:
		return "ready"
	case status == http.StatusNotFound:
		return "not_installed"
	}
	return "error"
}

func (b *BGEM3) Close() {}
