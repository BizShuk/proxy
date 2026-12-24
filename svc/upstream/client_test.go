package upstream

import (
	"context"
	"errors"
	"fmt"
	sdkanthropic "github.com/bizshuk/agentsdk/provider/anthropic"
	sdkcodex "github.com/bizshuk/agentsdk/provider/codex"
	sdkgrok "github.com/bizshuk/agentsdk/provider/grok"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	authmodel "github.com/bizshuk/auth/model"
	pxconfig "github.com/bizshuk/proxy/config"
	"github.com/bizshuk/proxy/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewClientValidatesDependenciesAndClonesTransport(t *testing.T) {
	validTimeouts := timeoutConfig()
	tests := []struct {
		name    string
		client  *http.Client
		cfg     pxconfig.TimeoutConfig
		wantErr bool
	}{
		{name: "nil client", cfg: validTimeouts, wantErr: true},
		{name: "zero messages timeout", client: http.DefaultClient, cfg: pxconfig.TimeoutConfig{StreamMessagesMs: 1, CountTokensMs: 1}, wantErr: true},
		{name: "zero stream timeout", client: http.DefaultClient, cfg: pxconfig.TimeoutConfig{MessagesMs: 1, CountTokensMs: 1}, wantErr: true},
		{name: "zero count timeout", client: http.DefaultClient, cfg: pxconfig.TimeoutConfig{MessagesMs: 1, StreamMessagesMs: 1}, wantErr: true},
		{name: "valid", client: http.DefaultClient, cfg: validTimeouts},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client, err := NewClient(tc.client, tc.cfg)
			if tc.wantErr {
				require.Error(t, err)
				assert.Nil(t, client)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, client)
		})
	}

	transport := &http.Transport{ResponseHeaderTimeout: 45 * time.Second}
	injected := &http.Client{Transport: transport, Timeout: time.Millisecond}
	client, err := NewClient(injected, validTimeouts)
	require.NoError(t, err)
	assert.Zero(t, client.httpClient.Timeout)
	assert.Equal(t, time.Millisecond, injected.Timeout)
	assert.Equal(t, 45*time.Second, transport.ResponseHeaderTimeout)
	cloned, ok := client.httpClient.Transport.(*http.Transport)
	require.True(t, ok)
	assert.NotSame(t, transport, cloned)
	assert.Equal(t, time.Duration(validTimeouts.MessagesMs)*time.Millisecond, cloned.ResponseHeaderTimeout)
	imageCloned, ok := client.imageHTTPClient.Transport.(*http.Transport)
	require.True(t, ok)
	assert.NotSame(t, cloned, imageCloned)
	assert.Equal(t, IMAGE_GENERATION_READ_TIMEOUT, imageCloned.ResponseHeaderTimeout)
}

