# CLI 與 API 參考 (CLI & API Reference)

由 `README.md` 原文下放。

## 使用方式 (Usage)

`啟動伺服器 (Startup):`

```bash
go run ./...                          # 預設綁 :8317
go run ./... -- --port 9000           # 自訂埠
```

或透過 pm2 (見 `ecosystem.config.js`，namespace `Service`)：

```bash
pm2 start ecosystem.config.js
```

`模型選項 (Model Options):`

列出目前 proxy 內建的 Codex 模型，以及 Grok image-generation 可用的模型：

```bash
proxy options
# `proxy models` 亦可使用
```

Codex 會先列出 `gpt-5`、`gpt-5-mini`、`gpt-5.6-sol`、`gpt-5.6-terra`、`gpt-5.6-luna`；接著列出 OpenAI 的 `gpt-image-2` 與目前圖片 MCP 的 `grok-imagine-image-quality`。

`公共 API 端點 (Public Endpoints):`

| Path                          | Method | 用途                                                |
| ----------------------------- | ------ | --------------------------------------------------- |
| `/health`                     | GET    | 自訂 health，`backends` 列出 embedding 與 decision 模型狀態 |
| `/healthz` / `/ping`          | GET    | gosdk 提供的運維端點                                |
| `/v1/models`                  | GET    | 列出 dispatcher 中所有 provider 的 catalog          |
| `/v1/chat/completions`        | POST   | OpenAI Chat Completions 介面 (代理至各家上游)        |
| `/v1/responses`               | POST   | OpenAI Responses 介面 (代理至各家上游)               |
| `/v1/messages`                | POST   | Anthropic Messages 介面                              |
| `/v1/messages/count_tokens`   | POST   | Anthropic 原生 token count 代理 (若 provider 支援)   |
| `/v1/images/generations`      | POST   | OpenAI `gpt-image-*` / xAI Imagine 圖片生成；JSON pass-through |
| `/v1/images/edits`            | POST   | OpenAI `gpt-image-*` / `dall-e-*` personal image outfit/hair edit；multipart pass-through |
| `/v1/decisions`               | POST   | 是非 / 多選一 / 分級判斷並附機率，見下方 Decision     |
| `/v1/embeddings`              | POST   | 文字 / 圖片 / 圖文混合轉向量，見下方 Embedding        |
| `/v1/embeddings/upload`       | POST   | multipart 圖片批次轉向量                              |
| `/v1/realtime?model=...`      | GET    | OpenAI Realtime WebSocket event/audio tunnel          |
| `/v1/realtime/calls`          | POST   | WebRTC unified-interface SDP/session 建立             |
| `/v1/realtime/client_secrets` | POST   | 建立瀏覽器/行動端使用的短效 Realtime credential      |
| `/admin/accounts`             | GET    | 預留 — `notImplemented`                             |
| `/admin/stats`                | GET    | 預留 — `notImplemented`                             |
| `/admin/reload`               | POST   | 預留 — `notImplemented`                             |

`向量嵌入 (Embedding):`

| Model                | 執行位置        | 輸入                  | 維度                   | 前置條件                                                       |
| -------------------- | --------------- | --------------------- | ---------------------- | -------------------------------------------------------------- |
| `bge-m3`             | 本機 Ollama     | `text`                | 固定 1024              | `ollama serve` 執行中，且已 `ollama pull bge-m3`               |
| `personvit`          | 本機 sidecar    | `image` (已裁好的單人) | 固定 384               | `embeddings.personvit_command` 指向 surf_eye 的 `reid_embed.py` |
| `gemini-embedding-2` | Gemini API      | `text` `image` `parts` | 128-3072，預設 3072    | proxy 程序讀得到 `GEMINI_API_KEY`                              |

```bash
curl http://localhost:8317/v1/embeddings -H "x-api-key: $PROXY_API_KEY" -H 'Content-Type: application/json' \
  -d '{"model":"gemini-embedding-2","input":[{"type":"text","text":"air reverse"}],"options":{"dimensions":768}}'

curl http://localhost:8317/v1/embeddings/upload -H "x-api-key: $PROXY_API_KEY" \
  -F model=personvit -F files=@crop_01.jpg -F files=@crop_02.jpg
```

- `personvit` 在第一個請求才載入：載入期間回 503 `MODEL_NOT_READY` 與 `Retry-After`，之後常駐。
- `return_sparse` 目前一律回 400 `UNSUPPORTED_OPTION`：Ollama 只提供 dense 向量。
- 超過 8,192 tokens 的文字回 400，不會靜默截斷。
- `normalize: false` 回傳模型原始輸出；Ollama 與 PersonViT sidecar 本來就輸出單位向量，結果相同。
- 圖片接受 JPEG / PNG / WebP，單張上限 20 MB；不套用 EXIF 旋轉。
- PersonViT 官方權重不要商用。

`決策 (Decision):`

