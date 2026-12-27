package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/bizshuk/agentsdk/provider"
	"github.com/bizshuk/proxy/model"
	"github.com/bizshuk/proxy/svc/decision"
	"github.com/bizshuk/proxy/svc/media"
	"github.com/gin-gonic/gin"
)

type decisionPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Data string `json:"data"`
	URL  string `json:"url"`
}

type decisionQuestion struct {
	Type         provider.QuestionType `json:"type"`
	Instructions string                `json:"instructions"`
	Criteria     json.RawMessage       `json:"criteria"`
}

type decisionRequest struct {
	Model     string                      `json:"model"`
	Input     json.RawMessage             `json:"input"`
	Questions map[string]decisionQuestion `json:"questions"`
}

// decisionAnswer uses pointers so a real 0 for noul or score is still sent.
type decisionAnswer struct {
	Type          provider.QuestionType `json:"type"`
	Noul          *float64              `json:"noul,omitempty"`
	Choice        *string               `json:"choice,omitempty"`
	Score         *float64              `json:"score,omitempty"`
	Confidence    float64               `json:"confidence"`
	Probabilities map[string]float64    `json:"probabilities"`
	Legend        map[string]string     `json:"legend,omitempty"`
}

type decisionUsage struct {
	InputTokens int64 `json:"input_tokens"`
	ImageCount  int   `json:"image_count"`
	LatencyMs   int64 `json:"latency_ms"`
}

type decisionResponse struct {
	Object  string                    `json:"object"`
	Model   string                    `json:"model"`
	Runtime string                    `json:"runtime"`
	Answers map[string]decisionAnswer `json:"answers"`
	Usage   decisionUsage             `json:"usage"`
}

// HandleDecisions answers typed questions about one input.
func (h *Handler) HandleDecisions() gin.HandlerFunc {
	return func(c *gin.Context) {
		startedAt := time.Now()
		body, err := h.readRequestBody(c)
		if err != nil {
			writeGatewayError(c, "decision", "", err)
			return
		}
		var request decisionRequest
		if err := json.Unmarshal(body, &request); err != nil {
			writeGatewayError(c, "decision", "", invalidDecision("request body is not valid JSON for this endpoint.", err))
			return
		}
		response, err := h.decide(c.Request.Context(), request)
		if err != nil {
			writeGatewayError(c, "decision", request.Model, err)
			return
		}
		response.Usage.LatencyMs = time.Since(startedAt).Milliseconds()
		slog.LogAttrs(c.Request.Context(), slog.LevelInfo, "proxy decision completed",
			slog.String("request_id", requestID(c.GetHeader("x-request-id"))),
			slog.String("model", request.Model),
			slog.String("runtime", response.Runtime),
			slog.Int("questions", len(request.Questions)),
			slog.Int("images", response.Usage.ImageCount),
			slog.Int64("input_tokens", response.Usage.InputTokens),
			slog.Int64("duration_ms", response.Usage.LatencyMs),
		)
		c.JSON(http.StatusOK, response)
	}
}

func (h *Handler) decide(ctx context.Context, request decisionRequest) (decisionResponse, error) {
	text, images, err := parseDecisionInput(request.Input)
	if err != nil {
		return decisionResponse{}, err
	}
	questions, err := parseDecisionQuestions(request.Questions)
	if err != nil {
		return decisionResponse{}, err
	}
	// Capabilities come first, so a request the model cannot serve never makes
	// the proxy download anything.
	info, err := h.decisions.Check(request.Model, len(images) > 0)
	if err != nil {
		return decisionResponse{}, err
	}
	input := decision.Input{Text: text}
	for _, part := range images {
		image, err := loadImage(ctx, part.Data, part.URL)
		if err != nil {
			return decisionResponse{}, err
		}
		input.Images = append(input.Images, image)
	}
	result, err := h.decisions.Decide(ctx, request.Model, input, questions)
	if err != nil {
		return decisionResponse{}, err
	}
	answers := make(map[string]decisionAnswer, len(result.Answers))
	for key, answer := range result.Answers {
		answers[key] = newDecisionAnswer(answer)
	}
	return decisionResponse{
		Object: "decision", Model: request.Model, Runtime: info.Runtime, Answers: answers,
		Usage: decisionUsage{InputTokens: result.Usage.InputTokens, ImageCount: len(images)},
	}, nil
}

