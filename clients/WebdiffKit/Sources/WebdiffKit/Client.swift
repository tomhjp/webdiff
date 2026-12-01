import Connect
import Foundation
import WebdiffProto

/// HubClient is the client of the hub service of wdd.
public typealias HubClient = HubHubServiceClient

/// makeHubClient returns a client of the wdd at host, for example
/// "https://wdd.example.ts.net".
public func makeHubClient(host: String) -> HubClient {
    let protocolClient = ProtocolClient(
        httpClient: URLSessionHTTPClient(),
        config: ProtocolClientConfig(
            host: host,
            networkProtocol: .connect,
            codec: ProtoCodec()
        )
    )
    return HubClient(client: protocolClient)
}
