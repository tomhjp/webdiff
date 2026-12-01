#if os(macOS)
import Foundation
import Observation

/// AixRunner runs `aix -json` for the GitHub actions on the Mac
/// (docs/split/README.md, S8), as the VS Code extension does. aix writes
/// a plan and a code; the app writes the code to aix only after the user
/// confirms the plan in the dialog of the app. aix checks each argument
/// again, and is the only program that uses the GitHub credentials.
@MainActor
@Observable
public final class AixRunner {
    /// Prompt is a plan of aix that waits for the user.
    public struct Prompt: Identifiable {
        public let id = UUID()
        public let action: String
        /// plan is the plan as text, with hidden characters as marks.
        public let plan: String
        let code: String
    }

    public private(set) var prompt: Prompt?
    public private(set) var running = false
    /// result is the last result of aix, as text.
    public private(set) var result: String?
    public private(set) var error: String?

    public static let pathKey = "aixPath"
    private var answer: CheckedContinuation<Bool, Never>?

    public init() {}

    /// path is the aix program: the setting, or ~/go/bin/aix.
    public var path: String {
        if let p = UserDefaults.standard.string(forKey: Self.pathKey), !p.isEmpty {
            return p
        }
        return FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("go/bin/aix").path
    }

    /// confirm answers the prompt.
    public func confirm(_ yes: Bool) {
        prompt = nil
        answer?.resume(returning: yes)
        answer = nil
    }

    /// run runs aix -json with args.
    public func run(_ args: [String]) async {
        guard !running else { return }
        running = true
        result = nil
        error = nil
        defer { running = false }
        let p = Process()
        p.executableURL = URL(fileURLWithPath: path)
        p.arguments = ["-json"] + args
        let stdin = Pipe(), stdout = Pipe(), stderr = Pipe()
        p.standardInput = stdin
        p.standardOutput = stdout
        p.standardError = stderr
        do {
            try p.run()
        } catch {
            self.error = "Cannot run \(path): \(error.localizedDescription). Install aix, or set its path in the settings."
            return
        }
        do {
            for try await line in stdout.fileHandleForReading.bytes.lines {
                guard let data = line.data(using: .utf8),
                      let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any]
                else { continue }
                if let r = obj["result"] {
                    result = Self.text(r)
                } else if let code = obj["code"] as? String {
                    let ok = await withCheckedContinuation { cont in
                        answer = cont
                        prompt = Prompt(
                            action: (obj["action"] as? String) ?? "act",
                            plan: Self.text(obj["plan"] ?? [:]),
                            code: code
                        )
                    }
                    if ok {
                        stdin.fileHandleForWriting.write(Data((code + "\n").utf8))
                    } else {
                        stdin.fileHandleForWriting.write(Data("\n".utf8))
                    }
                }
            }
        } catch {
            self.error = error.localizedDescription
        }
        p.waitUntilExit()
        if p.terminationStatus != 0 {
            let msg = String(decoding: stderr.fileHandleForReading.readDataToEndOfFile().prefix(8192), as: UTF8.self)
            error = Self.visible(msg.trimmingCharacters(in: .whitespacesAndNewlines))
        }
    }

    /// text formats a JSON value of aix for the dialog.
    static func text(_ v: Any) -> String {
        if let s = v as? String {
            return visible(s)
        }
        guard let d = try? JSONSerialization.data(withJSONObject: v, options: [.prettyPrinted, .sortedKeys]) else {
            return ""
        }
        return visible(String(decoding: d, as: UTF8.self))
    }

    /// visible shows control, bidi, and zero-width characters as
    /// "<U+XXXX>" (S7).
    static func visible(_ s: String) -> String {
        var out = ""
        for u in s.unicodeScalars {
            switch u.value {
            case 0x0A, 0x09:
                out.unicodeScalars.append(u)
            case 0x00...0x1F, 0x7F...0x9F, 0x200B...0x200F, 0x202A...0x202E, 0x2060...0x2069, 0xFEFF, 0x061C:
                out += String(format: "<U+%04X>", u.value)
            default:
                out.unicodeScalars.append(u)
            }
        }
        return out
    }
}
#endif
