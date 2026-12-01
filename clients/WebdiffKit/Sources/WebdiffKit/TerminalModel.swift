import Connect
import Foundation
import Observation
import WebdiffProto

/// TerminalModel follows the rows of a pane with StreamTerminal. It
/// applies the deltas of wdd: new = old[drop : drop+keep] + append.
@MainActor
@Observable
public final class TerminalModel {
    public private(set) var rows: [HubStyledLine] = []
    /// generation changes at each update, so that a view can scroll.
    public private(set) var generation = 0
    public private(set) var heading: HubHeading?
    public private(set) var error: String?
    public private(set) var connected = false

    private let paneID: String
    private var task: Task<Void, Never>?

    public init(paneID: String) {
        self.paneID = paneID
    }

    /// start follows the pane until stop. It connects again after an
    /// error.
    public func start(client: HubClient) {
        task?.cancel()
        let paneID = paneID
        task = Task { [weak self] in
            while !Task.isCancelled {
                let stream = client.streamTerminal()
                var req = HubStreamTerminalRequest()
                req.paneID = paneID
                req.withHeading = true
                do {
                    try stream.send(req)
                } catch {
                    self?.error = "\(error)"
                }
                for await result in stream.results() {
                    guard let self else { return }
                    switch result {
                    case .message(let m):
                        self.apply(m)
                    case .complete(_, let err, _):
                        if let err {
                            self.error = (err as? ConnectError)?.message ?? "\(err)"
                        }
                    case .headers:
                        self.connected = true
                    }
                }
                stream.cancel()
                self?.connected = false
                try? await Task.sleep(for: .seconds(2))
            }
        }
    }

    public func stop() {
        task?.cancel()
        task = nil
    }

    func apply(_ m: HubStreamTerminalResponse) {
        switch m.update {
        case .heading(let h):
            heading = h
        case .rows(let r):
            if r.reset {
                rows = []
            }
            let drop = Int(r.drop), keep = Int(r.keep)
            guard drop >= 0, keep >= 0, drop + keep <= rows.count else {
                error = "bad terminal update"
                return
            }
            rows = Array(rows[drop..<drop + keep]) + r.append
            generation += 1
            error = nil
        case nil:
            break
        }
    }
}
