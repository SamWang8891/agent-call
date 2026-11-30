# ringme — 讓 agent 用 iPhone 原生來電打給你

> 工作名稱 `ringme`（可改）。本文件是施工規格，給 Claude Code 照著做。
> 本文件沒寫到的決策：選最簡單、之後可替換的做法，並記在 `docs/decisions.md`。

## 0. 一句話說明

任何程式（Hermes、cron、其他專案）呼叫 ringme 的 API → ringme 送 APNs VoIP push → iPhone 跳出 **CallKit 原生來電畫面**（鎖屏也會響）→ 接聽後播放語音、聽使用者回答，把結果（文字或音檔）交回給呼叫方。

ringme **不含 LLM**，它只提供「打電話」這個能力。要說什麼、要不要繼續聊，都由呼叫方決定。

### 預設決策（Sam 沒改之前照這個做）

| 項目 | 決定 | 理由 |
|---|---|---|
| Server 語言 | Go，單一 binary（server / CLI / MCP 都是子指令） | 好部署；跟 ML 有關的全部交給 OpenAI 相容的 HTTP 服務 |
| v1 音訊模式 | 半雙工、輪流講 | 不需要回音消除；有「處理中音效」的互動本來就是輪流講 |
| 音訊傳輸 | WebSocket（PCM） | iOS 原生 `URLSessionWebSocketTask`；避免 WebRTC 函式庫跟 CallKit 搶 audio session |
| STT / TTS | 一律呼叫 OpenAI 相容 API | 本地（speaches）和雲端（OpenAI、Groq…）只差 `base_url` |
| iOS 專案 | 用 XcodeGen 產生 `.xcodeproj` | 不手寫 pbxproj，Linux 上也能維護 |
| 發佈 | Xcode 直裝 / TestFlight 內部測試 / Ad Hoc | 不上架 |

---

## 1. 目標與非目標

### 目標
1. 用 PushKit + CallKit 讓 iPhone 響原生來電，盡量能把睡著的人叫醒（見 §5.4 升級階梯）。
2. 四種模式：`announce`、`voice`、`text`、`converse`（§5.3）。
3. 使用者講完到下一段語音之間，手機播放「處理中」音效（登登登登），蓋住 STT 和呼叫方思考的時間。
4. STT 可選本地 Whisper 或 API Whisper，TTS 也一樣；每通電話都可以個別指定。
5. 對外介面：REST API + SSE、webhook、CLI、MCP server（stdio 與 HTTP）。
6. 全部自架，沒有每分鐘計費。

### 非目標（v1 不做）
- 全雙工、插話（barge-in）、串流 STT：留給 v2（§18 M6）。
- 打一般電話號碼（PSTN）。
- 上架 App Store、多租戶、Android。

---

## 2. 使用情境

| # | 情境 | 呼叫方式 |
|---|---|---|
| U1 | 行事曆提醒：會議前 10 分鐘打來念一句，要求確認 | `mode=announce`、`ack=true` |
| U2 | 叫醒：沒接就重撥，最後升級成鬧鐘 | `priority=urgent` + `ring.retries` |
| U3 | 問一句話，拿文字回來（「要延後嗎？」） | `mode=text` |
| U4 | 錄一段語音回覆交給別的程式 | `mode=voice` |
| U5 | 跟 Hermes 多輪對話 | `mode=converse`，之後每回合 `POST /turn` |

---

## 3. 架構

```
 Hermes / cron / 其他專案
   │  MCP（stdio / HTTP）  REST + SSE  CLI  webhook
   ▼
┌────────────────────── ringme serve（Go）──────────────────────┐
│ api/       REST、SSE、/mcp                                     │
│ call/      通話狀態機、turn 排程、重撥與升級                   │
│ apns/      VoIP push（HTTP/2 + JWT）                           │
│ media/     WebSocket 音訊 hub、earcon 指令                     │
│ vad/       端點偵測（使用者什麼時候講完）                      │
│ stt/ tts/  OpenAI 相容 client、TTS 快取                        │
│ textproc/  OpenCC、斷句、Whisper 幻覺過濾                      │
│ store/     SQLite（裝置、通話、turn、事件、錄音索引）          │
│ escalate/  Bark 等外部升級通道                                 │
└──────────────┬──────────────────────────────┬─────────────────┘
               │ APNs                         │ wss://…/v1/media/{call_id}
               ▼                              ▼
        Apple Push Service  ───────▶  iPhone app（PushKit + CallKit + AVAudioEngine）

 STT/TTS 後端（擇一或混用，只差設定）
   本地：speaches（faster-whisper + Kokoro / Piper），OpenAI 相容
   雲端：OpenAI、Groq 或任何 OpenAI 相容端點
```

---

## 4. Repo 結構

```
ringme/
├── plan.md
├── README.md
├── docker-compose.yml
├── config.example.yaml
├── .gitignore                  # 先寫好：secrets/、*.p8、.env、data/
├── docs/
│   ├── decisions.md            # 施工中的決策紀錄
│   ├── spike-results.md        # M0 實機測試結果
│   ├── hermes.md               # Hermes 接法
│   └── ios-setup.md            # .p8、XcodeGen、安裝方式、手動測試清單
├── api/
│   ├── openapi.yaml            # REST 合約（最先寫）
│   └── media-protocol.md       # WS 訊息定義（與 §8 一致）
├── server/                     # Go module
│   ├── Dockerfile
│   ├── cmd/ringme/main.go      # 子指令：serve / call / device / mcp / test-push / fake-device
│   └── internal/
│       ├── api/  call/  apns/  media/  vad/
│       ├── stt/  tts/  textproc/
│       ├── store/  escalate/  config/  auth/  metrics/
│       └── e2e/                # 端對端測試（fake APNs + fake device）
├── ios/
│   ├── project.yml             # XcodeGen
│   └── RingMe/
│       ├── App/                # RingMeApp.swift、設定頁、log viewer
│       ├── Push/               # PushKitManager.swift
│       ├── Call/               # CallManager.swift（CXProvider / CXCallController）
│       ├── Media/              # MediaSession.swift（WebSocket）、AudioEngine.swift、Earcons.swift
│       ├── Alarm/              # AlarmEscalation.swift（iOS 26+，視 M0 結果）
│       ├── Net/                # API client、Keychain
│       └── Resources/Sounds/   # ringtone.caf、listen_beep.caf、processing_loop.caf、done.caf、error.caf
└── tools/
    ├── gen_earcons.sh          # 用 ffmpeg 合成所有提示音（不使用任何外部素材）
    └── send_voip.sh            # 純 curl 版 VoIP push（M0 用）
```

