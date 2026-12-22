# RTMP Relay — Pure Go Multi-Platform RTMP/RTMPS Relay Server

高效能、低資源佔用的多平台直播轉推伺服器（類似 nginx-rtmp 的 push 轉發），專為 VPS 部署設計。

- **純 Go、零 CGo、零 FFmpeg**：所有轉推都是原畫質封包直通（passthrough），由推流端（如 OBS）統一輸出所有平台相容的碼率（建議 1080p60 / 6000 kbps / GOP 2s / AAC 128–160 kbps）。
- **架構分工**：標準版 Caddy 負責 HTTPS（WebUI / API / WebSocket / HTTP-FLV）反向代理與憑證續期；Go 伺服器自行監聽明文 RTMP（1935）與 RTMPS（1936，憑證檔熱載入、續期免重啟），並內建 RTMP/RTMPS 出站客戶端轉推到外部平台。
- **WebUI**：Svelte 5 + Vite + Tailwind CSS v4 暗色控制台，以 `go:embed` 打包進單一靜態執行檔。
- **功能**：JWT + HttpOnly Cookie 登入、bcrypt、Admin/User RBAC、Stream Key 管理、多平台轉推（douyin / bilibili / youtube / twitch / custom、`rtmp://` 與 `rtmps://`）、直播中熱開關/熱新增/強制重連、非阻塞 fan-out 與丟幀保護、GOP Cache、指數退避自動重連（1s→2s→4s→8s→10s）、HTTP-FLV 低延遲預覽、WebSocket 每秒即時統計。

## 目錄結構

```
cmd/server/            程式入口（DB、RTMP/RTMPS listener、HTTP 服務、優雅關閉）
internal/config/       環境變數與預設值
internal/db/           modernc.org/sqlite（純 Go）Schema 與 Migration
internal/auth/         JWT、bcrypt、RBAC 中介層
internal/rtmp/         純 Go RTMP/RTMPS 引擎（handshake/chunk/amf0/handler/hub/client/relay/tls）
internal/flv/          HTTP-FLV 即時封裝
internal/api/          REST API、WebSocket、靜態檔與 SPA fallback（dist 由 go:embed 嵌入）
web/                   Svelte 5 + Vite + Tailwind CSS v4 前端原始碼
deploy/                Caddyfile.example、rtmp-relay.service、env.example
docs/API.md            API 契約
```

## 環境變數

| 變數 | 預設值 | 說明 |
|---|---|---|
| `HTTP_ADDR` | `127.0.0.1:8080` | WebUI / API / HTTP-FLV 監聽位址（交由 Caddy 反代） |
| `RTMP_ENABLED` | `true` | 是否啟用明文 RTMP 入站 |
| `RTMP_PORT` | `1935` | 明文 RTMP 監聽埠 |
| `RTMPS_ENABLED` | `false` | 是否啟用加密 RTMPS 入站 |
| `RTMPS_PORT` | `1936` | 加密 RTMPS 監聽埠 |
| `TLS_CERT_FILE` | `""` | Caddy 憑證檔路徑（.crt） |
| `TLS_KEY_FILE` | `""` | Caddy 私鑰檔路徑（.key） |
| `PUBLIC_DOMAIN` | `""` | WebUI 顯示 OBS 推流網址用的主機名稱／網域 |
| `DB_PATH` | `./data/rtmp-relay.db` | SQLite 資料庫檔案路徑 |
| `JWT_SECRET` | （啟動時隨機生成） | JWT 簽名密鑰；生產環境請固定，否則重啟後登入狀態失效。`replace-with...` 佔位值會被忽略並改用隨機密鑰 |
| `ADMIN_USERNAME` | `admin` | 初始管理員帳號（僅在資料庫沒有使用者時建立） |
| `ADMIN_PASSWORD` | （隨機生成並印出） | 初始管理員密碼（8–72 bytes；`replace-with...` 佔位值會在啟動時被拒絕） |
| `RELAY_ALLOW_PRIVATE_NETWORKS` | `false` | 允許轉推目標指向 loopback／私有／link-local 位址；僅供本機 mock 平台測試，生產環境請保持 `false`（防 SSRF） |

