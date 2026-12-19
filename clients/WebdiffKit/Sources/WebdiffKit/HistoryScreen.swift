import Connect
import SwiftUI
import WebdiffProto

/// HistoryListScreen lists the archived sessions, of one checkout or of
/// all, the newest first.
public struct HistoryListScreen: View {
    @Environment(HubModel.self) private var model
    let ref: HubCheckoutRef?
    @State private var rows: [HubHistoryRow] = []
    @State private var error: String?

    public init(ref: HubCheckoutRef?) {
        self.ref = ref
    }

    public var body: some View {
        List {
            if let error {
                Text(error).foregroundStyle(.red)
            }
            ForEach(Array(rows.enumerated()), id: \.offset) { _, r in
                NavigationLink(value: AppRoute.history(r.id)) {
                    HStack {
                        VStack(alignment: .leading) {
                            Text(r.started.date, format: .dateTime.year().month().day().hour().minute())
                            Text(r.ref.name.isEmpty ? r.session : r.ref.name)
                                .font(.caption)
                                .foregroundStyle(.secondary)
                        }
                        Spacer()
                        Text(r.branch)
                            .font(.caption)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
            }
            if rows.isEmpty && error == nil {
                Text("No session history yet.").foregroundStyle(.secondary)
            }
        }
        .navigationTitle(ref == nil ? "session history" : "history: \(ref!.name)")
        .task {
            var req = HubListHistoryRequest()
            if let ref {
                req.ref = ref
            }
            switch await model.hub.listHistory(request: req).result {
            case .success(let resp):
                rows = resp.entries
            case .failure(let err):
                error = err.message ?? "\(err.code)"
            }
        }
    }
}

/// HistoryScreen shows one archived session, with resume and forget.
public struct HistoryScreen: View {
    @Environment(HubModel.self) private var model
    let id: String
    @State private var entry: HubGetHistoryResponse?
    @State private var error: String?
    @State private var resumed: String?
    var styled = StyledText()

    public init(id: String) {
        self.id = id
    }

    public var body: some View {
        Group {
            if let e = entry {
                ScrollView([.vertical, .horizontal]) {
                    LazyVStack(alignment: .leading, spacing: 0) {
                        if let resumed {
                            Notice(text: resumed)
                        }
                        if e.resume == .newSession && !e.textPath.isEmpty {
                            Notice(text: "A resume starts a new agent. Give it the old scrollback: \(e.textPath)")
                        }
                        ForEach(Array(e.lines.enumerated()), id: \.offset) { _, row in
                            Text(styled.attributed(row))
                                .lineLimit(1)
                                .fixedSize()
                        }
                    }
                    .padding(4)
                }
                .background(Color(rgb: styled.palette.background))
                .foregroundStyle(Color(rgb: styled.palette.foreground))
            } else if let error {
                ContentUnavailableView("Cannot show the session", systemImage: "exclamationmark.triangle", description: Text(error))
            } else {
                ProgressView()
            }
        }
        .navigationTitle(entry?.entry.ref.name ?? "session")
        .terminalChrome()
        .toolbar {
            if let e = entry {
                ToolbarItemGroup {
                    if e.resume != .unspecified {
                        Button("resume") {
                            Task { await resume(e) }
                        }
                    }
                    if e.canForget {
                        Button("forget", role: .destructive) {
                            Task { await forget() }
                        }
                    }
                }
            }
        }
        .task {
            await load()
        }
    }

    private func load() async {
        var req = HubGetHistoryRequest()
        req.id = id
        switch await model.hub.getHistory(request: req).result {
        case .success(let resp):
            entry = resp
        case .failure(let err):
            error = err.message ?? "\(err.code)"
        }
    }

    private func resume(_ e: HubGetHistoryResponse) async {
        var req = HubStartSessionRequest()
        req.ref = e.entry.ref
        req.n = e.n
        if e.resume == .piSession {
            req.resumeHistoryID = e.entry.id
        }
        switch await model.hub.startSession(request: req).result {
        case .success:
            // The session runs in Rex: open it there.
            resumed = "Resumed. Open the session in Rex."
        case .failure(let err):
            error = err.message ?? "\(err.code)"
        }
    }

    private func forget() async {
        var req = HubForgetHistoryRequest()
        req.id = id
        _ = await model.hub.forgetHistory(request: req)
        await load()
    }
}

/// FileScreen shows a directory or a file of a checkout.
public struct FileScreen: View {
    @Environment(HubModel.self) private var model
    let ref: HubCheckoutRef
    let path: String
    @State private var file: HubFileView?
    @State private var source = false
    @State private var error: String?
    var styled = StyledText()

    public init(ref: HubCheckoutRef, path: String) {
        self.ref = ref
        self.path = path
    }

    public var body: some View {
        Group {
            if let f = file {
                content(f)
            } else if let error {
                ContentUnavailableView("Cannot show the file", systemImage: "exclamationmark.triangle", description: Text(error))
            } else {
                ProgressView()
            }
        }
        .navigationTitle(path.isEmpty ? ref.name : (path as NSString).lastPathComponent)
        .terminalChrome()
        .toolbar {
            if case .markdown = file?.content {
                Button("source") { source = true }
            } else if source {
                Button("rendered") { source = false }
            }
        }
        .task(id: source) {
            var req = HubGetFileRequest()
            req.ref = ref
            req.path = path
            req.source = source
            switch await model.hub.getFile(request: req).result {
            case .success(let resp):
                file = resp.file
            case .failure(let err):
                error = err.message ?? "\(err.code)"
            }
        }
    }

    @ViewBuilder
    private func content(_ f: HubFileView) -> some View {
        switch f.content {
        case .directory(let d):
            List(Array(d.entries.enumerated()), id: \.offset) { _, e in
                NavigationLink(value: AppRoute.file(ref, path.isEmpty ? e.name : path + "/" + e.name)) {
                    Label(e.name, systemImage: e.isDir ? "folder" : "doc")
                }
            }
        case .text(let t):
            ScrollView([.vertical, .horizontal]) {
                LazyVStack(alignment: .leading, spacing: 0) {
                    ForEach(Array(t.lines.enumerated()), id: \.offset) { i, line in
                        HStack(spacing: 8) {
                            Text(verbatim: "\(i + 1)")
                                .foregroundStyle(.secondary)
                                .frame(width: 44, alignment: .trailing)
                            Text(styled.attributed(line))
                        }
                        .font(styled.font)
                        .lineLimit(1)
                        .fixedSize()
                    }
                }
                .padding(4)
            }
            .background(Color(rgb: styled.palette.background))
            .foregroundStyle(Color(rgb: styled.palette.foreground))
        case .markdown(let md):
            ScrollView {
                MarkdownText(source: md.source)
                    .padding()
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
        case .placeholder(let msg):
            ContentUnavailableView(msg, systemImage: "doc")
        case nil:
            EmptyView()
        }
    }
}

/// MarkdownText renders Markdown with the parser of Foundation, one
/// block for each paragraph. A link opens only through the openURL action
/// of the environment, which asks first (see RootView).
struct MarkdownText: View {
    let source: String

    var body: some View {
        let blocks = source.components(separatedBy: "\n\n")
        VStack(alignment: .leading, spacing: 10) {
            ForEach(Array(blocks.enumerated()), id: \.offset) { _, block in
                if block.hasPrefix("```") {
                    Text(block)
                        .font(.system(.footnote, design: .monospaced))
                        .textSelection(.enabled)
                } else if let a = try? AttributedString(markdown: block, options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace)) {
                    Text(a)
                        .font(block.hasPrefix("#") ? .headline : .body)
                        .textSelection(.enabled)
                } else {
                    Text(block)
                }
            }
        }
    }
}