---

## 5. 通話模型

### 5.1 狀態機

```
created ─▶ pushing ─▶ ringing ─▶ answered ─▶ active ─▶ ended
              │          │
              │          ├─(拒接)────────────────────────▶ ended(declined)
              │          └─(響鈴逾時)─▶ retry_wait ─▶ pushing …
              └─(ack 逾時)───────────▶ retry_wait
重撥用完 ─▶ escalating ─▶ ended(missed)
```

`active` 內部的子狀態（同一時間只會有一個）：
`playing` → `listening` → `processing` → (`waiting_caller` | `playing` | 結束)

| 狀態 | 進入條件 | 離開條件 |
|---|---|---|
| `pushing` | 送出 VoIP push | app 透過 WS 送 `hello`（→ `ringing`），或 `ack_timeout_s` 到 |
| `ringing` | 收到 `hello`（＝push 已送達、手機正在響） | `answered` / `declined` / `ring_timeout_s` 到 |
| `answered` | app 送 `answered`（audio session 已啟用） | 開始第一個 turn |
| `waiting_caller` | converse 模式中，這一回合的結果已交給呼叫方 | 呼叫方 `POST /turn` 或 `/hangup`，或 `caller_timeout_s` 到 |
| `ended` | 任一方掛斷或失敗 | — |

`end_reason`：`completed`、`hangup_user`、`hangup_caller`、`declined`、`missed`、`push_failed`、`caller_timeout`、`error`。

規則：
- 同一台裝置同時只能有一通進行中的通話；新的請求回 `409 device_busy`。
- 重撥沿用同一個 `call_id`，`attempt` +1，每次用新的 CallKit UUID。
- `declined` 預設不重撥（可用 `retry_on_decline` 改）。
- 伺服器判定 `missed` 的時間 = `ring_timeout_s` + 5 秒寬限。如果使用者在寬限之後才接，伺服器直接送 `hangup`。

### 5.2 Turn

一通電話由一連串 turn 組成。每個 turn 長這樣：

```jsonc
{
  "say": { "text": "九點有會議，要延後嗎？", "voice": "zh-TW-HsiaoChenNeural", "tts": "edge" },
  //  或 { "audio_url": "https://…/x.mp3" }
  //  或 { "audio_base64": "…", "format": "mp3" }
  "listen": {
    "return": ["text"],              // "text" | "audio"，可同時要
    "stt": "local",                  // 設定檔裡的 provider 名稱
    "language": "zh",
    "prompt": "以下是繁體中文的對話。",
    "max_seconds": 30,
    "silence_ms": 900,               // 安靜多久算講完
    "no_speech_timeout_s": 8,
    "reprompt": { "text": "我沒聽到，請再說一次。" }  // null = 不重問
  }
}
```

`say` 和 `listen` 都可以省略（只播或只聽）。省略的欄位用設定檔預設值。

Turn 結果：

```jsonc
{
  "call_id": "c_01JD…",
  "turn": 2,
  "result": {
    "kind": "speech",                // speech | no_speech | dtmf | hangup
    "text": "好，延到十點",
    "language": "zh",
    "audio_url": "https://ringme.example.com/v1/recordings/r_01JD….wav",
    "duration_ms": 2300,
    "dtmf": null,
    "stt_provider": "local",
    "stt_latency_ms": 420
  },
  "call_state": "waiting_caller"     // 或 "ended"
}
```

### 5.3 模式（＝第一個 turn 的預設組合 + 結束行為）

| mode | 行為 | 結束 |
|---|---|---|
| `announce` | 播 `say`。`ack=true` 時接著聽確認：講任何話或按 `1` 都算確認；沒確認就重播，最多 `repeat` 次 | 播完（或確認後）播 `goodbye`（可選）再自動掛斷 |
| `voice` | 播 `say` → 嗶 → 錄音，回傳音檔 | 自動掛斷 |
| `text` | 播 `say` → 嗶 → 錄音 → 處理音效 → STT，回傳文字 | 自動掛斷 |
| `converse` | 同 `text`，但結果交回後進入 `waiting_caller`，等呼叫方的下一個 turn | 呼叫方 `/hangup`、使用者掛斷，或 `caller_timeout_s`（預設 90）到了就念 `timeout_message` 再掛 |

小功能：
- 播放中按 `#`：跳過目前的播放，直接進入聽的階段。
- 按鍵（DTMF）由 `CXPlayDTMFCallAction` 取得，出現在 turn 結果的 `dtmf` 欄位。

### 5.4 叫醒的升級階梯

CallKit 來電受勿擾／專注模式管制，響鈴大約 60 秒會被系統停掉，靜音模式下可能只會震動（待 M0 確認）。所以「叫醒」要靠升級階梯，而不是一直響：

1. 第 1 次來電（`ring.timeout_s` 預設 45，**不可超過 55**）。
2. 等 `ring.retry_gap_s`（預設 90，**必須小於 180**，才能利用 iOS「允許重複來電」：3 分鐘內同一來源第二次來電不會被靜音）後重撥。
3. 重撥直到 `ring.retries` 用完。
4. AlarmKit 鬧鐘（iOS 26+，**能不能做由 M0 決定**）：app 收到第一次 push 時，排一個在「整個階梯結束時間」響的鬧鐘（payload 的 `alarm_at`）；接聽或拒接就取消。
5. 伺服器端外部通道（可選）：Bark critical alert。
6. 全部失敗 → `ended(missed)`，結果交回給呼叫方。