| Model               | 執行位置   | 輸入           | 前置條件                                                          |
| ------------------- | ---------- | -------------- | ----------------------------------------------------------------- |
| `laya`              | 本機 laya  | `text`         | laya 執行中；預設 `http://localhost:8503`，以 `LAYA_BASE_URL` 改位址 |
| `laya-<checkpoint>` | 本機 laya  | `text`         | 指定 `english` / `multilingual` / `fin`；`fin` 不可商用            |
| `gemini-decision-2` | Gemini API | `text` `image` | proxy 程序讀得到 `GEMINI_API_KEY`                                 |

```bash
curl http://localhost:8317/v1/decisions -H "x-api-key: $PROXY_API_KEY" -H 'Content-Type: application/json' -d '{
  "model": "laya",
  "input": "The blue mug I ordered arrived cracked.",
  "questions": {
    "damaged": {"type": "noul", "instructions": "Did the item arrive damaged?"},
    "queue": {"type": "choice", "instructions": "Which queue?",
              "criteria": {"billing": "Payment questions", "replacements": "Damaged items", "other": "Anything else"}},
    "severity": {"type": "score", "instructions": "How severe?", "criteria": ["none", "minor", "total loss"]}
  }
}'
```

- `criteria`：`choice` 是 `{選項: 何時選它}` (2-255 個)，`score` 是由低到高的陣列 (2-10 級)，`noul` 可省略或給 `{"true": "...", "false": "..."}`。
- `input` 含圖片時用 parts：`[{"type":"text","text":"..."},{"type":"image","data":"<base64>"}]`，圖片也可給 `url`。
- `confidence` 是所回報答案的機率。兩個模型的門檻要分開量，不能共用同一個數字。
- `laya` 不會自動改用 Gemini：內容是否能送到雲端由呼叫端決定。
- `laya` 收到約 8,192 tokens 以上的輸入會改載較慢的模型，首次可能超過一分鐘；長文件改用 `gemini-decision-2`。

`路由規範 (Routing Examples):`

```text
claude-3-5-sonnet-20240620                → anthropic
gpt-4o / o1-preview                      → openai (api_key) / openai-codex-oauth (oauth)
grok-2 / grok-2-mini                     → xai
gemini-1.5-pro                           → google
MiniMax-Text-01 / minimax-M2             → minimax
openai/gpt-4o                            → openai (強制走 openai family)
xai-responses/grok-4.5                    → xai (強制走 Responses)
xai-chat/grok-4.5                         → xai (強制走 Chat Completions)
xai-messages/grok-4.5                     → xai (強制走 Messages)
```

`xAI Grok OAuth inference contract`:

| Credential | Profile | Base URL | 支援的上游協定 |
| ---------- | ------- | -------- | -------------- |
| `xai` API key | `xai` | `https://api.x.ai` | Responses、Chat Completions |
| `xai` OAuth | `xai-grok-oauth` | `https://cli-chat-proxy.grok.com/v1` | Responses、Chat Completions、Messages |

- OAuth Responses endpoint：`/responses`；缺少 `store` 時補 `false`，並確保 `include` 含 `reasoning.encrypted_content`。
- Anthropic Messages 與 Responses 之間的 reasoning history 保留原始順序與 `id` / `summary` / `content` / `encrypted_content` / `status`；opaque metadata 透過 v2 `thinking.signature`（串流為 `signature_delta`）交給 Claude Code 往返，並相容既有 v1 signature decode，避免 tool loop 第二輪遺失 Grok reasoning state。
- OAuth Chat endpoint：`/chat/completions`；串流時補 `stream_options.include_usage=true`。
- OAuth Messages endpoint：`/messages`；`max_tokens` 缺少或為 `0` 時補 `128000`。
- OAuth request 固定注入 `X-XAI-Token-Auth: xai-grok-cli`、`x-authenticateresponse: authenticate-response`、`x-grok-client-*` 與 request metadata；`x-grok-model-override` 由實際 routed model 產生，不能由 downstream spoof。
- OAuth response 的 `x-grok-context-window`、`x-grok-max-completion-tokens`、`x-models-etag`、`x-should-retry` 會在成功與錯誤回應中安全轉送。
- xAI 登入、token refresh 與持久化仍由 `github.com/bizshuk/auth` 的 `xai_oauth` device flow 負責；本專案實作的是三種 inference wire protocol，不代理 Grok Conversations / Workspaces 產品 API。

`Image generation provider contract`:

- downstream 呼叫 `POST /v1/images/generations`；必要欄位為 `model` 與 `prompt`，其餘欄位原樣轉送。
- `gpt-image-*` 與 `dall-e-*` model 使用 `openai` API-key credential，直接呼叫 `https://api.openai.com/v1/images/generations`。
- xAI model 使用 `xai` API-key 或 OAuth credential，直接呼叫 `https://api.x.ai/v1/images/generations`；OAuth 使用既有 resolver 換發後的 access token 作 Bearer。
- OpenAI OAuth credential 會解析成 Codex profile；Codex profile 不提供圖片 endpoint，因此不會把 Codex OAuth token 當作 OpenAI API key 使用。
- Imagine OAuth request 不帶 inference-only 的 `X-XAI-Token-Auth`、`x-authenticateresponse` 或 `x-grok-model-override`。
- upstream status、safe headers 與 JSON body 原樣回傳；若 client 要儲存圖片，應送 `response_format: "b64_json"` 並由 client-side MCP tool 解碼。
- timeout 對齊 Grok Build：總請求 `300s`、response-header wait `240s`。

