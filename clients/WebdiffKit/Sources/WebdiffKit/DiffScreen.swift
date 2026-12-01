import Connect
import SwiftUI
import WebdiffProto

/// DiffScreen is the diff view of a checkout.
public struct DiffScreen: View {
    @Environment(HubModel.self) private var model
    let ref: HubCheckoutRef
    @State private var view: HubDiffView?
    @State private var comments: [HubReviewComment] = []
    @State private var error: String?
    @State private var loading = false
    /// commit is the commit of the commit view, or nil.
    @State private var commit: String?
    @State private var fullContext = false
    @State private var showPicker = false
    @State private var showComments = false
    @State private var composer: CommentTarget?
    #if os(macOS)
    @State private var aix = AixRunner()
    #endif

    public init(ref: HubCheckoutRef, commit: String? = nil) {
        self.ref = ref
        self._commit = State(initialValue: commit)
    }

    private struct LoadKey: Equatable {
        var revision: Int
        var commit: String?
        var fullContext: Bool
    }

    public var body: some View {
        Group {
            if let view {
                DiffContent(view: view, comments: comments, onCommit: { sha in commit = sha }, onComment: { composer = $0 })
            } else if let error {
                ContentUnavailableView("Cannot show the diff", systemImage: "exclamationmark.triangle", description: Text(error))
            } else {
                ProgressView()
            }
        }
        .navigationTitle(view?.heading.title ?? ref.name)
        .terminalChrome()
        .toolbar {
            ToolbarItemGroup {
                if loading {
                    ProgressView().controlSize(.small)
                }
                if commit != nil {
                    Button("all changes") {
                        commit = nil
                    }
                }
                Button {
                    showPicker = true
                } label: {
                    Text(verbatim: "changes (\(selectedCount))")
                }
                .disabled(view == nil || commit != nil)
                Button {
                    showComments = true
                } label: {
                    Label {
                        Text(verbatim: "comments (\(comments.count))")
                    } icon: {
                        Image(systemName: "text.bubble")
                    }
                }
                Menu {
                    if let s = view?.session {
                        NavigationLink(value: AppRoute.checkoutSession(ref, s.n)) {
                            Label(s.running ? "open \(s.label)" : "start \(s.label)", systemImage: "terminal")
                        }
                    }
                    NavigationLink(value: AppRoute.file(ref, "")) {
                        Label("files", systemImage: "folder")
                    }
                    Toggle(isOn: $fullContext) {
                        Label("full context", systemImage: "text.alignleft")
                    }
                    #if os(macOS)
                    if let g = view?.github, !g.branch.isEmpty {
                        Divider()
                        Button("push \(g.branch) to GitHub with aix…") {
                            Task { await aix.run(["push", g.repo, g.branch, g.dir, g.headSha]) }
                        }
                    }
                    #endif
                } label: {
                    Label("More", systemImage: "ellipsis.circle")
                }
            }
        }
        .sheet(isPresented: $showPicker) {
            if let view {
                ChangesPicker(choices: view.choices) { excluded in
                    Task {
                        _ = await model.saveSelection(ref, excluded: excluded)
                        await load()
                    }
                }
            }
        }
        .sheet(isPresented: $showComments) {
            if let view {
                CommentsSheet(ref: ref, view: view, comments: comments, onChange: { Task { await loadComments() } }, postToGitHub: postToGitHub)
            }
        }
        .sheet(item: $composer) { target in
            CommentComposer(ref: ref, target: target, headSHA: view?.headSha ?? "") {
                Task { await loadComments() }
            }
        }
        #if os(macOS)
        .sheet(item: Binding(get: { aix.prompt }, set: { _ in })) { prompt in
            AixConfirmSheet(prompt: prompt) { aix.confirm($0) }
        }
        .alert("aix", isPresented: Binding(get: { aix.result != nil || aix.error != nil }, set: { _ in })) {
            Button("OK") {}
        } message: {
            Text(aix.error ?? aix.result ?? "")
        }
        #endif
        .task(id: LoadKey(revision: model.revision(ref), commit: commit, fullContext: fullContext)) {
            await load()
        }
        .task(id: model.commentRevision(ref)) {
            await loadComments()
        }
        .refreshable {
            await load()
        }
    }

    private var postToGitHub: (() -> Void)? {
        #if os(macOS)
        guard let g = view?.github else { return nil }
        return {
            Task {
                await aix.run(["review", g.repo, g.dir])
                await loadComments()
            }
        }
        #else
        return nil
        #endif
    }