只有 `priority: urgent` 的通話才會走第 4、5 步；`normal` 只做 1–3。

### 5.5 提示音（earcons）

提示音全部打包在 app 裡，**在手機本地播放**，不受網路延遲影響。用 `tools/gen_earcons.sh`（ffmpeg）合成，再轉成 `.caf`。

| 檔名 | 用途 | 規格建議 |
|---|---|---|
| `ringtone.caf` | CallKit 來電鈴聲 | 吵、尖銳的鬧鐘型節奏，建議 ≤ 30 秒（會循環） |
| `listen_beep.caf` | 輪到使用者講話 | 880 Hz，150 ms，淡入淡出 |
| `processing_loop.caf` | 處理中（「登登登登」） | 四個短音（例：C5 E5 G5 C6，每個 90 ms、間隔 60 ms）+ 400 ms 靜音，可無縫循環 |
| `done.caf` | 收到確認 | 兩聲上行短音 |
| `error.caf` | 出錯 | 兩聲下行短音 |

播放規則（client 端）：
- 收到 `earcon {loop:true}` 就循環播放，直到收到 `earcon_stop`、`play_start`、`listen` 或 `hangup`。
- 伺服器送 `processing` 的時機：VAD 判定講完的那一刻（STT 開始之前）；converse 的 `waiting_caller` 期間持續播放。

---

## 6. REST API

先寫 `api/openapi.yaml`，server 和所有 client 都以它為準。

### 6.1 認證
- 呼叫方：`Authorization: Bearer <api_key>`。設定檔只存 API key 的 SHA-256。每個 key 有名字（例：`hermes`），會記在通話紀錄上。
- 裝置：配對後拿到 `device_secret`，只用來更新 push token、要求測試來電、以及 fake-push。
- 媒體 WebSocket：每通電話一個短期 `call_token`（§7.3）。

### 6.2 端點

| Method | Path | 誰呼叫 | 說明 |
|---|---|---|---|
| POST | `/v1/calls` | 呼叫方 | 建立通話。`?wait=true` 時會阻塞到第一個 turn 有結果或通話結束（最多 `wait_s`，預設 180） |
| GET | `/v1/calls/{id}` | 呼叫方 | 狀態、所有 turn 和結果 |
| GET | `/v1/calls/{id}/events` | 呼叫方 | SSE 事件流 |
| POST | `/v1/calls/{id}/turn` | 呼叫方 | 送下一個 turn；預設阻塞到結果出來（`?async=true` 立刻回） |
| POST | `/v1/calls/{id}/hangup` | 呼叫方 | body `{ "say": {…} }` 可選，先說再掛 |
| GET | `/v1/recordings/{id}.wav` | 呼叫方 | 下載錄音 |
| POST | `/v1/devices/pair` | app | 用配對碼註冊裝置 |
| PUT | `/v1/devices/{id}/token` | app | 更新 VoIP token |
| POST | `/v1/devices/{id}/test-call` | app | 「5 秒後打給我」 |
| GET | `/v1/devices` | 呼叫方 | 列出裝置 |
| DELETE | `/v1/devices/{id}` | 呼叫方 | 移除裝置 |
| GET | `/v1/devices/{id}/fake-push` | fake-device | 只在 `apns.driver: fake` 時存在，SSE 推送假的 push |
| GET | `/v1/media/{call_id}` | app | WebSocket 升級（§8） |
| POST/GET | `/mcp` | agent | MCP streamable HTTP（§11） |
| GET | `/healthz`、`/metrics` | 監控 | |

### 6.3 `POST /v1/calls` 請求

```jsonc
{
  "device": "sam-iphone",              // 省略時用 default_device
  "caller_name": "Hermes",             // 來電畫面顯示的名字
  "mode": "text",                      // announce | voice | text | converse
  "priority": "normal",                // normal | urgent
  "say":    { "text": "九點有會議，要延後嗎？" },
  "listen": { "return": ["text"] },    // 省略的欄位用設定檔預設
  "ack": false,                        // 只對 announce 有效
  "repeat": 2,                         // 只對 announce + ack 有效
  "goodbye": { "text": "好，晚點見。" },
  "ring": { "timeout_s": 45, "retries": 2, "retry_gap_s": 90 },
  "caller_timeout_s": 90,              // 只對 converse 有效
  "webhook": "https://hermes.local/ringme-hook",
  "metadata": { "source": "calendar", "event_id": "…" }   // 原樣帶回
}
```

回應：`202 { "call_id": "c_…", "status": "pushing" }`。`wait=true` 時回傳最終結果或第一個 turn 的結果（格式同 §5.2，另外加上 `status`、`end_reason`、`attempts`）。

錯誤碼：`400 invalid_request`、`401 unauthorized`、`404 device_not_found`、`409 device_busy`、`423 quiet_hours`、`429 rate_limited`、`502 tts_failed`。

### 6.4 SSE 事件

`event:` 的名稱：

```
call.pushing  call.ringing  call.answered  call.declined  call.retrying
call.escalated  call.missed  call.ended
turn.playing  turn.listening  turn.speech_started  turn.speech_ended
turn.processing  turn.result  call.waiting_caller
```

`data:` 一律是 JSON：`{ "call_id", "ts", "attempt", …事件專屬欄位 }`。`turn.result` 的內容跟 §5.2 一樣。

### 6.5 Webhook

請求有帶 `webhook` 時，每個事件都 POST 一份同樣的 JSON 過去。標頭 `X-Ringme-Signature: sha256=<HMAC-SHA256(body, server_secret)>`。失敗重試 3 次（間隔 1s / 5s / 25s）。

---

## 7. APNs VoIP push

