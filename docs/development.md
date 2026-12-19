# 開發指南 (Development Guide)

由 `AGENTS.md` 原文下放。

## 開發指南 (Development Guide)

### 前置需求 (Prerequisites)

- Go 1.26.0
- Node.js / npm（只作為統一開發命令入口，無 runtime dependency）
- 已安裝 `bizshuk/gosdk`、`bizshuk/auth`、`bizshuk/agentsdk` (透過 go.mod 自動取得)
- 本機預期有 `~/.config/proxy/settings.local.json` (首次跑 `proxy config default` 會建立)

### 安裝 (Installation)

```bash
go mod download
```

### 建置 (Build)

```bash
npm run build
```

### 測試 (Test)

```bash
npm test
```

(整個專案大量使用 `_test.go`：handlers/ 有 10 個、svc/transform/ 有 13 個、svc/route 有 1 個、svc/upstream 有 5 個、model 有 5 個、mcpimage/ 有 5 個。)

### 靜態檢查與完整驗證 (Static Analysis and Verification)

```bash
npm run vet
npm run verify
```

`npm run verify` 依序執行完整 Go test、build 與 vet；實際 Go 命令集中定義於 `package.json`。

### 部署 (Deploy)

- 單機：`go build && ./proxy --port 8317`
- pm2 (見 `ecosystem.config.js`)：`pm2 start ecosystem.config.js` (namespace `Service`、instances 1)

設定位於 `~/.config/proxy/settings.json` 與 `settings.local.json`；CLI `proxy config get|set` (由 `gosdk/cmd.ConfigCmd` 提供) 可即時讀寫。