func TestClientGenerateImageUsesDirectXAIAPIForAPIKeyAndOAuth(t *testing.T) {
	type recordedRequest struct {
		path          string
		authorization string
		headers       http.Header
		body          []byte
	}
	recorded := make(chan recordedRequest, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		recorded <- recordedRequest{
			path:          r.URL.Path,
			authorization: r.Header.Get("Authorization"),
			headers:       r.Header.Clone(),
			body:          body,
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"b64_json":"aW1hZ2U="}]}`)
	}))
	defer server.Close()

	requestBody := []byte(`{
		"model":"grok-imagine-image-quality",
		"prompt":"a space cat",
		"n":1,
		"aspect_ratio":"auto",
		"resolution":"1k",
		"response_format":"b64_json"
	}`)
	tests := []struct {
		name              string
		profileID         string
		credential        *authmodel.Credential
		wantAuthorization string
	}{
		{
			name:      "API key",
			profileID: "xai",
			credential: &authmodel.Credential{
				Provider: "xai", Kind: authmodel.KIND_API_KEY, APIKey: "xai-api-key",
			},
			wantAuthorization: "Bearer xai-api-key",
		},
		{
			name:      "OAuth bearer ignores inference base URL",
			profileID: XAI_GROK_OAUTH_PROFILE_ID,
			credential: &authmodel.Credential{
				Provider: "xai", Kind: authmodel.KIND_OAUTH, AccessToken: "xai-oauth-token",
				BaseURL: sdkgrok.OAuthBaseURL,
			},
			wantAuthorization: "Bearer xai-oauth-token",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			profile := defaultProfile(t, tc.profileID)
			profile.ImageGenerationBaseURL = server.URL
			client, err := NewClient(server.Client(), timeoutConfig())
			require.NoError(t, err)

			response, err := client.GenerateImage(context.Background(), profile, tc.credential, model.RequestEnvelope{
				Model:   "grok-imagine-image-quality",
				Headers: http.Header{"x-request-id": {"image-request-1"}},
				Body:    requestBody,
			})
			require.NoError(t, err)
			responseBody, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			assert.JSONEq(t, `{"data":[{"b64_json":"aW1hZ2U="}]}`, string(responseBody))

			upstreamRequest := <-recorded
			assert.Equal(t, "/v1/images/generations", upstreamRequest.path)
			assert.Equal(t, tc.wantAuthorization, upstreamRequest.authorization)
			assert.Equal(t, "image-request-1", upstreamRequest.headers.Get("x-request-id"))
			assert.Equal(t, sdkgrok.ClientVersion, upstreamRequest.headers.Get("x-grok-client-version"))
			assert.Equal(t, CLIENT_IDENTIFIER, upstreamRequest.headers.Get("x-grok-client-identifier"))
			assert.Equal(t, expectedXAIGrokUserAgent(), upstreamRequest.headers.Get("User-Agent"))
			assert.Empty(t, upstreamRequest.headers.Get(sdkgrok.TokenAuthHeader))
			assert.Empty(t, upstreamRequest.headers.Get(sdkgrok.AuthenticateResponseHeader))
			assert.Empty(t, upstreamRequest.headers.Get("x-grok-model-override"))
			assert.JSONEq(t, string(requestBody), string(upstreamRequest.body))
		})
	}
}

func TestClientGenerateImageUsesOpenAIImageAPIWithoutGrokHeaders(t *testing.T) {
	var got http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"b64_json":"aW1hZ2U="}]}`)
	}))
	defer server.Close()

	profile := defaultProfile(t, "openai-api")
	profile.ImageGenerationBaseURL = server.URL
	client, err := NewClient(server.Client(), timeoutConfig())
	require.NoError(t, err)

	response, err := client.GenerateImage(context.Background(), profile, &authmodel.Credential{
		Provider: "openai", Kind: authmodel.KIND_API_KEY, APIKey: "openai-api-key",
	}, model.RequestEnvelope{
		Model: "gpt-image-2",
		Body:  []byte(`{"model":"gpt-image-2","prompt":"a space cat"}`),
	})
	require.NoError(t, err)
	defer response.Body.Close()

	assert.Equal(t, "Bearer openai-api-key", got.Get("Authorization"))
	assert.Empty(t, got.Get("x-grok-client-version"))
	assert.Empty(t, got.Get("x-grok-client-identifier"))
	assert.Empty(t, got.Get("x-grok-model-override"))
}