### 7.1 傳送
- 套件：`github.com/sideshow/apns2`（token auth），或自己用 `net/http` 的 HTTP/2 寫。
- Host：sandbox 是 `api.sandbox.push.apple.com`，production 是 `api.push.apple.com`。**每台裝置要記自己的環境**：Xcode debug build 用 sandbox；TestFlight / Ad Hoc 用 production。環境用錯會回 `BadDeviceToken`。
- 標頭：
  - `authorization: bearer <JWT>`：ES256；header 帶 `kid`（Key ID）；claims 帶 `iss`（Team ID）和 `iat`。JWT 要快取，每 20–60 分鐘更新一次。
  - `apns-topic: <bundle_id>.voip`
  - `apns-push-type: voip`
  - `apns-priority: 10`
  - `apns-expiration: now + ack_timeout_s + 20`（手機短暫離線還送得到；太晚就丟掉，不要半小時後才突然響）
- `.p8` 的路徑寫在設定檔裡，檔案不進 repo。
- 驅動可切換：`apns.driver: real | log | fake`（`fake` 給 e2e 測試用，見 §17）。

### 7.2 Payload（上限 5 KB）

```json
{
  "aps": {},
  "ringme": {
    "v": 1,
    "type": "call",
    "call_id": "c_01JD…",
    "attempt": 1,
    "caller_name": "Hermes",
    "handle": "ringme",
    "mode": "text",
    "priority": "urgent",
    "ring_timeout_s": 45,
    "alarm_at": 1764500000,
    "ws_url": "wss://ringme.example.com/v1/media/c_01JD…",
    "call_token": "…"
  }
}
```

取消用的 payload：`{ "aps": {}, "ringme": { "v": 1, "type": "cancel", "call_id": "…" } }`。**只在伺服器確定 app 還在響鈴、但 WS 斷了的時候才送**；平常用 WS 的 `ring_cancel` 就好。

### 7.3 call_token
`base64url(call_id|device_id|exp) + "." + base64url(HMAC-SHA256(server_secret, 前半段))`。有效期到通話結束後 60 秒，讓同一通電話可以斷線重連。

---

## 8. 媒體 WebSocket 協定

`wss://<host>/v1/media/{call_id}?token=<call_token>`

- **text frame** 是 JSON 控制訊息，**binary frame** 是音訊。
- 上行音訊：PCM s16le、16 kHz、mono，每個 frame 20 ms（640 bytes）。只在 `listen` 之後、`stop_listening` 之前送。
- 下行音訊：PCM s16le、24 kHz、mono，每個 frame ≤ 100 ms（4800 bytes），夾在 `play_start` / `play_end` 之間。
- 心跳：雙方每 10 秒 `ping` / `pong`，30 秒沒收到就視為斷線。斷線後 app 用同一個 token 重連，最多 3 次。
- media 層要用 `Transport` interface 隔開，v2 才能加 WebRTC 實作。

### 8.1 App → Server

| type | 欄位 | 時機 |
|---|---|---|
| `hello` | `call_id, attempt, app_version, state:"ringing"` | 回報來電之後、WS 連上時（＝送達確認） |
| `answered` | | `didActivate audioSession` 之後 |
| `declined` | | 使用者拒接 |
| `ended` | `reason: user_hangup \| ring_timeout \| error` | 任何本地結束 |
| `playback_done` | `seq` | 某段音訊真正播完 |
| `dtmf` | `digits` | 使用者按鍵 |
| `muted` | `on` | 靜音切換（靜音時不送音訊） |
| `pong` | | 回應 `ping` |
| `log` | `level, msg` | 選用，遠端除錯 |

### 8.2 Server → App

| type | 欄位 | client 動作 |
|---|---|---|
| `ring_cancel` | `reason` | 結束 CallKit 通話（`.remoteEnded`） |
| `play_start` | `seq, sample_rate: 24000` | 停掉所有循環提示音，準備接收音訊 |
| `play_end` | `seq` | 全部播完後回 `playback_done` |
| `listen` | `seq, cue: "beep", max_seconds` | 播 `listen_beep`，播完開始送麥克風音訊 |
| `stop_listening` | `seq` | 停止送音訊 |
| `earcon` | `name, loop` | 播提示音 |
| `earcon_stop` | | 停止循環提示音 |
| `hangup` | `reason` | 結束 CallKit 通話 |
| `ping` | | 回 `pong` |

---

## 9. STT / TTS / VAD / 文字後處理

### 9.1 TTS
- `POST {base_url}/audio/speech`，body `{model, voice, input, response_format: "pcm"}`（24 kHz s16le mono）。provider 不支援 `pcm` 就改要 `wav` 再去掉 header；取樣率不對就用 ffmpeg 轉。
- 斷句：依 `。！？!?；\n` 切，一句一句合成，**第一句好了就開始送**，降低等待時間。
- `audio_url` / `audio_base64`：用 ffmpeg 轉成 `-f s16le -ac 1 -ar 24000`（Docker image 要裝 ffmpeg）。
- 快取：`sha256(provider|model|voice|text)` → 磁碟上的 PCM。給重問句、道別句這類固定句子用。

### 9.2 STT
- 把 16 kHz PCM 包成 WAV，`POST {base_url}/audio/transcriptions`（multipart：`file`、`model`、`language`、`prompt`、`response_format=json`）。
- `language` 以 `zh` 開頭時，結果再過一次 OpenCC `s2twp`（用純 Go 實作，例如 `github.com/longbridgeapp/opencc` 或 `github.com/liuzl/gocc`，挑還有在維護的那個）。
- **幻覺過濾**：Whisper 在靜音或雜音上常輸出固定的假字幕。以下情況一律視為 `no_speech`：
  - 有效語音長度 < `min_speech_ms`（預設 300）；
  - 結果整句符合 `stt.hallucination_blocklist`（預設放「謝謝觀看」、「請不吝點贊 訂閱 轉發 打賞支持明鏡與點點欄目」、「字幕由Amara.org社區提供」等）。
- 結果裡要帶 `stt_provider` 和 `stt_latency_ms`。

