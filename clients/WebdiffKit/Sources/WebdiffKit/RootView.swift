import SwiftUI
import WebdiffProto

/// RootView is the root of the macOS and iOS apps.
public struct RootView: View {
    @State private var model: HubModel
    @State private var path: [AppRoute]
    @State private var pendingURL: URL?
    @Environment(\.openURL) private var systemOpenURL

    /// open is a checkout to show first, for example
    /// "worktrees/corp-fix-x". Test runs from the CLI use it, because
    /// they cannot tap.
    public init(model: HubModel, open: String? = nil) {
        self._model = State(initialValue: model)
        var path: [AppRoute] = []
        if let open, let route = AppRoute(path: open) {
            path.append(route)
        }
        self._path = State(initialValue: path)
    }

    public var body: some View {
        NavigationStack(path: $path) {
            HomeScreen()
                .navigationDestination(for: AppRoute.self) { route in
                    destination(route)
                }
        }
        .environment(model)
        // A URL in a view can come from the sandbox (a link in Markdown
        // or in a terminal). The app opens it only after the user reads
        // it and says yes (docs/split/README.md, S6). Only http and https
        // URLs open, as for the links that wdd sends: another scheme can
        // be a deep link into an app (docs/security.md, Rule 1).
        .environment(\.openURL, OpenURLAction { url in
            guard Self.canOpen(url) else { return .discarded }
            pendingURL = url
            return .handled
        })
        .alert("Open this URL?", isPresented: Binding(get: { pendingURL != nil }, set: { if !$0 { pendingURL = nil } })) {
            Button("Open") {
                if let url = pendingURL {
                    systemOpenURL(url)
                }
                pendingURL = nil
            }
            Button("Cancel", role: .cancel) {
                pendingURL = nil
            }
        } message: {
            Text(pendingURL?.absoluteString ?? "")
        }
        .task {
            model.start()
        }
    }

    /// canOpen reports whether the app can open url from a view: only
    /// http and https URLs with a host.
    nonisolated static func canOpen(_ url: URL) -> Bool {
        guard let scheme = url.scheme?.lowercased(), scheme == "http" || scheme == "https" else { return false }
        return !(url.host ?? "").isEmpty
    }

    @ViewBuilder
    private func destination(_ route: AppRoute) -> some View {
        switch route {
        case .diff(let ref):
            DiffScreen(ref: ref)
        case .pane, .checkoutSession:
            SessionScreen(route: route)
        case .historyList(let ref):
            HistoryListScreen(ref: ref)
        case .history(let id):
            HistoryScreen(id: id)
        case .file(let ref, let path):
            FileScreen(ref: ref, path: path)
        }
    }
}

extension CheckoutRoute {
    /// init parses "<repos|worktrees>/<name>".
    public init?(path: String) {
        let parts = path.split(separator: "/", maxSplits: 1).map(String.init)
        guard parts.count == 2, !parts[1].isEmpty else { return nil }
        var ref = HubCheckoutRef()
        switch parts[0] {
        case "repos":
            ref.kind = .repo
        case "worktrees":
            ref.kind = .worktree
        default:
            return nil
        }
        ref.name = parts[1]
        self.init(ref: ref)
    }
}
