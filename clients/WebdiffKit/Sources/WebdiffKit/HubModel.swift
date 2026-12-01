import Connect
import Foundation
import Observation
import WebdiffProto

/// CheckoutRoute is a navigation target: the diff view of a checkout.
public struct CheckoutRoute: Hashable, Sendable {
    public let ref: HubCheckoutRef

    public init(ref: HubCheckoutRef) {
        self.ref = ref
    }
}

/// HubModel is the state of the app: the connection to wdd, the home
/// view, and the change counters that tell the other views to load
/// again.
@MainActor
@Observable
public final class HubModel {
    /// hubURL is the base URL of wdd, for example
    /// "https://wdd.example.ts.net". It is a setting of the user, and
    /// never comes from a server.
    public private(set) var hubURL: String
    public private(set) var home: HubHome?
    public private(set) var homeError: String?
    /// connected is true while the Watch stream is open and wdd is
    /// connected to the sandbox.
    public private(set) var connected = false
    /// sandboxError is the reason when wdd is not connected to the
    /// sandbox.
    public private(set) var sandboxError: String?
    /// revisions counts the changes of each checkout. A view of a
    /// checkout loads again when its count changes.
    public private(set) var revisions: [String: Int] = [:]
    /// commentRevisions counts the changes of the comments of each
    /// checkout.
    public private(set) var commentRevisions: [String: Int] = [:]

    private var client: HubClient
    private var watchTask: Task<Void, Never>?
    private var homeTask: Task<Void, Never>?

    public static let hubURLKey = "hubURL"

    public init(hubURL: String? = nil) {
        let url = hubURL ?? UserDefaults.standard.string(forKey: Self.hubURLKey) ?? "http://127.0.0.1:9420"
        self.hubURL = url
        self.client = makeHubClient(host: url)
    }

    /// setHubURL changes the server and connects again.
    public func setHubURL(_ url: String) {
        let url = url.trimmingCharacters(in: .whitespacesAndNewlines)
        guard url != hubURL, URL(string: url)?.scheme != nil else { return }
        UserDefaults.standard.set(url, forKey: Self.hubURLKey)
        hubURL = url
        client = makeHubClient(host: url)
        home = nil
        start()
    }

    public var hub: HubClient { client }

    /// revision returns the change count of a checkout.
    public func revision(_ ref: HubCheckoutRef) -> Int {
        revisions[Self.key(ref)] ?? 0
    }

    /// commentRevision returns the change count of the comments of a
    /// checkout.
    public func commentRevision(_ ref: HubCheckoutRef) -> Int {
        commentRevisions[Self.key(ref)] ?? 0
    }

    static func key(_ ref: HubCheckoutRef) -> String {
        "\(ref.kind.rawValue)/\(ref.name)"
    }

    /// start loads the home view and follows the events of wdd. It
    /// connects again after an error.
    public func start() {
        watchTask?.cancel()
        let client = self.client
        watchTask = Task { [weak self] in
            await self?.loadHome()
            while !Task.isCancelled {
                let stream = client.watch()
                do {
                    try stream.send(HubWatchRequest())
                } catch {
                    self?.homeError = "watch: \(error)"
                }
                for await result in stream.results() {
                    guard let self else { return }
                    switch result {
                    case .message(let ev):
                        self.handle(ev)
                    case .complete(_, let error, _):
                        if let error {
                            self.sandboxError = "\(error)"
                        }
                    case .headers:
                        break
                    }
                }
                stream.cancel()
                self?.connected = false
                try? await Task.sleep(for: .seconds(2))
            }
        }
    }

    private func handle(_ ev: HubWatchResponse) {
        switch ev.event {
        case .hello:
            if !connected {
                connected = true
                bumpAll()
                scheduleHome()
            }
        case .homeChanged, .sessionsChanged:
            scheduleHome()
        case .checkoutChanged(let c):
            revisions[Self.key(c.ref), default: 0] += 1
        case .sandboxStatus(let s):
            sandboxError = s.connected ? nil : s.error
            if s.connected {
                bumpAll()
                scheduleHome()
            }
        case .commentsChanged(let c):
            commentRevisions[Self.key(c.ref), default: 0] += 1
        case .turnEnded, .historyChanged, nil:
            break
        }
    }

    private func bumpAll() {
        for k in revisions.keys {
            revisions[k, default: 0] += 1
        }
    }

    /// scheduleHome loads the home view after a short wait, so that a
    /// burst of events makes one load.
    private func scheduleHome() {
        homeTask?.cancel()
        homeTask = Task { [weak self] in
            try? await Task.sleep(for: .milliseconds(300))
            guard !Task.isCancelled else { return }
            await self?.loadHome()
        }
    }

    public func loadHome() async {
        let resp = await client.getHome(request: HubGetHomeRequest())
        switch resp.result {
        case .success(let msg):
            home = msg.home
            homeError = nil
        case .failure(let err):
            homeError = err.message ?? "\(err.code)"
        }
    }

    /// diff returns the diff view of a checkout.
    public func diff(_ req: HubGetDiffRequest) async -> Result<HubDiffView, ConnectError> {
        await client.getDiff(request: req).result.map(\.diff)
    }

    /// saveSelection saves the excluded changes of a checkout.
    public func saveSelection(_ ref: HubCheckoutRef, excluded: [String]) async -> ConnectError? {
        var req = HubSaveSelectionRequest()
        req.ref = ref
        req.selection.excluded = excluded
        if case .failure(let err) = await client.saveSelection(request: req).result {
            return err
        }
        return nil
    }
}