func TestClientGenerateImageUsesMiniMaxBearerOnImageSurface(t *testing.T) {
	var got http.Header
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"b64_json":"aW1hZ2U="}]}`)
	}))
	defer server.Close()

	profile := defaultProfile(t, "minimax")
	assert.Equal(t, AUTH_X_API_KEY, profile.AuthScheme, "messages surface keeps x-api-key")
	profile.ImageGenerationBaseURL = server.URL
	client, err := NewClient(server.Client(), timeoutConfig())
	require.NoError(t, err)

	response, err := client.GenerateImage(context.Background(), profile, &authmodel.Credential{
		Provider: "minimax", Kind: authmodel.KIND_API_KEY, APIKey: "minimax-api-key",
	}, model.RequestEnvelope{
		Model: "MiniMax-H3-Image",
		Body:  []byte(`{"model":"MiniMax-H3-Image","prompt":"a space cat"}`),
	})
	require.NoError(t, err)
	defer response.Body.Close()

	assert.Equal(t, "/v1/images/generations", gotPath)
	assert.Equal(t, "Bearer minimax-api-key", got.Get("Authorization"))
	assert.Empty(t, got.Get("x-api-key"))
}

func TestClientGenerateImageRejectsUnavailableClient(t *testing.T) {
	profile := defaultProfile(t, "xai")
	credential := &authmodel.Credential{
		Provider: "xai", Kind: authmodel.KIND_API_KEY, APIKey: "xai-api-key",
	}

	var client *Client
	response, err := client.GenerateImage(context.Background(), profile, credential, model.RequestEnvelope{
		Model: "grok-imagine-image-quality",
		Body:  []byte(`{"model":"grok-imagine-image-quality","prompt":"a space cat"}`),
	})

	require.Error(t, err)
	assert.Nil(t, response)
	var proxyErr *model.ProxyError
	require.ErrorAs(t, err, &proxyErr)
	assert.Equal(t, model.ERROR_UNAVAILABLE, proxyErr.Kind)
}

func TestClientDoNeverFollowsRedirects(t *testing.T) {
	redirects := []struct {
		name        string
		locationFor func(string) string
	}{
		{
			name: "different hostname",
			locationFor: func(targetURL string) string {
				return strings.Replace(targetURL, "127.0.0.1", "localhost", 1)
			},
		},
		{
			name:        "same hostname different port",
			locationFor: func(targetURL string) string { return targetURL },
		},
	}
	credentials := []struct {
		name       string
		profileID  string
		target     model.Format
		credential *authmodel.Credential
	}{
		{
			name:       "Authorization",
			profileID:  "xai",
			target:     model.FORMAT_OPENAI_RESPONSES,
			credential: &authmodel.Credential{Provider: "xai", Kind: authmodel.KIND_API_KEY, APIKey: "secret"},
		},
		{
			name:       "x-api-key",
			profileID:  "anthropic",
			target:     model.FORMAT_ANTHROPIC_MESSAGES,
			credential: &authmodel.Credential{Provider: "anthropic", Kind: authmodel.KIND_API_KEY, APIKey: "secret"},
		},
	}
	for _, redirect := range redirects {
		for _, credential := range credentials {
			t.Run(redirect.name+"/"+credential.name, func(t *testing.T) {
				var redirected bool
				var authorization string
				var apiKey string
				target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					redirected = true
					authorization = r.Header.Get("Authorization")
					apiKey = r.Header.Get("x-api-key")
					w.WriteHeader(http.StatusOK)
				}))
				defer target.Close()

				source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Location", redirect.locationFor(target.URL))
					w.WriteHeader(http.StatusTemporaryRedirect)
				}))
				defer source.Close()

				injected := source.Client()
				injected.CheckRedirect = func(*http.Request, []*http.Request) error { return nil }
				client, err := NewClient(injected, timeoutConfig())
				require.NoError(t, err)
				profile := defaultProfile(t, credential.profileID)
				profile.BaseURL = source.URL

				response, err := client.Do(context.Background(), profile, credential.credential, model.RequestEnvelope{
					TargetFormat: credential.target, Body: []byte(`{}`),
				})
				require.NoError(t, err)
				require.NoError(t, response.Body.Close())

				assert.Equal(t, http.StatusTemporaryRedirect, response.StatusCode)
				assert.False(t, redirected)
				assert.Empty(t, authorization)
				assert.Empty(t, apiKey)
			})
		}
	}
}

func TestClientDoUsesProfileEndpointAndSanitizedHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/responses", r.URL.Path)
		assert.Equal(t, "Bearer secret", r.Header.Get("Authorization"))
		assert.Empty(t, r.Header.Get("x-api-key"))
		assert.Empty(t, r.Header.Get("X-Forwarded-Authorization"))
		assert.Equal(t, "req_client", r.Header.Get("x-request-id"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Empty(t, r.Header.Get("Accept"))
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		assert.JSONEq(t, `{"model":"grok-4.5","input":"hi"}`, string(body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_1","status":"completed"}`))
	}))
	defer server.Close()

	profile := testXAIProfile(server.URL)
	client, err := NewClient(server.Client(), timeoutConfig())
	require.NoError(t, err)
	resp, err := client.Do(context.Background(), profile, &authmodel.Credential{Provider: "xai", Kind: authmodel.KIND_API_KEY, APIKey: "secret"}, model.RequestEnvelope{
		TargetFormat: model.FORMAT_OPENAI_RESPONSES,
		Headers: http.Header{
			"x-request-id":              {"req_client"},
			"Authorization":             {"Bearer client-secret"},
			"X-Forwarded-Authorization": {"Bearer forwarded-secret"},
		},
		Body: []byte(`{"model":"grok-4.5","input":"hi"}`),
	})
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
}

