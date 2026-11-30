import Foundation

/// Every user-visible string in the app, in Traditional Chinese (zh-TW).
/// Change wording here only.
///
/// Exceptions: the Info.plist permission texts (microphone, AlarmKit, local
/// network) live in `ios/project.yml` under `targets.AgentCall.info.properties`.
enum L10n {
    // MARK: - App
    static let appTitle = "Agent Call"
    static let unknownCaller = "未知來電"
    static let defaultCallerName = "Agent Call"

    // MARK: - Status section
    static let sectionStatus = "狀態"
    static let server = "伺服器"
    static let deviceName = "裝置名稱"
    static let deviceID = "裝置 ID"
    static let apnsEnv = "APNs 環境"
    static let pushToken = "VoIP push token"
    static let copyFullToken = "複製完整 token"
    static let tokenCopied = "已複製完整 token"
    static let tokenMissing = "尚未取得"
    static let lastPush = "最後收到 push"
    static let never = "從未"
    static let notPaired = "尚未配對"
    static let microphone = "麥克風"
    static let micGranted = "已允許"
    static let micDenied = "未允許（請到「設定」開啟）"
    static let micUndetermined = "尚未詢問"
    static let currentCall = "目前通話"

    // MARK: - Actions section
    static let sectionActions = "測試"
    static let callMeIn5s = "5 秒後打給我"
    static let refreshDevice = "向伺服器查詢這台裝置"
    static let serverTokenPrefix = "伺服器記錄的 token"
    static let serverLastSeen = "伺服器最後看到"
    static let serverAPNsEnv = "伺服器記錄的 APNs 環境"
    static func testCallScheduled(at: String) -> String { "已排程，\(at) 會響，現在可以鎖定螢幕。" }
    static let testCallScheduledNoTime = "已排程，5 秒後會響，現在可以鎖定螢幕。"
    static let deviceRefreshed = "已更新裝置資訊"

    // MARK: - Pairing
    static let sectionPairing = "配對"
    static let pairDevice = "配對伺服器"
    static let repairDevice = "重新配對"
    static let forgetPairing = "清除配對"
    static let forgetPairingConfirm = "清除後這台手機就收不到來電，要重新配對才行。確定要清除？"
    static let forgetPairingDone = "已清除配對"
    static let cancel = "取消"
    static let pairTitle = "配對伺服器"
    static let serverURLField = "伺服器網址"
    static let serverURLPlaceholder = "https://agentcall.example.com"
    static let pairNameField = "裝置名稱"
    static let pairNamePlaceholder = "sam-iphone"
    static let pairCodeField = "配對碼"
    static let pairCodePlaceholder = "XXXX-XXXX"
    static let pairNameHint = "名稱必須和在伺服器上執行 `agentcall device pair --name …` 時用的名稱一樣（小寫英數與 -）。"
    static let pairButton = "配對"
    static let pairing = "配對中…"
    static let waitingForToken = "等待 VoIP push token…"
    static let tokenTimeout = "等不到 VoIP push token。請確認網路正常，或重新開啟 app 再試。"
    static let pairSuccess = "配對成功"
    static let invalidServerURL = "伺服器網址格式不正確"
    static let invalidPairName = "裝置名稱只能用小寫英文、數字和 -，而且開頭不能是 -"
    static let missingPairCode = "請輸入配對碼"
    static let pairLinkOpened = "已從連結帶入配對資料，確認名稱後按「配對」"

    // MARK: - Settings
    static let sectionSettings = "設定"
    static let ringtone = "鈴聲"
    static let ringtoneSystem = "系統預設鈴聲"
    static let ringtoneBundled = "內建鬧鐘鈴聲"
    static func ringtoneCustom(_ title: String) -> String { "自訂：\(title)" }
    static let ringtoneCustomFallbackTitle = "匯入的音檔"
    static let ringtoneImport = "匯入自訂音檔…"
    static let ringtonePreview = "試聽"
    static let ringtonePreviewStop = "停止試聽"
    static let ringtoneFooter = "系統預設鈴聲就是手機本身設定的鈴聲，無法在 app 內試聽。自訂音檔超過 30 秒會被截斷。"
    static func ringtoneImported(_ title: String, seconds: Int, trimmed: Bool) -> String {
        "已匯入「\(title)」（\(seconds) 秒\(trimmed ? "，已截成 30 秒" : "")），下一通來電生效"
    }
    static func ringtoneUnreadable(_ detail: String) -> String { "無法讀取這個音檔：\(detail)" }
    static let ringtoneEmpty = "這個音檔沒有聲音內容"
    static func ringtoneWriteFailed(_ detail: String) -> String { "轉檔失敗：\(detail)" }
    static let showInRecents = "顯示在通話紀錄"
    static let showInRecentsFooter = "開啟後，在「電話」的「最近通話」點 Agent Call 的紀錄就會回撥未接來電。"
    static let alarmKitBackup = "AlarmKit 備援鬧鐘"
    static let alarmKitFooter = "緊急來電（伺服器有給 alarm_at）沒接時，在指定時間響鬧鐘。接聽或拒接會取消。"
    static let alarmKitAuth = "鬧鐘權限"
    static let alarmKitAuthorized = "已允許"
    static let alarmKitDenied = "未允許（請到「設定」開啟）"
    static let alarmKitNotDetermined = "尚未詢問"
    static let alarmKitUnsupported = "AlarmKit 需要 iOS 26 以上"