    private var selectedCount: Int {
        view?.choices.filter { $0.selected && $0.enabled }.count ?? 0
    }

    private func load() async {
        loading = true
        defer { loading = false }
        var req = HubGetDiffRequest()
        req.ref = ref
        req.fullContext = fullContext
        req.columns = 120
        if let commit {
            req.commitSha = commit
        }
        switch await model.diff(req) {
        case .success(let v):
            view = v
            error = nil
        case .failure(let err):
            error = err.message ?? "\(err.code)"
        }
    }

    private func loadComments() async {
        var req = HubListCommentsRequest()
        req.ref = ref
        if case .success(let resp) = await model.hub.listComments(request: req).result {
            comments = resp.comments
        }
    }
}

/// CommentTarget is where a new comment goes: a line, a file, or the
/// whole change.
public struct CommentTarget: Identifiable, Hashable, Sendable {
    public var file = ""
    public var oldLine = ""
    public var newLine = ""
    public var id: String { "\(file)|\(oldLine)|\(newLine)" }

    var label: String {
        switch true {
        case file.isEmpty: "the whole change"
        case !newLine.isEmpty: "\(file):\(newLine)"
        case !oldLine.isEmpty: "\(file) (removed line \(oldLine))"
        default: "\(file) (whole file)"
        }
    }
}

/// DiffRow is one row of the diff list.
enum DiffRow {
    case file(index: Int)
    case line(file: Int, line: Int)
    case comment(HubReviewComment)
}

/// DiffContent shows a diff view. Tests render it with sample data.
///
/// The files and lines are one lazy list in a scroll view that scrolls in
/// both directions, because delta does not wrap the lines. A list with
/// one view for each line of a large diff uses too much memory.
public struct DiffContent: View {
    let view: HubDiffView
    var comments: [HubReviewComment] = []
    var onCommit: (String) -> Void = { _ in }
    var onComment: (CommentTarget) -> Void = { _ in }
    var styled = StyledText()
    @State private var closed: Set<Int> = []

    public init(view: HubDiffView, comments: [HubReviewComment] = [], onCommit: @escaping (String) -> Void = { _ in }, onComment: @escaping (CommentTarget) -> Void = { _ in }) {
        self.view = view
        self.comments = comments
        self.onCommit = onCommit
        self.onComment = onComment
    }

    /// commentKey is the place of a comment: the file, and the last line
    /// of its range on the new side, or else on the old side.
    static func commentKey(file: String, old: String, new: String) -> String {
        let last = { (r: String) in r.split(separator: "-").last.map(String.init) ?? "" }
        if !new.isEmpty { return "\(file)|n\(last(new))" }
        if !old.isEmpty { return "\(file)|o\(last(old))" }
        return "\(file)|"
    }

    private var rows: [DiffRow] {
        var byKey: [String: [HubReviewComment]] = [:]
        for c in comments where !c.file.isEmpty {
            byKey[Self.commentKey(file: c.file, old: c.oldLine, new: c.newLine), default: []].append(c)
        }
        var out: [DiffRow] = []
        for (i, f) in view.files.enumerated() {
            out.append(.file(index: i))
            for c in byKey["\(f.path)|"] ?? [] {
                out.append(.comment(c))
            }
            if closed.contains(i) { continue }
            for (j, l) in f.lines.enumerated() {
                out.append(.line(file: i, line: j))
                var keys: [String] = []
                if l.newLine > 0 { keys.append("\(f.path)|n\(l.newLine)") }
                if l.oldLine > 0 && l.newLine == 0 { keys.append("\(f.path)|o\(l.oldLine)") }
                for k in keys {
                    for c in byKey[k] ?? [] {
                        out.append(.comment(c))
                    }
                }
            }
        }
        return out
    }

