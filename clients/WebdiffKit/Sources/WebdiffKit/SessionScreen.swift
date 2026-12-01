import Connect
import SwiftUI
import WebdiffProto

/// SessionScreen is the view of an agent session: the terminal, the keys,
/// and a message box, as the stream page of the web UI.
public struct SessionScreen: View {
    @Environment(HubModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let route: AppRoute
    @State private var session: HubSessionView?
    @State private var terminal: TerminalModel?
    @State private var error: String?
    @State private var message = ""
    @State private var agent = ""
    @State private var busy = false
    @State private var confirmRestart: String?
    @State private var follow = true
    @State private var lastSize: (Int32, Int32) = (0, 0)
    var styled = StyledText()

    public init(route: AppRoute) {
        self.route = route
    }

    public var body: some View {
        VStack(spacing: 0) {
            if let h = terminal?.heading ?? session?.heading {
                HeadingBar(heading: h)
            }
            if let terminal {
                TerminalView(model: terminal, styled: styled, follow: $follow)
                    .onGeometryChange(for: CGSize.self) { $0.size } action: { size in
                        resize(size)
                    }
                inputBar
            } else if let session, !session.running {
                startPanel(session)
            } else if let error {
                ContentUnavailableView("Cannot show the session", systemImage: "exclamationmark.triangle", description: Text(error))
            } else {
                ProgressView().frame(maxHeight: .infinity)
            }
        }
        .navigationTitle(title)
        .terminalChrome()
        .toolbar {
            ToolbarItem {
                menu
            }
        }
        .alert("Restart the session?", isPresented: Binding(get: { confirmRestart != nil }, set: { if !$0 { confirmRestart = nil } })) {
            Button("Restart", role: .destructive) {
                Task { await restart() }
            }
            Button("Cancel", role: .cancel) {}
        } message: {
            if let path = confirmRestart, !path.isEmpty {
                Text("The scrollback is saved at \(path). Give that path to the new agent to continue.")
            } else {
                Text("A new agent starts in this checkout.")
            }
        }
        .task {
            await load()
        }
        .onDisappear {
            terminal?.stop()
        }
    }

    private var title: String {
        if let s = session {
            let base = s.heading.title.isEmpty ? s.session : s.heading.title
            return s.tag.isEmpty ? base : "\(base) \(s.tag)"
        }
        return "session"
    }

    private var ref: HubCheckoutRef? {
        if case .checkoutSession(let r, _) = route { return r }
        if let s = session, s.hasHeading { return s.heading.ref }
        return nil
    }

    @ViewBuilder private var menu: some View {
        Menu {
            if let ref {
                NavigationLink(value: AppRoute.diff(ref)) {
                    Label("diff", systemImage: "plus.forwardslash.minus")
                }
                NavigationLink(value: AppRoute.historyList(ref)) {
                    Label("session history", systemImage: "clock")
                }
                Button {
                    Task { await newAgent(ref) }
                } label: {
                    Label("new agent", systemImage: "plus")
                }
            }
            if session?.agent == "pi" {
                Button {
                    key(.ctrlT)
                } label: {
                    Label("toggle thinking", systemImage: "brain")
                }
            }
            if session?.managed == true {
                Divider()
                Button(role: .destructive) {
                    Task { await askRestart() }
                } label: {
                    Label("restart session", systemImage: "arrow.clockwise")
                }
                Button(role: .destructive) {
                    Task { await stop() }
                } label: {
                    Label("stop session", systemImage: "stop")
                }
            }
        } label: {
            Label("More", systemImage: "ellipsis.circle")
        }
    }

    private var inputBar: some View {
        VStack(spacing: 6) {
            HStack(spacing: 8) {
                keyButton("esc", .escape)
                keyButton("←", .left)
                keyButton("↑", .up)
                keyButton("↓", .down)
                keyButton("→", .right)
                keyButton("enter", .enter)
                Spacer()
                if !follow {
                    Button("bottom") {
                        follow = true
                    }
                    .buttonStyle(.bordered)
                }
            }
            HStack(alignment: .bottom) {
                TextField("message…", text: $message, axis: .vertical)
                    .lineLimit(1...6)
                    .textFieldStyle(.roundedBorder)
                Button("send") {
                    Task { await send() }
                }
                .buttonStyle(.borderedProminent)
                .disabled(message.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || busy)
            }
        }
        .font(.callout)
        .padding(8)
        .background(.bar)
    }

    private func keyButton(_ label: String, _ k: HubKey) -> some View {
        Button(label) {
            key(k)
        }
        .buttonStyle(.bordered)
        .controlSize(.small)
    }

    private func startPanel(_ s: HubSessionView) -> some View {
        VStack(spacing: 12) {
            Text("No agent runs in this session.")
                .foregroundStyle(.secondary)
            Picker("agent", selection: $agent) {
                ForEach(s.agents, id: \.self) { a in
                    Text(a).tag(a)
                }
            }
            .pickerStyle(.segmented)
            .frame(maxWidth: 300)
            Button("start \(agent.isEmpty ? "agent" : agent)") {
                Task { await start() }
            }
            .buttonStyle(.borderedProminent)
            .disabled(busy)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    // MARK: actions

    private func load() async {
        var req = HubGetSessionRequest()
        switch route {
        case .pane(let id):
            req.paneID = id
        case .checkoutSession(let ref, let n):
            var cs = HubCheckoutSession()
            cs.ref = ref
            cs.n = n
            req.checkout = cs
        default:
            return
        }
        switch await model.hub.getSession(request: req).result {
        case .success(let resp):
            session = resp.session
            if agent.isEmpty {
                agent = resp.session.agents.first ?? ""
            }
            if resp.session.running {
                attach(resp.session.paneID)
            }
        case .failure(let err):
            error = err.message ?? "\(err.code)"
        }
    }

    private func attach(_ paneID: String) {
        terminal?.stop()
        let t = TerminalModel(paneID: paneID)
        t.start(client: model.hub)
        terminal = t
        follow = true
        lastSize = (0, 0)
    }

    private var paneID: String? {
        session?.running == true ? session?.paneID : nil
    }

    private func start() async {
        guard let ref else { return }
        busy = true
        defer { busy = false }
        var req = HubStartSessionRequest()
        req.ref = ref
        req.n = session?.n ?? 1
        req.agent = agent
        switch await model.hub.startSession(request: req).result {
        case .success:
            await load()
        case .failure(let err):
            error = err.message ?? "\(err.code)"
        }
    }

    private func newAgent(_ ref: HubCheckoutRef) async {
        var req = HubStartSessionRequest()
        req.ref = ref
        req.newSession = true
        req.agent = session?.agent ?? ""
        if case .failure(let err) = await model.hub.startSession(request: req).result {
            error = err.message ?? "\(err.code)"
        }
    }

    private func key(_ k: HubKey) {
        guard let paneID else { return }
        Task {
            var req = HubSendKeyRequest()
            req.paneID = paneID
            req.key = k
            _ = await model.hub.sendKey(request: req)
        }
        follow = true
    }

    private func send() async {
        guard let paneID else { return }
        busy = true
        defer { busy = false }
        var req = HubSendTextRequest()
        req.paneID = paneID
        req.text = message
        switch await model.hub.sendText(request: req).result {
        case .success:
            message = ""
            follow = true
        case .failure(let err):
            error = err.message ?? "\(err.code)"
        }
    }

    private func askRestart() async {
        guard let paneID else { return }
        var req = HubArchiveSessionRequest()
        req.paneID = paneID
        let path = (try? await model.hub.archiveSession(request: req).result.get().textPath) ?? ""
        confirmRestart = path
    }

    private func restart() async {
        guard let paneID, let ref else { return }
        var stopReq = HubStopSessionRequest()
        stopReq.paneID = paneID
        stopReq.restart = true
        if case .failure(let err) = await model.hub.stopSession(request: stopReq).result {
            error = err.message ?? "\(err.code)"
            return
        }
        terminal?.stop()
        terminal = nil
        var req = HubStartSessionRequest()
        req.ref = ref
        req.n = session?.n ?? 1
        req.agent = session?.agent ?? ""
        _ = await model.hub.startSession(request: req)
        await load()
    }

    private func stop() async {
        guard let paneID else { return }
        var req = HubStopSessionRequest()
        req.paneID = paneID
        if case .failure(let err) = await model.hub.stopSession(request: req).result {
            error = err.message ?? "\(err.code)"
            return
        }
        terminal?.stop()
        dismiss()
    }

    /// resize sets the terminal of the pane to the size of the view, as
    /// the stream page does.
    private func resize(_ size: CGSize) {
        guard let paneID, session?.managed == true else { return }
        let cell = styled.cellSize
        let cols = Int32(max(20, (size.width - 8) / cell.width))
        let rows = Int32(max(5, size.height / cell.height))
        guard (cols, rows) != lastSize else { return }
        lastSize = (cols, rows)
        Task {
            try? await Task.sleep(for: .milliseconds(300))
            guard lastSize == (cols, rows) else { return }
            var req = HubResizeTerminalRequest()
            req.paneID = paneID
            req.columns = cols
            req.rows = rows
            _ = await model.hub.resizeTerminal(request: req)
        }
    }
}

/// HeadingBar shows the branch and the stats of a checkout.
struct HeadingBar: View {
    let heading: HubHeading

    var body: some View {
        HStack {
            Text(heading.branch)
                .bold()
                .lineLimit(1)
            Spacer()
            SummaryText(summary: heading.stats)
        }
        .font(.caption)
        .padding(.horizontal)
        .padding(.vertical, 4)
        .background(.bar)
    }
}

/// TerminalView shows the rows of a pane. It follows the bottom until the
/// user scrolls up.
struct TerminalView: View {
    let model: TerminalModel
    let styled: StyledText
    @Binding var follow: Bool

    var body: some View {
        ScrollViewReader { proxy in
            ScrollView([.vertical, .horizontal]) {
                LazyVStack(alignment: .leading, spacing: 0) {
                    ForEach(Array(model.rows.enumerated()), id: \.offset) { i, row in
                        Text(styled.attributed(row))
                            .lineLimit(1)
                            .fixedSize()
                            .id(i)
                    }
                    Color.clear.frame(height: 1).id("bottom")
                }
                .padding(4)
            }
            .background(Color(rgb: styled.palette.background))
            .foregroundStyle(Color(rgb: styled.palette.foreground))
            .onChange(of: model.generation) {
                if follow {
                    proxy.scrollTo("bottom", anchor: .bottom)
                }
            }
            .onChange(of: follow) {
                if follow {
                    proxy.scrollTo("bottom", anchor: .bottom)
                }
            }
            .onScrollPhaseChange { _, phase in
                // A drag of the user stops the follow.
                if phase == .interacting {
                    follow = false
                }
            }
            .overlay(alignment: .top) {
                if let err = model.error {
                    Notice(text: err)
                }
            }
        }
    }
}
