import SwiftUI
import UIKit

/// The last 500 log lines, newest at the bottom, with export/copy/clear.
struct LogView: View {
    @EnvironmentObject private var log: AppLog
    @State private var export: ExportItem?

    var body: some View {
        ScrollViewReader { proxy in
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 2) {
                    if log.lines.isEmpty {
                        Text(L10n.logEmpty)
                            .foregroundStyle(.secondary)
                            .padding()
                    }
                    ForEach(Array(log.lines.enumerated()), id: \.offset) { index, line in
                        Text(line)
                            .font(.system(size: 11, design: .monospaced))
                            .foregroundStyle(color(for: line))
                            .textSelection(.enabled)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .id(index)
                    }
                }
                .padding(.horizontal, 8)
            }
            .onAppear { scrollToBottom(proxy) }
            .onChange(of: log.lines.count) { _, _ in scrollToBottom(proxy) }
        }
        .navigationTitle(L10n.logTitle)
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .primaryAction) {
                Menu {
                    Button(L10n.logExport) {
                        if let url = log.exportFile() { export = ExportItem(url: url) }
                    }
                    Button(L10n.logCopy) {
                        UIPasteboard.general.string = log.text
                    }
                    Button(L10n.logClear, role: .destructive) {
                        log.clear()
                    }
                } label: {
                    Image(systemName: "square.and.arrow.up")
                }
            }
        }
        .sheet(item: $export) { item in
            ActivityView(items: [item.url])
        }
    }

    private func scrollToBottom(_ proxy: ScrollViewProxy) {
        guard !log.lines.isEmpty else { return }
        proxy.scrollTo(log.lines.count - 1, anchor: .bottom)
    }

    private func color(for line: String) -> Color {
        if line.contains(" E [") { return .red }
        if line.contains(" W [") { return .orange }
        return .primary
    }
}

private struct ExportItem: Identifiable {
    let url: URL
    var id: String { url.path }
}

/// UIActivityViewController for sharing the exported log file.
private struct ActivityView: UIViewControllerRepresentable {
    let items: [Any]

    func makeUIViewController(context: Context) -> UIActivityViewController {
        UIActivityViewController(activityItems: items, applicationActivities: nil)
    }

    func updateUIViewController(_ controller: UIActivityViewController, context: Context) {}
}
