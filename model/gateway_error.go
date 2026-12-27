package model

import "net/http"

// Codes shared by the endpoints that own their wire shape (embeddings and
// decisions) instead of imitating a vendor protocol.
const (
	CODE_INVALID_REQUEST      = "INVALID_REQUEST"
	CODE_INVALID_IMAGE        = "INVALID_IMAGE"
	CODE_UNKNOWN_MODEL        = "UNKNOWN_MODEL"
	CODE_UNSUPPORTED_MODALITY = "UNSUPPORTED_MODALITY"
	CODE_PAYLOAD_TOO_LARGE    = "PAYLOAD_TOO_LARGE"
	CODE_RATE_LIMITED         = "RATE_LIMITED"
	CODE_UPSTREAM_ERROR       = "UPSTREAM_ERROR"
	CODE_MODEL_NOT_READY      = "MODEL_NOT_READY"
)

// NewRequestError reports a request the caller must change.
func NewRequestError(code, message string, cause error) *ProxyError {
	return &ProxyError{Kind: ERROR_INVALID_REQUEST, Status: http.StatusBadRequest, Code: code, Message: message, Cause: cause}
}

// NewRateLimitError reports an exhausted upstream quota.
func NewRateLimitError(message string) *ProxyError {
	return &ProxyError{Kind: ERROR_RATE_LIMIT, Status: http.StatusTooManyRequests, Code: CODE_RATE_LIMITED, Message: message}
}

// NewUpstreamError reports a model that failed or cannot be reached.
func NewUpstreamError(message string, cause error) *ProxyError {
	return &ProxyError{Kind: ERROR_UPSTREAM, Status: http.StatusBadGateway, Code: CODE_UPSTREAM_ERROR, Message: message, Cause: cause}
}

// NewNotReadyError reports a model that is not configured, installed or loaded.
func NewNotReadyError(message string, cause error) *ProxyError {
	return &ProxyError{Kind: ERROR_UNAVAILABLE, Status: http.StatusServiceUnavailable, Code: CODE_MODEL_NOT_READY, Message: message, Cause: cause}
}
