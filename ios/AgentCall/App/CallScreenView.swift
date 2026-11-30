import AVFoundation
import AVKit
import SwiftUI

/// Full-screen in-app call UI. iOS shows only a banner or the status-bar pill
/// for an unlocked phone; tapping it opens the app, which then shows this.
/// All actions go through CallKit (CXCallController) so the system UI stays
/// in sync; the speaker uses the audio session directly.
struct CallScreenView: View {
    @EnvironmentObject private var calls: CallManager
    @StateObject private var route = AudioRouteModel()
    @State private var showKeypad = false
    @State private var dialed = ""
    let onMinimize: () -> Void
    /// Fixed call to show instead of the live one (SwiftUI previews, snapshots).
    var previewCall: CallSnapshot?

    var body: some View {
        ZStack {
            LinearGradient(colors: [Color(white: 0.18), .black], startPoint: .top, endPoint: .bottom)
                .ignoresSafeArea()
            if let call = previewCall ?? calls.current {
                content(call)
            }
        }
        .preferredColorScheme(.dark)
        .onAppear { route.refresh() }
    }

    private func content(_ call: CallSnapshot) -> some View {
        VStack(spacing: 0) {
            HStack {
                Button(action: onMinimize) {
                    Image(systemName: "chevron.down")
                        .font(.title2.weight(.semibold))
                        .frame(width: 48, height: 48)
                }
                .accessibilityLabel(L10n.callMinimize)
                Spacer()
            }
            .padding(.horizontal, 12)

            VStack(spacing: 10) {
                Text(call.callerName)
                    .font(.system(size: 34, weight: .semibold))
                    .multilineTextAlignment(.center)
                    .lineLimit(2)
                    .minimumScaleFactor(0.6)
                Text(call.simulated ? "\(call.stateLabel) · \(L10n.callSimulatedTag)" : call.stateLabel)
                    .font(.title3)
                    .foregroundStyle(.white.opacity(0.75))
                TimelineView(.periodic(from: .now, by: 1)) { context in
                    Text(CallSnapshot.elapsedText(from: call.connectedAt, to: context.date))
                        .font(.title3.monospacedDigit())
                        .foregroundStyle(.white.opacity(0.6))
                }
                // Current output in a reserved line, so the grid never moves.
                Text(route.routeLabel.isEmpty ? " " : route.routeLabel)
                    .font(.footnote)
                    .foregroundStyle(.white.opacity(0.6))
                    .lineLimit(1)
                    .frame(height: 18)
            }
            .padding(.top, 16)
            .padding(.horizontal, 24)

            Spacer(minLength: 24)

            if showKeypad {
                VStack(spacing: 20) {
                    Text(dialed.isEmpty ? " " : dialed)
                        .font(.system(size: 32, weight: .medium, design: .monospaced))
                        .lineLimit(1)
                        .truncationMode(.head)
                        .padding(.horizontal, 24)
                    DTMFKeypad { key in
                        dialed += key
                        calls.requestDTMF(call.uuid, digits: key)
                    }
                }
            } else {
                controls(call)
            }

            Spacer(minLength: 24)

            ZStack {
                Button {
                    calls.requestEnd(call.uuid)
                } label: {
                    Image(systemName: "phone.down.fill")
                        .font(.system(size: 34, weight: .semibold))
                        .frame(width: 84, height: 84)
                        .foregroundStyle(.white)
                        .background(Circle().fill(Color.red))
                }
                .accessibilityLabel(L10n.callHangUp)
                if showKeypad {
                    HStack {
                        Spacer()
                        Button(L10n.callHideKeypad) { showKeypad = false }
                            .font(.title3)
                            .frame(width: 96, height: 84)
                    }
                    .padding(.horizontal, 24)
                }
            }
            .padding(.bottom, 32)
        }
        .foregroundStyle(.white)
    }

    /// Fixed 2×2 grid: every cell has the same circle and label size.
    private func controls(_ call: CallSnapshot) -> some View {
        Grid(horizontalSpacing: 48, verticalSpacing: 28) {
            GridRow {
                CallControlButton(title: L10n.callMute, systemImage: call.muted ? "mic.slash.fill" : "mic.slash", isOn: call.muted) {
                    calls.requestMute(call.uuid, on: !call.muted)
                }
                CallControlButton(title: L10n.callKeypad, systemImage: "circle.grid.3x3.fill", isOn: false) {
                    showKeypad = true
                }
            }
            GridRow {
                CallControlButton(title: L10n.callSpeaker, systemImage: "speaker.wave.3.fill", isOn: route.speakerOn) {
                    route.setSpeaker(!route.speakerOn)
                }
                CallControlCell(title: L10n.callAudioRoute) {
                    ZStack {
                        Circle().fill(Color.white.opacity(0.18))
                        RoutePickerButton()
                            .frame(width: 48, height: 48)
                    }
                }
                .accessibilityElement(children: .contain)
                .accessibilityLabel(L10n.callAudioRoute)
            }
        }
    }
}