    public var body: some View {
        ScrollView([.vertical, .horizontal]) {
            LazyVStack(alignment: .leading, spacing: 0) {
                VStack(alignment: .leading, spacing: 8) {
                    DiffHeader(view: view)
                    if !view.selectionReset.isEmpty {
                        Notice(text: "The selected changes cannot be shown, so all changes are shown. \(view.selectionReset)")
                    }
                    ForEach(Array(comments.filter { $0.file.isEmpty }.enumerated()), id: \.offset) { _, c in
                        CommentBubble(comment: c)
                    }
                    if !view.commitMessages.isEmpty {
                        CommitMessages(messages: view.commitMessages, onCommit: onCommit)
                    }
                    if view.files.isEmpty {
                        Text(view.emptyMessage)
                            .foregroundStyle(.secondary)
                            .padding()
                    } else if !view.emptyMessage.isEmpty {
                        Notice(text: view.emptyMessage)
                    }
                }
                .frame(maxWidth: 700, alignment: .leading)
                .padding(.vertical, 8)
                ForEach(Array(rows.enumerated()), id: \.offset) { _, row in
                    switch row {
                    case .file(let i):
                        FileHeading(file: view.files[i], open: !closed.contains(i)) {
                            if closed.contains(i) {
                                closed.remove(i)
                            } else {
                                closed.insert(i)
                            }
                        } onComment: {
                            onComment(CommentTarget(file: view.files[i].path))
                        }
                        .frame(maxWidth: 700, alignment: .leading)
                    case .line(let i, let j):
                        let line = view.files[i].lines[j]
                        DiffLineView(line: line, styled: styled)
                            .padding(.horizontal, 4)
                            .contentShape(Rectangle())
                            .onTapGesture {
                                if line.newLine > 0 || line.oldLine > 0 {
                                    onComment(CommentTarget(
                                        file: view.files[i].path,
                                        oldLine: line.newLine > 0 ? "" : "\(line.oldLine)",
                                        newLine: line.newLine > 0 ? "\(line.newLine)" : ""))
                                } else if line.kind == .fileAnchor {
                                    onComment(CommentTarget(file: view.files[i].path))
                                }
                            }
                    case .comment(let c):
                        CommentBubble(comment: c)
                            .frame(maxWidth: 600, alignment: .leading)
                            .padding(.leading, 60)
                    }
                }
            }
        }
        .background(Color(rgb: styled.palette.background))
        .foregroundStyle(Color(rgb: styled.palette.foreground))
    }
}

/// CommentBubble shows one comment.
struct CommentBubble: View {
    let comment: HubReviewComment

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            HStack {
                Text(comment.source == .agent ? comment.author : "you").bold()
                if comment.outdated {
                    Text("outdated").foregroundStyle(.orange)
                }
            }
            .font(.caption)
            Text(comment.text)
                .font(.callout)
                .textSelection(.enabled)
        }
        .padding(8)
        .background(comment.source == .agent ? Color.purple.opacity(0.3) : Color.blue.opacity(0.3), in: RoundedRectangle(cornerRadius: 8))
        .padding(.vertical, 4)
    }
}

/// CommentComposer writes a new draft.
struct CommentComposer: View {
    @Environment(HubModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let ref: HubCheckoutRef
    let target: CommentTarget
    let headSHA: String
    let onSaved: () -> Void
    @State private var text = ""
    @State private var error: String?

    var body: some View {
        NavigationStack {
            Form {
                Section(target.label) {
                    TextEditor(text: $text)
                        .frame(minHeight: 120)
                }
                if let error {
                    Text(error).foregroundStyle(.red)
                }
            }
            .navigationTitle("comment")
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button("Save") {
                        Task { await save() }
                    }
                    .disabled(text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                }
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") { dismiss() }
                }
            }
        }
    }

    private func save() async {
        var req = HubSaveCommentRequest()
        req.ref = ref
        req.file = target.file
        req.oldLine = target.oldLine
        req.newLine = target.newLine
        req.text = text
        req.headSha = headSHA
        switch await model.hub.saveComment(request: req).result {
        case .success:
            onSaved()
            dismiss()
        case .failure(let err):
            error = err.message ?? "\(err.code)"
        }
    }
}

