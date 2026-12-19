# 變更紀錄 (Changelog)

由 `project-docs` 的整併模式自 `AGENTS.md` 與 `README.todo` 搬移彙整，新的在上。

| 日期 (Date) | 變更 (Change) | 來源 (Source) | 原始文件 (Reference) |
| ----------- | ------------- | ------------- | -------------------- |
| 2026-08-03 | 最小修正：讓 `responses.InputItem.Summary` 在 encoding 時區分 absent 與 present-empty，並在 Anthropic 空 `thinking` 轉換時保留 `summary: []` | `README.todo` | 無 |
| 2026-08-03 | 在 `responses.DecodeInput` 加入 presence-aware variant validation；`type: reasoning` 缺少、為 `null` 或不是 array 的 `summary` 應在 proxy 內回報帶 `input[index].summary` 的 invalid-request error，不送 upstream | `README.todo` | 無 |
| 2026-08-03 | 擴充 reasoning round-trip test matrix：empty/non-empty summary × streaming/non-streaming × `openai-api`/`openai-codex-oauth` normalizer，並斷言 message/function item 不會多出 `summary` | `README.todo` | 無 |
| 2026-08-03 | 新增 handler-level two-turn regression test：mock upstream 首輪回傳 `summary: []` + `encrypted_content` + function call，次輪收到 Anthropic tool result 時必須送出合法 reasoning replay 並完成 2xx | `README.todo` | 無 |
| 2026-08-03 | 稽核 Responses reasoning replay 的完整欄位集合；若 `status`、`content` 或新 opaque fields 必須跨 Anthropic transport 保存，升級 versioned signature envelope 並保持 v1 decode compatibility | `README.todo` | 無 |
| 2026-07-29 | agentsdk 已於 `v0.0.19` 公開 stdlib-only `provider/protocol/sse`，並於 `v0.0.24` 完成 provider consumer migration | `README.todo` | [specs/2026-12-19-Summary.md](specs/2026-12-19-Summary.md)（原 `2026-07-28-agentsdk-protocol-handover.md`，已整併） |
| 2026-07-29 | agentsdk 已於 `v0.0.17` 公開 `provider/protocol/openaichat`；評估結論是它屬 `core.Model*` adapter projection，不能取代 proxy 的 lossless `model/chat/types.go` | `README.todo` | 無 |
| 2026-07-29 | proxy 已升至 `agentsdk v0.0.24`，以 compatibility alias / wrapper 採用 `provider/protocol/sse` 並移除 `model/sse.go` 的重複實作 | `README.todo` | 無 |
| 2026-07-27 | 完成 Codex / Claude Code `generate_image` MCP tool，呼叫 proxy `POST /v1/images/generations` | `README.todo` | [specs/2026-12-19-Summary.md](specs/2026-12-19-Summary.md)（原 `2026-07-27-xai-image-generation.md`，已整併） |
| 2026-07-27 | 加入 `/imagine <prompt>` Skill，原樣把 `$ARGUMENTS` 交給 `generate_image` | `README.todo` | 無 |
| 2026-07-27 | MCP tool 固定要求 `b64_json`、驗證並儲存至 project `images/`，回傳 image content 與相對路徑 | `README.todo` | 無 |
| 2026-07-27 | 完成 xAI API key / OAuth 的 `POST /v1/images/generations` proxy protocol | `README.todo` | 無 |
| 2026-07-27 | 加入 OpenAI `gpt-image-2` API-key image provider，保留 xAI Imagine routing | `README.todo` | 無 |
| 2026-07-27 | 完成 xAI Grok OAuth 的 Responses、Chat Completions、Messages inference protocol | `README.todo` | 無 |
