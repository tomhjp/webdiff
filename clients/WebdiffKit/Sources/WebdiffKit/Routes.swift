import Foundation
import WebdiffProto

/// AppRoute is a screen of the app.
public enum AppRoute: Hashable, Sendable {
    /// The diff view of a checkout.
    case diff(HubCheckoutRef)
    /// A live pane.
    case pane(String)
    /// Session n of a checkout, which can be not running.
    case checkoutSession(HubCheckoutRef, Int32)
    /// The list of the archived sessions, of one checkout or of all.
    case historyList(HubCheckoutRef?)
    /// One archived session.
    case history(String)
    /// A directory or a file of a checkout.
    case file(HubCheckoutRef, String)
}

extension AppRoute {
    /// init parses a route for WEBDIFF_OPEN: "<repos|worktrees>/<name>"
    /// is the diff view of the checkout, and
    /// "files/<repos|worktrees>/<name>[/<path>]" a file view.
    public init?(path: String) {
        if let rest = path.split(separator: "/", maxSplits: 1).last, path.hasPrefix("files/") {
            let parts = rest.split(separator: "/", maxSplits: 2).map(String.init)
            guard parts.count >= 2, let route = CheckoutRoute(path: parts[0] + "/" + parts[1]) else { return nil }
            self = .file(route.ref, parts.count == 3 ? parts[2] : "")
            return
        }
        guard let route = CheckoutRoute(path: path) else { return nil }
        self = .diff(route.ref)
    }
}