    // MARK: - Debug
    static let sectionDebug = "除錯"
    static let m0AlarmTest = "M0 AlarmKit 測試"
    static let m0AlarmFooter = "開啟後，每次收到沒有 alarm_at 的來電 push，都會排一個 60 秒後的鬧鐘。"
    static let cancelAllAlarms = "取消所有鬧鐘"
    static let alarmsCanceled = "已取消所有鬧鐘"
    static let simulateCall = "模擬來電（5 秒後，可先鎖定螢幕）"
    static let simulateBrokenPush = "模擬格式錯誤的 push"
    static let simulateScheduled = "5 秒後模擬來電"
    static let simulatedCallerName = "Agent Call 模擬來電"
    static let logViewer = "記錄"

    // MARK: - Log viewer
    static let logTitle = "記錄"
    static let logExport = "匯出／分享"
    static let logCopy = "複製全部"
    static let logClear = "清除記錄"
    static let logCopied = "已複製"
    static let logEmpty = "還沒有記錄"

    // MARK: - Call phases (status line)
    static let phaseRinging = "響鈴中"
    static let phaseAnswering = "接聽中"
    static let phaseActive = "通話中"
    static let phaseEnded = "已結束"
    static func attempt(_ n: Int) -> String { "第 \(n) 次" }

    // MARK: - Call screen
    static let activityConnecting = "連線中"
    static let activityPlaying = "播放中"
    static let activityListening = "請說話"
    static let activityProcessing = "處理中"
    static let activityWaiting = "等待中"
    static let callMute = "靜音"
    static let callKeypad = "鍵盤"
    static let callSpeaker = "擴音"
    static let callAudioRoute = "音訊"
    static let callHangUp = "掛斷"
    static let callHideKeypad = "隱藏"
    static let callMinimize = "縮小"
    static let callReturn = "回到通話畫面"
    static let callSimulatedTag = "模擬"
    static let routeSpeaker = "擴音"
    static let routeReceiver = "聽筒"
    static let routeBluetooth = "藍牙"
    static let routeHeadphones = "耳機"
    static let routeAirPlay = "AirPlay"
    static let routeCar = "車用音響"

    // MARK: - Calling an agent (dial)
    static let agentsSection = "打給 agent"
    static func dialButton(_ name: String) -> String { "打給 \(name)" }
    static func agentThinking(_ name: String) -> String { "\(name) 思考中…" }
    static let agentNotFound = "找不到這個 agent"
    static func dialStarting(_ name: String) -> String { "正在打給 \(name)…" }
    static func dialFailed(_ detail: String) -> String { "撥號失敗：\(detail)" }
    static let dialSocketFailed = "撥號失敗：連不上語音連線"
    static let agentsFooter = "下拉可以重新整理清單。也可以在「最近通話」點 agent 的紀錄，或說「嘿 Siri，用 Agent Call 打給 Hermes」。"

    // MARK: - Missed-call notifications
    static let missedTitle = "未接來電"
    static let missedBodyFallback = "點一下回撥"
    static func missedAttemptSuffix(_ n: Int) -> String { "（第 \(n) 次）" }
    static let missedActionCallback = "回撥"
    static func missedCount(_ n: Int) -> String { "\(n) 通未接來電" }
    static let notifications = "通知"
    static let notificationsAuthorized = "已允許"
    static let notificationsDenied = "未允許（請到「設定」開啟，否則看不到未接來電）"
    static let notificationsNotDetermined = "尚未詢問"

    // MARK: - Callback
    static let callbackButton = "回撥未接來電"
    static let callbackFooter = "播放還沒回撥的未接來電，需要回答的會在播放後聽你說。"
    static let callbackCallerName = "Agent Call 回撥"
    static let callbackBusy = "目前有通話進行中"
    static let callbackStarting = "回撥中…"
    static func callbackMissed(_ n: Int) -> String { n == 0 ? "沒有未接來電" : "回撥 \(n) 通未接來電" }
    static func callbackFailed(_ detail: String) -> String { "回撥失敗：\(detail)" }
    static let callbackSocketFailed = "回撥失敗：連不上語音連線"
    static let callbackAudioFailed = "通話失敗：無法啟用音訊"

    // MARK: - AlarmKit
    static let alarmTitle = "Agent Call：有未接的緊急來電"
    static let alarmStop = "停止"

    // MARK: - Errors
    static let errorNotPaired = "還沒配對伺服器"
    static func errorHTTP(_ status: Int) -> String { "伺服器回應錯誤（HTTP \(status)）" }
    static let errorNetwork = "連不上伺服器"
    static let errorBadResponse = "伺服器回應格式不正確"

    /// Maps a stable API error code (`api/openapi.yaml` `Error.code`) to a message.
    static func apiError(code: String?, serverMessage: String?, status: Int) -> String {
        switch code {
        case "invalid_pair_code": return "配對碼錯誤、已使用或已過期（也可能是裝置名稱和產生配對碼時的不一樣）"
        case "name_taken": return "這個裝置名稱已經被其他裝置使用"
        case "unauthorized": return "裝置憑證無效，請重新配對"
        case "device_not_found", "not_found": return "伺服器找不到這台裝置，請重新配對"
        case "device_busy": return callbackBusy
        case "agent_not_found": return agentNotFound
        case "rate_limited": return "太頻繁了，請稍後再試"
        case "invalid_request": return "請求格式不正確：\(serverMessage ?? "")"
        case "internal": return "伺服器內部錯誤"
        default:
            if let serverMessage, !serverMessage.isEmpty { return serverMessage }
            return errorHTTP(status)
        }
    }
}