func TestClientDoJoinsBasePathAndAllowsCredentialOverride(t *testing.T) {
	paths := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	client, err := NewClient(server.Client(), timeoutConfig())
	require.NoError(t, err)
	profile := defaultProfile(t, "minimax")
	profile.BaseURL = server.URL + "/anthropic"
	resp, err := client.Do(context.Background(), profile, &authmodel.Credential{
		Provider: "minimax", Kind: authmodel.KIND_API_KEY, APIKey: "secret",
	}, model.RequestEnvelope{TargetFormat: model.FORMAT_ANTHROPIC_MESSAGES, Body: []byte(`{}`)})
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, "/anthropic/v1/messages", <-paths)

	profile.BaseURL = "https://unused.example.com/base"
	resp, err = client.Do(context.Background(), profile, &authmodel.Credential{
		Provider: "minimax", Kind: authmodel.KIND_API_KEY, APIKey: "secret", BaseURL: server.URL + "/gateway",
	}, model.RequestEnvelope{TargetFormat: model.FORMAT_ANTHROPIC_MESSAGES, Body: []byte(`{}`)})
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, "/gateway/v1/messages", <-paths)
}

func TestClientDoRejectsUnsafeBaseURLs(t *testing.T) {
	client, err := NewClient(http.DefaultClient, timeoutConfig())
	require.NoError(t, err)
	profile := defaultProfile(t, "xai")
	tests := []string{
		"",
		"//api.example.com",
		"ftp://api.example.com",
		"http://api.example.com",
		"http://192.168.1.10",
		"https:///v1",
		"https://user:secret@api.example.com",
		"https://api.example.com?debug=true",
		"https://api.example.com#fragment",
	}
	for _, rawURL := range tests {
		t.Run(rawURL, func(t *testing.T) {
			profile.BaseURL = rawURL
			_, err := client.Do(context.Background(), profile, &authmodel.Credential{
				Provider: "xai", Kind: authmodel.KIND_API_KEY, APIKey: "secret",
			}, model.RequestEnvelope{TargetFormat: model.FORMAT_OPENAI_RESPONSES, Body: []byte(`{}`)})
			var proxyErr *model.ProxyError
			require.ErrorAs(t, err, &proxyErr)
			assert.Equal(t, model.ERROR_UNAVAILABLE, proxyErr.Kind)
		})
	}
}

