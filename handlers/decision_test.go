package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bizshuk/proxy/svc/decision"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func decisionEngine(t *testing.T, reply string, sent *map[string]any) *gin.Engine {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.NoError(t, json.NewDecoder(r.Body).Decode(sent))
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(upstream.Close)
	gateway, err := decision.NewGateway(decision.Config{LayaBaseURL: upstream.URL})
	require.NoError(t, err)
	engine := gin.New()
	engine.POST("/v1/decisions", (&Handler{decisions: gateway, maxBodyBytes: 1 << 16}).HandleDecisions())
	return engine
}

func TestHandleDecisionsMapsQuestionsAndKeepsZeroAnswers(t *testing.T) {
	var sent map[string]any
	engine := decisionEngine(t, `{"answers":{
		"refund":{"type":"noul","noul":0},
		"queue":{"type":"choice","choice":"billing","probabilities":{"billing":0.8,"other":0.2}},
		"urgency":{"type":"score","score":0,"probabilities":{"0":1,"1":0},"legend":{"0":"low","1":"high"}}},
		"usage":{"input_tokens":9}}`, &sent)

	response := post(engine, "/v1/decisions", "application/json", []byte(`{"model":"laya","input":{"body": "hi"},"questions":{
		"refund":{"type":"noul","instructions":"Refund?","criteria":{"true":"asks for money back"}},
		"queue":{"type":"choice","instructions":"Queue?","criteria":{"billing":"payments","other":"else"}},
		"urgency":{"type":"score","instructions":"Urgent?","criteria":["low","high"]}}}`))

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Equal(t, `{"body":"hi"}`, sent["state"])
	assert.Equal(t, []any{"low", "high"}, sent["questions"].(map[string]any)["urgency"].(map[string]any)["criteria"])

	var body struct {
		Object  string                    `json:"object"`
		Runtime string                    `json:"runtime"`
		Answers map[string]map[string]any `json:"answers"`
		Usage   map[string]float64        `json:"usage"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	assert.Equal(t, "decision", body.Object)
	assert.Equal(t, "local", body.Runtime)
	assert.Equal(t, 0.0, body.Answers["refund"]["noul"])
	assert.Equal(t, 1.0, body.Answers["refund"]["confidence"])
	assert.NotContains(t, body.Answers["refund"], "choice")
	assert.Equal(t, "billing", body.Answers["queue"]["choice"])
	assert.Equal(t, 0.8, body.Answers["queue"]["confidence"])
	assert.Equal(t, 0.0, body.Answers["urgency"]["score"])
	assert.Equal(t, 9.0, body.Usage["input_tokens"])
}

func TestHandleDecisionsRejectsInvalidRequests(t *testing.T) {
	const NOUL = `"questions":{"q":{"type":"noul","instructions":"?"}}`
	cases := map[string]struct{ body, code string }{
		"malformed":        {`{`, "INVALID_REQUEST"},
		"no input":         {`{"model":"laya",` + NOUL + `}`, "INVALID_REQUEST"},
		"numeric input":    {`{"model":"laya","input":3,` + NOUL + `}`, "INVALID_REQUEST"},
		"unknown part":     {`{"model":"laya","input":[{"type":"audio"}],` + NOUL + `}`, "INVALID_REQUEST"},
		"image on laya":    {`{"model":"laya","input":[{"type":"image","data":"aGk="}],` + NOUL + `}`, "UNSUPPORTED_MODALITY"},
		"no questions":     {`{"model":"laya","input":"x"}`, "INVALID_REQUEST"},
		"no instructions":  {`{"model":"laya","input":"x","questions":{"q":{"type":"noul"}}}`, "INVALID_REQUEST"},
		"unknown question": {`{"model":"laya","input":"x","questions":{"q":{"type":"rank","instructions":"?"}}}`, "INVALID_REQUEST"},
		"one option":       {`{"model":"laya","input":"x","questions":{"q":{"type":"choice","instructions":"?","criteria":{"a":"b"}}}}`, "INVALID_REQUEST"},
		"wrong criteria":   {`{"model":"laya","input":"x","questions":{"q":{"type":"score","instructions":"?","criteria":{"a":"b"}}}}`, "INVALID_REQUEST"},
		"noul typo":        {`{"model":"laya","input":"x","questions":{"q":{"type":"noul","instructions":"?","criteria":{"yes":"b"}}}}`, "INVALID_REQUEST"},
		"unknown model":    {`{"model":"x","input":"x",` + NOUL + `}`, "UNKNOWN_MODEL"},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			var sent map[string]any
			response := post(decisionEngine(t, `{}`, &sent), "/v1/decisions", "application/json", []byte(testCase.body))
			assert.Equal(t, http.StatusBadRequest, response.Code)
			assert.Contains(t, response.Body.String(), `"code":"`+testCase.code+`"`)
			assert.Nil(t, sent, "nothing may reach the model")
		})
	}
}