### 9.3 VAD（伺服器端）
- 介面：`type VAD interface { Reset(); Process(frame []int16) Event }`，`Event` 是 `None | SpeechStart | SpeechEnd`。
- v1 預設用 `energy`（純 Go）：
  - 每 20 ms 算一次 RMS（dBFS）；
  - 用嗶聲後頭 300 ms 加上移動最小值估計噪音底；
  - 高於噪音底 +12 dB 連續 3 個 frame 算開始講話；
  - 開始講之後，低於門檻持續 `silence_ms` 就算講完；
  - 另外有 `max_seconds` 上限和 `no_speech_timeout_s`。
- 選配 `silero`（`github.com/streamer45/silero-vad-go`，需要 onnxruntime），用 build tag 隔開，不影響預設建置。

### 9.4 設定檔裡的 provider

```yaml
stt:
  default: local
  providers:
    local:  { base_url: "http://speaches:8000/v1", model: "Systran/faster-whisper-large-v3", api_key: "" }
    openai: { base_url: "https://api.openai.com/v1", model: "whisper-1", api_key_env: "OPENAI_API_KEY" }
    groq:   { base_url: "https://api.groq.com/openai/v1", model: "whisper-large-v3", api_key_env: "GROQ_API_KEY" }
  language: zh
  prompt: "以下是繁體中文的對話。"
  opencc: s2twp
  min_speech_ms: 300
  hallucination_blocklist: ["謝謝觀看", "字幕由Amara.org社區提供", "請不吝點贊 訂閱 轉發 打賞支持明鏡與點點欄目"]

tts:
  default: local
  providers:
    local: { base_url: "http://speaches:8000/v1", model: "speaches-ai/Kokoro-82M-v1.0-ONNX", voice: "zf_xiaobei" }
    edge:  { base_url: "http://openai-edge-tts:5050/v1", model: "tts-1", voice: "zh-TW-HsiaoChenNeural" }  # 選用，台灣口音
```

模型名稱、voice 名稱以 speaches 和各 provider 的文件為準，施工時要確認。

---

## 10. iOS app

### 10.1 專案設定
- iOS 17 以上；AlarmKit 的部分用 `if #available(iOS 26, *)` 包起來。
- SwiftUI，v1 不使用第三方套件。
- XcodeGen `project.yml`：一個 app target、一個 unit test target。
- Capabilities：Push Notifications；Background Modes → Voice over IP、Audio。
- Info.plist：`NSMicrophoneUsageDescription`；`NSAlarmKitUsageDescription`（啟用 AlarmKit 時）；URL scheme `ringme`（配對用）。
- Bundle ID、Team ID 用 `project.yml` 的變數，不要寫死。

### 10.2 啟動與配對
1. `PKPushRegistry(queue: .main)`，`desiredPushTypes = [.voIP]`。
2. 配對：server 端跑 `ringme device pair --name sam-iphone`，終端機印出 QR code，內容是 `ringme://pair?server=https://…&code=XXXX-XXXX`（10 分鐘有效）。用 iOS 相機掃描 → 開啟 app → `POST /v1/devices/pair { code, name, voip_token, apns_env, app_version }` → 拿到 `device_id`、`device_secret`，存進 Keychain。設定頁也要能手動輸入伺服器網址和配對碼。
3. 拿到新的 VoIP token 時呼叫 `PUT /v1/devices/{id}/token`。
4. `apns_env`：Debug configuration = `sandbox`，Release = `production`（用 build setting 注入）。

### 10.3 來電流程（照順序，不能亂）

1. `pushRegistry(_:didReceiveIncomingPushWith:for:completion:)`：
   - 解析 payload。**不管解析成不成功，都要在呼叫 `completion()` 之前先 `reportNewIncomingCall`**。解析失敗就回報一通「未知來電」再立刻結束。不這樣做的話，iOS 會殺掉 app，之後也不再送 VoIP push。
   - `type == "cancel"`：有對應的通話就結束它；沒有就照樣回報一通，再立刻用 `.remoteEnded` 結束。
   - `CXCallUpdate`：`remoteHandle = CXHandle(type: .generic, value: handle)`（handle 型別由 M0 實驗決定，見 §18）、`localizedCallerName = caller_name`、`hasVideo = false`、`supportsDTMF = true`、`supportsHolding = false`、`supportsGrouping = false`、`supportsUngrouping = false`。
2. 回報成功後：連 WS、送 `hello`；啟動本地計時器 `ring_timeout_s`，時間到就用 `.unanswered` 結束，並送 `ended(ring_timeout)`。
3. `priority == urgent` 且 payload 有 `alarm_at`：排一個 AlarmKit 鬧鐘（由 M0 結果決定要不要做）。
4. `CXAnswerCallAction`：只**設定** `AVAudioSession`（category `.playAndRecord`、mode `.voiceChat`、options 允許藍牙），**不要自己呼叫 `setActive(true)`**；然後 `action.fulfill()`。
5. `provider(_:didActivate:)`：啟動 `AVAudioEngine`，送 `answered`，取消鬧鐘。
   - 如果 2 秒內都沒等到 `didActivate`：記 log、送 `ended(error)`、結束通話（這是已知的 iOS 問題，見 §19）。
6. `CXEndCallAction`：送 `ended(user_hangup)`（還在響鈴時改送 `declined`）、關 WS、停 engine、取消鬧鐘。
7. `CXPlayDTMFCallAction` → 送 `dtmf`；`CXSetMutedCallAction` → 停止上傳並送 `muted`。
8. 伺服器送 `hangup` / `ring_cancel` → `provider.reportCall(with:endedAt:reason:)`。

`CXProviderConfiguration`：`ringtoneSound = "ringtone.caf"`、`supportsVideo = false`、`maximumCallGroups = 1`、`maximumCallsPerCallGroup = 1`、`includesCallsInRecents`（可在設定頁切換）、`iconTemplateImageData` 用 app icon 剪影。