func TestClientDoAppliesProviderSpecificHeaders(t *testing.T) {
	tests := []struct {
		name       string
		profileID  string
		credential *authmodel.Credential
		target     model.Format
		stream     bool
		headers    http.Header
		assert     func(*testing.T, http.Header)
	}{
		{
			name: "Anthropic API key", profileID: "anthropic", target: model.FORMAT_ANTHROPIC_MESSAGES,
			credential: &authmodel.Credential{Provider: "anthropic", Kind: authmodel.KIND_API_KEY, APIKey: "anthropic-key"},
			assert: func(t *testing.T, header http.Header) {
				assert.Equal(t, "anthropic-key", header.Get("x-api-key"))
				assert.Empty(t, header.Get("Authorization"))
				assert.Equal(t, sdkanthropic.APIVersion, header.Get("anthropic-version"))
			},
		},
		{
			name: "Anthropic OAuth", profileID: "anthropic", target: model.FORMAT_ANTHROPIC_MESSAGES, stream: true,
			credential: &authmodel.Credential{Provider: "anthropic", Kind: authmodel.KIND_OAUTH, AccessToken: "anthropic-token"},
			headers:    http.Header{"anthropic-beta": {"tools-2024-04-04", sdkanthropic.OAuthBetaValue + ", tools-2024-04-04"}},
			assert: func(t *testing.T, header http.Header) {
				assert.Equal(t, "Bearer anthropic-token", header.Get("Authorization"))
				assert.Empty(t, header.Get("x-api-key"))
				assert.Equal(t, "true", header.Get("anthropic-dangerous-direct-browser-access"))
				assert.ElementsMatch(t, []string{"tools-2024-04-04", sdkanthropic.OAuthBetaValue}, commaSeparatedValues(header.Values("anthropic-beta")))
				assert.Equal(t, "text/event-stream", header.Get("Accept"))
			},
		},
		{
			name: "MiniMax", profileID: "minimax", target: model.FORMAT_ANTHROPIC_MESSAGES,
			credential: &authmodel.Credential{Provider: "minimax", Kind: authmodel.KIND_API_KEY, APIKey: "minimax-key"},
			assert: func(t *testing.T, header http.Header) {
				assert.Equal(t, "minimax-key", header.Get("x-api-key"))
				assert.Empty(t, header.Get("Authorization"))
			},
		},
		{
			name: "OpenAI API", profileID: "openai-api", target: model.FORMAT_OPENAI_RESPONSES,
			credential: &authmodel.Credential{Provider: "openai", Kind: authmodel.KIND_API_KEY, APIKey: "openai-key"},
			assert: func(t *testing.T, header http.Header) {
				assert.Equal(t, "Bearer openai-key", header.Get("Authorization"))
			},
		},
		{
			name: "Codex OAuth", profileID: "openai-codex-oauth", target: model.FORMAT_OPENAI_RESPONSES, stream: true,
			credential: &authmodel.Credential{Provider: "openai", Kind: authmodel.KIND_OAUTH, AccessToken: "codex-token", AccountID: "acct-uuid"},
			assert: func(t *testing.T, header http.Header) {
				assert.Equal(t, "Bearer codex-token", header.Get("Authorization"))
				assert.Equal(t, "acct-uuid", header.Get("ChatGPT-Account-ID"))
				assert.Equal(t, sdkcodex.CodexOriginator, header.Get("originator"))
				assert.Equal(t, sdkcodex.CodexVersion, header.Get("version"))
				assert.Equal(t, expectedCodexUserAgent(), header.Get("User-Agent"))
			},
		},
		{
			name: "xAI", profileID: "xai", target: model.FORMAT_OPENAI_RESPONSES,
			credential: &authmodel.Credential{Provider: "xai", Kind: authmodel.KIND_API_KEY, APIKey: "xai-key"},
			assert: func(t *testing.T, header http.Header) {
				assert.Equal(t, "Bearer xai-key", header.Get("Authorization"))
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tc.assert(t, r.Header)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{}`))
			}))
			defer server.Close()
			profile := defaultProfile(t, tc.profileID)
			profile.BaseURL = server.URL
			client, err := NewClient(server.Client(), timeoutConfig())
			require.NoError(t, err)

			resp, err := client.Do(context.Background(), profile, tc.credential, model.RequestEnvelope{
				TargetFormat: tc.target,
				Stream:       tc.stream,
				Headers:      tc.headers,
				Body:         []byte(`{}`),
			})
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
		})
	}
}

func TestClientDoAppliesXAIGrokOAuthProtocol(t *testing.T) {
	tests := []struct {
		name       string
		credential *authmodel.Credential
		headers    http.Header
		assert     func(*testing.T, http.Header)
	}{
		{
			name: "preserves caller tracking metadata and owns auth identity",
			credential: &authmodel.Credential{
				Provider: "xai", Kind: authmodel.KIND_OAUTH, AccessToken: "xai-oauth-token",
				AccountID: "credential-user-123",
			},
			headers: http.Header{
				"x-request-id":             {"request-123"},
				"x-grok-req-id":            {"grok-request-123"},
				"x-grok-conv-id":           {"conversation-123"},
				"x-grok-session-id":        {"session-123"},
				"x-grok-agent-id":          {"agent-123"},
				"x-grok-turn-idx":          {"7"},
				"x-grok-deployment-id":     {"deployment-123"},
				"x-grok-model-override":    {"spoofed-model"},
				"x-grok-user-id":           {"spoofed-user"},
				"X-XAI-Token-Auth":         {"spoofed-token-mode"},
				"x-authenticateresponse":   {"spoofed-auth-response"},
				"x-grok-client-version":    {"0.0.0"},
				"x-grok-client-identifier": {"spoofed-client"},
				"x-grok-client-mode":       {"interactive"},
			},
			assert: func(t *testing.T, header http.Header) {
				assert.Equal(t, "grok-request-123", header.Get("x-grok-req-id"))
				assert.Equal(t, "conversation-123", header.Get("x-grok-conv-id"))
				assert.Equal(t, "session-123", header.Get("x-grok-session-id"))
				assert.Equal(t, "agent-123", header.Get("x-grok-agent-id"))
				assert.Equal(t, "7", header.Get("x-grok-turn-idx"))
				assert.Equal(t, "deployment-123", header.Get("x-grok-deployment-id"))
				assert.Equal(t, "credential-user-123", header.Get("x-grok-user-id"))
			},
		},
		{
			name:       "derives missing tracking metadata from proxy request",
			credential: &authmodel.Credential{Provider: "xai", Kind: authmodel.KIND_OAUTH, AccessToken: "xai-oauth-token"},
			headers:    http.Header{"x-request-id": {"request-fallback"}},
			assert: func(t *testing.T, header http.Header) {
				assert.Equal(t, "request-fallback", header.Get("x-grok-req-id"))
				assert.Equal(t, "request-fallback", header.Get("x-grok-conv-id"))
				assert.Equal(t, "request-fallback", header.Get("x-grok-session-id"))
				assert.Equal(t, CLIENT_IDENTIFIER, header.Get("x-grok-agent-id"))
				assert.Empty(t, header.Get("x-grok-turn-idx"))
				assert.Empty(t, header.Get("x-grok-deployment-id"))
				assert.Empty(t, header.Get("x-grok-user-id"))
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/v1/responses", r.URL.Path)
				assert.Equal(t, "Bearer xai-oauth-token", r.Header.Get("Authorization"))
				assert.Equal(t, sdkgrok.TokenAuthValue, r.Header.Get(sdkgrok.TokenAuthHeader))
				assert.Equal(t, sdkgrok.AuthenticateResponseValue, r.Header.Get(sdkgrok.AuthenticateResponseHeader))
				assert.Equal(t, sdkgrok.DefaultClientMode, r.Header.Get("x-grok-client-mode"))
				assert.Equal(t, sdkgrok.ClientVersion, r.Header.Get("x-grok-client-version"))
				assert.Equal(t, CLIENT_IDENTIFIER, r.Header.Get("x-grok-client-identifier"))
				assert.Equal(t, "grok-4.5", r.Header.Get("x-grok-model-override"))
				assert.Equal(t, expectedXAIGrokUserAgent(), r.Header.Get("User-Agent"))
				tc.assert(t, r.Header)

				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("x-grok-context-window", "131072")
				w.Header().Set("x-grok-max-completion-tokens", "32768")
				w.Header().Set("x-models-etag", `"models-v1"`)
				w.Header().Set("x-should-retry", "false")
				_, _ = w.Write([]byte(`{}`))
			}))
			defer server.Close()

			profile := defaultProfile(t, "xai-grok-oauth")
			profile.BaseURL = server.URL + "/v1"
			client, err := NewClient(server.Client(), timeoutConfig())
			require.NoError(t, err)
			response, err := client.Do(context.Background(), profile, tc.credential, model.RequestEnvelope{
				TargetFormat: model.FORMAT_OPENAI_RESPONSES,
				Model:        "grok-4.5",
				Headers:      tc.headers,
				Body:         []byte(`{"model":"grok-4.5","input":"hi"}`),
			})
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
		})
	}
}

func TestClientDoOmitsEmptyCodexAccountID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("ChatGPT-Account-ID"))
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	profile := defaultProfile(t, "openai-codex-oauth")
	profile.BaseURL = server.URL
	client, err := NewClient(server.Client(), timeoutConfig())
	require.NoError(t, err)

	resp, err := client.Do(context.Background(), profile, &authmodel.Credential{
		Provider: "openai", Kind: authmodel.KIND_OAUTH, AccessToken: "token",
	}, model.RequestEnvelope{TargetFormat: model.FORMAT_OPENAI_RESPONSES, Stream: true, Body: []byte(`{}`)})
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
}

func TestClientDoUsesRequestTimeoutAndCancelsOnBodyClose(t *testing.T) {
	tests := []struct {
		name        string
		stream      bool
		wantTimeout time.Duration
	}{
		{name: "non-stream", wantTimeout: 2 * time.Second},
		{name: "stream", stream: true, wantTimeout: 5 * time.Second},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var captured context.Context
			transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				captured = req.Context()
				deadline, ok := captured.Deadline()
				require.True(t, ok)
				remaining := time.Until(deadline)
				assert.Greater(t, remaining, tc.wantTimeout-500*time.Millisecond)
				assert.LessOrEqual(t, remaining, tc.wantTimeout)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{}`)),
					Request:    req,
				}, nil
			})
			injected := &http.Client{Transport: transport, Timeout: time.Nanosecond}
			client, err := NewClient(injected, timeoutConfig())
			require.NoError(t, err)
			profile := defaultProfile(t, "xai")

			resp, err := client.Do(context.Background(), profile, &authmodel.Credential{
				Provider: "xai", Kind: authmodel.KIND_API_KEY, APIKey: "secret",
			}, model.RequestEnvelope{TargetFormat: model.FORMAT_OPENAI_RESPONSES, Stream: tc.stream, Body: []byte(`{}`)})
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			select {
			case <-captured.Done():
			case <-time.After(time.Second):
				t.Fatal("request context was not canceled when response body closed")
			}
		})
	}
}

