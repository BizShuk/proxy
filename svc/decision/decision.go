// Package decision answers typed questions (yes/no, one-of, graded) about one
// input with classifier models. The wire protocols belong to agentsdk's
// provider.Decider; this package owns model names, capabilities and errors.
package decision

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bizshuk/agentsdk/core"
	"github.com/bizshuk/agentsdk/provider"
	sdkgoogle "github.com/bizshuk/agentsdk/provider/google"
	sdklaya "github.com/bizshuk/agentsdk/provider/laya"
	"github.com/bizshuk/proxy/model"
	"github.com/bizshuk/proxy/svc/media"
)

const (
	LAYA_MODEL     = "laya"
	GEMINI_MODEL   = sdkgoogle.DefaultDecisionModel
	HEALTH_TIMEOUT = time.Second

	MODALITY_TEXT  = "text"
	MODALITY_IMAGE = "image"

	RUNTIME_LOCAL = "local"
	RUNTIME_CLOUD = "cloud"
)

// Input is the material the questions are about.
type Input struct {
	Text   string
	Images []*media.Image
}

// ModelInfo describes a model on /v1/models.
type ModelInfo struct {
	ID            string                  `json:"id"`
	Object        string                  `json:"object"`
	Runtime       string                  `json:"runtime"`
	Modalities    []string                `json:"modalities"`
	QuestionTypes []provider.QuestionType `json:"question_types"`
}

// backend is one decider and the models it serves.
type backend struct {
	models map[string]string // public ID -> upstream name; "" lets the server route
	infos  []ModelInfo
	// decider is nil when the backend lacks its credential.
	decider   provider.Decider
	notReady  string
	name      string
	healthURL string
}

// Gateway routes a decision request to the backend that serves its model.
type Gateway struct {
	backends []backend
}

// Config locates the backends. Empty LayaBaseURL means the local default.
type Config struct {
	LayaBaseURL  string
	GeminiAPIKey string
}

// NewGateway wires Laya and Gemini Decision.
func NewGateway(cfg Config) (*Gateway, error) {
	return newGateway(cfg, sdkgoogle.DefaultDecisionBaseURL)
}

func newGateway(cfg Config, geminiBaseURL string) (*Gateway, error) {
	layaURL := strings.TrimRight(strings.TrimSpace(cfg.LayaBaseURL), "/")
	if layaURL == "" {
		layaURL = sdklaya.DefaultBaseURL
	}
	layaDecider, err := sdklaya.NewDecider(provider.ResolvedConfig{BaseURL: layaURL})
	if err != nil {
		return nil, fmt.Errorf("new laya decider: %w", err)
	}
	// "laya" picks a checkpoint from the text; "laya-<checkpoint>" pins one.
	laya := backend{
		name: LAYA_MODEL, decider: layaDecider, healthURL: layaURL + "/health",
		models: map[string]string{LAYA_MODEL: ""},
		infos:  []ModelInfo{newInfo(LAYA_MODEL, RUNTIME_LOCAL, MODALITY_TEXT)},
	}
	for _, spec := range sdklaya.DefaultCatalog() {
		id := LAYA_MODEL + "-" + spec.ID
		laya.models[id] = spec.ID
		laya.infos = append(laya.infos, newInfo(id, RUNTIME_LOCAL, MODALITY_TEXT))
	}

	gemini := backend{
		name:   GEMINI_MODEL,
		models: map[string]string{GEMINI_MODEL: GEMINI_MODEL},
		infos:  []ModelInfo{newInfo(GEMINI_MODEL, RUNTIME_CLOUD, MODALITY_TEXT, MODALITY_IMAGE)},
	}
	if key := strings.TrimSpace(cfg.GeminiAPIKey); key == "" {
		gemini.notReady = "GEMINI_API_KEY is not set."
	} else {
		gemini.decider, err = sdkgoogle.NewDecider(provider.ResolvedConfig{
			BaseURL: geminiBaseURL, Model: GEMINI_MODEL, Auth: core.Auth{APIKey: key},
		})
		if err != nil {
			return nil, fmt.Errorf("new gemini decider: %w", err)
		}
	}
	return &Gateway{backends: []backend{laya, gemini}}, nil
}

func newInfo(id, runtime string, modalities ...string) ModelInfo {
	return ModelInfo{
		ID: id, Object: "model", Runtime: runtime, Modalities: modalities,
		QuestionTypes: []provider.QuestionType{
			provider.QUESTION_TYPE_NOUL, provider.QUESTION_TYPE_CHOICE, provider.QUESTION_TYPE_SCORE,
		},
	}
}

// Models lists every model that can answer.
func (g *Gateway) Models() []ModelInfo {
	var infos []ModelInfo
	for _, backend := range g.backends {
		infos = append(infos, backend.infos...)
	}
	return infos
}

// Check returns the model's capabilities, or an error when it cannot take this
// input. It runs before images are loaded.
func (g *Gateway) Check(modelID string, hasImages bool) (ModelInfo, error) {
	_, info, err := g.lookup(modelID)
	if err != nil {
		return ModelInfo{}, err
	}
	if !hasImages {
		return info, nil
	}
	for _, modality := range info.Modalities {
		if modality == MODALITY_IMAGE {
			return info, nil
		}
	}
	return ModelInfo{}, model.NewRequestError(model.CODE_UNSUPPORTED_MODALITY,
		fmt.Sprintf("Model '%s' does not accept 'image' input.", modelID), nil)
}

// Decide answers every question about input in one model call.
func (g *Gateway) Decide(ctx context.Context, modelID string, input Input, questions map[string]provider.Question) (provider.DecisionResult, error) {
	if _, err := g.Check(modelID, len(input.Images) > 0); err != nil {
		return provider.DecisionResult{}, err
	}
	backend, _, err := g.lookup(modelID)
	if err != nil {
		return provider.DecisionResult{}, err
	}
	request := provider.DecisionRequest{Model: backend.models[modelID], State: input.Text, Questions: questions}
	for _, image := range input.Images {
		request.Media = append(request.Media, provider.DecisionMedia{Kind: MODALITY_IMAGE, Data: image.Data, MIMEType: image.MIME})
	}
	if err := request.Validate(); err != nil {
		return provider.DecisionResult{}, model.NewRequestError(model.CODE_INVALID_REQUEST, err.Error()+".", err)
	}
	if backend.decider == nil {
		return provider.DecisionResult{}, model.NewNotReadyError(backend.notReady, nil)
	}
	result, err := backend.decider.Decide(ctx, request)
	if err != nil {
		return provider.DecisionResult{}, decideError(backend.name, err)
	}
	// A partial answer set would read as a missing key in the caller's code.
	for key := range questions {
		if _, answered := result.Answers[key]; !answered {
			return provider.DecisionResult{}, model.NewUpstreamError(
				fmt.Sprintf("%s did not answer question '%s'.", backend.name, key), nil)
		}
	}
	return result, nil
}

// Health reports each backend's readiness. Gemini is only checked for a key,
// since a real probe would leave the machine on every health check.
func (g *Gateway) Health(ctx context.Context) map[string]string {
	statuses := make(map[string]string, len(g.backends))
	for _, backend := range g.backends {
		statuses[backend.name] = backend.status(ctx)
	}
	return statuses
}

func (b backend) status(ctx context.Context) string {
	if b.decider == nil {
		return "not_configured"
	}
	if b.healthURL == "" {
		return "configured"
	}
	ctx, cancel := context.WithTimeout(ctx, HEALTH_TIMEOUT)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, b.healthURL, nil)
	if err != nil {
		return "error"
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "unreachable"
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "error"
	}
	return "ready"
}

func (g *Gateway) lookup(modelID string) (backend, ModelInfo, error) {
	for _, backend := range g.backends {
		for _, info := range backend.infos {
			if info.ID == modelID {
				return backend, info, nil
			}
		}
	}
	return backend{}, ModelInfo{}, model.NewRequestError(model.CODE_UNKNOWN_MODEL,
		fmt.Sprintf("Unknown decision model '%s'.", modelID), nil)
}

func decideError(name string, err error) error {
	var apiErr *provider.APIError
	if errors.As(err, &apiErr) {
		message := fmt.Sprintf("%s returned HTTP %d: %s", name, apiErr.StatusCode, apiErr.Message)
		switch apiErr.StatusCode {
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
			return model.NewRequestError(model.CODE_INVALID_REQUEST, message, err)
		case http.StatusTooManyRequests:
			return model.NewRateLimitError(message)
		}
		return model.NewUpstreamError(message, err)
	}
	var transportErr *url.Error
	if errors.As(err, &transportErr) {
		if transportErr.Timeout() {
			return model.NewUpstreamError(name+" timed out.", err)
		}
		return model.NewUpstreamError(name+" is unreachable.", err)
	}
	return model.NewUpstreamError(name+" returned no usable answer.", err)
}