> 若 `RTMPS_ENABLED=true` 但啟動時憑證檔缺失、損壞或連接埠無法監聽，伺服器會記錄 Warning 並先以明文 RTMP 運行，不會崩潰；背景每 15 秒重試憑證載入與監聽，成功後自動啟用 RTMPS（無需重啟），WebUI 的 RTMPS 網址也隨實際狀態顯示／隱藏。
>
> 安全性：登入失敗過多會暫時鎖定（429 + `Retry-After`，bcrypt 併發有上限）；登出或管理員重設密碼會立即使該使用者先前簽發的 JWT 失效；`?token=` 僅允許用於 WebSocket 與 HTTP-FLV，REST API 只接受 Cookie 或 `Authorization` 標頭。

## 建置

需求：Go 1.26+、Node.js 22+、pnpm 10+。

```bash
make build-web     # cd web && pnpm install --frozen-lockfile && pnpm build -> internal/api/dist
make build-linux   # CGO_ENABLED=0 GOOS=linux GOARCH=amd64 -> bin/rtmp-relay-linux-amd64（單一靜態檔）
make build         # 編譯本機平台版本 -> bin/rtmp-relay
make test          # go test ./... -count=1
make check         # go vet ./... + 前端 svelte-check
```

前端開發：`cd web && pnpm dev`（Vite 會把 `/api`、`/live` 與 WebSocket proxy 到 `127.0.0.1:8080`）。

## 本機執行

```bash
ADMIN_PASSWORD=admin12345 JWT_SECRET=dev-secret PUBLIC_DOMAIN=localhost \
  go run ./cmd/server
```

開啟 `http://127.0.0.1:8080`，以 `admin / admin12345` 登入。在「推流金鑰與轉推」建立 Stream Key 與轉推目標後，於 OBS 設定：

- 伺服器：`rtmp://<domain>:1935/<app_name>`（或啟用 RTMPS 時 `rtmps://<domain>:1936/<app_name>`）
- 推流金鑰：該 Stream Key 的 `stream_key`

## 部署（VPS + Caddy）

1. `make build-linux`，把 `bin/rtmp-relay-linux-amd64` 放到 `/opt/rtmp-relay/rtmp-relay`。
2. 參考 `deploy/env.example` 建立 `/etc/rtmp-relay/env`（`chmod 600`），設定 `PUBLIC_DOMAIN`、`JWT_SECRET`、`ADMIN_PASSWORD`、Caddy 憑證路徑等。
3. 參考 `deploy/Caddyfile.example` 設定 Caddy（`/live/*` 關閉 buffering：`flush_interval -1`；Caddy 不支援路徑中段萬用字元，所以用 `/live/*` 前綴而非 `/live/*.flv`），重新載入 Caddy。
4. 參考 `deploy/rtmp-relay.service` 安裝 systemd 服務。Caddy 憑證檔為 `caddy` 使用者 0600，最簡便是讓服務同以 `caddy` 使用者執行（`chown -R caddy:caddy /var/lib/rtmp-relay`），詳見 service 檔註解。
5. 防火牆放行 tcp/80、443（Caddy）、1935（RTMP）、1936（RTMPS）；`HTTP_ADDR` 保持在 loopback。

RTMPS 憑證熱載入：每次 TLS 握手時比對憑證/私鑰檔的 mtime 與大小，Caddy 續期替換檔案後下一個連線即使用新憑證；若新檔案暫時無效，會保留舊憑證繼續服務並記錄 log。

## 測試

`go test ./...` 涵蓋：

- AMF0 編解碼 round-trip、wire format 與錯誤輸入
- Chunk Stream 分段/重組、fmt0–3 標頭壓縮、交錯封包、extended timestamp
- 握手、`CertReloader` 憑證熱載入（續期、損壞回退、恢復）與併發
- JWT、bcrypt、RBAC 中介層（401/403、停用帳號即時失效）
- Hub 非阻塞 fan-out（慢訂閱者不拖慢推流）、GOP Cache 與 init 封包、重複推流踢舊連線
- Relay Worker 佇列滿載丟幀策略（非關鍵影格優先丟棄、關鍵影格保留）
- **本地雙埠 Mock 轉推**：主推流 → 兩模擬平台；中斷單一平台後自動重連、補發 Sequence Headers，主推流與另一平台不受影響；另驗證直播中熱新增/熱停用/強制重連
- API：Auth、帳號管理（停用帳號同步踢流）、Stream Key/Relay 權限與密鑰遮罩、WebSocket 每秒統計與使用者過濾、HTTP-FLV 串流
- HTTP-FLV 封裝與時間戳重基準

## API

詳見 [`docs/API.md`](docs/API.md)。

## License

[MIT](LICENSE) © 2026 Miku0139oao
