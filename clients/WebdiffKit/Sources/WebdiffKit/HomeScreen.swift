import SwiftUI
import WebdiffProto

/// HomeScreen is the home view: the repos, the worktrees grouped by
/// branch, and the other sessions.
public struct HomeScreen: View {
    @Environment(HubModel.self) private var model
    @State private var showSettings = false

    public init() {}

    public var body: some View {
        Group {
            if let home = model.home {
                HomeList(home: home)
            } else if let err = model.homeError {
                ContentUnavailableView("Cannot reach wdd", systemImage: "network.slash", description: Text(err))
            } else {
                ProgressView()
            }
        }
        .navigationTitle(model.home?.rootName ?? "webdiff")
        .toolbar {
            ToolbarItemGroup {
                NavigationLink(value: AppRoute.historyList(nil)) {
                    Label("history", systemImage: "clock")
                }
                Button {
                    showSettings = true
                } label: {
                    Label("Settings", systemImage: "gear")
                }
            }
        }
        .sheet(isPresented: $showSettings) {
            SettingsSheet()
        }
        .safeAreaInset(edge: .top) {
            if let err = model.sandboxError {
                Text(err)
                    .font(.footnote)
                    .padding(6)
                    .frame(maxWidth: .infinity)
                    .background(.orange.opacity(0.3))
            }
        }
    }
}

/// HomeList is the list of the home view, for a home value. Tests render
/// it with sample data.
public struct HomeList: View {
    let home: HubHome
    @Environment(HubModel.self) private var model

    public init(home: HubHome) {
        self.home = home
    }

    public var body: some View {
        // Each checkout and each session is a row of its own: a row with
        // more than one link does not work well in a List.
        List {
            if !home.onMain.isEmpty {
                Section {
                    ForEach(Array(home.onMain.enumerated()), id: \.offset) { _, row in
                        CheckoutRowView(row: row)
                        SessionRows(rows: row.sessions)
                    }
                }
            }
            if !home.repos.isEmpty {
                Section("repos") {
                    ForEach(Array(home.repos.enumerated()), id: \.offset) { _, repo in
                        NavigationLink(value: AppRoute.diff(repo.ref)) {
                            Text(repo.name).font(.headline)
                        }
                        SessionRows(rows: repo.sessions)
                    }
                }
            }
            if !home.worktreeGroups.isEmpty {
                Section("worktrees") {
                    ForEach(Array(home.worktreeGroups.enumerated()), id: \.offset) { _, group in
                        Text(group.title)
                            .font(.headline)
                            .lineLimit(1)
                        ForEach(Array(group.worktrees.enumerated()), id: \.offset) { _, row in
                            CheckoutRowView(row: row)
                            SessionRows(rows: row.sessions)
                        }
                    }
                }
            }
            if !home.otherSessions.isEmpty {
                Section("other sessions") {
                    SessionRows(rows: home.otherSessions)
                }
            }
        }
        .refreshable {
            await model.loadHome()
        }
    }
}

/// CheckoutRowView is one repo or worktree, with its stats and sessions.
/// The name is at the left, the state at the right, and the line counts
/// below the name, so that the row fits on a phone.
struct CheckoutRowView: View {
    let row: HubCheckoutRow

    var body: some View {
        Group {
            NavigationLink(value: AppRoute.diff(row.ref)) {
                HStack(alignment: .firstTextBaseline) {
                    VStack(alignment: .leading, spacing: 2) {
                        Text(row.label)
                            .lineLimit(1)
                        SummaryText(summary: row.allChanges)
                            .font(.caption)
                    }
                    Spacer()
                    Group {
                        if row.broken {
                            Text("broken")
                        } else if !row.error.isEmpty {
                            Text("unavailable")
                        } else if row.ref.kind == .worktree {
                            Text(verbatim: "\(row.commitCount) \(row.commitCount == 1 ? "commit" : "commits")")
                        } else {
                            Text(row.branchLabel)
                        }
                    }
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    if row.ref.kind == .worktree {
                        Text(verbatim: row.dirty ? "●" : " ")
                            .foregroundStyle(.orange)
                            .accessibilityLabel(row.dirty ? "uncommitted changes" : "")
                    }
                }
                .font(.subheadline)
            }
        }
    }
}

/// SummaryText shows the counts of changed files and lines. The digits
/// do not use the separators of the locale, as in git.
struct SummaryText: View {
    let summary: HubSummary

    var body: some View {
        if summary.files > 0 {
            HStack(spacing: 4) {
                Text(verbatim: "\(summary.files) \(summary.files == 1 ? "file" : "files")")
                    .foregroundStyle(.secondary)
                if summary.insertions > 0 {
                    Text(verbatim: "+\(summary.insertions)").foregroundStyle(.green)
                }
                if summary.deletions > 0 {
                    Text(verbatim: "-\(summary.deletions)").foregroundStyle(.red)
                }
            }
            .lineLimit(1)
            .fixedSize()
            .monospacedDigit()
        }
    }
}

/// SessionRows lists sessions. A stopped row opens its archive. A live
/// row only shows the state: Rex shows the terminal.
struct SessionRows: View {
    let rows: [HubSessionRow]

    var body: some View {
        ForEach(Array(rows.enumerated()), id: \.offset) { _, s in
            if s.stopped {
                NavigationLink(value: AppRoute.history(s.historyID)) {
                    row(s)
                }
            } else {
                row(s)
            }
        }
    }

    private func row(_ s: HubSessionRow) -> some View {
        HStack(spacing: 6) {
            Circle()
                .fill(s.stopped ? Color.gray : (s.spinning ? Color.orange : Color.green))
                .frame(width: 7, height: 7)
            Text(s.description_p)
                .lineLimit(1)
                .foregroundStyle(s.stopped ? .secondary : .primary)
            Spacer()
            if s.hasLastUsed {
                Text(s.lastUsed.date, style: .relative)
                    .foregroundStyle(.secondary)
            }
        }
        .font(.caption)
    }
}

/// SettingsSheet sets the URL of wdd.
struct SettingsSheet: View {
    @Environment(HubModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var url = ""

    var body: some View {
        NavigationStack {
            Form {
                Section("wdd") {
                    TextField("URL", text: $url)
                        .autocorrectionDisabled()
                        #if os(iOS)
                        .textInputAutocapitalization(.never)
                        .keyboardType(.URL)
                        #endif
                }
            }
            .navigationTitle("Settings")
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button("Save") {
                        model.setHubURL(url)
                        dismiss()
                    }
                }
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") {
                        dismiss()
                    }
                }
            }
        }
        .onAppear {
            url = model.hubURL
        }
    }
}