/// CommentsSheet lists the comments of the checkout: send them to the
/// agent, or on the Mac to GitHub with aix; edit or delete each.
struct CommentsSheet: View {
    @Environment(HubModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let ref: HubCheckoutRef
    let view: HubDiffView
    let comments: [HubReviewComment]
    let onChange: () -> Void
    let postToGitHub: (() -> Void)?
    @State private var editing: HubReviewComment?
    @State private var editText = ""
    @State private var newOverall = ""
    @State private var error: String?

    var body: some View {
        NavigationStack {
            List {
                Section("overall comment") {
                    TextField("a comment on the whole change", text: $newOverall, axis: .vertical)
                    Button("add") {
                        Task { await addOverall() }
                    }
                    .disabled(newOverall.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                }
                Section("comments (\(comments.count))") {
                    ForEach(Array(comments.enumerated()), id: \.offset) { _, c in
                        VStack(alignment: .leading, spacing: 4) {
                            Text(location(c)).font(.caption).foregroundStyle(.secondary)
                            if editing?.id == c.id {
                                TextField("text", text: $editText, axis: .vertical)
                                HStack {
                                    Button("save") { Task { await saveEdit(c) } }
                                    Button("cancel") { editing = nil }
                                }
                            } else {
                                CommentBubble(comment: c)
                                HStack {
                                    Button("edit") {
                                        editing = c
                                        editText = c.text
                                    }
                                    Button("delete", role: .destructive) {
                                        Task { await delete([c.id]) }
                                    }
                                }
                                .buttonStyle(.borderless)
                                .font(.caption)
                            }
                        }
                    }
                }
                if let error {
                    Text(error).foregroundStyle(.red)
                }
            }
            .navigationTitle("comments")
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Close") { dismiss() }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button("send to \(view.session.label)") {
                        Task { await send() }
                    }
                    .disabled(comments.isEmpty)
                }
                if let postToGitHub, view.hasGithub {
                    ToolbarItem {
                        Button(view.github.fullView ? "post to GitHub…" : "post to GitHub (partial view)…") {
                            postToGitHub()
                            dismiss()
                        }
                        .disabled(comments.isEmpty)
                    }
                }
            }
        }
    }

    private func location(_ c: HubReviewComment) -> String {
        CommentTarget(file: c.file, oldLine: c.oldLine, newLine: c.newLine).label
    }

    private func addOverall() async {
        var req = HubSaveCommentRequest()
        req.ref = ref
        req.text = newOverall
        req.headSha = view.headSha
        if case .failure(let err) = await model.hub.saveComment(request: req).result {
            error = err.message ?? "\(err.code)"
            return
        }
        newOverall = ""
        onChange()
    }

    private func saveEdit(_ c: HubReviewComment) async {
        var req = HubSaveCommentRequest()
        req.ref = ref
        req.id = c.id
        req.text = editText
        if case .failure(let err) = await model.hub.saveComment(request: req).result {
            error = err.message ?? "\(err.code)"
            return
        }
        editing = nil
        onChange()
    }

    private func delete(_ ids: [String]) async {
        var req = HubDeleteCommentsRequest()
        req.ref = ref
        req.ids = ids
        _ = await model.hub.deleteComments(request: req)
        onChange()
    }

    private func send() async {
        var req = HubSendCommentsRequest()
        req.ref = ref
        req.n = view.session.n
        req.ids = comments.map(\.id)
        switch await model.hub.sendComments(request: req).result {
        case .success:
            onChange()
            dismiss()
        case .failure(let err):
            error = err.message ?? "\(err.code)"
        }
    }
}

#if os(macOS)
/// AixConfirmSheet shows the plan of aix, and the user confirms it.
struct AixConfirmSheet: View {
    let prompt: AixRunner.Prompt
    let answer: (Bool) -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("aix will \(prompt.action)").font(.headline)
            Text("aix made this plan from GitHub and the sandbox. Read it before you confirm.")
                .font(.caption)
                .foregroundStyle(.secondary)
            ScrollView {
                Text(prompt.plan)
                    .font(.system(.caption, design: .monospaced))
                    .textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
            .frame(minHeight: 200, maxHeight: 500)
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { answer(false) }
                    .keyboardShortcut(.cancelAction)
                Button(prompt.action) { answer(true) }
            }
        }
        .padding()
        .frame(minWidth: 520)
    }
}
#endif

struct Notice: View {
    let text: String

    var body: some View {
        Text(text)
            .font(.footnote)
            .padding(8)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(.orange.opacity(0.25))
    }
}

/// DiffHeader is the heading of the diff view: the checkout, the branch,
/// and the stats.
struct DiffHeader: View {
    let view: HubDiffView

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            HStack {
                Text(view.heading.branch).bold()
                Spacer()
                SummaryText(summary: view.heading.stats)
            }
            Text(view.heading.displayPath)
                .font(.caption)
                .foregroundStyle(.secondary)
        }
        .font(.subheadline)
        .padding(.horizontal)
    }
}

/// CommitMessages shows the messages of the selected commits.
struct CommitMessages: View {
    let messages: [HubCommitMessage]
    let onCommit: (String) -> Void
    @State private var open = true