### 10.4 音訊
- 一個 `AVAudioEngine` 處理全部：
  - 上行：`inputNode.installTap` → `AVAudioConverter` 轉成 16 kHz mono Int16 → 切成 20 ms frame → WS binary。只在 `listen` 狀態才送。
  - 下行：`AVAudioPlayerNode`，把 24 kHz Int16 轉成 engine 格式後 `scheduleBuffer`；收到 `play_end` 後，最後一個 buffer 播完的 callback 送 `playback_done`。
  - 提示音：另一個 `AVAudioPlayerNode`，循環播放用 `.loops`。
- 聽筒或喇叭交給 CallKit 系統畫面切換，app 不另外處理。
- 半雙工：播放中不送麥克風音訊（按 `#` 跳過時例外）。

### 10.5 App 畫面（簡單就好）
- 狀態：伺服器網址、裝置名稱、APNs 環境、push token 前 8 碼、最後一次收到 push 的時間。
- 按鈕：「5 秒後打給我」（呼叫 `POST /v1/devices/{id}/test-call`，按完馬上鎖屏測試）。
- Log viewer：最近 500 行（push 到達、CallKit 事件、WS 事件、audio session 事件），可以匯出。**除錯 push 問題主要靠這個**。
- 設定：鈴聲選擇、是否顯示在通話紀錄、AlarmKit 開關（iOS 26+）。

---

## 11. MCP、CLI、Hermes

### 11.1 MCP tools
實作兩種傳輸：
- `ringme mcp`：stdio，內部呼叫 REST API，讀 `RINGME_URL`、`RINGME_API_KEY`。
- server 上的 `/mcp`：streamable HTTP。

套件用官方的 `github.com/modelcontextprotocol/go-sdk`。

| Tool | 參數 | 回傳 |
|---|---|---|
| `call_user` | `message`（必填）、`expect: none \| ack \| text \| voice`（預設 text）、`keep_open: bool`（true ＝ converse）、`priority`、`device`、`caller_name` | `call_id, status, end_reason, result` |
| `call_turn` | `call_id`、`message`、`expect: none \| text \| voice` | `result, call_state` |
| `call_hangup` | `call_id`、`message`（可選） | `status` |
| `call_status` | `call_id` | 完整通話狀態 |

工具描述裡要寫清楚給 agent 的使用規則：
- `message` 是要**念出來**的話：一到兩句、口語，不要網址、程式碼、長串數字或 markdown。
- `keep_open=true` 時，使用者每次講完會聽到處理音效；你必須在 `caller_timeout_s`（預設 90 秒）內呼叫 `call_turn` 或 `call_hangup`，不然電話會自動結束。
- 只有真的需要叫醒或很緊急時才用 `priority=urgent`。

### 11.2 CLI

```
ringme serve [--config path]
ringme call --say "…" [--expect none|ack|text|voice] [--mode …] [--device …] [--urgent] [--json]
ringme device pair --name sam-iphone | list | rm <id>
ringme test-push --token <hex> --env sandbox|production [--config path]   # M0 用，不需要 DB
ringme mcp                                                                 # stdio MCP server
ringme fake-device --server <url> --mic in.wav --out got.wav [--answer-after 2s] [--decline] [--no-answer]
```

`ringme call` 預設 `wait=true`，結束時印出結果（`--json` 印完整 JSON）。exit code：0 有接聽、2 未接、3 拒接、1 錯誤。方便給 cron 和 shell 用。

### 11.3 Hermes
`docs/hermes.md` 要寫：

```yaml
# ~/.hermes/config.yaml
mcp_servers:
  ringme:
    command: "ringme"
    args: ["mcp"]
    env:
      RINGME_URL: "https://ringme.example.com"
      RINGME_API_KEY: "…"
```

注意：Hermes 啟動 stdio MCP 時只會轉傳少數安全的環境變數，憑證一定要寫在 `env` 裡。

另外附一個範例：用 Hermes 內建的 cron 每 5 分鐘看一次行事曆，10 分鐘內有活動就 `call_user(expect=ack)`。

---

## 12. 設定檔（`config.example.yaml`）

```yaml
listen: ":8080"
public_base_url: "https://ringme.example.com"
server_secret_env: RINGME_SERVER_SECRET     # call_token / webhook HMAC 用
default_device: sam-iphone

api_keys:
  - { name: hermes, sha256: "…" }
  - { name: cli,    sha256: "…" }

apns:
  driver: real              # real | log | fake
  team_id: "XXXXXXXXXX"
  key_id: "YYYYYYYYYY"
  key_path: "/secrets/AuthKey_YYYYYYYYYY.p8"
  bundle_id: "tw.example.ringme"
  ack_timeout_s: 10

ring:
  timeout_s: 45             # 不可超過 55
  retries: 2
  retry_gap_s: 90           # 必須 < 180
  retry_on_decline: false

converse:
  caller_timeout_s: 90
  timeout_message: "我晚點再打給你。"

listen_defaults:
  return: ["text"]
  max_seconds: 30
  silence_ms: 900
  no_speech_timeout_s: 8
  reprompt: "我沒聽到，請再說一次。"

stt: {}                     # 見 §9.4
tts: {}                     # 見 §9.4

escalation:
  alarmkit: false           # M0 證實可行才打開
  bark:
    enabled: false
    url_env: BARK_URL       # https://api.day.app/<key>
    level: critical

policy:
  quiet_hours: null         # 例：{ start: "01:00", end: "07:30", tz: "Asia/Taipei" }
  during_quiet_hours: urgent_only    # urgent_only | allow | deny
  max_calls_per_hour: 6     # 每個 API key

storage:
  sqlite: /data/ringme.db
  recordings_dir: /data/recordings
  tts_cache_dir: /data/tts-cache
  retention_days: 7
```

所有 `*_env` 欄位都從環境變數讀，秘密不寫在 YAML 裡。

---

## 13. 資料儲存（SQLite，`modernc.org/sqlite`，不用 cgo）