func TestClientDoPropagatesCallerCancellation(t *testing.T) {
	started := make(chan struct{})
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		close(started)
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	client, err := NewClient(&http.Client{Transport: transport}, timeoutConfig())
	require.NoError(t, err)
	profile := defaultProfile(t, "xai")
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := client.Do(ctx, profile, &authmodel.Credential{
			Provider: "xai", Kind: authmodel.KIND_API_KEY, APIKey: "secret",
		}, model.RequestEnvelope{TargetFormat: model.FORMAT_OPENAI_RESPONSES, Body: []byte(`{}`)})
		result <- err
	}()
	<-started
	cancel()
	select {
	case err := <-result:
		var proxyErr *model.ProxyError
		require.ErrorAs(t, err, &proxyErr)
		assert.Equal(t, model.ERROR_UPSTREAM, proxyErr.Kind)
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("upstream request did not observe caller cancellation")
	}
}

func TestClientDoMapsTransportFailures(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		wantKind model.ErrorKind
		status   int
	}{
		{name: "deadline", err: context.DeadlineExceeded, wantKind: model.ERROR_TIMEOUT, status: http.StatusGatewayTimeout},
		{name: "network timeout", err: timeoutError{}, wantKind: model.ERROR_TIMEOUT, status: http.StatusGatewayTimeout},
		{name: "generic upstream", err: errors.New("dial refused"), wantKind: model.ERROR_UPSTREAM, status: http.StatusBadGateway},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client, err := NewClient(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, tc.err
			})}, timeoutConfig())
			require.NoError(t, err)
			_, err = client.Do(context.Background(), defaultProfile(t, "xai"), &authmodel.Credential{
				Provider: "xai", Kind: authmodel.KIND_API_KEY, APIKey: "secret",
			}, model.RequestEnvelope{TargetFormat: model.FORMAT_OPENAI_RESPONSES, Body: []byte(`{}`)})
			var proxyErr *model.ProxyError
			require.ErrorAs(t, err, &proxyErr)
			assert.Equal(t, tc.wantKind, proxyErr.Kind)
			assert.Equal(t, tc.status, proxyErr.StatusCode())
		})
	}
}

