# RTMP Relay

[![CI](https://github.com/Miku0139oao/rtmp-go/actions/workflows/ci.yml/badge.svg)](https://github.com/Miku0139oao/rtmp-go/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

純 Go、零 CGo、零 FFmpeg 的 RTMP／RTMPS 多平台直播轉推伺服器，附內建 WebUI 控制台，打包成單一靜態執行檔，適合想在 VPS 自架多平台推流的人。

![轉推目標頁](docs/screenshots/stream-keys.png)

*轉推目標頁：集中管理轉推目標、一次性串流碼與各把推流金鑰的套用狀態。*

## 它有什麼

**推流與轉推**

- **一次推流，同步轉推多平台**：支援 `douyin`、`bilibili`、`youtube`、`twitch`、`facebook` 與 `custom`，出站同時支援 `rtmp://` 與 `rtmps://`。
- **原畫質直通，省 CPU 資源**：伺服器不做轉碼，直接轉發原始影音封包（passthrough），支援 H.264／AAC，也能原樣直通 Enhanced RTMP 的 HEVC／AV1／VP9 封包（見下方「支援的編碼」）。請在 OBS 統一輸出各平台相容的碼率，建議 `1080p60 / 6000 kbps / GOP 2s / AAC 128–160 kbps`（H.264＋AAC 相容性最好）。
- **單一平台不穩不拖累全局**：每個轉推目標各自使用非阻塞轉發與丟幀保護（佇列滿載時優先丟棄非關鍵影格），並搭配 GOP Cache（保存從關鍵影格起的影音資料，讓剛連上的預覽或重連後的平台能更快取得可解碼畫面）。目標斷線時會以指數退避（`1s → 2s → 4s → 8s → 10s`）自動重連。
- **轉推錯誤分類與停損**：平台明確拒絕（串流碼錯誤、目標被封鎖或格式無效）等永久性錯誤會立刻停止重連並在介面標示原因；可重試錯誤才會退避重連，連續失敗達 `RELAY_MAX_RETRIES` 次後停止並標示「重試已達上限」，不會無止境地重試。
- **直播中熱切換**：正在直播時也能直接開關目標、新增目標、套用到金鑰或強制重連，不必中斷 OBS 推流。
- **開播前設定精靈（建立本次直播）**：在「活躍串流」或「轉推目標」頁開啟三步驟精靈——選推流金鑰 → 逐一勾選這次要推送到哪些平台（可一併勾「記住成預設」）→ 確認套用。直播中會立即熱套用成「僅本次直播」的臨時覆蓋；離線金鑰則排程到下一次開播，且只在該場生效、播完自動恢復預設。
- **推流端斷線緩衝（Grace Period）**：OBS 因網路瞬斷而斷線時，預設保留推流工作階段與所有平台轉推連線 `10` 秒（`INGEST_GRACE_PERIOD_SEC`）；時限內重新推流會接回同一個工作階段並自動對齊時間戳，不會重連下游平台。超過時限才關閉轉推、觸發告警並清除一次性串流碼。
- **本地 FLV 備份錄影與雲端歸檔（DVR，選配）**：設 `RECORD_ENABLED=true` 後，每把推流金鑰（可在「轉推目標」頁逐把開關）的直播會直接寫成一個 FLV 檔備份，不做轉碼、不增加顯著 CPU 負擔；獨立佇列與背景 goroutine 寫檔，磁碟慢或滿時只丟錄影封包、絕不卡住推流與轉推。搭配 `RECORD_CLOUD_ENABLED=true` 與外部 [rclone](https://rclone.org/) CLI，可把每一段錄影自動上傳到 Google Drive／S3／OneDrive／WebDAV 等任何 rclone 支援的遠端，上傳成功後刪除本地檔（適合磁碟空間有限的機器）；WebUI 的「錄影」頁可查看上傳狀態並重試失敗項目。

**加密與架構**

- **RTMPS 加密入站，憑證免重啟**：只要設 `RTMPS_ENABLED=true`，明文 RTMP（1935）預設會自動停用，避免推流金鑰與畫面走明文；憑證檔更新後下一個連線就會自動生效。
- **單一執行檔、分工單純**：標準版 Caddy（免外掛）負責 HTTPS 反代與憑證續期；Go 伺服器負責 RTMP／RTMPS 入站與出站轉推。前端（Svelte 5 + Vite + Tailwind CSS v4）以 `go:embed` 內嵌進執行檔。

**WebUI 與管理**

- **介面支援繁體中文／English 切換**：暗色控制台涵蓋總覽 Dashboard、活躍串流、錄影、轉推目標、帳號安全、存取日誌（管理員）、稽核紀錄（管理員）、告警通知（管理員）與帳號管理（管理員）。「錄影」頁列出雲端錄影上傳紀錄（狀態、大小、時間、遠端路徑〔管理員〕、錯誤訊息），失敗項目可一鍵重試；一般使用者只會看到自己推流金鑰的錄影。
- **轉推目標可重複套用，也支援一次性串流**：同一個目標可以套用到多把推流金鑰，移除時不會刪掉目標本體；多把套用的金鑰同時開播時，同一個目標一次只會由一把金鑰推送（其餘顯示「候補待命」），可在 WebUI 指定「候選金鑰」並隨時熱切換；一次性串流則專為每次開播都要換串流碼的平台（例如 Facebook）設計。「建立本次直播」精靈把每把金鑰的永久預設與單場臨時覆蓋收在同一個流程裡，平常用這個即可。
- **HTTP-FLV 即時預覽與即時統計**：透過 `mpegts.js` 直接在瀏覽器看直播畫面，並以 WebSocket 每秒更新頻寬、推流與各轉推目標狀態。
- **Passkey 登入與權限區隔**：內建 JWT + HttpOnly Cookie、bcrypt 雜湊、Admin／User 角色管理，以及 Passkey（WebAuthn，用指紋、Face ID 或硬體金鑰免密碼登入）。推流金鑰可隨時重新生成（格式為 `sk_` 加 24 位小寫十六進位字元）。
- **存取日誌與延遲統計（管理員）**：記錄最近的 API、靜態資源、HTTP-FLV 與 WebSocket 請求（記憶體保留最近 500 筆，重啟清空），並計算近 5 分鐘 API 延遲的 p50／p95／p99；推流金鑰與 `?token=` 會自動遮罩。
- **Webhook 主動告警（管理員）**：在「告警通知」頁設定 Generic（附 HMAC-SHA256 簽章）、Discord 或 Telegram webhook，事件涵蓋推流異常斷線／停滯、轉推斷線與停止重連、RTMPS 憑證載入失敗；同一事件有冷卻時間避免重複洗版，並可逐一發送測試通知確認設定。
- **操作稽核紀錄（管理員）**：帳號、Passkey、推流金鑰、轉推目標（新增／修改／刪除、綁定、熱開關、強制重連）、Webhook 與設定匯入等關鍵寫入操作都會寫入 SQLite 的 `audit_logs` 表；「稽核紀錄」頁可依動作、操作者、結果、目標類型與關鍵字篩選並分頁檢視。每筆記錄含操作者帳號／角色、動作、目標 ID 與名稱、來源 IP、成功或失敗與 HTTP 狀態碼；密碼、推流金鑰、轉推串流碼、Webhook URL／密鑰／Token 等敏感欄位絕不寫入 detail。
- **設定匯出與匯入（管理員）**：在「稽核紀錄」頁可將使用者、推流金鑰、共享轉推目標、綁定關係與 Webhook 結構匯出為帶 `schema_version` 的 JSON（所有秘密欄位一律省略並列於 `omitted_fields`）；匯入前可先 dry-run 預覽各區段的新增／更新／跳過數量與警告，確認後才寫入並記錄 Audit Log。匯入不會刪除既有資料，缺少秘密的新轉推目標與 Webhook 會以停用狀態建立並提示重新輸入。

## 與其他方案的差異

| 方案 | 定位 | 和本專案的差別 |
|---|---|---|
| **MediaMTX** | 純 Go 多協議媒體伺服器（RTSP／RTMP／WebRTC／SRT／HLS 等） | 協議與輸出格式最完整，適合通用串流與邊緣分發；本專案不做 HLS／DASH／SRT／WebRTC，專注 RTMP／RTMPS 入站、多平台「共享轉推目標」、一次性串流碼，以及內建 WebUI／RBAC／Passkey／稽核／告警 |
| **SRS** | C++ 功能完整的媒體伺服器（轉碼、HLS／WebRTC／SRT、叢集） | 功能多、資源與部署需求也較高；本專案零轉碼、零 CGo、零 FFmpeg，單一靜態執行檔即可在小型 VPS 上把 OBS 同步轉推到多個平台 |
| **nginx-rtmp-module** | 經典 nginx C 模組 | 需自行編譯 nginx 與手寫設定，沒有內建管理介面、帳號權限、稽核與共享轉推目標；本專案內嵌 WebUI 與完整管理 API，HTTPS WebUI 仍可交給 Caddy 等反向代理 |
| **rtmp-relay（本專案）** | 專為「一次推流、多平台轉推」設計的輕量直播轉推器 | 純 Go 單一靜態執行檔；RTMPS 入站與憑證熱載入內建；適合自架 VPS 的個人／小團隊直播 |

限制：不做轉碼（平台需要不同編碼時請在 OBS 端設定），不提供 HLS／DASH／SRT／WebRTC 輸出；HTTPS 的 WebUI 由 Caddy 等反向代理提供。

## 介面截圖

實際執行畫面（非示意圖）：

| 總覽 Dashboard | 轉推目標 | 存取日誌 |
|---|---|---|
| ![Dashboard](docs/screenshots/dashboard.png) | ![轉推目標](docs/screenshots/stream-keys.png) | ![存取日誌](docs/screenshots/access-log.png) |

> 即時預覽（HTTP-FLV）畫面截圖尚未收錄，歡迎維護者補上。

## 快速開始（本機試跑）

1. **準備環境**：安裝 Go 1.26 以上（`go.mod` 指定 `go 1.26.0`）。只是試跑不需要 Node.js，因為前端編譯結果已內嵌在 repo 中。

2. **啟動伺服器**：

   ```bash
   ADMIN_PASSWORD=admin12345 JWT_SECRET=dev-secret go run ./cmd/server
   ```

   （Windows PowerShell 請改用 `$env:ADMIN_PASSWORD="admin12345"; $env:JWT_SECRET="dev-secret"; go run ./cmd/server`。）

3. **登入控制台**：打開 `http://localhost:8080`，以帳號 `admin`、密碼 `admin12345` 登入。本機測試 Passkey 請用 `localhost` 而非 `127.0.0.1`（瀏覽器不接受 IP 形式的 RP ID）。

4. **建立推流金鑰與轉推目標**：到「轉推目標」頁新增一組轉推目標和一把推流金鑰，再把目標套用到那把金鑰。

5. **設定 OBS 並開播**：
   - **伺服器**：`rtmp://<domain>:1935/<app_name>`（預設 `RTMPS_ENABLED=false`；啟用 RTMPS 時為 `rtmps://<domain>:1936/<app_name>`；可用 `RTMPS_PUBLIC_HOST`／`RTMPS_PUBLIC_PORT` 覆寫 WebUI 顯示的對外 RTMPS 位址，例如經 SNI 分流代理的 `rtmps://<domain>:443/<app_name>`）
   - **推流金鑰**：填入剛才那把金鑰的 `stream_key`

## WebUI 截圖

轉推目標頁見開頭主視覺截圖；以下為其他兩個核心頁面。

總覽頁（即時頻寬、活躍推流數、轉推狀態與近 5 分鐘 HTTP API 延遲）：

![總覽 Dashboard](docs/screenshots/dashboard.png)

存取日誌頁（管理員專用；查看 API、HTTP-FLV、WebSocket 與靜態資源請求，金鑰與 token 自動遮罩）：

![存取日誌頁](docs/screenshots/access-log.png)

## 核心概念

- **推流金鑰（Stream Key）**：填進 OBS「串流金鑰」的那串密碼，決定誰能推流進這台伺服器。
- **轉推目標（Relay Target）**：要轉發出去的目的地，包含平台、伺服器網址與串流碼。
- **套用**：一個轉推目標可以同時套用到多把推流金鑰，共用同一份設定與串流碼（例如主用與備用 OBS 金鑰推到同一個頻道）。多把套用的金鑰同時開播時，同一個目標同一時間只會由一把金鑰推送，避免兩條連線搶同一個平台串流；可在「轉推目標」頁設定候選金鑰（或於「活躍串流」頁即時切換），細節見下方「共享轉推目標與候選金鑰」。從某把金鑰移除時，只會取消這把金鑰的套用，目標本身會保留下來，其他金鑰也不受影響。
- **一次性串流**：適合 Facebook 這類每次開播都會發新串流碼的平台。勾選後建立目標時可以先留空串流碼，等開播前或直播中再填入，直播結束後伺服器會自動清除這次用過的串流碼，避免下次誤推到舊場次。

## 支援的編碼（Codec）與 Enhanced RTMP

本伺服器只做原封包直通（passthrough），不轉碼；「支援」指的是能正確辨識封包並原樣轉送。建議一律使用 **H.264/AVC＋AAC**。

| 類別 | 格式 | 行為 |
|---|---|---|
| 建議基準 | 舊式 FLV H.264/AVC（video codec id `7`，OBS 預設輸出）＋ AAC | 所有轉推平台與瀏覽器 HTTP-FLV 預覽皆相容；OBS 請使用這個組合。 |
| Enhanced RTMP 直通 | H.264（FourCC `avc1`）、HEVC/H.265（`hvc1`／`hev1`，或舊式 codec id `12`）、AV1（`av01`）、VP9（`vp09`） | 封包（含 Enhanced 標頭與 FourCC）原樣保留並轉送到轉推目標、HTTP-FLV 與 DVR 錄影檔；入站 `connect` 結果與出站 `connect` 都會宣告 `fourCcList`。播不播得出來取決於下游平台是否支援 Enhanced RTMP；WebUI 的 HTTP-FLV 預覽走 `mpegts.js`，對 Enhanced 封包的支援有限且取決於瀏覽器／作業系統（可能只有黑畫面，但轉推本身仍會照送）。 |
| 不支援 | 其他 Enhanced RTMP FourCC、其他舊式 FLV 影像 codec（H.263／VP6 等）、空封包或缺少 FourCC 的畸形 Enhanced 封包 | 入站即拒絕：記錄一行含 codec／FourCC 與 stream key `#id`（不含金鑰明文）的 log，透過 RTMP `onStatus` 回傳可讀錯誤（`NetStream.Publish.BadMedia`）並關閉該連線；無效封包不會進入 Hub、轉推、HTTP-FLV 或錄影。 |

音訊建議使用 AAC（MP3、Opus 也能辨識並原樣轉送）。若推流端誤開 HEVC／AV1／VP9 而轉推目標不支援 Enhanced RTMP，平台端會自行拒絕或顯示黑畫面；此時請把 OBS 輸出改回 H.264＋AAC。詳細欄位說明見 [`docs/API.md`](docs/API.md)。

## 部署到 VPS（Caddy + systemd）

假設你已經有網域（以下以 `stream.example.com` 為例）指向 VPS，且安裝了標準版 Caddy：

1. **編譯執行檔**：執行 `make build-linux`，把產出的 `bin/rtmp-relay-linux-amd64` 放到 `/opt/rtmp-relay/rtmp-relay`。

2. **建立環境變數檔**：參考 [`deploy/env.example`](deploy/env.example) 建立 `/etc/rtmp-relay/env`，執行 `chmod 600 /etc/rtmp-relay/env`。重點欄位：
   - `PUBLIC_DOMAIN`：填你的網域；它同時決定 WebUI 顯示的 OBS 網址，以及 Passkey 的 WebAuthn RP ID（固定為 `https://<PUBLIC_DOMAIN>`）。RTMPS 對外位址不同時（例如經 SNI 分流代理的 443），另以 `RTMPS_PUBLIC_HOST`／`RTMPS_PUBLIC_PORT` 覆寫 WebUI 顯示值（不影響 Passkey RP ID）。
   - **反向代理（HAProxy）在 RTMPS 前面時**：HAProxy 的 RTMPS backend 加上 `server rtmps 127.0.0.1:1936 send-proxy-v2`，並在 rtmp-relay 設定 `RTMPS_PROXY_PROTOCOL=true`（同機 HAProxy 免調 `RTMPS_PROXY_PROTOCOL_TRUSTED`）。rtmp-relay 會在 TLS 握手前解析 PROXY protocol v1／v2 標頭，推流來源 IP 顯示真實用戶端位址而不是 `127.0.0.1`；未帶標頭或非信任來源的連線會被拒絕。
   - `JWT_SECRET`：建議用 `openssl rand -hex 32` 產生，否則重啟後所有人得重新登入。
   - `ADMIN_PASSWORD`：只在資料庫還沒有任何使用者時套用（8–72 bytes）；留空則會自動產生一組並印在 journal log。
   - `TLS_CERT_FILE`／`TLS_KEY_FILE`：填入 Caddy 簽發的 `.crt`／`.key` 路徑。

3. **設定 Caddy 反向代理**：參考 [`deploy/Caddyfile.example`](deploy/Caddyfile.example) 設定 `/etc/caddy/Caddyfile` 後重新載入 Caddy。`/live/*` 區塊會加上 `flush_interval -1` 關閉緩衝，讓 HTTP-FLV 即時送出（Caddy 只支援路徑尾端萬用字元，所以比對 `/live/*` 而非 `/live/*.flv`）。

4. **安裝 systemd 服務**：參考 [`deploy/rtmp-relay.service`](deploy/rtmp-relay.service)。Caddy 簽發的憑證檔預設屬於 `caddy` 使用者且權限為 `0600`，最簡便的做法是讓 `rtmp-relay` 也以 `caddy` 使用者執行（記得先 `chown -R caddy:caddy /var/lib/rtmp-relay`）。若想改用獨立使用者，請透過 hook 或排程把憑證複製到該使用者可讀的路徑，詳見 service 檔註解。

5. **設定防火牆**：放行 `tcp/80`、`tcp/443`（給 Caddy）與 `tcp/1936`（給 RTMPS）。明文 `tcp/1935` 在啟用 RTMPS 後預設不再監聽，可以一併關閉；`HTTP_ADDR` 保持在 loopback（`127.0.0.1:8080`），不要直接對外。

RTMPS 憑證熱載入：伺服器會在每次 TLS 握手時比對憑證與私鑰檔的 mtime 與大小，Caddy 自動續期換檔後，下一個連線就會改用新憑證，不需要重啟服務（若新檔暫時無效，會繼續沿用舊憑證並寫入 log）。

## Docker 部署（選項）

repo 根目錄提供 [`Dockerfile`](Dockerfile)、[`docker-compose.yml`](docker-compose.yml) 與 `.dockerignore`（多階段建置：Node 22 + pnpm `10.12.3` 建置前端 → Go 1.26 建置靜態執行檔 → `alpine:3.22` 精簡執行環境，以非 root `10001:10001` 執行）。

### 快速啟動

```bash
cp deploy/env.example .env           # 至少設定 PUBLIC_DOMAIN、JWT_SECRET、ADMIN_PASSWORD、RTMPS_ENABLED=true
mkdir -p data certs
# 把 Caddy 簽發的憑證與私鑰放進 ./certs/tls.crt 與 ./certs/tls.key
sudo chown -R 10001:10001 data certs # 容器以 uid/gid 10001 執行，確保可讀寫 data/ 與讀取憑證
docker compose up -d --build
```

### 設定說明

- **服務與環境檔**：服務名為 `rtmp-relay`，映像由 [`Dockerfile`](Dockerfile) 建置，透過 `env_file: .env` 載入設定。
- **連接埠**：
  - `1936:1936`：RTMPS 入站，對外開放給 OBS 推流。
  - `127.0.0.1:8080:8080`：WebUI／API／HTTP-FLV，只監聽主機 loopback，交由你既有的 Caddy 或 Nginx 反向代理做 HTTPS。
- **健康檢查**：`GET /healthz` 免登入、輕量且不洩漏任何設定或串流狀態，回傳 `{"status":"ok"}`；[`Dockerfile`](Dockerfile) 與 [`docker-compose.yml`](docker-compose.yml) 的 `HEALTHCHECK` 都打這個端點。
- **由 Compose 覆寫的環境變數**（`.env` 不用另外改這四項）：
  - `HTTP_ADDR=0.0.0.0:8080`（容器內需要監聽所有介面，主機端仍只綁 loopback）
  - `DB_PATH=/var/lib/rtmp-relay/rtmp-relay.db`
  - `TLS_CERT_FILE=/certs/tls.crt`
  - `TLS_KEY_FILE=/certs/tls.key`
- **磁碟區**：
  - `./data:/var/lib/rtmp-relay`：SQLite 資料庫（`data/` 已列入 `.gitignore`）。
  - `./certs:/certs:ro`：請把 Caddy 簽發的憑證放成 `certs/tls.crt` 與 `certs/tls.key`；更新檔案後下一個 TLS 連線即生效，免重啟容器。
- **想改用明文 RTMP（1935）**：若不用 RTMPS，在 `.env` 設 `RTMPS_ENABLED=false`（或同時設 `RTMP_ALLOW_PLAINTEXT=true`），並取消註解 [`docker-compose.yml`](docker-compose.yml) 中的 `1935:1935` 對應。

### 停止與更新

- **停止**：`docker compose down`
- **套用新設定或更新版本**：`docker compose up -d --build`

資料庫存在 `./data`，重建容器不會影響既有資料。

## 設定（環境變數）

完整範例與註解見 [`deploy/env.example`](deploy/env.example)（註：該範例預設為 VPS 正式環境開啟 `RTMPS_ENABLED=true`，下表列出的是程式內預設值）。

### 基本

| 變數 | 預設值 | 說明 |
|---|---|---|
| `HTTP_ADDR` | `127.0.0.1:8080` | WebUI／API／HTTP-FLV 監聽位址；正式環境交由 Caddy 反代，維持在 loopback |
| `PUBLIC_DOMAIN` | `""` | WebUI 顯示 OBS 網址用的網域，同時固定 Passkey 的 WebAuthn RP ID；留空時依請求 Host／scheme 推導 |
| `DB_PATH` | `./data/rtmp-relay.db` | SQLite 資料庫檔案路徑 |

### RTMPS／RTMP 入站

| 變數 | 預設值 | 說明 |
|---|---|---|
| `RTMPS_ENABLED` | `false` | 是否啟用加密 RTMPS 入站；設為 `true` 時會自動停用明文 RTMP |
| `RTMPS_PORT` | `1936` | 加密 RTMPS 監聽埠 |
| `RTMPS_PUBLIC_HOST` | `""` | WebUI 顯示的 RTMPS 主機名稱，用於對外經 SNI 分流代理（例如 HAProxy 443 → 本機 1936）的情境；留空時沿用 `PUBLIC_DOMAIN` |
| `RTMPS_PUBLIC_PORT` | `0` | WebUI 顯示的 RTMPS 埠（例如 `443`）；`0` 表示沿用 `RTMPS_PORT` |
| `RTMPS_PROXY_PROTOCOL` | `false` | 設為 `true` 時，RTMPS 監聽在 TLS 握手前要求 PROXY protocol v1／v2 標頭（供本機／內網反向代理如 HAProxy 的 `send-proxy-v2` 使用）；解析出的來源位址會成為推流者的 `remote_addr`（活躍串流的「推流來源 IP」、告警與稽核都會顯示真實用戶端 IP）。Fail-closed：非 `RTMPS_PROXY_PROTOCOL_TRUSTED` 的連線直接關閉、沒有合法標頭的連線 TLS 握手失敗 |
| `RTMPS_PROXY_PROTOCOL_TRUSTED` | `""`（僅 loopback：`127.0.0.0/8`、`::1/128`） | 允許送出 PROXY 標頭的來源 IP／CIDR 清單（逗號分隔）；HAProxy 與 rtmp-relay 同機時留空即可 |
| `TLS_CERT_FILE` | `""` | TLS 憑證檔路徑（`.crt`） |
| `TLS_KEY_FILE` | `""` | TLS 私鑰檔路徑（`.key`） |
| `RTMP_ENABLED` | `true` | 是否啟用明文 RTMP 入站（啟用 RTMPS 時會自動停用） |
| `RTMP_PORT` | `1935` | 明文 RTMP 監聽埠 |
| `RTMP_ALLOW_PLAINTEXT` | `false` | 是否在啟用 RTMPS 的同時仍開放明文 RTMP（不建議，金鑰與影音會以明文傳輸） |
| `INGEST_GRACE_PERIOD_SEC` | `10` | 推流端非預期斷線後保留工作階段、預覽與轉推連線等待重連的秒數（上限 600）；`0` 代表停用斷線緩衝、立即收尾。正常停止推流、管理員踢流與伺服器關閉不受影響 |

### 帳號與安全

| 變數 | 預設值 | 說明 |
|---|---|---|
| `JWT_SECRET` | （啟動時隨機產生） | JWT 簽名密鑰；正式環境請固定，否則重啟後登入失效。`replace-with...` 佔位值會被忽略並改用隨機密鑰 |
| `ADMIN_USERNAME` | `admin` | 初始管理員帳號，只在資料庫沒有任何使用者時建立 |
| `ADMIN_PASSWORD` | （隨機產生並印出） | 初始管理員密碼（8–72 bytes），只在資料庫沒有使用者時套用；`replace-with...` 佔位值會在啟動時被拒絕 |

### 轉推

| 變數 | 預設值 | 說明 |
|---|---|---|
| `RELAY_ALLOW_PRIVATE_NETWORKS` | `false` | 是否允許轉推目標指向 loopback／私有／link-local 位址；僅供本機測試，正式環境請保持 `false` 以防 SSRF（伺服器端請求偽造） |
| `RELAY_MAX_RETRIES` | `10` | 可重試錯誤連續失敗幾次後停止重連並進入 `error` 狀態；`0` 代表不限次數。一次失敗指連線失敗，或連上後不到 30 秒就斷線（穩定連線 30 秒以上會重新計數）。永久性錯誤一律立即停止，不受此值影響 |

### 告警（Webhook）

| 變數 | 預設值 | 說明 |
|---|---|---|
| `ALERT_COOLDOWN_SEC` | `60` | 同一條告警（同 webhook + 事件 + 對象）的最短發送間隔秒數；`0` 代表關閉冷卻 |
| `ALERT_STALL_SEC` | `15` | 已連線的推流連續幾秒沒有影音封包就發出 `ingest.stalled` 告警；`0` 代表停用停滯監控 |
| `ALERT_ALLOW_PRIVATE_NETWORKS` | `false` | 是否允許 webhook 網址（與 Telegram API）指向 loopback／私有／link-local 位址；僅供本機測試，正式環境請保持 `false` 以防 SSRF |

### 錄影備份（DVR）

| 變數 | 預設值 | 說明 |
|---|---|---|
| `RECORD_ENABLED` | `false` | 是否啟用本地 FLV 備份錄影（全域總開關）；關閉時不論金鑰設定都不錄影 |
| `RECORD_DIR` | `./data/recordings` | 錄影檔輸出目錄（`deploy/rtmp-relay.service` 部署時請用 `/var/lib/rtmp-relay/recordings`，見 `deploy/env.example`）；檔名只含金鑰資料列 ID、UTC 片段開始時間、執行期 stream id 與隨機後綴，不含推流金鑰明文 |
| `RECORD_MAX_SIZE_MB` | `0` | 單一錄影檔（或分段）大小上限（MiB）；`0` 代表不限。未啟用分段時達到上限會收尾停止，串流的 `recording.state` 顯示 `limit_reached`（`stream.state` 仍是直播／重連狀態）；啟用分段時則在達到上限前輪替下一段，錄影持續 |
| `RECORD_MAX_TOTAL_GB` | `10` | 錄影目錄總容量上限（GiB）；`0` 代表不限。達到上限時停止錄影（`recording.state=limit_reached`）。上傳成功刪除本地檔後會釋放額度 |
| `RECORD_RETENTION_DAYS` | `0` | 自動刪除超過天數的 `.flv` 錄影檔（啟動時與每小時清理；待上傳／上傳中的檔案不會被清）；`0` 代表永久保留 |
| `RECORD_SEGMENT_MINUTES` | `0`（兩個分段變數都未設定且啟用雲端上傳時為 `10`） | 連續錄影每幾分鐘切換成新的 FLV 片段；`0` 為不依時間分段。每段獨立可播放，上傳佇列以段為單位 |
| `RECORD_SEGMENT_SIZE_MB` | `0`（兩個分段變數都未設定且啟用雲端上傳時為 `512`） | 單一片段達到此大小（MiB）時切換下一段；`0` 為不依大小分段。與時間條件先到者為準 |
| `RECORD_CLOUD_ENABLED` | `false` | 是否把收尾的錄影（或每一段）以外部 rclone CLI 上傳到雲端；需同時 `RECORD_ENABLED=true` 並設定 `RECORD_CLOUD_REMOTE` |
| `RECORD_CLOUD_REMOTE` | （空） | rclone 目的地基底，例如 `gdrive:rtmp-recordings`、`s3:bucket/prefix`；每個檔案上傳到 `<remote>/<檔名>`。只接受具名 remote 或本機路徑，拒絕內嵌參數（`,key=...`）與 `..` 路徑 |
| `RECORD_CLOUD_RCLONE_BIN` | `rclone` | rclone 執行檔路徑（服務依照 rclone 設定檔讀取 remote；需可由服務使用者執行） |
| `RECORD_CLOUD_RCLONE_CONFIG` | （空） | 選用，傳給 rclone 的 `--config=<路徑>`；非空時需為絕對路徑且結尾 `.conf`；未設定時沿用 rclone 預設或 `RCLONE_CONFIG`／`RCLONE_CONFIG_<REMOTE>_*` 環境變數。建議放在 `/var/lib/rtmp-relay/rclone/rclone.conf`（OAuth 續期需要可寫） |
| `RECORD_CLOUD_KEEP_LOCAL` | `false` | `false`（預設）：上傳成功並寫入狀態後刪除本地檔；`true`：保留本地檔，僅上傳副本。以上傳當下的設定為準，之後改回 `false` 不會刪除先前保留的檔案（仍受 `RECORD_RETENTION_DAYS` 清理） |
| `RECORD_CLOUD_CONCURRENCY` | `1` | 同時進行的 rclone 上傳數（1–8） |
| `RECORD_CLOUD_MAX_ATTEMPTS` | `5` | 每個檔案最多自動嘗試次數（1–100）；用完後狀態為 `failed`，可在 WebUI「錄影」頁手動重試。rclone 永久性錯誤（exit code 2/3/4/6/7/8/10/11）不重試 |
| `RECORD_CLOUD_BWLIMIT` | （空） | 選用，rclone `--bwlimit` 值（例如 `10M`），限制上傳頻寬 |

### 稽核紀錄

| 變數 | 預設值 | 說明 |
|---|---|---|
| `AUDIT_LOG_RETENTION_DAYS` | `90` | 自動刪除超過天數的稽核紀錄（每次寫入稽核紀錄後清理）；`0` 代表不依天數刪除。上限 3650 |
| `AUDIT_LOG_MAX_ENTRIES` | `10000` | 最多保留最新幾筆稽核紀錄，超過時刪除最舊資料；`0` 代表不限筆數。上限 1000000 |

## 建置與開發

### 需求版本

| 工具 | 版本需求 | 備註 |
|---|---|---|
| Go | 1.26+ | `go.mod` 指定 `go 1.26.0` |
| Node.js | 22+ | 只有建置或修改前端時需要 |
| pnpm | 10 | CI 使用 `10.12.3` |

### Makefile 常用目標

```bash
make build-web     # 建置 Svelte 前端並輸出至 internal/api/dist（供 go:embed 嵌入）
make build-linux   # 交叉編譯單一靜態 Linux amd64 執行檔 -> bin/rtmp-relay-linux-amd64
make build         # 編譯本機平台執行檔 -> bin/rtmp-relay
make test          # 執行 go test ./... -count=1
make check         # 執行 go vet ./... 與前端 svelte-check
make clean         # 刪除 bin/ 編譯輸出
```

### 前端開發

```bash
cd web && pnpm dev
```

Vite 會把 `/api`、`/live` 與 WebSocket proxy 到 `127.0.0.1:8080`。

## 進階與行為細節

<details>
<summary>RTMPS 憑證尚未就緒或無效時的行為</summary>

- 設了 `RTMPS_ENABLED=true` 但啟動時找不到憑證、檔案損壞或埠被佔用，伺服器不會崩潰，也不會偷偷退回明文 RTMP。
- 背景會每 15 秒重試載入憑證與監聽，成功後自動啟用 RTMPS（免重啟），啟動時會印出 `WARNING: no ingest listener is active yet…`。
- WebUI 顯示的 OBS 位址與 `server-info` 的 `rtmps_enabled` 都反映實際監聽狀態；當沒有任何入站監聽器在線時，WebUI 會每 15 秒輪詢一次 `server-info`。
- 若 `TLS_CERT_FILE` 或 `TLS_KEY_FILE` 未設定，不會啟動背景重試，只會在 log 明確提醒設定不完整且明文 RTMP 已停用。

</details>

<details>
<summary>Passkey（WebAuthn）規則</summary>

- 需要安全上下文（HTTPS 或 `http://localhost`），不支援 IP 形式的 RP ID；設定 `PUBLIC_DOMAIN` 後固定為 `https://<PUBLIC_DOMAIN>`，不受請求的 `Host` 標頭影響。
- 註冊新 Passkey 前必須再輸入一次目前密碼；每個帳號上限 20 把（寫入資料庫交易內會再檢查一次）。
- `login/begin` 每 IP 每分鐘最多 60 次，超過會回傳 `429`。
- 登入成功會回寫簽章計數與 backup flags；若偵測到計數倒退，會記錄 clone warning，並透過序列化驗證避免並行登入遺失警告。
- Passkey 的公開金鑰與詮釋資料存於 SQLite 的 `passkeys` 表，隨使用者刪除一併清除。完整 API 流程見 [`docs/API.md`](docs/API.md)。

</details>

<details>
<summary>共享轉推目標與候選金鑰（多把金鑰同時開播）</summary>

- 同一個轉推目標可以套用到多把推流金鑰；**同一個目標同一時間只會建立一條轉推連線**，不會因為兩把金鑰一起開播而同時推兩份到同一個平台串流。
- 候選順序：① 若目標設定了「候選金鑰」且該金鑰正在直播並符合條件（目標已啟用、已有串流碼，且該金鑰對此目標的有效開關為開啟，見下方三層開關）→ 由候選金鑰推送；② 否則剛結束推送的原金鑰若在 15 秒內重新開播（例如同把金鑰重新推流、舊連線先收尾）且符合條件 → 由它取回；③ 否則目前正在推送的金鑰若仍符合條件就維持不變；④ 否則由**最早開播**且符合條件的金鑰推送。
- 其他同樣在直播、也套用此目標且有效的金鑰會顯示狀態 `standby`（候補待命），不建立對外連線、不計流量，也不影響它們推往其他未被佔用的目標；有效開關為關閉的直播金鑰則顯示 `disabled`，不參與推手選舉。
- 正在推送的金鑰結束（或目標被停用、串流碼被清除、金鑰取消套用、持久開關關閉、臨時開關關閉）時，會自動改由下一把符合條件的直播金鑰接手；接手的新連線一定等舊推送連線關閉後才建立。會影響多把直播金鑰的目標變更（停用／編輯／刪除／改綁定／換候選／匯入設定）會一次套用到所有相關金鑰後才重新選出推手，不會拿舊設定誤推。
- 在「轉推目標」頁的目標卡片（或「活躍串流」頁的待命卡片）可選取候選金鑰：候選金鑰正在直播且有效時，**直播中切換會立即熱切換**（舊的推送連線關閉、新的連線建立），不會中斷 OBS 推流；候選金鑰雖在直播但有效開關為關閉時，要等開關打開才會接手。選取「自動」則清除候選設定，目前推送中的金鑰會維持到結束，之後再由最早開播者接手。
- 候選金鑰被取消套用或刪除時，候選設定會自動清除；設定變更會記錄為 `relay.select_key` 稽核事件，設定匯出／匯入也會包含 `candidate_stream_key`。
- **開關分成「全域 → 預設 → 本次」**：① 目標卡片的**全域總開關**是總閘（停用後所有套用的金鑰都不推，任何臨時開關都不能繞過）；② 每把套用的金鑰各有自己的**持久預設**（存在資料庫，預設開啟；關閉只影響這把金鑰，其他金鑰照常，下次開播沿用）；③ 每次直播可再有**臨時覆蓋**（與預設不同時才存在）：直播中設定會立即生效（`live_override`），可一鍵「恢復預設」，該場結束或取消套用後消失（同把金鑰重新推流接手時保留）；離線金鑰設定則**排程到下一次開播**（`pending_override`，存在 `stream_key_relay_plans`），開播時在第一次推手選舉前就套用、只作用於該場，開播後自動清除；若開播時剛好有同把金鑰接手帶過來的 live 覆蓋，會以 live 覆蓋為準。
- **「建立本次直播」精靈**：「活躍串流」與「轉推目標」頁右上角都有入口；已啟用的已排程卡片與金鑰設定摘要列另有「修改設定」，直接跳到該金鑰的步驟 2。步驟 1 選推流金鑰（停用金鑰不可選；若只有一把可用金鑰會自動選取；已有設定的金鑰會標示「已有本次直播設定」與摘要數字，停用但仍有設定的金鑰另顯示摘要明細與就地取消）→ 步驟 2 對每個已套用目標直接切換「本次要推嗎？」，旁邊顯示目前預設開／關與是否已在本次覆蓋；與預設不同時才會出現「記住成預設」勾選（勾了就把持久預設改成這次的選擇，不再留臨時覆蓋）；全域停用的目標與他人管理的目標顯示唯讀且不會送出；已有設定時提示列會顯示「N 個臨時覆蓋 · N 個預設變更」、可還原預設的目標與還原後狀態，以及取消按鈕 → 步驟 3 只列出真正有變更的目標（直播中標示「立即套用」，離線金鑰標示「套用到下一次開播；結束後自動恢復預設」）；沒有變更時「套用」停用並提示返回上一步。若這次的選擇等於預設，會直接清除原本的臨時覆蓋／排程，而不是留下多餘的覆蓋狀態。在精靈內取消既有設定不會清掉尚未套用的草稿。
- **取消本次直播設定**：套用後的成功通知附「取消本次直播設定」，與其他取消按鈕一樣會取消該金鑰目前的整組設定（清除所有臨時覆蓋並還原可還原預設，並非只反轉單次調整）；也可從「活躍串流」的直播卡片（有臨時覆蓋或可還原預設時，卡片下方會說明取消的即時效果）、「活躍串流」的「已排程的下次直播設定」區塊（離線金鑰尚未套用的排程，含已停用的金鑰並標示停用徽章）、「轉推目標」頁每把金鑰的設定摘要列（在已套用狀態之前，附可還原預設的目標與還原後狀態），或精靈步驟 2 的提示列一鍵取消；有排程或設定摘要列的已啟用金鑰也可用「修改設定」直接調整。取消會清除該金鑰所有臨時覆蓋（排程與直播中的覆蓋，直播中立即熱套用並重新選出推手），並還原先前套用時「記住成預設」所改的持久預設——只還原之後沒有再手動改過的預設（可還原的預設記錄在 `stream_key_relay_plan_undo`）；目標全域總開關、綁定與其他金鑰不受影響。重複取消是安全的（沒有可取消的內容時回傳 0，通知改為資訊訊息說明已無可取消內容）；通知會標明金鑰名稱與清除／還原的數量，同一把金鑰只保留一則設定通知，對該金鑰取消或重新套用後舊通知會關閉，若該金鑰的設定已在他處變更，舊通知上的取消按鈕在送出前會重新確認並提示已失效而不會誤送。通知與提示按鈕在滑鼠停留或鍵盤聚焦時不會自動消失，按 Esc 可關閉；取消失敗時通知會保留按鈕供重試。每次取消記錄一筆 `stream_key.broadcast_plan_cancel` 稽核事件（無變更時附 `noop: true`）。
- **介面上的三態控制**：「活躍串流」卡片對每個目標提供「跟隨預設／開啟／關閉」三態分段控制；「轉推目標」頁則把每把金鑰拆成「預設」開關與獨立的「本次直播」覆蓋區（含「恢復預設」），離線金鑰若有排程會顯示「下次直播：已排程臨時開啟／關閉」並可單獨「清除排程」。切換持久開關、live 覆蓋與本次直播設定分別記錄為 `relay.binding_toggle`／`relay.live_toggle`／`stream_key.broadcast_plan` 稽核事件（絕不包含串流碼）。
- 等待一次性串流碼（`awaiting_secret`）的目標不會啟動任何推送，也不會進入候補狀態。

</details>

<details>
<summary>一次性串流細節</summary>

- 勾選一次性串流的目標，建立時可以不填串流碼，此時狀態為 `awaiting_secret`，不會啟動轉推 worker。
- 開播前或直播中填入串流碼都會生效；直播中設定會立即熱啟動轉推。
- 來源直播結束時會自動清除本場使用的串流碼（伺服器重啟造成的關閉不會清除）；若直播中把既有串流碼改成新碼，新碼會視為下一場預填而保留。
- 當同一個目標套用到多把推流金鑰時，所有金鑰共用同一組串流碼，只要仍有其他金鑰正在直播，就會保留到最後一把結束才清除。
- 單純編輯名稱／網址或切換開關不會覆寫已清除的串流碼，必須明確輸入新碼才會更新。

</details>

<details>
<summary>推流端斷線緩衝（Ingest Grace Period）</summary>

- 只有「非預期斷線」（網路中斷、編碼器崩潰）才會進入緩衝狀態；推流端正常停止（`FCUnpublish`）、管理員踢流、停用／輪替金鑰、停用帳號、重複推流取代與伺服器關閉都會立即收尾。
- 緩衝期間串流狀態為 `reconnecting`（WebSocket 每秒推送，API 另附 `grace_until` 截止時間）：預覽觀眾與所有轉推 worker 保持連線，`ingest.stalled` 停滯監控暫停。
- 同一把推流金鑰在時限內重新連上時會接回原本的串流工作階段（同一個 stream id、不重建轉推 worker）：新的 metadata 與 Sequence Headers 會照常送往各平台（舊 epoch 快取的檔頭與佇列封包會丟棄，避免新舊混送），轉推時間戳會從最後送出的時間繼續遞增，不會因推流端時鐘歸零而倒退；進行中的 HTTP-FLV 預覽回應會在 epoch 切換時正常結束，播放器重連後取得符合新推流軌道（例如開關麥克風）的 FLV 標頭與新時間軸。
- 超過時限仍未重連：串流自 Hub 移除、預覽中斷、轉推 worker 關閉、一次性串流碼依既有規則清除，並發出 `ingest.disconnected` 告警（持續時間計算到斷線當下）。
- 設 `INGEST_GRACE_PERIOD_SEC=0` 可關閉緩衝，恢復斷線即收尾的行為。

</details>

<details>
<summary>本地 FLV 備份錄影（DVR）與雲端歸檔（rclone）</summary>

- 全域總開關是 `RECORD_ENABLED`（預設 `false`）；開啟後每把推流金鑰預設錄影，可在推流金鑰的編輯視窗逐把開關（`record_enabled`），直播中切換會立即開始／收尾當場錄影。
- 錄影直接寫入 FLV 容器（Header、onMetaData、Sequence Headers、連續 Tag），開錄時若已錯過關鍵影格會先等下一顆關鍵影格才寫入影像；推流端在斷線緩衝期間重連接回時，同一場錄影會持續、時間戳保持單調遞增，不會切成兩個檔。
- 寫檔由每場錄影獨立的 goroutine 與有界佇列（512 個封包）負責；佇列滿載時只會丟棄錄影封包並在收尾 log 記錄，RTMP 入站、預覽與轉推完全不受影響。
- 推流正常結束、管理員踢流、斷線緩衝逾時或伺服器優雅關閉時都會 flush 並關閉檔案；大小上限（`RECORD_MAX_SIZE_MB`／`RECORD_MAX_TOTAL_GB`）達到時收尾目前檔案並將 `recording.state` 標為 `limit_reached`（不影響串流本身），WebUI 的活躍串流頁會標示錄影狀態與容量上限警告。
- 超過 `RECORD_RETENTION_DAYS` 的錄影檔會在啟動與每小時自動清除；`RECORD_DIR` 內的檔案請視為備份資料，自行搭配磁碟監控。
- **雲端歸檔**：`RECORD_CLOUD_ENABLED=true` 時，每個收尾的 FLV（或每一段）會以 `rclone copyto` 上傳到 `RECORD_CLOUD_REMOTE`。系統用外部 rclone 執行檔（需自行安裝並設定 remote），因此支援 rclone 的所有後端（Google Drive、S3、Cloudflare R2、OneDrive、WebDAV…），本專案維持純 Go、零 CGo。
- **磁碟空間有限時**：啟用雲端上傳但未設定分段時，預設每 10 分鐘或 512 MiB 切一段（先到者為準），一段收尾後立即上傳，成功並寫入 `uploaded` 狀態後刪除本地檔（`RECORD_CLOUD_KEEP_LOCAL=false`）。本機同時只會保留正在錄的片段與尚未上傳完成的片段；上傳失敗的片段會留著並自動退避重試（`RECORD_CLOUD_MAX_ATTEMPTS`），用完後在「錄影」頁可手動重試。
- 上傳佇列與歷史存在 SQLite（`recording_uploads` 表，行程重啟後接續）；`RECORD_DIR` 裡沒有紀錄的既有 `.flv` 檔會在啟動時自動加入佇列。空片段（只有檔頭／Sequence Headers、沒有任何影音封包）會被刪除且不上傳；寫檔錯誤收尾的片段只留本地、不自動上傳（雲端上傳啟用時會記為 `failed` 紀錄，之後啟動也不會被接手）。待上傳／上傳中的檔案不會被保留期限清理，寫入錯誤或永久失敗的檔案才會在期滿後被清。尚未上傳的紀錄（pending／failed）重試時會使用當下設定的 `RECORD_CLOUD_REMOTE`；已上傳的歷史保留當時的路徑。
- **WebUI 設定（管理員）**：側邊欄「系統設定」（`/settings`）的「錄影與雲端上傳」表單可調整本地錄影開關、單檔／總容量上限、保留天數、分段分鐘數／大小與全部雲端上傳選項（`RECORD_ENABLED`、`RECORD_MAX_SIZE_MB`、`RECORD_MAX_TOTAL_GB`、`RECORD_RETENTION_DAYS`、`RECORD_SEGMENT_MINUTES`、`RECORD_SEGMENT_SIZE_MB`、`RECORD_CLOUD_*`；**`RECORD_DIR` 仍只由環境變數決定，重啟前固定在啟動時的目錄**）。環境變數作為預設值，WebUI 存下的逐欄覆寫存在 SQLite `recording_settings`（可逐欄改回「跟隨環境變數」或整頁重設）。儲存後**免重啟立即套用**：錄影開關／容量上限／保留天數／分段會即時生效（停用時進行中的錄影會正常收尾），雲端選項變更會重建上傳管理員（進行中的 rclone 會取消並以新設定續傳；重建期間不會把正在寫入的錄影檔當成待上傳檔案）。規則：關閉本地錄影時雲端上傳一律停用；若環境變數或既有覆寫組合無效（例如環境開雲端但關錄影），伺服器會停用雲端／回落至安全的環境預設值而不是失效開放，API 會以 `adjusted: true` 標示並在啟動 log 警告。同一頁也可開啟 **「rclone 設定精靈」**：選擇服務商（Google Drive、OneDrive、Dropbox、Amazon S3、Cloudflare R2、S3 相容〔MinIO／Wasabi 等〕、WebDAV〔Nextcloud 等〕或本機資料夾）→ 填寫欄位（remote 名稱、bucket／資料夾、金鑰；OAuth 服務附 `rclone authorize "<type>"` 指令引導貼上 token JSON；WebDAV 密碼由伺服器端以 `rclone obscure` 編碼）→ 「測試連線」以暫存私有設定執行 `rclone mkdir` → 「寫入並套用」把設定區段合併進既有 `rclone.conf`（保留其他區段與註解、原子寫入 0600），並把 `cloud_remote`／`rclone_config`（可選同時啟用雲端上傳）存成覆寫即時套用；所有欄位僅接受白名單鍵值，憑證只寫不讀。同一頁另可手動寫入整個 rclone 設定檔內容（只寫不讀；`rclone_config` 僅接受絕對路徑且結尾 `.conf`，上層目錄需存在且服務使用者可寫）、「測試目的地」按鈕（執行 `rclone mkdir <remote>` 驗證已儲存的 binary／設定檔／憑證）與「重設為環境變數預設」。所有變更（含測試失敗）都會寫入稽核紀錄（`recording.settings_update`／`recording.settings_test`／`recording.rclone_config_update`），且僅管理員可見。
- **正式機（systemd，服務使用者 `caddy`）設定**：rclone 設定檔請放在 `/var/lib/rtmp-relay/rclone/rclone.conf`（`ProtectHome=true` 下無法讀 `~/.config/rclone`；OAuth remote 續期需要可寫，該目錄已在 `ReadWritePaths` 內），`chown -R caddy:caddy`、權限 `0600`；並設定 `RECORD_CLOUD_RCLONE_CONFIG=/var/lib/rtmp-relay/rclone/rclone.conf`（或改用 `RCLONE_CONFIG_<REMOTE>_*` 環境變數）。rclone 子行程只會繼承必要環境變數與 `RCLONE_*`，不會看到 `JWT_SECRET`／`ADMIN_PASSWORD` 等伺服器秘密。
- 雲端設定範例（Google Drive）：在伺服器以 `sudo -u caddy rclone --config /var/lib/rtmp-relay/rclone/rclone.conf config` 授權後，於 env 加 `RECORD_CLOUD_ENABLED=true`、`RECORD_CLOUD_REMOTE=gdrive:rtmp-recordings`；重新啟動服務即生效。小磁碟建議同時調低 `RECORD_MAX_TOTAL_GB`（例如 4）並設 `RECORD_RETENTION_DAYS=7`。

</details>

<details>
<summary>稽核紀錄與設定匯出／匯入</summary>

- 稽核紀錄涵蓋：`user.create`／`user.update`（含停用）／`user.password_reset`／`user.delete`、`passkey.create`／`passkey.delete`、`stream_key.create`／`stream_key.update`／`stream_key.regenerate`／`stream_key.delete`／`stream_key.broadcast_plan`／`stream_key.broadcast_plan_cancel`、`relay.create`／`relay.update`／`relay.delete`／`relay.bind`／`relay.unbind`／`relay.bindings_update`／`relay.binding_toggle`／`relay.live_toggle`／`relay.toggle`／`relay.restart`／`relay.select_key`、`webhook.create`／`webhook.update`／`webhook.delete`／`webhook.test`、`recording.upload_retry`（雲端錄影手動重試）與 `config.import`。
- 只有管理員可查詢 `GET /api/v1/audit-logs`；篩選條件（`q`、`actor`、`action`、`target_type`、`result`）與 `limit`（1–200）／`offset` 分頁見 [`docs/API.md`](docs/API.md)。留存量由 `AUDIT_LOG_RETENTION_DAYS` 與 `AUDIT_LOG_MAX_ENTRIES` 控制，兩者皆為 `0` 時不自動清理。
- Detail 只記錄白名單欄位（例如 `fields`、`kind`、`enabled`、`added`／`updated`／`skipped` 統計），`password`、`secret`、`token`、`stream_key`、`url`、`hash` 等敏感鍵與其值會被剝除；推流金鑰、轉推串流碼、Webhook URL／密鑰／Bot Token 與密碼雜湊不會出現在稽核紀錄、匯出檔或錯誤訊息中。
- 匯出（`GET /api/v1/config/export`）固定省略 `users.password_hash`、`stream_keys.stream_key`、`relays.stream_secret`、`relays.rtmp_url_userinfo`、`relays.rtmp_url_query`、`webhooks.url`、`webhooks.secret`、`webhooks.bot_token`，並在 `omitted_fields` 明確標示；`rtmp_url` 只輸出不含帳密的基準網址（若原本網址夾帶 userinfo／query token 會被剝除）。設定過候選金鑰的轉推目標會以 `candidate_stream_key`（擁有者＋app 名稱＋金鑰標題）一併匯出；每筆套用（binding）也會帶上自己的持久開關 `is_enabled`（舊備份沒有此欄位時：新綁定預設開啟、既有綁定維持原開關；匯入明確的 `is_enabled` 可更新既有套用的開關並即時套用，失敗會回滾）。
- 匯入（`POST /api/v1/config/import`，上限 1 MiB、拒絕未知欄位）比對身分：使用者以 `username`、推流金鑰與轉推目標以擁有者＋app／平台＋名稱、Webhook 以名稱、綁定以兩端參照。既有使用者一律跳過（不覆寫密碼或角色）；新建使用者沒有可用密碼，需由管理員重設。新建推流金鑰會自動產生新的 `sk_` 密鑰；更新既有金鑰只調整啟用與錄影旗標，不覆寫原密鑰。檔案內重複的推流金鑰／轉推目標／Webhook 身分（或資料庫已有多筆相符）會跳過並警告，因此含重複身分的正常匯出檔仍可安全重匯。轉推網址若原本夾帶 userinfo／query，匯入相同基準網址時會保留原值；網址變更時會清除並警告。
- 新轉推目標與 Webhook 因未匯出秘密而強制以停用狀態建立並附警告（一次性轉推目標可保持啟用）；既有目標有秘密時保留原值、只更新名稱／網址／旗標。同名但種類不同的 Webhook、或資料庫中已有多筆相符項目會被跳過並警告；匯入不會刪除匯出檔未列出的既有資料。dry-run 不寫入也不記稽核，正式套用會記一筆 `config.import`。

</details>

<details>
<summary>Webhook 告警與轉推重連策略</summary>

- 事件：`ingest.disconnected`（推流非預期斷線，例如網路中斷或編碼器崩潰；推流端正常結束推流（`FCUnpublish`）、管理員踢流、金鑰輪替、停用帳號、重複推流取代與伺服器關閉都不會觸發）、`ingest.stalled`（推流仍在線但沒有影音封包）、`relay.disconnected`（轉推連線中斷）、`relay.retry_exhausted`（永久性錯誤或連續失敗達 `RELAY_MAX_RETRIES` 後停止重連）、`tls.reload_failed`（RTMPS 憑證載入或熱重載失敗）與 `webhook.test`（測試通知，不受事件訂閱與冷卻限制）。
- Generic webhook 以 JSON POST 送出，標頭帶 `X-RTMP-Relay-Event` 與 `X-RTMP-Relay-Signature: sha256=<HMAC-SHA256(body, secret)>`（未設定密鑰時不帶簽章標頭）；Discord 與 Telegram 會轉成各自的訊息格式。
- 告警內容已去除推流金鑰、轉推密鑰與網址中的敏感片段；API 回應只顯示遮罩後的 URL、密鑰與 Bot Token，編輯時留空即保留原值。
- 出站請求在解析 DNS 後檢查實際 IP，預設阻擋 loopback／私有／link-local 位址，避免 webhook 成為 SSRF 跳板；轉址只跟隨同 scheme、同主機且最多 3 跳，並移除 `Referer`，避免把帶有 token 的 webhook URL 或告警內容送到其他來源。
- 轉推錯誤分類：平台 `onStatus` 拒絕（例如 `NetStream.Publish.BadName`）、目標位址被封鎖或網址格式無效屬於永久性錯誤，立刻停止重連；連線被拒、逾時、中途斷線等屬於可重試錯誤，以指數退避重連。詳細欄位見 [`docs/API.md`](docs/API.md)。

</details>

<details>
<summary>安全機制</summary>

- 登入失敗過多會暫時鎖定（回傳 `429` 與 `Retry-After`，並限制 bcrypt 併發數量）；Passkey 登入失敗依 IP 計數。
- 登出或管理員重設密碼會立即讓該使用者先前簽發的所有 JWT 失效；停用或刪除帳號會同步踢除進行中的推流與 WebSocket 連線。
- `?token=` 查詢參數僅允許用於 WebSocket 與 HTTP-FLV；REST API 只接受 Cookie 或 `Authorization` 標頭。
- 更多驗證、CSRF 與去識別化規則請參考 [`docs/API.md`](docs/API.md) 與 [`deploy/env.example`](deploy/env.example)。

</details>

## 目錄結構

| 路徑 | 說明 |
|---|---|
| `cmd/server/` | 程式入口：資料庫、RTMP／RTMPS 監聽、HTTP 服務、優雅關閉、一次性串流生命週期、停滯監控與告警事件組裝 |
| `internal/config/` | 環境變數讀取與預設值 |
| `internal/db/` | 純 Go SQLite（`modernc.org/sqlite`）Schema 與 Migration |
| `internal/auth/` | JWT、bcrypt 與 RBAC 權限中介層 |
| `internal/rtmp/` | 純 Go RTMP／RTMPS 引擎（握手、Chunk、AMF0、Hub、Client、轉推管理、錯誤分類、憑證熱載入） |
| `internal/alert/` | 告警管理：有界佇列、冷卻、Generic／Discord／Telegram 格式化與 SSRF 安全 HTTP 客戶端 |
| `internal/flv/` | HTTP-FLV 即時封裝，提供 FLV Header／Tag 編碼給錄影使用 |
| `internal/record/` | 本地 FLV 備份錄影（DVR）：非阻塞佇列、單場 goroutine、分段、容量上限與過期清理 |
| `internal/recordupload/` | 雲端錄影上傳：rclone CLI 佇列、重試退避、SQLite 狀態、本地刪除與路徑/錯誤清理 |
| `internal/api/` | REST API、WebSocket、存取日誌與靜態檔服務（前端 `dist` 由 `go:embed` 嵌入） |
| `web/` | Svelte 5 + Vite + Tailwind CSS v4 前端原始碼 |
| `deploy/` | `Caddyfile.example`、`rtmp-relay.service`、`env.example` |
| `docs/` | `API.md` 與 WebUI 截圖 |
| `Dockerfile` / `docker-compose.yml` | 容器多階段建置與 Compose 部署設定 |

## 測試

執行 `make test`（即 `go test ./... -count=1`），主要涵蓋：

- **協定與串流引擎**：AMF0 編解碼、Chunk Stream 分段與重組、握手、時間戳處理、`CertReloader` 憑證熱載入與併發、Hub 非阻塞轉發與 GOP Cache、重複推流踢舊連線、轉推佇列丟幀策略、HTTP-FLV 封裝。
- **本地雙埠模擬轉推**：主推流同步轉推到兩個模擬平台，驗證單一平台斷線後自動重連並補發 Sequence Headers（不影響主推流與另一平台），以及直播中熱新增、熱停用與強制重連。
- **認證、API 與設定**：JWT／bcrypt／RBAC、Passkey 完整流程（註冊、登入、防重放、限流、上限、RP ID）、帳號停用踢流、推流金鑰與轉推權限／密鑰遮罩、一次性串流與多金鑰共用清除規則、共享轉推目標的單一推送仲裁（候選金鑰設定／熱切換、先開播優先、自動接手、待命狀態、匯入匯出候選參照）、存取日誌與遮罩、WebSocket 統計與使用者過濾、RTMPS 啟用時自動停用明文 RTMP 的設定判斷。
- **告警與轉推錯誤處理**：Generic／Discord／Telegram 格式與 HMAC 簽章、冷卻與佇列滿載丟棄、SSRF 位址檢查、測試通知、告警事件組裝與去重、非預期斷線與主動停止的區分、停滯監控與恢復、永久性錯誤立即停止、重試上限與一次性串流提示、錯誤訊息敏感資料去除、Webhook CRUD API 與遮罩。
- **斷線緩衝（Grace Period）**：Hub 狀態機（live／reconnecting／結束）、時限內重連接回同一工作階段且不重建轉推 worker、時間戳不倒退（轉推跨 epoch 單調遞增、HTTP-FLV 於 epoch 切換時正常結束讓播放器重連）、重連時更新推流來源位址與標題、超過時限關閉訂閱與轉推並清除一次性串流碼、緩衝期間踢流立即原子收尾（含伺服器關閉時一併收尾緩衝串流並拒絕晚到的推流）、重連與踢流競態不會留下殭屍推流、停滯監控不誤報。
- **操作稽核與設定備份**：稽核紀錄寫入與篩選分頁、各類變更操作的 action／失敗狀態碼、敏感值遮罩、留存筆數與天數清理、設定匯出不含任何秘密與 `omitted_fields`、匯入 dry-run 與正式套用、冪等重匯、使用者／金鑰／轉推／Webhook 規則與警告、SSRF 與欄位驗證、1 MiB 上限、schema 版本與未知欄位拒絕。
- **本地 FLV 備份錄影（DVR）**：預設關閉；輸出檔案含有效 FLV Header、metadata、Sequence Headers 與連續 Tag、檔名不含推流金鑰、跨斷線緩衝重連時間戳單調、mid-GOP 開錄等待關鍵影格、單檔與總容量上限停止錄影並標示 `limit_reached`、慢速磁碟佇列滿載時丟棄錄影封包而不阻塞 Hub 廣播、過期檔案清理、推流結束與優雅關閉時 flush 收尾、逐把金鑰開關與直播中熱切換、API `recording` 狀態與 `record_enabled` 欄位。
- **雲端錄影歸檔（rclone）**：分段輪替（時間／大小）與獨立可播放片段、片段檔名唯一（刪除本地後仍不重複）、空片段丟棄、完成回呼與保護清單；rclone 參數（旗標在 `--` 前）、成功上傳後刪本地、保留本地、暫時性失敗指數退避後成功、永久性錯誤立即失敗、錯誤訊息遮罩（remote／路徑／憑證）、重試 API 原子狀態轉換與權限、啟動復原（pending／uploading／本地遺失／已上傳本地清理／未追蹤檔案接手）、關閉取消中斷上傳並重啟續傳、rclone 子行程環境變數白名單、真實 rclone 本機複製整合測試，以及錄影列表 API 權限／篩選／分頁／統計與稽核紀錄。

## CI 與 Release

GitHub Actions（[`.github/workflows/ci.yml`](.github/workflows/ci.yml)）在 push 到 `main` 與 pull request 時執行兩個 job：

- **Go**：`gofmt` 檢查、`go mod tidy -diff`、`go vet ./...`、`go test -race ./... -count=1` 與 Linux amd64 靜態建置。
- **Web**：`pnpm install --frozen-lockfile`、`pnpm check`、`pnpm build`，並驗證提交的 `internal/api/dist` 與前端原始碼同步。

推送 `v*` tag（例如 `git tag v1.0.0 && git push origin v1.0.0`）會觸發 [`.github/workflows/release.yml`](.github/workflows/release.yml)：執行測試後以 `CGO_ENABLED=0` 建置 Linux `amd64`／`arm64` 靜態執行檔，透過 `-ldflags -X main.version／main.commit／main.buildTime` 注入版本、commit 與建置時間（啟動 log 與 `GET /api/v1/server-info` 會顯示），產生 `SHA256SUMS` 並上傳到 GitHub Release。

## API

完整端點與資料格式見 [`docs/API.md`](docs/API.md)。

## License

[MIT](LICENSE) © 2026 Miku0139oao