```
devices    (id, name UNIQUE, voip_token, apns_env, secret_hash, app_version, created_at, last_seen_at)
pair_codes (code_hash, name, expires_at, used_at)
calls      (id, device_id, api_key_name, mode, priority, status, end_reason, attempt,
            request_json, metadata_json, created_at, answered_at, ended_at)
turns      (id, call_id, idx, say_json, listen_json, result_json, started_at, ended_at)
events     (id, call_id, type, data_json, ts)
recordings (id, call_id, turn_id, path, duration_ms, created_at)
```

- ID 用帶前綴的 ULID：`c_`、`t_`、`d_`、`r_`。
- 背景工作依 `retention_days` 清掉錄音和舊事件。
- Migration 用嵌入的 SQL 檔依序執行。

---

## 14. 部署

```yaml
# docker-compose.yml（speaches 的 image 名稱、tag、模型下載方式以官方文件為準）
services:
  ringme:
    build: ./server
    ports: ["8080:8080"]
    env_file: .env
    volumes:
      - ./config.yaml:/etc/ringme/config.yaml:ro
      - ./secrets:/secrets:ro
      - ringme-data:/data
    depends_on: [speaches]

  speaches:
    image: ghcr.io/speaches-ai/speaches:latest-cuda    # 沒有 GPU 就用 CPU 版
    volumes:
      - hf-cache:/home/ubuntu/.cache/huggingface/hub
    deploy:
      resources:
        reservations:
          devices: [{ driver: nvidia, count: 1, capabilities: [gpu] }]

  # openai-edge-tts:   # 選用：要台灣口音 TTS 時再加

volumes:
  ringme-data: {}
  hf-cache: {}
```

- Server Dockerfile 用 multi-stage，最終 image 要有 ffmpeg 和 CA 憑證。
- 對外一定要 **HTTPS + WSS**（iOS ATS 要求），反向代理要支援 WebSocket upgrade（Caddy 預設就支援，Cloudflare Tunnel 也可以）。
- 手機在行動網路上也要連得到，所以 `/v1/media/*` 和 `/v1/devices/*` 要對外開放；其他端點可以用 IP 白名單或只開在內網。

---

## 15. 安全
- API key、device secret、配對碼都只存雜湊值。
- 配對碼只能用一次，10 分鐘過期。
- `call_token` 綁定 call_id + device_id，有過期時間。
- Webhook 帶 HMAC 簽章。
- 錄音預設保留 7 天。log 不記音訊內容和完整逐字稿（只記長度和 hash），逐字稿只存在 DB。
- 每個 API key 有每小時通話上限，避免 agent 進入迴圈一直打。
- `.p8` 和其他秘密不進 git（`.gitignore` 先寫好）。

---

## 16. 可觀測性
- 用 `log/slog` 輸出 JSON log，每行都帶 `call_id`、`attempt`。
- `/metrics`（Prometheus 格式）：
  - `ringme_calls_total{mode,priority,end_reason}`
  - `ringme_push_seconds`：送出 push 到收到 `hello`
  - `ringme_answer_seconds`：`hello` 到 `answered`
  - `ringme_stt_seconds{provider}`、`ringme_tts_seconds{provider}`
  - `ringme_turn_gap_seconds`：使用者講完到下一段語音開始（＝處理音效播了多久）

---

## 17. 測試
- **Go 單元測試**（table-driven）：
  - 狀態機每一個轉移、重撥與升級的時間計算；
  - JWT 產生與快取、payload 大小 < 5 KB、call_token 驗證；
  - VAD（`testdata/` 放幾個 wav：靜音、短句、長句、有雜音）；
  - 斷句、OpenCC、幻覺過濾、quiet hours、rate limit。
- **STT / TTS client**：用 `httptest` 做假 server，回固定結果。
- **端對端（不需要 iPhone）**：`apns.driver: fake` 時，server 不真的送 push，改從 `GET /v1/devices/{id}/fake-push`（SSE）推給 `ringme fake-device`。fake-device 的行為跟 app 完全一樣：收到 push → 連 WS → `hello` → `answered` → 把收到的音訊寫成 wav，收到 `listen` 就從 `--mic` 的 wav 送音訊。`internal/e2e` 用它跑完四種模式，再加上未接、拒接、重撥、斷線重連。**CI 跑這一組。**
- **iOS**：XCTest 測 payload 解析（包含亂掉的 payload 也一定會回報來電）、PCM 轉換、WS 訊息編解碼。CallKit 的行為用 `docs/ios-setup.md` 裡的手動測試清單驗證。

---

## 18. 里程碑（照順序做，每一個都要過驗收才往下）

### M0 — 實機實驗（決定叫醒機制）
要做：
- iOS app 骨架：PushKit 註冊、畫面顯示 VoIP token（可複製）、收到 push 就回報來電、log viewer。
- `tools/send_voip.sh`（curl `--http2` + openssl 產 JWT）和 `ringme test-push`。
- AlarmKit 實驗：收到 push 時排一個 `now + 60s` 的鬧鐘。

測試矩陣（結果寫進 `docs/spike-results.md`）：

| 變數 | 值 |
|---|---|
| 螢幕 | 鎖定 / 解鎖 / app 在前景 |
| 響鈴開關 | 開 / 靜音 |
| 專注模式 | 關 / 睡眠（沒允許）/ 睡眠（允許該聯絡人）/ 睡眠 + 3 分鐘內重撥 |
| CXHandle 型別 | `.generic` / `.phoneNumber`（存成聯絡人）/ `.emailAddress`（存成聯絡人） |
| AlarmKit | 從 push handler 排程成不成功；鎖屏 + 靜音時會不會準時響 |

驗收：知道哪些組合會響、能不能吵醒人；決定 `escalation.alarmkit` 和 `handle` 型別的預設值。

### M1 — 只播語音（announce）
要做：設定檔、SQLite、API key、裝置配對、APNs 傳送、狀態機（含重撥）、`POST /v1/calls`、`GET`、SSE、TTS → PCM、媒體 WS 的 `play_*` / `hangup` / `ring_cancel`、iOS 端接聽與播放、`ringme call`、fake-device、e2e。

