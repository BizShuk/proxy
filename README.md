# proxy — 通用 LLM 協定轉譯代理 (Generic LLM Protocol Translation Proxy)

`proxy` 是一個通用的 LLM API 轉譯代理伺服器。它在客戶端 CLI (例如 Claude Code、Codex CLI) 與上游 LLM 提供者 (Anthropic、OpenAI、xAI、Google Gemini、MiniMax、Codex OAuth、Antigravity、Ollama) 之間居中：接收一種協定格式 (Anthropic Messages / OpenAI Chat Completions / OpenAI Responses)、依模型名稱路由到對應上游、把請求翻譯成上游原生協定 (含必要的 header/auth 規範化)、回程再翻譯回客戶端期待的格式 (含 SSE 串流)。

它同時具備`多帳號 OAuth 登入狀態的代理轉發`能力：`auth login --provider X` 寫入的憑證由 `proxy` 在每次請求時讀取、過期自動換發，並依 credentials 自動選擇 api-key 或 OAuth 模式。xAI API key 的 inference 維持走公開 `api.x.ai`；xAI OAuth inference 則依 [`xai-org/grok-build`](https://github.com/xai-org/grok-build/tree/b41c75a578f98bddbd326ab02cd53618451d97ee) contract 走 `cli-chat-proxy.grok.com`，支援 Responses、Chat Completions、Messages 三種上游協定。圖片生成可依 model 選擇 OpenAI Image API、MiniMax H3 或 xAI Imagine；OpenAI-compatible Image Edit 則由 `/v1/images/edits` 轉送 multipart personal image 與 styling prompt。內附的 [`proxy-imagegen` plugin](plugins/proxy-imagegen) 會把圖片 API 暴露成 `MCP` 工具，供 Codex 與 Claude Code 直接產圖、顯示圖片並取得專案內的檔案路徑。

---

## 業務領域 (Business Domains)

### 1. 協定轉譯 (Protocol Translation)

在 Anthropic Messages、OpenAI Chat Completions、OpenAI Responses 三種 LLM 線上格式之間做雙向轉譯，涵蓋非串流 JSON 與 SSE 串流。

`領域流程 (Domain Flow):`

1. `Handler.Handle(format)` 從 `transform.Registry.Lookup(format, targetFormat)` 取得對應的 `Pair`
2. 請求方向：`Pair.Request(ctx, RequestEnvelope)` 解碼來源 JSON、轉換欄位、編碼目標 JSON
3. 回應方向：`Pair.Response(ctx, ResponseEnvelope)` 解碼目標 JSON、轉換欄位、編碼來源 JSON
4. 串流方向：`Pair.NewStream(exchange)` 產生 `StreamTransform`，每個上游 SSE frame 進 `Push`、出一組來源格式 frame；`Close` 收尾
5. 當 client 要求非串流但上游只能串流 (例如 Codex OAuth) 時，啟動 `handleBridge`：用 `StreamCollector` 把整段串流摺成 JSON 回應

`核心實體 (Key Entities):` `Pair`, `RequestEnvelope`, `ResponseEnvelope`, `StreamTransform`, `StreamCollector`, `SSEFrame`, `Warning`, `SemanticLoss`

`相關處理器 (Related Handlers):` `svc/transform/registry.go`, `svc/transform/default.go`, `svc/transform/identity.go`, `svc/transform/response.go`, `svc/transform/collector.go`, `svc/transform/*_request.go`, `svc/transform/*_stream.go`

---

### 2. 模型路由 (Model Routing)

依客戶端送出的模型名稱，決定該請求要送給哪一家上游 provider family (anthropic / openai / xai / google / minimax) 以及要強制使用哪一種目標格式。

`領域流程 (Domain Flow):`

1. `Router.Resolve(format, modelName)` 檢查模型字串
2. 若第一個 `/` 前是已知 `qualifier` (`provider/model` 或 `provider-<format>/model`)，剝離前綴並 trim 為 `routed_model`；`/` 前不是已知 qualifier 時，整個名稱 (例如 `z-uo/qwen2.5vl_tools:7b`) 落入下一步比對；`*-responses`、`*-chat`、`*-messages` 分別強制 target = `FORMAT_OPENAI_RESPONSES`、`FORMAT_OPENAI_CHAT`、`FORMAT_ANTHROPIC_MESSAGES`
3. 否則以完整名稱依序比對 `ExactModels`、再比對 `Prefixes`，必須恰好命中一家，否則視為 `unknown_model`
4. 結果傳給 `Catalog.ResolveProfile` 解析成具體 `Profile` (含 endpoint、auth scheme、header allowlist、normalizer)

`核心實體 (Key Entities):` `route.Profile`, `Route`, `Router`, `Profile`, `Catalog`

`相關處理器 (Related Handlers):` `svc/route/router.go`, `svc/route/profile.go`, `svc/upstream/profile.go` (`ResolveProfile` / `NewRouter` / `DefaultCatalog`)

---

### 3. 憑證解析 (Credential Resolution)

從檔案儲存或環境變數挑選 provider family 對應的憑證，OAuth 過期時自動換發，並把憑證映射為 live `core.Provider` 物件供 dispatcher 使用。

`領域流程 (Domain Flow):`

1. `CredentialResolver.Resolve(ctx, family)` 委託 `auth/svc.Resolver`：優先從 `cfg.AuthDir` (`utils.NewFileStore`) 讀取，否則走 env fallback (`svc.EnvLookup`)
2. OAuth 模式下 `provider.For(cred).Refresh()` 在過期或即將過期時換發新 token 並 `Save` 回磁碟
3. dispatcher 端：`BuildProvider(cred)` 依 `cred.Kind` 分流到 `buildAPIKeyProvider` 或 `buildOAuthProvider`，把通用 `authmodel.Credential` 映射為該 provider 的 `WithAPIKey` 或 `NewWithOAuth` 構造參數；auth storage 的 `xai` family 會映射為 Agents SDK 的 `grok` provider
4. 結果是一個 `core.Provider` 實例，登錄到 `Dispatcher` 供後續請求使用

`核心實體 (Key Entities):` `authmodel.Credential`, `authmodel.Kind` (api_key / oauth), `CredentialResolver`, `core.Provider`, `auth/svc.Resolver`

`相關處理器 (Related Handlers):` `svc/upstream/credential.go`, `svc/upstream/dispatcher_oauth.go` (`BuildProvider`, `NewDispatcherWithAuth`, `NewDispatcherWithAuthAndEnv`), `handlers/server.go` (FileStore 組裝)

---

### 4. 上游調度 (Upstream Provider Dispatch)

封裝每一家上游 provider 的「連線目標 + 認證形式 + 請求規範化」，並管理運行期 `core.Provider` 物件集合。

`領域流程 (Domain Flow):`

1. 啟動時 `DefaultCatalog()` 載入 7 個 `Profile` (anthropic / minimax / openai-api / openai-codex-oauth / xai / xai-grok-oauth / google)，每個含 endpoint map、auth scheme、header allowlist、`AdvertisedModels`、選填的 `NormalizeRequest`；`openai-api`、`minimax`、`xai` 與 `xai-grok-oauth` 另宣告圖片 endpoint，其中 `openai-api` 同時宣告 Image Edit endpoint
2. `Client.do(...)` 依 profile + credential 構造 HTTP request、套用 allowlist 過濾 header、注入 `x-api-key` / `Authorization`、必要時加 `anthropic-version` / Codex headers / Grok OAuth headers；`Client.GenerateImage(...)` 與 `Client.EditImage(...)` 分別依 image profile 把 JSON 或 multipart bearer request 送到 OpenAI Image API、MiniMax H3 或 xAI Imagine
3. `Profile.NormalizeRequest(envelope)` 在轉譯完成後執行：例如 `normalizeCodexRequest` 把 `instructions` 從 system/developer 訊息裡 lift 出來、刪除 `max_output_tokens`、強制 `stream: true`；API-key `normalizeXAIRequest` 拒絕非 function 類型 tool；OAuth `normalizeXAIGrokOAuthRequest` 則保留 `x_search` 等 xAI raw tools，並依協定補齊 Grok defaults
4. `Dispatcher.Lookup(family)` 提供 `/v1/models` 端點的 `AdvertisedModels` 來源

`核心實體 (Key Entities):` `Profile`, `Catalog`, `Dispatcher`, `NormalizeRequest`, `NormalizedRequest`

`相關處理器 (Related Handlers):` `svc/upstream/profile.go`, `svc/upstream/dispatcher.go`, `svc/upstream/dispatcher_default.go`, `svc/upstream/client.go`

---

### 5. HTTP 公開介面與中介層 (HTTP Surface & Middleware)

把代理伺服器的 HTTP 表面組裝起來：路由表、認證、CORS、rate limit、metrics，以及 OpenAI Realtime 長連線入口。

`領域流程 (Domain Flow):`

1. `Server.New(cfg)` 透過 `gin.New()` 構造 engine，依序掛 `Recovery` → `mw.CorrelationID()` → `mw.Helmet()` → `corsLocalhost()`
2. 從 `cfg.APIKeySet()` 構造 `requireAPIKey` 中介層，掛在 `/v1/*` 與 `/admin/*`；支援 `Authorization: Bearer` 與 `x-api-key` 兩種格式，key 比對採 `subtle.ConstantTimeCompare` 防 timing oracle
3. 同一 group 上再掛 `rateLimitPerIP` (per-IP 60 req/min 固定窗口)
4. `router.HealthRouterGroup` / `router.PingRouterGroup` 提供 `/healthz` / `/ping`，自訂 `/health` 與 `/v1/*`、`/admin/*` 由 handler 與 group 註冊；`/v1/images/generations` 與 `/v1/images/edits` 由獨立 handler 做 OpenAI-compatible pass-through，不進三格式 transform matrix
5. `NewTransformObserver` 註冊 OTel counters：`agentsdk.proxy.transform.warnings`、`agentsdk.proxy.transform.losses`
6. `RealtimeHandler` 在同一 `/v1` 認證群組提供 WebSocket tunnel、WebRTC unified call 與 ephemeral client secret 三條 OpenAI-compatible 路徑

`核心實體 (Key Entities):` `Server`, `gin.Engine`, `TransformObserver`, `PROXY_API_KEY`, `rateBucket`

`相關處理器 (Related Handlers):` `handlers/server.go`, `handlers/image_generation.go`, `handlers/middleware.go`, `handlers/observability.go`, `cmd/proxy.go`

---

### 6. 請求生命週期與錯誤處理 (Request Lifecycle & Error Handling)

`Handler.Handle(format)` 編排一個請求從進入到結束的全流程，包含 body 讀取、路由、憑證、轉譯、上游呼叫、串流/非串流/橋接三條回程路徑、以及錯誤處理與結構化日誌。

`領域流程 (Domain Flow):`

1. `readRequestBody` 包 `MaxBytesReader` 限制 body 大小 (預設 `body_limit_mb=200`)，超過回 `request_too_large` 413
2. 解出 `model` / `stream` 後由 `Router.Resolve` → `CredentialResolver.Resolve` → `Catalog.ResolveProfile` 取得 `Profile`
3. `pair.Request` 翻譯請求；`recordDiagnostics` 把 `Warning` / `SemanticLoss` 餵給 observer
4. `Profile.NormalizeRequest` 套用 provider-specific 修正；codex 路徑額外呼叫 `logCodexRequestPayload` 印出脫敏後的 metadata (model / stream / store / instructions_bytes / input roles / tool names)
5. `Client.Do` 送上游；若 `BridgeToNonStream` 走 `handleBridge`、若 `stream` 走 `handleStream`、否則走 `handleNonStream`
6. 4xx/5xx 上游回應 → `logUpstreamError` 印出脫敏 headers + 截斷 body → `DecodeUpstreamError` 翻成 `ProxyError` → `writeError` 以來源格式編碼回 client
7. SSE 串流中途錯誤 → `logStreamError` 印出 cause token 與原始 `err` (client 斷線一律記 `context_canceled`) → `writeTerminalStreamError` 寫一條對應格式的錯誤 frame 結束串流

`核心實體 (Key Entities):` `Handler`, `HandlerDeps`, `Exchange`, `codexRequestPayloadSummary`, `ProxyError`

`相關處理器 (Related Handlers):` `handlers/handler.go`, `handlers/codex_log.go`, `handlers/upstream_error_log.go`, `model/error.go`

---

### 7. 設定與生命週期 (Configuration & Lifecycle)

透過 gosdk 的 layered viper 載入設定、補上預設值、提供 cobra CLI 與 graceful shutdown。

`領域流程 (Domain Flow):`

1. `cmd/proxy.go` `ProxyCmd.RunE` 呼叫 `pxconfig.LoadConfig()`：先 `gosdkconfig.Default(WithAppName("proxy"))` 合併 `settings.json` + `settings.local.json` (OS env 只補上設定檔沒有的鍵)
2. `setDefaults` 補上 `server.port=8317`、`body_limit_mb=200`、timeout 預設值
3. `ensureAPIKey`：若 `.env` 的 `PROXY_API_KEY` 為空，隨機產生一把 `sk-...` 放進 in-memory config (不寫回磁碟)
4. `resolveAuthDir`：空字串時 fallback 到 `<AppDataDir>/auth`，`~` 開頭展開成絕對路徑
5. `Server.Run(ctx)` 用 `signal.NotifyContext(SIGINT, SIGTERM)` 啟動；`SHUTDOWN_TIMEOUT=10s` graceful shutdown，`WriteTimeout: 0` 避免切斷 SSE 串流

`核心實體 (Key Entities):` `Config`, `ServerConfig`, `TimeoutConfig`, `StatsConfig`, `ProxyCmd`

`相關處理器 (Related Handlers):` `config/config.go`, `cmd/proxy.go`, `main.go`, `svc/upstream/config.go`, `ecosystem.config.js` (pm2)

---

### 8. 圖片生成 MCP 接入 (Image Generation MCP Integration)

以同一個 `stdio MCP` server 接入 Codex 與 Claude Code，不要求兩套 client 各自實作 xAI wire protocol。

`領域流程 (Domain Flow):`

1. Plugin 執行 `proxy image-mcp`，以環境變數或 Claude Code `userConfig` 取得 proxy `base_url`、`port`、`api_key` 與預設模型
2. Agent 呼叫 `generate_image`，可傳 `prompt`、`model`、`n`、`aspect_ratio`、`resolution`
3. MCP client 強制送 `response_format: "b64_json"` 至 proxy `POST /v1/images/generations`
4. 回應經 Base64 解碼及實際 MIME 驗證後，寫入專案 `images/`，同時回傳 MCP image content 與相對路徑

`核心實體 (Key Entities):` `mcpimage.Config`, `ProxyClient`, `Generator`, `generate_image`

`相關處理器 (Related Handlers):` `mcpimage/config.go`, `mcpimage/client.go`, `mcpimage/tool.go`, `mcpimage/server.go`, `cmd/image_mcp.go`, `plugins/proxy-imagegen`

---

### 9. 向量嵌入 (Embedding)

以同一個 request 格式把文字與圖片轉成向量：`bge-m3` 與 `personvit` 在本機執行，`gemini-embedding-2` 轉送 Gemini API。

`領域流程 (Domain Flow):`

1. `POST /v1/embeddings` (JSON) 或 `POST /v1/embeddings/upload` (multipart 圖片) 解析輸入，每個 item 對應一個向量
2. `Gateway.Check` 依模型能力檢查 modality、圖片張數、維度與 sparse，不符合就在下載圖片與呼叫模型之前拒絕
3. 圖片來自 base64 或公開 URL；URL 指向內網或 loopback 時拒絕
4. 對應的 `Backend` 產生向量，`Gateway` 依 `normalize` 做 L2 正規化

`核心實體 (Key Entities):` `embedding.Gateway`, `Backend`, `Item`, `Options`, `ModelInfo`

`相關處理器 (Related Handlers):` `handlers/embedding.go`, `svc/embedding/`, `svc/media/`, `config/embeddings.go`

---

### 10. 決策 (Decision)

對一份輸入問一或多題型別化問題 (`noul` 是非 / `choice` 多選一 / `score` 分級)，回傳答案與機率，不生成文字。`laya` 在本機執行，`gemini-decision-2` 轉送 Gemini API，兩者使用同一個 request 與 response 格式。

`領域流程 (Domain Flow):`

1. `POST /v1/decisions` 解析 `input` (字串、JSON object 或 text / image parts) 與 `questions`
2. `Gateway.Check` 先確認模型存在且接受圖片，才載入圖片
3. `Gateway.Decide` 交給 agentsdk 的 `provider.Decider`；任何一題沒有答案都視為上游錯誤
4. `confidence` 一律是`所回報答案的機率`，不沿用上游各自定義的同名欄位

`核心實體 (Key Entities):` `decision.Gateway`, `Input`, `provider.Decider`, `provider.Question`, `provider.Answer`

`相關處理器 (Related Handlers):` `handlers/decision.go`, `svc/decision/decision.go`

---

### 9. GPT 即時語音 (GPT Realtime Voice)

Realtime 語音不是第四種 request/response format，而是持續存在的雙向 session transport。proxy 保留 OpenAI GA Realtime event schema，不讓它進入既有 pairwise transform matrix。

`領域流程 (Domain Flow):`

1. 瀏覽器或行動端透過 `POST /v1/realtime/calls` 建立 WebRTC session，或先由 `POST /v1/realtime/client_secrets` 取得短效 token 後直連 OpenAI
2. server media pipeline 透過 `GET /v1/realtime?model=...` 升級成 WebSocket，雙向透傳 JSON event 與 Base64 audio chunk
3. downstream 使用 proxy API key；`CredentialResolver` 只接受標準 OpenAI API-key credential，移除 downstream authorization 後才注入 upstream credential
4. `RealtimeHandler` 固定 upstream path、限制握手 body 與同時 WebSocket session 數；不解析、不轉換、不記錄 audio/event payload
5. `OpenAI-Safety-Identifier` 可透過 proxy 傳入，但日誌只記錄是否存在，不記錄其值

`核心實體 (Key Entities):` `RealtimeHandler`, `RealtimeHandlerDeps`, `upstream.RealtimeTarget`, `RealtimeConfig`

`相關處理器 (Related Handlers):` `handlers/realtime.go`, `svc/upstream/realtime.go`, `handlers/server.go`, `config/config.go`

完整協定、failure semantics 與驗收證據：

📄 [`plans/2026-12-19-Refresh.md`](plans/2026-12-19-Refresh.md) (原 `2026-07-26-gpt-realtime-voice-proxy.md`，已整併)

---

## 領域關聯 (Domain Relationships)

```mermaid
flowchart LR
    Agent["Codex / Claude Code"] -->|"MCP stdio"| ImageMCP["圖片 MCP 接入 (#8)"]
    ImageMCP -->|"POST /v1/images/generations"| HTTP["HTTP 表面 (#5)"]
    HTTP -->|"route"| Lifecycle["請求生命週期 (#6)"]
    Lifecycle -->|"Resolve model"| Routing["模型路由 (#2)"]
    Lifecycle -->|"Resolve credential"| Cred["憑證解析 (#3)"]
    Lifecycle -->|"Pair.Request / Response"| Trans["協定轉譯 (#1)"]
    Lifecycle -->|"NormalizeRequest + Do"| Upstream["上游調度 (#4)"]
    Realtime["GPT Realtime (#9)"] -->|"native event tunnel"| Upstream
    Realtime -->|"Resolve OpenAI API key"| Cred
    HTTP -->|"upgrade / handshake"| Realtime
    Cred -->|"BuildProvider"| Upstream
    Config["設定 (#7)"] -->|"HTTP server"| HTTP
    Config -->|"MCP client"| ImageMCP
    Config -->|"Realtime limits"| Realtime
    Config --> Upstream
    Trans -.->|"讀"| Lifecycle
```

- (#2) 路由的輸出是 (#4) 選 `Profile` 的輸入；二者共享 `route.Profile` 這個宣告結構。
- (#3) 解析出的 credential 同時被 (#4) 用來構造 request header，也被 (#4) dispatcher 拿來建 `core.Provider`。
- (#1) 與 (#4) 並無直接耦合：trans 層只讀 `model.Format`，upstream 層只讀 `Profile` 與 `Format`，handler 在中間把它們接起來。
- (#7) 設定只在啟動時影響 (#4)、(#5)、(#8) 與 (#9)；運行期無熱重載。

---

## 使用方式 (Usage)

專案標準操作見 [`package.json`](package.json) (`pnpm run dev` / `start` / `test` / `build` / `install` / `lint` / `deploy:proxy` / `deploy:config` / `deploy:pm2` / `destroy:pm2` / `run:setup`).

```bash
pnpm run run:setup   # 首次準備 ~/.config/proxy 與 tmp/config
pnpm run dev         # 開發模式啟動 (預設 :8317)
pnpm run start       # 等於 pnpm run dev
```

完整端點、路由範例、xAI Grok OAuth / Image / Edit contract 與 Plugin 安裝說明見 [`docs/cli.md`](docs/cli.md).

---

## 已淘汰功能 (Deprecated Features)

| 淘汰日期 | 功能 | 原始文件 | 說明 |
| -------- | ---- | -------- | ---- |
| 2026-12-19 | `client-llm-adaptor` (`proxy/adaptor/`) | `2026-07-16-client-llm-adaptor.md` | 已由 `pairwise transform` 取代並於 commit `c424a13` 移除 |
| 2026-12-19 | `flatten-auth-provider-packages` (`provider/<name>/`) | `2026-07-19-flatten-auth-provider-packages.md` | 未採用, 已確認移除 |
| 2026-12-19 | `extract-llm-provider-module` (`github.com/bizshuk/llm_provider`) | `2026-07-20-extract-llm-provider-module.md` | 未採用, 已確認移除 |