    var body: some View {
        DisclosureGroup(isExpanded: $open) {
            VStack(alignment: .leading, spacing: 10) {
                ForEach(Array(messages.enumerated()), id: \.offset) { _, m in
                    VStack(alignment: .leading, spacing: 4) {
                        HStack {
                            Button(String(m.sha.prefix(12))) {
                                onCommit(m.sha)
                            }
                            .buttonStyle(.borderless)
                            .font(.system(.caption, design: .monospaced))
                            Text(m.author).font(.caption)
                            Text(m.date.date, format: .dateTime.year().month().day().hour().minute())
                                .font(.caption)
                                .foregroundStyle(.secondary)
                        }
                        Text(m.body)
                            .font(.system(size: 12, design: .monospaced))
                            .textSelection(.enabled)
                    }
                }
            }
            .padding(.top, 4)
        } label: {
            Text(verbatim: "commit messages (\(messages.count))").bold()
        }
        .padding(.horizontal)
    }
}

/// FileHeading is the heading of a file: a button that shows or hides
/// its lines, and a button for a comment on the whole file.
struct FileHeading: View {
    let file: HubFileDiff
    let open: Bool
    let toggle: () -> Void
    var onComment: () -> Void = {}

    var body: some View {
        HStack {
            Button(action: toggle) {
                HStack {
                    Image(systemName: open ? "chevron.down" : "chevron.right")
                        .frame(width: 12)
                    Text(file.heading)
                        .bold()
                        .lineLimit(1)
                        .truncationMode(.head)
                    Spacer()
                    if file.binary {
                        Text("binary").foregroundStyle(.secondary)
                    } else {
                        Text(verbatim: "+\(file.added)").foregroundStyle(.green)
                        Text(verbatim: "-\(file.removed)").foregroundStyle(.red)
                    }
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            Button(action: onComment) {
                Image(systemName: "text.bubble")
            }
            .buttonStyle(.borderless)
            .accessibilityLabel("comment on this file")
        }
        .font(.subheadline)
        .padding(.horizontal)
        .padding(.vertical, 6)
    }
}

/// FileDiffView shows the heading and the lines of one file, with no
/// scroll view. The snapshot tests use it.
struct FileDiffView: View {
    let file: HubFileDiff
    let styled: StyledText
    @State private var open = true

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            FileHeading(file: file, open: open) {
                open.toggle()
            }
            if open {
                FileLines(lines: file.lines, styled: styled)
            }
        }
    }
}

/// FileLines are the lines of a file diff.
struct FileLines: View {
    let lines: [HubDiffLine]
    let styled: StyledText

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            ForEach(Array(lines.enumerated()), id: \.offset) { _, line in
                DiffLineView(line: line, styled: styled)
            }
        }
        .padding(.horizontal, 4)
    }
}

/// DiffLineView is one line: the gutter, then the code.
struct DiffLineView: View {
    let line: HubDiffLine
    let styled: StyledText

    var body: some View {
        HStack(spacing: 0) {
            if line.hasGutter {
                Text(styled.attributed(line.gutter))
            }
            Text(styled.attributed(line.code))
        }
        .lineLimit(1)
        .fixedSize(horizontal: true, vertical: false)
    }
}

/// ChangesPicker selects the commits and the working tree of the diff.
struct ChangesPicker: View {
    let choices: [HubChangeChoice]
    let onApply: ([String]) -> Void
    @Environment(\.dismiss) private var dismiss
    @State private var selected: Set<String> = []

    var body: some View {
        NavigationStack {
            List {
                ForEach(Array(choices.enumerated()), id: \.offset) { _, c in
                    Toggle(isOn: Binding(
                        get: { selected.contains(c.id) },
                        set: { on in
                            if on {
                                selected.insert(c.id)
                            } else {
                                selected.remove(c.id)
                            }
                        }
                    )) {
                        VStack(alignment: .leading) {
                            Text(c.enabled ? c.label : "\(c.label) (no changes)")
                                .font(.system(.body, design: .monospaced))
                                .lineLimit(2)
                            SummaryText(summary: c.summary).font(.caption)
                        }
                    }
                    .disabled(!c.enabled)
                }
            }
            .navigationTitle("changes")
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button("Apply") {
                        // The selection is saved as what it excludes, so
                        // that a new commit is selected.
                        let excluded = choices.filter { $0.enabled && !selected.contains($0.id) }.map(\.id)
                        onApply(excluded)
                        dismiss()
                    }
                }
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") {
                        dismiss()
                    }
                }
                ToolbarItem {
                    Menu("Select") {
                        Button("All") {
                            selected = Set(choices.filter(\.enabled).map(\.id))
                        }
                        Button("None") {
                            selected = []
                        }
                    }
                }
            }
        }
        .onAppear {
            selected = Set(choices.filter { $0.selected && $0.enabled }.map(\.id))
        }
    }
}
