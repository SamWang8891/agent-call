import Foundation
import PushKit

/// Registers for VoIP pushes at launch and forwards pushes to the handler.
/// The registry queue is main, so every callback runs on the main thread.
final class PushKitManager: NSObject, PKPushRegistryDelegate {
    static let shared = PushKitManager()

    private var registry: PKPushRegistry?

    /// Call from `application(_:didFinishLaunchingWithOptions:)`, every launch
    /// (including background launches caused by a VoIP push).
    func start() {
        guard registry == nil else { return }
        let registry = PKPushRegistry(queue: .main)
        registry.delegate = self
        registry.desiredPushTypes = [.voIP]
        self.registry = registry
        Log.info(.push, "PushKit registered for VoIP (APNs env \(AppInfo.apnsEnvironment))")
    }

    func pushRegistry(_ registry: PKPushRegistry, didUpdate pushCredentials: PKPushCredentials, for type: PKPushType) {
        guard type == .voIP else { return }
        let hex = pushCredentials.token.map { String(format: "%02x", $0) }.joined()
        Log.info(.push, "VoIP token: \(hex.prefix(8))… (\(pushCredentials.token.count) bytes)")
        MainActor.assumeIsolated {
            AppModel.shared.voipTokenUpdated(hex)
        }
    }

    func pushRegistry(_ registry: PKPushRegistry, didInvalidatePushTokenFor type: PKPushType) {
        guard type == .voIP else { return }
        Log.warn(.push, "VoIP token invalidated")
        MainActor.assumeIsolated {
            AppModel.shared.voipTokenUpdated(nil)
        }
    }

    func pushRegistry(_ registry: PKPushRegistry, didReceiveIncomingPushWith payload: PKPushPayload, for type: PKPushType, completion: @escaping () -> Void) {
        Log.info(.push, "VoIP push received (type \(type.rawValue))")
        AppSettings.shared.lastPushAt = Date()
        // Always goes through the handler, even for an unexpected type: every
        // VoIP push must end in reportNewIncomingCall before completion().
        IncomingPushHandler.shared.handle(payload.dictionaryPayload, completion: completion)
    }
}