`Image Edit provider contract`:

- downstream 呼叫 `POST /v1/images/edits`；必要 multipart fields 為 `model`、`prompt` 與非空 `image`，其餘 fields 原樣轉送。
- `gpt-image-*` 與 `dall-e-*` model 使用 `openai` API-key credential，直接呼叫 `https://api.openai.com/v1/images/edits`；proxy 不把 image bytes 或 prompt 寫入一般 routing log。
- OpenAI OAuth/Codex credential 不提供 Image Edit capability；必須由 server-side `OPENAI_API_KEY` 或 stored OpenAI API-key credential 提供上游 Bearer。
- upstream status、safe headers 與 JSON body 原樣回傳；success response 預期為 OpenAI `data[].b64_json`。

### Codex / Claude Code 圖片生成 Plugin

Plugin 只負責啟動 `stdio MCP` server；`proxy` binary 與 HTTP proxy server 是兩個獨立程序。先安裝 binary，並另行啟動 HTTP proxy：

```bash
go install .
proxy --port 8317
```

`Codex` 安裝：

```bash
export PROXY_IMAGE_BASE_URL="http://127.0.0.1"
export PROXY_IMAGE_PORT="8317"
export PROXY_IMAGE_API_KEY="sk-..."
export PROXY_IMAGE_MODEL="grok-imagine-image-quality"
export PROXY_IMAGE_OUTPUT_DIR="images"

codex plugin marketplace add .
codex plugin add proxy-imagegen@proxy-local
```

`Codex` plugin 透過 `env_vars` 從啟動 Codex 的環境轉送設定；變更後需開新 session。`PROXY_IMAGE_API_KEY` 必填，也可改用既有的 `PROXY_API_KEY`。

`Claude Code` 安裝：

```bash
export PROXY_IMAGE_API_KEY="sk-..."

claude plugin marketplace add .
claude plugin install proxy-imagegen@proxy-local \
  --config base_url=http://127.0.0.1 \
  --config port=8317 \
  --config api_key="$PROXY_IMAGE_API_KEY" \
  --config model=grok-imagine-image-quality
```

安裝後可直接要求 agent 生成圖片，或呼叫 `/imagine <prompt>`。`generate_image` 會回傳 inline MCP image content，並預設把檔案寫到目前專案的 `images/`。

| 設定 | 預設值 | 說明 |
| --- | --- | --- |
| `PROXY_IMAGE_BASE_URL` / `base_url` | `http://127.0.0.1` | Proxy scheme 與 host，不含 port |
| `PROXY_IMAGE_PORT` / `port` | `8317` | Proxy HTTP port |
| `PROXY_IMAGE_API_KEY` / `api_key` | 無 | Proxy 接受的 Bearer key，必填 |
| `PROXY_IMAGE_MODEL` / `model` | `grok-imagine-image-quality` | 工具未指定 `model` 時使用 |
| `PROXY_IMAGE_OUTPUT_DIR` | `images` | Codex 可覆寫；相對路徑必須留在專案內 |

若要使用 OpenAI `gpt-image-2`，在 proxy 執行環境提供 `OPENAI_API_KEY`，並把 `PROXY_IMAGE_MODEL` / plugin `model` 設為 `gpt-image-2`；MCP 連回 proxy 的 `PROXY_IMAGE_API_KEY` 仍是另一組 proxy access key。

`HTTP client 設定範例 (Client Config):`

```bash
# Claude Code (.env or settings.local.json)
ANTHROPIC_BASE_URL=http://localhost:8317
ANTHROPIC_API_KEY=sk-...

# Codex CLI
OPENAI_BASE_URL=http://localhost:8317/v1
OPENAI_API_KEY=sk-...

# Server-side Realtime WebSocket
websocat -H='Authorization: Bearer sk-...' \
  'ws://localhost:8317/v1/realtime?model=gpt-realtime-2.1'
```

`瀏覽器 Realtime WebRTC sample:`

```bash
python3 -m http.server 8080 --directory scripts
open http://localhost:8080/realtime-webrtc.html
```

頁面會把 SDP 與 session config 送到 proxy 的 `/v1/realtime/calls`；麥克風與模型音訊走 WebRTC media track，Realtime events 走 `oai-events` data channel。瀏覽器欄位只應填 proxy API key，不得填 OpenAI upstream key。

`結構化日誌 (Structured Logs):`

- `proxy request routed` / `proxy request completed` / `proxy count_tokens routed`
- `proxy transform warning` / `proxy transform semantic loss`
- `proxy codex request payload` (Debug 級，脫敏)
- `proxy upstream error response` / `proxy upstream stream error`
- `proxy realtime session routed` / `proxy realtime session completed` / `proxy realtime upstream failed`

`Metrics (OTel):`

- `agentsdk.proxy.transform.warnings` (counter, labels: provider / source_format / target_format)
- `agentsdk.proxy.transform.losses` (counter, labels: provider / source_format / target_format)
