---
name: proxy
description: Use when calling an LLM, embedding, decision or image API through the local proxy on port 8317, pointing an SDK or CLI (Claude Code, Codex, OpenAI or Anthropic SDK) at it, or debugging its 401, 403, 429, 503, unknown_model or credential_unavailable responses. Not for drawing a picture on request (use imagine or img). Triggers on "proxy api", "PROXY_API_KEY", "127.0.0.1:8317", "call the proxy", "/v1/messages", "/v1/chat/completions", "/v1/embeddings", "/v1/decisions", "透過 proxy 呼叫", "proxy token", "接 proxy".
---

# Proxy API

One local HTTP server speaks the Anthropic Messages, OpenAI Chat Completions and OpenAI Responses formats, and routes each request to a provider by its `model` name. Any of the three formats works with any chat model.

## Access

```bash
PROXY_URL="${PROXY_URL:-http://127.0.0.1:8317}"
PROXY_API_KEY="${PROXY_API_KEY:-xyz}"

curl -sS "$PROXY_URL/health"    # no key needed; lists embedding and decision backends
curl -sS "$PROXY_URL/v1/models" -H "Authorization: Bearer $PROXY_API_KEY" | jq -r '.data[].id'
```

- The token is `xyz` unless `PROXY_API_KEY` is set. Every `/v1/*` call needs it, as `Authorization: Bearer` or `x-api-key`.
- This token only opens the proxy. Provider keys live on the server; never send one from the client.
- The limit is 60 requests per minute per IP.

## Chat

```bash
curl -sS "$PROXY_URL/v1/chat/completions" \
  -H "Authorization: Bearer $PROXY_API_KEY" -H 'Content-Type: application/json' \
  -d '{"model":"gemini-3.5-flash-lite","messages":[{"role":"user","content":"Hello"}]}'
```

Add `"stream": true` for SSE (and `curl -N`). `/v1/messages` takes the Anthropic body and also needs `max_tokens`; `/v1/responses` takes `input` instead of `messages`.

| Model name | Provider |
| --- | --- |
| `claude-*` | anthropic |
| `gpt-*`, `o1-*`, `o3-*` | openai |
| `grok-*` | xai |
| `gemini-*`, `gemma-*` | google |
| `MiniMax-*` | minimax |
| `<provider>/<model>`, e.g. `openai/gpt-5.5` | the named provider |

A model in `/v1/models` can still fail: the list does not prove that the server holds a credential for that provider. Send one short request before building on a model.

## SDKs and CLIs

| Client | Base URL | Key |
| --- | --- | --- |
| Anthropic SDK, Claude Code | `ANTHROPIC_BASE_URL=http://127.0.0.1:8317` (no `/v1`) | `ANTHROPIC_API_KEY=xyz` |
| OpenAI SDK | `OPENAI_BASE_URL=http://127.0.0.1:8317/v1` | `OPENAI_API_KEY=xyz` |

## Other endpoints

All are `POST` with the same key.

| Path | Body |
| --- | --- |
| `/v1/embeddings` | `{"model":"bge-m3","input":[{"type":"text","text":"hello"}]}`; `input` is an array of objects, not strings |
| `/v1/embeddings/upload` | multipart: `model=personvit`, one `files=@x.jpg` per image |
| `/v1/decisions` | see below |
| `/v1/images/generations` | `model`, `prompt`, and `"response_format":"b64_json"` to save the file |
| `/v1/images/edits` | multipart: `model`, `prompt`, `image=@x.png` |
| `/v1/messages/count_tokens` | Anthropic Messages body; returns 501 where the provider has no token counting, such as google |

Embedding models: `bge-m3` (text, local), `personvit` (cropped person image, local), `gemini-embedding-2` (text and image, cloud).

A decision answers typed questions with a probability instead of text. `laya` is local and text only; `gemini-decision-2` is cloud and also takes images.

```bash
curl -sS "$PROXY_URL/v1/decisions" \
  -H "Authorization: Bearer $PROXY_API_KEY" -H 'Content-Type: application/json' -d '{
  "model": "laya",
  "input": "The mug arrived cracked.",
  "questions": {
    "damaged": {"type": "noul", "instructions": "Did the item arrive damaged?"},
    "queue": {"type": "choice", "instructions": "Which queue?",
              "criteria": {"billing": "Payment questions", "replacements": "Damaged items"}},
    "severity": {"type": "score", "instructions": "How severe?", "criteria": ["none", "minor", "total loss"]}
  }
}'
```

## Errors

| Response | Meaning | Action |
| --- | --- | --- |
| connection refused | the server is down | ask the user to start it: `proxy --port 8317` |
| 401 `Missing API key` | no key header | add the header |
| 403 `Invalid API key` | this server uses another key | ask the user for `PROXY_API_KEY` |
| 400 `unknown_model` | the name matches no provider | use a name from the routing table |
| 503 `credential_unavailable` | the server has no login for that provider | use another provider, or ask the user to run `auth login --provider <name>`. Google uses an API key: `auth login --provider google` stores `GOOGLE_API_KEY` or `GEMINI_API_KEY`; the variable alone does not enable chat |
| 503 `MODEL_NOT_READY` | a local model is loading | wait for `Retry-After`, then retry |
| 429 `Too many requests` | the proxy's own limit | wait one minute |
| 429 `upstream_error` | the provider's quota is used up | use another provider |