// parseDecisionInput accepts a string, a JSON object (sent as its JSON text) or
// an array of text and image parts.
func parseDecisionInput(raw json.RawMessage) (string, []decisionPart, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return "", nil, invalidDecision("input is required.", nil)
	}
	switch raw[0] {
	case '"':
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", nil, invalidDecision("input is not a valid string.", err)
		}
		return text, nil, nil
	case '{':
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			return "", nil, invalidDecision("input is not a valid object.", err)
		}
		return compact.String(), nil, nil
	case '[':
		return parseDecisionParts(raw)
	}
	return "", nil, invalidDecision("input must be a string, an object or an array of parts.", nil)
}

func parseDecisionParts(raw json.RawMessage) (string, []decisionPart, error) {
	var parts []decisionPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", nil, invalidDecision("input parts are malformed.", err)
	}
	var texts []string
	var images []decisionPart
	for index, part := range parts {
		switch part.Type {
		case decision.MODALITY_TEXT:
			texts = append(texts, part.Text)
		case decision.MODALITY_IMAGE:
			if (part.Data == "") == (part.URL == "") {
				return "", nil, invalidDecision(fmt.Sprintf("input[%d] image needs exactly one of data or url.", index), nil)
			}
			images = append(images, part)
		default:
			return "", nil, invalidDecision(fmt.Sprintf("input[%d] has unsupported type '%s'.", index, part.Type), nil)
		}
	}
	return strings.Join(texts, "\n\n"), images, nil
}

func parseDecisionQuestions(raw map[string]decisionQuestion) (map[string]provider.Question, error) {
	questions := make(map[string]provider.Question, len(raw))
	for key, source := range raw {
		// Models never see the key, so a question without text is unanswerable.
		if strings.TrimSpace(source.Instructions) == "" {
			return nil, invalidDecision(fmt.Sprintf("questions.%s.instructions is required.", key), nil)
		}
		question := provider.Question{Type: source.Type, Instructions: source.Instructions}
		var target any
		var noul struct {
			True  string `json:"true"`
			False string `json:"false"`
		}
		shape := ""
		switch source.Type {
		case provider.QUESTION_TYPE_CHOICE:
			target, shape = &question.Choices, `{"<option>": "<when to pick it>"}`
		case provider.QUESTION_TYPE_SCORE:
			target, shape = &question.Levels, `["<lowest>", ..., "<highest>"]`
		case provider.QUESTION_TYPE_NOUL:
			target, shape = &noul, `{"true": "...", "false": "..."}`
		default:
			return nil, invalidDecision(fmt.Sprintf("questions.%s.type must be noul, choice or score.", key), nil)
		}
		if len(source.Criteria) > 0 {
			decoder := json.NewDecoder(bytes.NewReader(source.Criteria))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(target); err != nil {
				return nil, invalidDecision(fmt.Sprintf("questions.%s.criteria must look like %s.", key, shape), err)
			}
		}
		question.True, question.False = noul.True, noul.False
		questions[key] = question
	}
	return questions, nil
}

func newDecisionAnswer(answer provider.Answer) decisionAnswer {
	converted := decisionAnswer{
		Type: answer.Type, Confidence: answer.Confidence,
		Probabilities: answer.Probabilities, Legend: answer.Legend,
	}
	switch answer.Type {
	case provider.QUESTION_TYPE_NOUL:
		converted.Noul = &answer.Noul
	case provider.QUESTION_TYPE_CHOICE:
		converted.Choice = &answer.Choice
	case provider.QUESTION_TYPE_SCORE:
		converted.Score = &answer.Score
	}
	return converted
}

// loadImage reads an image part from whichever source the caller gave.
func loadImage(ctx context.Context, data, url string) (*media.Image, error) {
	if url != "" {
		return media.ImageFromURL(ctx, url)
	}
	return media.ImageFromBase64(data)
}

func invalidDecision(message string, cause error) error {
	return model.NewRequestError(model.CODE_INVALID_REQUEST, message, cause)
}
