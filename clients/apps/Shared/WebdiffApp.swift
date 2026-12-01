import SwiftUI
import WebdiffKit

/// The app of the split (docs/split/README.md) for macOS and iOS. All
/// the code is in WebdiffKit.
@main
struct WebdiffApp: App {
    @State private var model: HubModel

    init() {
        // WEBDIFF_HUB_URL sets the server for a test run from the CLI.
        let url = ProcessInfo.processInfo.environment["WEBDIFF_HUB_URL"]
        _model = State(initialValue: HubModel(hubURL: url))
    }

    var body: some Scene {
        WindowGroup {
            RootView(model: model, open: ProcessInfo.processInfo.environment["WEBDIFF_OPEN"])
        }
    }
}