/// One grid cell: an 80 pt circle and a one-line label of fixed height.
struct CallControlCell<Content: View>: View {
    static var circleSize: CGFloat { 80 }
    let title: String
    @ViewBuilder let circle: () -> Content

    var body: some View {
        VStack(spacing: 8) {
            circle()
                .frame(width: Self.circleSize, height: Self.circleSize)
            Text(title)
                .font(.footnote)
                .lineLimit(1)
                .frame(height: 18)
        }
        .frame(width: 96)
    }
}

/// Round control like the system call screen; filled white when on.
struct CallControlButton: View {
    let title: String
    let systemImage: String
    let isOn: Bool
    let action: () -> Void

    var body: some View {
        CallControlCell(title: title) {
            Button(action: action) {
                Image(systemName: systemImage)
                    .font(.system(size: 30, weight: .medium))
                    .frame(width: 80, height: 80)
                    .foregroundStyle(isOn ? Color.black : Color.white)
                    .background(Circle().fill(isOn ? Color.white : Color.white.opacity(0.18)))
            }
            .accessibilityLabel(title)
            .accessibilityAddTraits(isOn ? .isSelected : [])
        }
    }
}

/// DTMF keys 1–9, *, 0, #.
struct DTMFKeypad: View {
    static let rows = [["1", "2", "3"], ["4", "5", "6"], ["7", "8", "9"], ["*", "0", "#"]]
    let onKey: (String) -> Void

    var body: some View {
        VStack(spacing: 14) {
            ForEach(Self.rows, id: \.self) { row in
                HStack(spacing: 26) {
                    ForEach(row, id: \.self) { key in
                        Button {
                            onKey(key)
                        } label: {
                            Text(key)
                                .font(.system(size: 34, weight: .regular))
                                .frame(width: 78, height: 78)
                                .background(Circle().fill(Color.white.opacity(0.18)))
                        }
                        .foregroundStyle(.white)
                    }
                }
            }
        }
    }
}

/// AVRoutePickerView (Bluetooth / AirPlay route chooser) for SwiftUI.
struct RoutePickerButton: UIViewRepresentable {
    func makeUIView(context: Context) -> AVRoutePickerView {
        let view = AVRoutePickerView()
        view.tintColor = .white
        view.activeTintColor = .systemBlue
        view.prioritizesVideoDevices = false
        return view
    }

    func updateUIView(_ view: AVRoutePickerView, context: Context) {}
}

/// Current audio output, and the speaker override.
final class AudioRouteModel: ObservableObject {
    @Published private(set) var speakerOn = false
    /// Localized name of the current output (擴音 / 聽筒 / 藍牙 / 耳機 / AirPlay).
    @Published private(set) var routeLabel = ""
    private var observer: NSObjectProtocol?

    init() {
        refresh()
        observer = NotificationCenter.default.addObserver(
            forName: AVAudioSession.routeChangeNotification, object: nil, queue: .main
        ) { [weak self] _ in
            self?.refresh()
        }
    }

    deinit {
        if let observer { NotificationCenter.default.removeObserver(observer) }
    }

    static func isSpeaker(_ outputs: [AVAudioSession.Port]) -> Bool {
        outputs.contains(.builtInSpeaker)
    }

    /// zh-TW word for an output port; unknown ports fall back to their name.
    static func label(for port: AVAudioSession.Port?, portName: String?) -> String {
        guard let port else { return "" }
        switch port {
        case .builtInSpeaker: return L10n.routeSpeaker
        case .builtInReceiver: return L10n.routeReceiver
        case .bluetoothHFP, .bluetoothA2DP, .bluetoothLE: return L10n.routeBluetooth
        case .headphones, .headsetMic, .usbAudio: return L10n.routeHeadphones
        case .airPlay: return L10n.routeAirPlay
        case .carAudio: return L10n.routeCar
        default: return portName ?? ""
        }
    }

    func refresh() {
        let outputs = AVAudioSession.sharedInstance().currentRoute.outputs
        speakerOn = Self.isSpeaker(outputs.map(\.portType))
        routeLabel = Self.label(for: outputs.first?.portType, portName: outputs.first?.portName)
    }

    func setSpeaker(_ on: Bool) {
        do {
            try AVAudioSession.sharedInstance().overrideOutputAudioPort(on ? .speaker : .none)
            Log.info(.audio, "speaker \(on ? "on" : "off") (call screen)")
        } catch {
            Log.error(.audio, "speaker override failed: \(error.localizedDescription)")
        }
        refresh()
    }
}