func TestClientCountTokensUsesNativeEndpointAndTimeout(t *testing.T) {
	var capturedContext context.Context
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		capturedContext = req.Context()
		assert.Equal(t, "/v1/messages/count_tokens", req.URL.Path)
		assert.Equal(t, "anthropic-key", req.Header.Get("x-api-key"))
		assert.Equal(t, sdkanthropic.APIVersion, req.Header.Get("anthropic-version"))
		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		assert.JSONEq(t, `{"model":"claude-3-5-sonnet-latest","messages":[]}`, string(body))
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"input_tokens":7}`)),
			Request:    req,
		}, nil
	})
	client, err := NewClient(&http.Client{Transport: transport}, timeoutConfig())
	require.NoError(t, err)
	profile := defaultProfile(t, "anthropic")
	profile.BaseURL = "https://api.example.com"

	resp, err := client.CountTokens(context.Background(), profile, &authmodel.Credential{
		Provider: "anthropic", Kind: authmodel.KIND_API_KEY, APIKey: "anthropic-key",
	}, model.RequestEnvelope{TargetFormat: model.FORMAT_ANTHROPIC_MESSAGES, Body: []byte(`{"model":"claude-3-5-sonnet-latest","messages":[]}`)})
	require.NoError(t, err)
	deadline, ok := capturedContext.Deadline()
	require.True(t, ok)
	remaining := time.Until(deadline)
	assert.Greater(t, remaining, 1500*time.Millisecond)
	assert.LessOrEqual(t, remaining, 2*time.Second)
	require.NoError(t, resp.Body.Close())
}

func TestClientCountTokensRejectsUnsupportedProfile(t *testing.T) {
	client, err := NewClient(http.DefaultClient, timeoutConfig())
	require.NoError(t, err)

	_, err = client.CountTokens(context.Background(), defaultProfile(t, "xai"), &authmodel.Credential{
		Provider: "xai", Kind: authmodel.KIND_API_KEY, APIKey: "secret",
	}, model.RequestEnvelope{TargetFormat: model.FORMAT_OPENAI_RESPONSES, Body: []byte(`{}`)})
	var proxyErr *model.ProxyError
	require.ErrorAs(t, err, &proxyErr)
	assert.Equal(t, model.ERROR_UNSUPPORTED_FEATURE, proxyErr.Kind)
	assert.Equal(t, http.StatusNotImplemented, proxyErr.StatusCode())
}

func testXAIProfile(baseURL string) Profile {
	catalog, err := DefaultCatalog()
	if err != nil {
		panic(err)
	}
	profile, ok := catalog.Lookup("xai")
	if !ok {
		panic("default xAI profile missing")
	}
	profile.BaseURL = baseURL
	return profile
}

func timeoutConfig() pxconfig.TimeoutConfig {
	return pxconfig.TimeoutConfig{
		MessagesMs: 2000, StreamMessagesMs: 5000, CountTokensMs: 2000,
	}
}

func defaultProfile(t *testing.T, id string) Profile {
	t.Helper()
	catalog, err := DefaultCatalog()
	require.NoError(t, err)
	profile, ok := catalog.Lookup(id)
	require.True(t, ok)
	return profile
}

func commaSeparatedValues(values []string) []string {
	var result []string
	for _, value := range values {
		for _, item := range strings.Split(value, ",") {
			item = strings.TrimSpace(item)
			if item != "" && !containsString(result, item) {
				result = append(result, item)
			}
		}
	}
	return result
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func expectedCodexUserAgent() string {
	platform := "linux"
	switch runtime.GOOS {
	case "darwin":
		platform = "macos"
	case "windows":
		platform = "windows"
	}
	architecture := "x86_64"
	if runtime.GOARCH == "arm64" {
		architecture = "arm64"
	}
	return fmt.Sprintf("%s/%s (%s; %s)", sdkcodex.CodexOriginator, sdkcodex.CodexVersion, platform, architecture)
}

func expectedXAIGrokUserAgent() string {
	platform := "linux"
	switch runtime.GOOS {
	case "darwin":
		platform = "macos"
	case "windows":
		platform = "windows"
	}
	architecture := "x86_64"
	if runtime.GOARCH == "arm64" {
		architecture = "arm64"
	}
	return fmt.Sprintf("%s/%s (%s; %s)", CLIENT_IDENTIFIER, sdkgrok.ClientVersion, platform, architecture)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "transport timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }
