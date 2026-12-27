// Package embedding serves dense vectors from local and cloud models behind one
// request shape. It is separate from the pairwise transform matrix: embedding
// has no client wire formats to translate between.
package embedding

import (
	"context"
	"fmt"
	"math"
	"net/http"

	"github.com/bizshuk/proxy/model"
	"github.com/bizshuk/proxy/svc/media"
)

// Modality names one kind of input item.
type Modality string

const (
	MODALITY_TEXT  Modality = "text"
	MODALITY_IMAGE Modality = "image"
	MODALITY_PARTS Modality = "parts"

	RUNTIME_LOCAL = "local"
	RUNTIME_CLOUD = "cloud"

	CODE_INVALID_DIMENSIONS = "INVALID_DIMENSIONS"
	CODE_UNSUPPORTED_OPTION = "UNSUPPORTED_OPTION"
)

// Part is either text or an image.
type Part struct {
	Text  string
	Image *media.Image
}

// Item becomes exactly one vector. Text and image items hold a single part.
type Item struct {
	Modality Modality
	Parts    []Part
}

// Options tune the returned vectors. Dimensions 0 means the model default.
type Options struct {
	Dimensions   int
	Normalize    bool
	ReturnSparse bool
}

// Result holds one vector per item, in input order.
type Result struct {
	Vectors     [][]float32
	InputTokens int
}

// ModelInfo describes a model on /v1/models.
type ModelInfo struct {
	ID             string     `json:"id"`
	Object         string     `json:"object"`
	Runtime        string     `json:"runtime"`
	Modalities     []Modality `json:"modalities"`
	MaxDimensions  int        `json:"max_dimensions,omitempty"`
	SupportsSparse bool       `json:"supports_sparse"`

	minDimensions int // 0 means the output size is fixed at MaxDimensions
	maxImages     int // per request; 0 means unlimited
}

// Backend runs one embedding model.
type Backend interface {
	Info() ModelInfo
	Embed(ctx context.Context, items []Item, dimensions int) (Result, error)
	// Status is a short readiness word for /health. It must not cost money.
	Status(ctx context.Context) string
	Close()
}

// Gateway validates requests against a model's capabilities and dispatches them.
type Gateway struct {
	backends []Backend
}

// NewGateway serves the given backends, listed in this order on /v1/models.
func NewGateway(backends ...Backend) *Gateway {
	return &Gateway{backends: backends}
}

// Models lists the capabilities of every backend.
func (g *Gateway) Models() []ModelInfo {
	infos := make([]ModelInfo, 0, len(g.backends))
	for _, backend := range g.backends {
		infos = append(infos, backend.Info())
	}
	return infos
}

// Health reports each backend's readiness by model ID.
func (g *Gateway) Health(ctx context.Context) map[string]string {
	statuses := make(map[string]string, len(g.backends))
	for _, backend := range g.backends {
		statuses[backend.Info().ID] = backend.Status(ctx)
	}
	return statuses
}

// Close stops every process the backends own.
func (g *Gateway) Close() {
	for _, backend := range g.backends {
		backend.Close()
	}
}

// Check rejects a request the model cannot serve and returns its capabilities.
// It needs only the shape of items, so callers run it before fetching images.
func (g *Gateway) Check(modelID string, items []Item, options Options) (ModelInfo, error) {
	backend, err := g.lookup(modelID)
	if err != nil {
		return ModelInfo{}, err
	}
	info := backend.Info()
	return info, info.check(items, options)
}

// Embed returns one vector per item.
func (g *Gateway) Embed(ctx context.Context, modelID string, items []Item, options Options) (Result, error) {
	backend, err := g.lookup(modelID)
	if err != nil {
		return Result{}, err
	}
	if err := backend.Info().check(items, options); err != nil {
		return Result{}, err
	}
	result, err := backend.Embed(ctx, items, options.Dimensions)
	if err != nil {
		return Result{}, err
	}
	if len(result.Vectors) != len(items) {
		return Result{}, model.NewUpstreamError(fmt.Sprintf("model returned %d vectors for %d inputs", len(result.Vectors), len(items)), nil)
	}
	if options.Normalize {
		for _, vector := range result.Vectors {
			normalize(vector)
		}
	}
	return result, nil
}

func (g *Gateway) lookup(modelID string) (Backend, error) {
	for _, backend := range g.backends {
		if backend.Info().ID == modelID {
			return backend, nil
		}
	}
	return nil, model.NewRequestError(model.CODE_UNKNOWN_MODEL, fmt.Sprintf("Unknown embedding model '%s'.", modelID), nil)
}

func (info ModelInfo) check(items []Item, options Options) error {
	if len(items) == 0 {
		return model.NewRequestError(model.CODE_INVALID_REQUEST, "input must contain at least one item.", nil)
	}
	images := 0
	for index, item := range items {
		if !info.accepts(item.Modality) {
			return model.NewRequestError(model.CODE_UNSUPPORTED_MODALITY,
				fmt.Sprintf("Model '%s' does not accept '%s' input.", info.ID, item.Modality), nil)
		}
		if len(item.Parts) == 0 {
			return model.NewRequestError(model.CODE_INVALID_REQUEST, fmt.Sprintf("input[%d] has no parts.", index), nil)
		}
		images += item.imageCount()
	}
	if info.maxImages > 0 && images > info.maxImages {
		return &model.ProxyError{
			Kind: model.ERROR_INVALID_REQUEST, Status: http.StatusRequestEntityTooLarge, Code: model.CODE_PAYLOAD_TOO_LARGE,
			Message: fmt.Sprintf("Model '%s' accepts at most %d images per request, got %d.", info.ID, info.maxImages, images),
		}
	}
	if options.ReturnSparse && !info.SupportsSparse {
		return model.NewRequestError(CODE_UNSUPPORTED_OPTION,
			fmt.Sprintf("Model '%s' cannot return sparse weights on this gateway.", info.ID), nil)
	}
	return info.checkDimensions(options.Dimensions)
}

func (info ModelInfo) checkDimensions(dimensions int) error {
	switch {
	case dimensions == 0:
		return nil
	case info.minDimensions == 0 && dimensions != info.MaxDimensions:
		return model.NewRequestError(CODE_INVALID_DIMENSIONS,
			fmt.Sprintf("Model '%s' has a fixed output size of %d.", info.ID, info.MaxDimensions), nil)
	case dimensions < info.minDimensions || dimensions > info.MaxDimensions:
		return model.NewRequestError(CODE_INVALID_DIMENSIONS,
			fmt.Sprintf("Model '%s' supports %d to %d dimensions.", info.ID, info.minDimensions, info.MaxDimensions), nil)
	}
	return nil
}

func (info ModelInfo) accepts(modality Modality) bool {
	for _, accepted := range info.Modalities {
		if accepted == modality {
			return true
		}
	}
	return false
}

func (item Item) imageCount() int {
	count := 0
	for _, part := range item.Parts {
		if part.Image != nil {
			count++
		}
	}
	return count
}

// CountImages totals the images across items.
func CountImages(items []Item) int {
	total := 0
	for _, item := range items {
		total += item.imageCount()
	}
	return total
}

// normalize scales vector to unit length in place. A zero vector has no
// direction and stays as it is.
func normalize(vector []float32) {
	var sum float64
	for _, value := range vector {
		sum += float64(value) * float64(value)
	}
	if sum == 0 {
		return
	}
	norm := math.Sqrt(sum)
	for index, value := range vector {
		vector[index] = float32(float64(value) / norm)
	}
}
