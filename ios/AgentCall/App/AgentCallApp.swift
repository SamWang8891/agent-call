import Intents
import SwiftUI
import UIKit

@main
struct AgentCallApp: App {
    @UIApplicationDelegateAdaptor(AppDelegate.self) private var appDelegate
    @StateObject private var model = AppModel.shared
    @StateObject private var settings = AppSettings.shared
    @StateObject private var log = AppLog.shared
    @StateObject private var calls = CallManager.shared
    @Environment(\.scenePhase) private var scenePhase

    var body: some Scene {
        WindowGroup {
            ContentView()
                .environmentObject(model)
                .environmentObject(settings)
                .environmentObject(log)
                .environmentObject(calls)
                .onOpenURL { model.handleOpenURL($0) }
                // Tapping an Agent Call entry in iPhone Recents → callback.
                .onContinueUserActivity("INStartCallIntent") { model.handleStartCallActivity($0) }
                .onContinueUserActivity("INStartAudioCallIntent") { model.handleStartCallActivity($0) }
        }
        .onChange(of: scenePhase) { _, phase in
            guard phase == .active else { return }
            model.refreshPermissions()
            model.appBecameActive()
            MissedCallNotifier.shared.refreshAuthorization()
            MissedCallNotifier.shared.refreshCount()
            Task { await model.syncTokenIfNeeded() }
            Task { await model.refreshAgents() }
        }
    }
}

final class AppDelegate: NSObject, UIApplicationDelegate {
    /// In-app SiriKit handling for 「用 Agent Call 打給 Hermes」.
    func application(_ application: UIApplication, handlerFor intent: INIntent) -> Any? {
        intent is INStartCallIntent ? StartCallIntentHandler() : nil
    }

    func application(_ application: UIApplication, didFinishLaunchingWithOptions launchOptions: [UIApplication.LaunchOptionsKey: Any]? = nil) -> Bool {
        Log.info(.app, "launch: v\(AppInfo.version) (\(AppInfo.build)), APNs \(AppInfo.apnsEnvironment), state=\(application.applicationState.rawValue)")
        // Notification delegate + category before any response is delivered
        // (a tap on a missed-call notification can be what launched us).
        MissedCallNotifier.shared.registerWithSystem()
        MissedCallNotifier.shared.onCallbackRequested = {
            AppModel.shared.callbackFromNotification()
        }
        // The CallKit provider must exist before any push is handled.
        _ = CallManager.shared
        if AppInfo.isRunningTests {
            Log.info(.app, "unit-test host: PushKit not started")
            return true
        }
        // Register on every launch, including background launches caused by
        // a VoIP push: the push is delivered right after this.
        PushKitManager.shared.start()
        return true
    }
}
