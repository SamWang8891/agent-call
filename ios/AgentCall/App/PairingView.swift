import SwiftUI

/// Manual pairing form; also opened (prefilled) by `agentcall://pair?…` links.
struct PairingView: View {
    @EnvironmentObject private var model: AppModel
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    TextField(L10n.serverURLPlaceholder, text: $model.pairServer)
                        .keyboardType(.URL)
                        .textContentType(.URL)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                } header: {
                    Text(L10n.serverURLField)
                }

                Section {
                    TextField(L10n.pairNamePlaceholder, text: $model.pairName)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .monospaced()
                } header: {
                    Text(L10n.pairNameField)
                } footer: {
                    Text(L10n.pairNameHint)
                }

                Section {
                    TextField(L10n.pairCodePlaceholder, text: $model.pairCode)
                        .textInputAutocapitalization(.characters)
                        .autocorrectionDisabled()
                        .monospaced()
                } header: {
                    Text(L10n.pairCodeField)
                }

                Section {
                    Button {
                        Task {
                            if await model.pair() { dismiss() }
                        }
                    } label: {
                        HStack {
                            Text(L10n.pairButton)
                            if model.pairing {
                                Spacer()
                                ProgressView()
                            }
                        }
                    }
                    .disabled(model.pairing)
                    if let message = model.pairMessage {
                        Text(message)
                            .foregroundStyle(.secondary)
                    }
                }
            }
            .navigationTitle(L10n.pairTitle)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(L10n.cancel) { dismiss() }
                }
            }
        }
    }
}