驗收：
- `ringme call --say "測試" --expect none` → 手機響 → 接起來聽到 TTS → 自動掛斷 → CLI 印出 `answered`、exit 0。
- 不接 → 依設定重撥 → CLI 印出 `missed`、exit 2。
- 拒接 → `declined`、exit 3，不重撥。
- e2e 全部通過。

### M2 — 聽（text / voice / ack）
要做：麥克風上傳、VAD、提示音（`gen_earcons.sh` + 播放規則）、STT providers、OpenCC、幻覺過濾、錄音存檔與下載、`no_speech` 重問、DTMF、`#` 跳過、announce 的 `ack` / `repeat`。

驗收：
- `--expect text`：講一句國語 → 拿到**繁體**文字；講完到掛斷之間聽得到「登登登登」。
- 只改設定檔就能把 STT 從 `local` 換成 `openai` 或 `groq`。
- 不講話 → 重問一次 → 回傳 `no_speech`。
- `--expect voice` 回傳的 `audio_url` 可以下載、可以播放。

### M3 — 對話 + MCP
要做：`/turn`（阻塞與 async）、`waiting_caller` 期間持續播處理音效、`caller_timeout_s`、webhook、`ringme mcp`（stdio）、`/mcp`（HTTP）、`docs/hermes.md`、TTS 斷句串流與快取。

驗收：
- 在 Hermes 裡說「打給我，問我明天幾點起床，然後幫我設提醒」→ 多輪通話完成，Hermes 拿到每一輪的文字。
- 呼叫方 90 秒沒回應 → 手機聽到 `timeout_message` 後掛斷。

### M4 — 叫醒強化
要做：`priority`、quiet hours、每小時上限、升級階梯、AlarmKit（M0 通過的話）、Bark。

驗收：手機靜音 + 睡眠專注模式下，照 M0 結論設定好之後，`--urgent` 的通話能把人吵醒（實機測試）。

### M5 — 收尾
要做：讓 `api/openapi.yaml` 跟實作一致、README、`docs/ios-setup.md`（.p8 申請、XcodeGen、Xcode 直裝 / TestFlight 內部測試 / Ad Hoc 安裝方式）、Dockerfile、docker-compose、`/metrics`、retention 清理。

驗收：在一台新機器上照 README 從零部署，30 分鐘內能打通第一通電話。

### M6 — v2（不在這次範圍，只先留好介面）
WebRTC 全雙工與插話、串流 STT、多使用者、Android client。

---

## 19. 已知風險與待驗證事項

| 風險 | 說明 | 對策 |
|---|---|---|
| 勿擾／專注模式擋來電 | CallKit 會遵守系統的勿擾設定 | M0 測試矩陣；聯絡人 + 允許名單；3 分鐘內重撥 |
| 靜音模式只震動 | 推測跟一般來電一樣，待 M0 確認 | AlarmKit / Bark 升級 |
| 響鈴約 60 秒被系統停掉 | 有人回報 iOS 16 起有這個行為 | `timeout_s` ≤ 55，靠重撥 |
| VoIP push 被系統停用 | 收到 push 卻沒回報來電，app 會被殺、push 會被停 | §10.3 第 1 點：任何情況都先回報 |
| CallKit 沒呼叫 `didActivate` | iOS 有已知問題；app 自己先啟用播放用的 session 也會造成 | 不要自己 activate；2 秒逾時處理；記 log |
| AlarmKit 不可靠 | 有人回報由伺服器觸發的鬧鐘在鎖屏時排不進去，或晚了十幾分鐘才響 | 只當備援；M0 驗證 |
| Whisper 幻覺 | 靜音時會吐出假字幕 | §9.2 過濾 |
| APNs 環境錯誤 | debug / release 的 token 不通用 | 每台裝置記自己的 `apns_env` |

---

## 20. 給 Claude Code 的施工規則
1. 照里程碑順序做。每個里程碑結束時更新 `docs/decisions.md`，列出跟本文件不一樣的地方和原因。
2. **先寫 `api/openapi.yaml` 和 `api/media-protocol.md`**，再寫對應的 Go struct 和 Swift Codable，兩邊以同一份文件為準。
3. 你在 Linux 上沒辦法編譯或執行 iOS app：Swift 程式碼要寫得保守、少用太新的 API、加上註解。每個跟 iOS 有關的里程碑，都要附一份「Sam 要在 Mac 上手動測的清單」。
4. 伺服器端的每個功能都要能用 fake-device 測試，不能依賴真的 iPhone。
5. Go 依賴只用以下這些（要加別的，先記在 decisions.md）：`sideshow/apns2`、`coder/websocket`、`modernc.org/sqlite`、`modelcontextprotocol/go-sdk`、OpenCC（擇一）、`gopkg.in/yaml.v3`、`prometheus/client_golang`、`oklog/ulid`。
6. 秘密一律從環境變數或掛載的檔案讀，不進 repo。
7. 使用者聽得到、看得到的文字（提示句、錯誤訊息）預設用繁體中文，而且都放在設定檔裡可以改。

---

## 21. 參考資料
- PushKit + CallKit：https://developer.apple.com/documentation/pushkit/responding-to-voip-notifications-from-pushkit
- VoIP push 規則與勿擾（Apple 論壇）：https://developer.apple.com/forums/thread/117939
- CallKit audio session 問題（Apple 論壇）：https://developer.apple.com/forums/thread/783870
- CallKit 響鈴 60 秒上限（Apple 論壇）：https://developer.apple.com/forums/thread/726015
- AlarmKit：https://developer.apple.com/documentation/alarmkit/scheduling-an-alarm-with-alarmkit
- speaches：https://github.com/speaches-ai/speaches
- Hermes MCP：https://hermes-agent.nousresearch.com/docs/user-guide/features/mcp
- Hermes MCP 設定參考：https://hermes-agent.nousresearch.com/docs/reference/mcp-config-reference
