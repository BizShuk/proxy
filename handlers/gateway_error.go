package handlers

import (
	"log/slog"
	"net/http"
	"strconv"

	"github.com/bizshuk/proxy/model"
	"github.com/gin-gonic/gin"
)

// writeGatewayError answers and logs a failure in the {code, message, model}
// shape of the embedding and decision endpoints.
func writeGatewayError(c *gin.Context, operation, modelID string, err error) {
	proxyErr := asProxyError(err)
	code := proxyErr.Code
	// Errors from the shared body reader carry the proxy-wide lowercase codes.
	switch {
	case proxyErr.StatusCode() == http.StatusRequestEntityTooLarge:
		code = model.CODE_PAYLOAD_TOO_LARGE
	case code == "invalid_request":
		code = model.CODE_INVALID_REQUEST
	case code == "proxy_error":
		code = model.CODE_UPSTREAM_ERROR
	}
	attrs := []slog.Attr{
		slog.String("request_id", requestID(c.GetHeader("x-request-id"))),
		slog.String("operation", operation),
		slog.String("model", modelID),
		slog.Int("status", proxyErr.StatusCode()),
		slog.String("error_code", code),
		slog.String("error_message", proxyErr.Message),
	}
	if proxyErr.Cause != nil {
		attrs = append(attrs, slog.String("cause", proxyErr.Cause.Error()))
	}
	slog.LogAttrs(c.Request.Context(), slog.LevelWarn, "proxy gateway request failed", attrs...)
	if proxyErr.RetryAfter > 0 {
		c.Header("Retry-After", strconv.Itoa(int(proxyErr.RetryAfter.Seconds())))
	}
	failure := gin.H{"code": code, "message": proxyErr.Message}
	if modelID != "" {
		failure["model"] = modelID
	}
	c.JSON(proxyErr.StatusCode(), gin.H{"error": failure})
}
