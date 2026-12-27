import AppKit
import SwiftUI
import TermvimKit

/// The AI assistant, docked at the bottom of a terminal pane. It talks to
/// that pane's session (one conversation per tab or split, shared with paired
/// devices that were given AI access). The terminal shrinks above it, so no
/// rows are hidden. Collapsed, it is a single input line.
struct AIDock: View {
    @ObservedObject var win: WindowModel
    let sessionID: String
    let paneID: UUID
    /// Height of the pane, to size the conversation drawer.
    let paneHeight: CGFloat
    /// Makes this pane the focused one (the dock was clicked).
    var onFocusPane: () -> Void
    @EnvironmentObject var app: AppModel
    @ObservedObject private var ai = AIStore.shared
    @Environment(\.chrome) private var chrome
    @Environment(\.openSettings) private var openSettings
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @AppStorage("aiDrawerFraction") private var fraction = 0.45
    @State private var draft = ""
    @State private var dragStart: Double?
    @FocusState private var composerFocused: Bool

    private var conv: AISnapshot? { ai.conversations[sessionID] }
    private var ready: Bool { ai.status?.isReady == true }
    private var collapsed: Bool { win.aiCollapsed.contains(paneID) }
    @State private var tail = TranscriptTail()
    /// Nothing said yet: the dock stays small and leaves the terminal its rows.
    private var isEmpty: Bool { ready && (conv?.items.isEmpty ?? true) }

    /// The conversation's height: a share of the pane, leaving the terminal
    /// at least a few rows.
    private var drawerHeight: CGFloat {
        let want = paneHeight * fraction
        return max(80, min(want, paneHeight - 150))
    }

    var body: some View {
        VStack(spacing: 0) {
            if !collapsed {
                header
                Group {
                    if !(ai.status?.enabled ?? true) {
                        notice("The assistant is turned off.", detail: "Turn it on in Settings ▸ AI.")
                    } else if !ready && (conv?.items.isEmpty ?? true) {
                        notice("Connect an AI provider",
                               detail: "Add an Anthropic or OpenAI API key, or sign in with ChatGPT, in Settings ▸ AI.")
                    } else {
                        transcript
                    }
                }
                .frame(height: isEmpty ? nil : drawerHeight)
            }
            composer
        }
        .background(chrome.sidebar, ignoresSafeAreaEdges: [])
        .overlay(alignment: .top) { edge }
        .task(id: sessionID) { await ai.load(sessionID) }
        // Not in onAppear: the message box is not in the window yet then, and
        // SwiftUI drops the request, leaving the keys going to the shell.
        .task(id: win.aiFocusRequest.n) {
            guard win.aiFocusRequest.pane == paneID else { return }
            win.aiFocusRequest.pane = nil
            composerFocused = true
        }
        .onChange(of: composerFocused) { _, f in if f { onFocusPane() } }
        // A question or an approval opens the drawer so it can be answered.
        .onChange(of: conv?.needsUser?.id) { _, id in
            if id != nil { setCollapsed(false) }
        }
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Assistant for this terminal")
    }

    private func setCollapsed(_ c: Bool) {
        withAnimation(reduceMotion ? nil : .snappy(duration: 0.18)) {
            if c { win.aiCollapsed.insert(paneID) } else { win.aiCollapsed.remove(paneID) }
        }
    }

    /// The line between the terminal and the assistant; drag it to resize
    /// the conversation.
    private var edge: some View {
        ZStack { chrome.separator.frame(height: 1) }
            .frame(height: collapsed ? 1 : 7)
            .contentShape(Rectangle())
            .onHover { inside in
                guard !collapsed else { return }
                if inside { NSCursor.resizeUpDown.push() } else { NSCursor.pop() }
            }
            .gesture(DragGesture(minimumDistance: 1, coordinateSpace: .global)
                .onChanged { v in
                    guard !collapsed, paneHeight > 0 else { return }
                    let start = dragStart ?? Double(drawerHeight)
                    dragStart = start
                    fraction = min(0.8, max(0.15, (start - v.translation.height) / paneHeight))
                }
                .onEnded { _ in dragStart = nil })
            .offset(y: collapsed ? 0 : -3)
            .accessibilityHidden(true)
    }

    // MARK: header

    private var header: some View {
        HStack(spacing: 8) {
            Image(systemName: "sparkles").font(.system(size: 12)).foregroundStyle(chrome.secondary).accessibilityHidden(true)
            Text("Assistant").font(.system(size: 12, weight: .semibold))
            Text(subtitle).font(.system(size: 11)).foregroundStyle(chrome.secondary).lineLimit(1).truncationMode(.tail)
            Spacer(minLength: 4)
            stateChip
            optionsMenu
            IconButton(symbol: "chevron.down", label: "Collapse Assistant", help: "Collapse to one line", size: 22) {
                setCollapsed(true)
            }
            IconButton(symbol: "xmark", label: "Close Assistant", help: "Close Assistant", size: 22) { win.closeAI(paneID) }
        }
        .padding(.leading, 12).padding(.trailing, 6)
        .frame(height: 32)
        .overlay(alignment: .bottom) { chrome.separator.opacity(0.6).frame(height: 1) }
    }

    @ViewBuilder private var stateChip: some View {
        if let c = conv, let label = stateLabel(c) {
            StateChip(label: label, busy: c.busy, tint: c.needsUser != nil ? .orange : nil)
        }
    }

    private var subtitle: String {
        guard let c = conv, !c.provider.isEmpty else {
            return ai.status.flatMap { $0.provider.isEmpty ? nil : [providerName($0.provider), $0.model].filter { !$0.isEmpty }.joined(separator: " · ") }
                ?? "Not connected"
        }
        return [providerName(c.provider), c.model, approvalsLabel(c.mode)].filter { !$0.isEmpty }.joined(separator: " · ")
    }

    private func providerName(_ id: String) -> String { ai.provider(id)?.name ?? id }

    private func approvalsLabel(_ mode: String) -> String {
        switch mode {
        case "ask": return "asks before every command"
        case "smart": return "asks before risky commands"
        case "auto": return "asks before high-risk commands"
        default: return mode
        }
    }

    private var optionsMenu: some View {
        Menu {
            Picker("Approvals", selection: Binding(get: { conv?.override?.mode ?? "" },
                                                   set: { ai.configure(sessionID, mode: $0) })) {
                Text("Default (\((ai.status?.mode ?? "smart").capitalized))").tag("")
                Text("Ask before every command").tag("ask")
                Text("Smart: ask for risky commands").tag("smart")
                Text("Auto: ask only for high risk").tag("auto")
            }
            let connected = ai.status?.providers?.filter(\.connected) ?? []
            if connected.count > 1 {
                Picker("Provider", selection: Binding(get: { conv?.override?.provider ?? "" },
                                                      set: { ai.configure(sessionID, provider: $0) })) {
                    Text("Default").tag("")
                    ForEach(connected) { p in Text(p.name).tag(p.id) }
                }
            }
            if let pid = conv?.provider, let models = ai.models[pid], !models.isEmpty {
                Picker("Model", selection: Binding(get: { conv?.override?.model ?? "" },
                                                   set: { ai.configure(sessionID, model: $0) })) {
                    Text("Default").tag("")
                    ForEach(models) { m in Text(m.name.isEmpty ? m.id : m.name).tag(m.id) }
                }
            }
            Divider()
            Button("New Conversation") { ai.reset(sessionID) }.disabled(conv?.busy ?? true)
            Button("AI Settings…") { openSettings() }
        } label: {
            Image(systemName: "ellipsis.circle").font(.system(size: 13))
        }
        .menuStyle(.borderlessButton)
        .menuIndicator(.hidden)
        .fixedSize()
        .help("Assistant options")
        .accessibilityLabel("Assistant options")
        .onAppear { if let p = conv?.provider, !p.isEmpty, ai.models[p] == nil { Task { await ai.loadModels(p) } } }
    }

    private func stateLabel(_ c: AISnapshot) -> String? {
        guard c.busy else { return nil }
        switch c.state {
        case "planning": return "Thinking"
        case "inspecting": return "Inspecting"
        case "awaiting_user_input": return "Waiting for you"
        case "awaiting_approval": return "Needs approval"
        case "executing": return "Running"
        case "analyzing": return "Reading output"
        case "verifying": return "Verifying"
        default: return "Working"
        }
    }

    private func notice(_ title: String, detail: String) -> some View {
        VStack(spacing: 8) {
            Text(title).font(.system(size: 13, weight: .semibold))
            Text(detail).font(.system(size: 12)).foregroundStyle(chrome.secondary).multilineTextAlignment(.center)
            Button("Open Settings") { openSettings() }.controlSize(.small)
        }
        .padding(16)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    // MARK: transcript

    private var transcript: some View {
        Group {
            if let c = conv, !c.items.isEmpty {
                GeometryReader { viewport in
                    ScrollViewReader { proxy in
                        ScrollView {
                            VStack(alignment: .leading, spacing: 10) {
                                ForEach(visibleItems(c)) { item in
                                    AIItemView(item: item, conv: c, sessionID: sessionID).id(item.id)
                                }
                                if let working = workingLabel(c) {
                                    WorkingRow(label: working)
                                }
                                Color.clear.frame(height: 1).id("end")
                            }
                            // Readable line length in wide panes.
                            .frame(maxWidth: Self.column, alignment: .leading)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .padding(.horizontal, 12).padding(.vertical, 10)
                            .background(GeometryReader { content in
                                let f = content.frame(in: .named("ai-transcript"))
                                Color.clear.onChange(of: TranscriptMetrics(height: f.height, bottom: f.maxY, viewport: viewport.size.height)) { old, new in
                                    follow(old, new, proxy)
                                }
                            })
                        }
                        .coordinateSpace(name: "ai-transcript")
                        .defaultScrollAnchor(.bottom)
                        // Your own message, and anything waiting for you, come into view.
                        .onChange(of: c.items.last { $0.kind == "user" }?.id) { _, _ in toEnd(proxy) }
                        .onChange(of: c.needsUser?.id) { _, id in if id != nil { toEnd(proxy) } }
                    }
                }
            } else {
                welcome
            }
        }
    }

    /// The width of the conversation and the composer in a wide pane.
    static let column: CGFloat = 860

    private func toEnd(_ proxy: ScrollViewProxy) {
        tail.atBottom = true
        DispatchQueue.main.async { proxy.scrollTo("end", anchor: .bottom) }
    }

    /// Keeps the newest text in view while you are at the bottom, and leaves
    /// the view alone once you scroll up to read. A change in height is new
    /// content (or a resized drawer); anything else is you scrolling.
    private func follow(_ old: TranscriptMetrics, _ new: TranscriptMetrics, _ proxy: ScrollViewProxy) {
        if abs(new.height - old.height) > 0.5 || abs(new.viewport - old.viewport) > 0.5 {
            if tail.atBottom { DispatchQueue.main.async { proxy.scrollTo("end", anchor: .bottom) } }
        } else {
            tail.atBottom = new.bottom <= new.viewport + 24
        }
    }

    /// A command waiting for approval is shown by its approval card, and a
    /// settled approval by its command: each command appears once.
    private func visibleItems(_ c: AISnapshot) -> [AIItem] {
        let open = Set(c.items.compactMap { $0.approval?.isOpen == true ? $0.approval?.commandItem : nil })
        let commands = Set(c.items.compactMap { $0.command != nil ? $0.id : nil })
        return c.items.filter { item in
            if item.command != nil { return !open.contains(item.id) }
            if let a = item.approval, !a.isOpen, let cmd = a.commandItem, commands.contains(cmd) { return false }
            return true
        }
    }

    /// What the assistant is doing, at the end of the conversation where the
    /// eye is. Nothing while text is streaming or a card says it already.
    private func workingLabel(_ c: AISnapshot) -> String? {
        guard c.busy, c.needsUser == nil else { return nil }
        if c.items.last?.streaming == true || c.items.last?.command?.status == "running" { return nil }
        return stateLabel(c).map { $0 + "…" }
    }

    private var welcome: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Ask about this terminal or describe a task. Commands run in this pane, where you can see them, and anything risky waits for your approval.")
                .font(.system(size: 12)).foregroundStyle(chrome.secondary)
                .fixedSize(horizontal: false, vertical: true)
            // Side by side when they fit, stacked in a narrow split.
            ViewThatFits(in: .horizontal) {
                HStack(spacing: 6) { suggestions }
                VStack(alignment: .leading, spacing: 6) { suggestions }
            }
        }
        .frame(maxWidth: Self.column, alignment: .leading)
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, 12).padding(.top, 10).padding(.bottom, 4)
    }

    @ViewBuilder private var suggestions: some View {
        ForEach(["Why did the last command fail?", "What is using disk space here?", "Run this project's tests"], id: \.self) { s in
            Button { draft = s; composerFocused = true } label: {
                Text(s).font(.system(size: 12)).lineLimit(1)
                    .padding(.horizontal, 10).padding(.vertical, 5)
                    .background(chrome.hover, in: Capsule())
            }
            .buttonStyle(.plain)
            .help("Put this in the message box")
        }
    }

    // MARK: composer

    private var composer: some View {
        HStack(alignment: .center, spacing: 6) {
            if collapsed {
                Image(systemName: "sparkles").font(.system(size: 12)).foregroundStyle(chrome.secondary).accessibilityHidden(true)
            }
            TextField(placeholder, text: $draft, axis: .vertical)
                .textFieldStyle(.plain)
                .font(.system(size: 13))
                .lineLimit(1...6)
                .focused($composerFocused)
                .onSubmit(submit)
                .onKeyPress(.return, phases: .down) { press in
                    guard press.modifiers.contains(.shift) || press.modifiers.contains(.option) else { return .ignored }
                    draft += "\n"
                    return .handled
                }
                .onKeyPress(.escape) {
                    win.focusTerminal()
                    return .handled
                }
                .padding(.horizontal, 10).padding(.vertical, 7)
                .background(chrome.background, in: RoundedRectangle(cornerRadius: 8))
                .overlay(RoundedRectangle(cornerRadius: 8).stroke(composerFocused ? Color.accentColor.opacity(0.6) : chrome.separator))
                .disabled(!ready)
                .accessibilityLabel("Message to the assistant")
                .help(disclosure)
                .layoutPriority(1)
            if collapsed, let c = conv, let label = stateLabel(c) {
                // Short, so the input keeps its width in a narrow split.
                Button { setCollapsed(false) } label: {
                    if let n = c.needsUser {
                        StateChip(label: n.approval != nil ? "Approve" : "Answer", busy: true, tint: .orange)
                    } else {
                        ProgressView().controlSize(.small).padding(.horizontal, 2)
                    }
                }
                .buttonStyle(.plain)
                .fixedSize()
                .help("\(label): show the conversation")
                .accessibilityLabel(label)
            }
            if conv?.busy == true && draft.isEmpty {
                Button { ai.cancel(sessionID) } label: {
                    Image(systemName: "stop.circle.fill").font(.system(size: 22)).foregroundStyle(.red)
                }
                .buttonStyle(.plain)
                .help("Stop the assistant (and any command it runs)")
                .accessibilityLabel("Stop")
            } else {
                let empty = draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                Button(action: submit) {
                    Image(systemName: "arrow.up.circle.fill").font(.system(size: 22))
                        .foregroundStyle(empty || !ready ? AnyShapeStyle(chrome.tertiary) : AnyShapeStyle(Color.accentColor))
                }
                .buttonStyle(.plain)
                .disabled(!ready || empty)
                .help("Send (Return). Shift-Return for a new line")
                .accessibilityLabel("Send")
            }
            if collapsed {
                IconButton(symbol: "chevron.up", label: "Expand Assistant", help: "Show the conversation", size: 22) { setCollapsed(false) }
                IconButton(symbol: "xmark", label: "Close Assistant", help: "Close Assistant", size: 22) { win.closeAI(paneID) }
            }
        }
        // Lines up with the conversation above it in a wide pane.
        .frame(maxWidth: collapsed ? .infinity : Self.column + 34, alignment: .leading)
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, 10).padding(.vertical, 7)
    }

    private var placeholder: String {
        if !ready { return "Connect a provider in Settings ▸ AI" }
        if conv?.needsUser?.question != nil { return "Answer…" }
        return "Ask about this terminal…"
    }

    private var disclosure: String {
        let pid = conv?.provider.isEmpty == false ? conv!.provider : (ai.status?.provider ?? "")
        let name = pid.isEmpty ? "the provider" : providerName(pid)
        let billing = ai.provider(pid)?.billing ?? ""
        return "Sent to \(name): your messages, commands it runs and their output (secrets masked), folder and shell. Not your environment or history."
            + (billing.isEmpty ? "" : " \(billing).")
    }

    private func submit() {
        let t = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !t.isEmpty, ready else { return }
        ai.send(sessionID, t)
        draft = ""
        setCollapsed(false)
    }
}

private struct StateChip: View {
    var label: String
    var busy: Bool
    var tint: Color?
    @Environment(\.chrome) private var chrome

    var body: some View {
        HStack(spacing: 5) {
            if busy && tint == nil { ProgressView().controlSize(.mini) }
            if tint != nil { Circle().fill(tint!).frame(width: 6, height: 6) }
            Text(label).font(.system(size: 11, weight: .medium))
        }
        .padding(.horizontal, 8).padding(.vertical, 3)
        .background((tint ?? chrome.hover).opacity(tint == nil ? 1 : 0.15), in: Capsule())
        .accessibilityElement(children: .combine)
    }
}

// MARK: - items

struct AIItemView: View {
    let item: AIItem
    let conv: AISnapshot
    let sessionID: String
    @ObservedObject private var ai = AIStore.shared
    @Environment(\.chrome) private var chrome

    var body: some View {
        switch item.kind {
        case "user":
            HStack {
                Spacer(minLength: 40)
                Text(item.text ?? "").font(.system(size: 13)).textSelection(.enabled)
                    .padding(.horizontal, 10).padding(.vertical, 7)
                    .background(Color.accentColor.opacity(0.16), in: RoundedRectangle(cornerRadius: 10))
            }
            .accessibilityLabel("You: \(item.text ?? "")")
        case "assistant":
            MarkdownText(text: item.text ?? "", streaming: item.streaming == true)
        case "command":
            if let c = item.command {
                CommandCard(id: item.id, cmd: c, approval: conv.items.last { $0.approval?.commandItem == item.id }?.approval)
            }
        case "approval":
            if let a = item.approval {
                ApprovalCard(id: item.id, approval: a, command: conv.items.first { $0.id == a.commandItem }?.command, sessionID: sessionID)
            }
        case "question":
            if let q = item.question { QuestionCard(id: item.id, q: q, sessionID: sessionID) }
        case "plan":
            if let p = item.plan { PlanCard(steps: p) }
        case "result":
            if let r = item.result { ResultCard(result: r) }
        case "error":
            Card(tint: .red) {
                HStack(alignment: .firstTextBaseline, spacing: 7) {
                    Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.red).font(.system(size: 12))
                        .accessibilityLabel("Error")
                    Text(item.text ?? "Something went wrong.").font(.system(size: 12.5)).textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                    Spacer(minLength: 6)
                    // Only the newest failure can be retried: it sends your last message again.
                    if !conv.busy, conv.items.last?.id == item.id,
                       let last = conv.items.last(where: { $0.kind == "user" })?.text, !last.isEmpty {
                        Button("Try Again") { ai.send(sessionID, last) }
                            .controlSize(.small)
                            .help("Send your last message again")
                    }
                }
            }
        default:
            Text(item.text ?? "").font(.system(size: 11)).foregroundStyle(chrome.secondary)
                .frame(maxWidth: .infinity).multilineTextAlignment(.center)
        }
    }
}

/// Assistant text: headings, lists and code blocks laid out, inline styles
/// applied. Links are never clickable: the text comes from a model that may
/// have read untrusted output, so an address is shown, not hidden behind words.
private struct MarkdownText: View {
    var text: String
    var streaming: Bool
    @Environment(\.chrome) private var chrome

    var body: some View {
        let blocks = MarkdownBlock.parse(text)
        VStack(alignment: .leading, spacing: 7) {
            ForEach(Array(blocks.enumerated()), id: \.offset) { i, block in
                view(block, last: streaming && i == blocks.count - 1)
            }
            if blocks.isEmpty && streaming { Text("▍").font(.system(size: 13)).foregroundStyle(chrome.secondary) }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    @ViewBuilder private func view(_ block: MarkdownBlock, last: Bool) -> some View {
        let caret = last ? " ▍" : ""
        switch block {
        case let .paragraph(t):
            Text(Self.inline(t + caret)).font(.system(size: 13)).lineSpacing(2).textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
        case let .heading(level, t):
            Text(Self.inline(t + caret)).font(.system(size: level <= 2 ? 14 : 13, weight: .semibold)).textSelection(.enabled)
                .padding(.top, 2)
                .accessibilityAddTraits(.isHeader)
        case let .item(marker, t, depth):
            HStack(alignment: .firstTextBaseline, spacing: 6) {
                Text(marker).font(.system(size: 13).monospacedDigit()).foregroundStyle(chrome.secondary)
                    .frame(minWidth: 12, alignment: .trailing)
                Text(Self.inline(t + caret)).font(.system(size: 13)).lineSpacing(2).textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .padding(.leading, CGFloat(depth) * 14)
        case let .code(_, t):
            CodeBlock(text: t + caret)
        case let .quote(t):
            Text(Self.inline(t + caret)).font(.system(size: 13)).foregroundStyle(chrome.secondary).textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
                .padding(.leading, 9)
                .overlay(alignment: .leading) { chrome.separator.frame(width: 2) }
        }
    }

    static func inline(_ t: String) -> AttributedString {
        guard var a = try? AttributedString(markdown: t, options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace)) else {
            return AttributedString(t)
        }
        // Show where a link goes instead of making it clickable.
        for run in a.runs.reversed() {
            guard let url = run.link else { continue }
            let shown = String(a[run.range].characters)
            a[run.range].link = nil
            if shown != url.absoluteString {
                a.insert(AttributedString(" (\(url.absoluteString))"), at: run.range.upperBound)
            }
        }
        return a
    }
}

/// Fenced code: fixed-width type on its own background, with Copy on hover.
private struct CodeBlock: View {
    var text: String
    @State private var hover = false
    @State private var copied = false
    @Environment(\.chrome) private var chrome

    var body: some View {
        Text(text).font(.system(size: 12, design: .monospaced)).lineSpacing(2).textSelection(.enabled)
            .fixedSize(horizontal: false, vertical: true)
            .padding(.horizontal, 10).padding(.vertical, 8)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(chrome.hover, in: RoundedRectangle(cornerRadius: 7))
            .overlay(alignment: .topTrailing) {
                if hover || copied {
                    Button(copied ? "Copied" : "Copy") {
                        NSPasteboard.general.clearContents()
                        NSPasteboard.general.setString(text, forType: .string)
                        copied = true
                        Task { try? await Task.sleep(nanoseconds: 1_400_000_000); copied = false }
                    }
                    .buttonStyle(.plain)
                    .font(.system(size: 10.5, weight: .medium))
                    .padding(.horizontal, 7).padding(.vertical, 3)
                    .background(chrome.sidebar, in: Capsule())
                    .padding(5)
                    .accessibilityLabel("Copy code")
                }
            }
            .onHover { hover = $0 }
            .accessibilityLabel("Code: \(text)")
    }
}

/// Where the conversation is scrolled to, kept outside view state so that
/// scrolling does not redraw the conversation.
@MainActor private final class TranscriptTail {
    var atBottom = true
}

private struct TranscriptMetrics: Equatable {
    var height: CGFloat
    var bottom: CGFloat
    var viewport: CGFloat
}

/// "Thinking…" at the end of the conversation while the assistant works.
private struct WorkingRow: View {
    var label: String
    @Environment(\.chrome) private var chrome

    var body: some View {
        HStack(spacing: 7) {
            ProgressView().controlSize(.small).scaleEffect(0.8)
            Text(label).font(.system(size: 12)).foregroundStyle(chrome.secondary)
        }
        .accessibilityElement(children: .combine)
    }
}

/// A rounded card used for commands, approvals, questions and results.
private struct Card<Content: View>: View {
    var tint: Color?
    @ViewBuilder var content: Content
    @Environment(\.chrome) private var chrome

    var body: some View {
        VStack(alignment: .leading, spacing: 8) { content }
            .padding(10)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(chrome.background, in: RoundedRectangle(cornerRadius: 9))
            .overlay(RoundedRectangle(cornerRadius: 9).stroke(tint?.opacity(0.55) ?? chrome.separator))
    }
}

private struct RiskBadge: View {
    var risk: String
    var body: some View {
        if risk != "low" {
            Text(risk == "high" ? "High risk" : "Changes things")
                .font(.system(size: 10, weight: .semibold))
                .padding(.horizontal, 6).padding(.vertical, 2)
                .foregroundStyle(risk == "high" ? .red : .orange)
                .background((risk == "high" ? Color.red : .orange).opacity(0.14), in: Capsule())
        }
    }
}

/// One command: what ran, why, and how it ended, on two lines. The output
/// opens underneath; the terminal above already showed it live.
private struct CommandCard: View {
    let id: String
    let cmd: AICommand
    /// The approval that let it run (or stopped it), if it needed one.
    var approval: AIApproval?
    @State private var expanded = false
    @Environment(\.chrome) private var chrome

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                statusIcon.frame(width: 15)
                VStack(alignment: .leading, spacing: 3) {
                    Text(cmd.command).font(.system(size: 12, design: .monospaced)).textSelection(.enabled)
                        .lineLimit(expanded ? nil : 2)
                    if !detail.isEmpty {
                        Text(detail).font(.system(size: 11.5)).foregroundStyle(chrome.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                Spacer(minLength: 6)
                RiskBadge(risk: cmd.risk)
                outcome
            }
            if cmd.context.kind == "nested" {
                Label("In \(cmd.context.program ?? "a remote shell"), not on this Mac", systemImage: "network")
                    .font(.system(size: 11.5)).foregroundStyle(.orange).padding(.leading, 23)
            }
            if expanded, let out = shownOutput, !out.isEmpty {
                ScrollView {
                    Text(out).font(.system(size: 11.5, design: .monospaced)).textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(8)
                }
                .frame(maxHeight: 220)
                .background(chrome.hover, in: RoundedRectangle(cornerRadius: 6))
                .padding(.leading, 23)
                .accessibilityLabel("Output")
            }
        }
        .padding(.horizontal, 10).padding(.vertical, 8)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(chrome.background, in: RoundedRectangle(cornerRadius: 9))
        .overlay(RoundedRectangle(cornerRadius: 9).stroke(cmd.status == "running" ? Color.accentColor.opacity(0.55) : chrome.separator.opacity(0.6)))
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Command \(cmd.command), \(statusText)")
    }

    private var shownOutput: String? { cmd.status == "running" ? cmd.liveOutput : cmd.output }
    private var failed: Bool { cmd.status == "done" && (cmd.exitCode ?? 0) != 0 }

    private var statusText: String {
        switch cmd.status {
        case "pending": return "waiting"
        case "running": return "running"
        case "done": return failed ? "failed, exit code \(cmd.exitCode ?? 0)" : "finished"
        case "denied": return "denied"
        case "refused": return "not run"
        case "cancelled": return "stopped"
        case "timed_out": return "timed out"
        default: return cmd.status
        }
    }

    /// Why it ran, then anything worth knowing about how.
    private var detail: String {
        var parts: [String] = []
        if let p = cmd.purpose, !p.isEmpty { parts.append(p) }
        if let e = cmd.error, !e.isEmpty, cmd.status != "done" { parts.append(e) }
        if cmd.truncated == true { parts.append("output shortened") }
        if let r = cmd.redactions, r > 0 { parts.append("\(r) secret\(r == 1 ? "" : "s") masked") }
        if let a = approval, !a.isOpen {
            let by = a.by.map { $0 == "desktop" ? " on this Mac" : " by \($0)" } ?? ""
            switch a.status {
            case "approved": parts.append((a.decision == "conversation" ? "allowed for this conversation" : "approved") + by)
            case "denied": if let who = a.by, who != "desktop" { parts.append("denied by \(who)") } // the status already says "denied"
            case "expired": parts.append("the approval expired")
            default: break
            }
        } else if let a = cmd.approvedBy, a != "policy" {
            parts.append(a == "conversation" ? "allowed for this conversation" : "approved")
        }
        return parts.joined(separator: " · ")
    }

    /// How it ended; opens the output when there is some.
    @ViewBuilder private var outcome: some View {
        let hasOutput = !(shownOutput ?? "").isEmpty
        let label = outcomeLabel
        if hasOutput {
            Button { expanded.toggle() } label: {
                HStack(spacing: 4) {
                    Text(label).monospacedDigit()
                    Image(systemName: "chevron.right").font(.system(size: 8, weight: .bold))
                        .rotationEffect(.degrees(expanded ? 90 : 0))
                }
                .font(.system(size: 11.5))
                .foregroundStyle(failed ? AnyShapeStyle(Color.red) : AnyShapeStyle(chrome.secondary))
                .padding(.horizontal, 7).padding(.vertical, 3)
                .background(chrome.hover, in: Capsule())
                .contentShape(Capsule())
            }
            .buttonStyle(.plain)
            .help(expanded ? "Hide the output" : "Show the output")
            .accessibilityLabel(expanded ? "Hide output" : "Show output")
            .accessibilityValue(label)
        } else if !label.isEmpty {
            Text(label).font(.system(size: 11.5)).monospacedDigit()
                .foregroundStyle(failed ? AnyShapeStyle(Color.red) : AnyShapeStyle(chrome.secondary))
        }
    }

    private var outcomeLabel: String {
        var parts: [String] = []
        switch cmd.status {
        case "pending": break
        case "done": parts.append(failed ? "exit \(cmd.exitCode ?? 0)" : (cmd.exitCode == nil ? "finished" : "ok"))
        default: parts.append(statusText)
        }
        if let d = cmd.durationMs, d >= 100 { parts.append(d < 1000 ? "\(d) ms" : String(format: "%.1f s", Double(d) / 1000)) }
        return parts.joined(separator: " · ")
    }

    @ViewBuilder private var statusIcon: some View {
        switch cmd.status {
        case "running": ProgressView().controlSize(.mini)
        case "done":
            Image(systemName: failed ? "xmark.circle.fill" : "checkmark.circle.fill")
                .foregroundStyle(failed ? .red : .green)
        case "denied", "refused": Image(systemName: "hand.raised.fill").foregroundStyle(.orange)
        case "cancelled": Image(systemName: "stop.circle").foregroundStyle(chrome.secondary)
        case "timed_out": Image(systemName: "clock.badge.exclamationmark").foregroundStyle(.orange)
        default: Image(systemName: "terminal").foregroundStyle(chrome.secondary)
        }
    }
}

private struct ApprovalCard: View {
    let id: String
    let approval: AIApproval
    let command: AICommand?
    let sessionID: String
    @ObservedObject private var ai = AIStore.shared
    @Environment(\.chrome) private var chrome

    var body: some View {
        Card(tint: approval.isOpen ? (approval.risk == "high" ? .red : .orange) : nil) {
            HStack {
                Text(approval.isOpen ? "Run this command?" : "Command approval").font(.system(size: 12, weight: .semibold))
                Spacer()
                RiskBadge(risk: approval.risk)
            }
            Text(approval.action).font(.system(size: 12, design: .monospaced)).textSelection(.enabled)
                .padding(8).frame(maxWidth: .infinity, alignment: .leading)
                .background(chrome.hover, in: RoundedRectangle(cornerRadius: 6))
            if let r = approval.reason ?? command?.purpose, !r.isEmpty {
                Text(r).font(.system(size: 12.5)).fixedSize(horizontal: false, vertical: true)
            }
            if let reasons = command?.reasons, !reasons.isEmpty {
                VStack(alignment: .leading, spacing: 2) {
                    Text("Asks because it").font(.system(size: 11.5)).foregroundStyle(chrome.secondary)
                    ForEach(reasons, id: \.self) { Text("• " + $0).font(.system(size: 11.5)).foregroundStyle(chrome.secondary) }
                }
            }
            if command?.context.kind == "nested" {
                Label("Runs in \(command?.context.program ?? "a remote shell"), not on this Mac", systemImage: "network")
                    .font(.system(size: 11)).foregroundStyle(.orange)
            }
            if approval.isOpen {
                HStack(spacing: 8) {
                    Button("Run Once") { ai.approve(sessionID, item: id, decision: "once") }
                        .keyboardShortcut(.return, modifiers: .command)
                        .buttonStyle(.borderedProminent)
                        .help("Run it this time (⌘Return)")
                    if approval.allowConversation {
                        Button("Always Allow in This Conversation") { ai.approve(sessionID, item: id, decision: "conversation") }
                            .help("Run this exact command again in this folder without asking, until the conversation is reset")
                    }
                    Spacer()
                    Button("Deny", role: .destructive) { ai.approve(sessionID, item: id, decision: "deny") }
                        .keyboardShortcut(.escape, modifiers: .command)
                        .help("Do not run it (⌘Esc)")
                }
                .padding(.top, 2)
            } else {
                Text(resolved).font(.system(size: 11)).foregroundStyle(chrome.secondary)
            }
        }
        .onAppear {
            if approval.isOpen { announce("The assistant asks to run \(approval.action)", priority: .high) }
        }
    }

    private var resolved: String {
        let by = approval.by.map { $0 == "desktop" ? " on this Mac" : " by \($0)" } ?? ""
        switch approval.status {
        case "approved": return (approval.decision == "conversation" ? "Allowed for this conversation" : "Approved once") + by
        case "denied": return "Denied" + by
        case "expired": return "The approval expired"
        default: return "Cancelled"
        }
    }
}

private struct QuestionCard: View {
    let id: String
    let q: AIQuestion
    let sessionID: String
    @ObservedObject private var ai = AIStore.shared
    @State private var picked: Set<String> = []
    @State private var custom = ""
    @Environment(\.chrome) private var chrome

    var body: some View {
        Card(tint: q.isOpen ? .accentColor : nil) {
            Text(q.question).font(.system(size: 13, weight: .medium)).textSelection(.enabled)
            if q.isOpen {
                ForEach(q.options ?? []) { o in option(o) }
                if q.mode == "text" || q.allowCustom {
                    TextField(q.mode == "text" ? "Your answer" : "Something else…", text: $custom, axis: .vertical)
                        .textFieldStyle(.roundedBorder).lineLimit(1...4)
                        .onSubmit(submit)
                }
                HStack {
                    Button("Answer", action: submit).buttonStyle(.borderedProminent).disabled(!canSubmit)
                    Button("Skip") { ai.answer(sessionID, item: id, dismiss: true) }
                        .help("Let the assistant decide")
                    Spacer()
                }
                .padding(.top, 2)
            } else {
                Text(answered).font(.system(size: 11)).foregroundStyle(chrome.secondary)
            }
        }
        .onAppear {
            if q.isOpen, picked.isEmpty, q.mode != "multiple", let r = q.recommended { picked = [r] }
            if q.isOpen { announce("The assistant asks: \(q.question)", priority: .high) }
        }
    }

    private func option(_ o: AIOption) -> some View {
        let on = picked.contains(o.id)
        return Button {
            if q.mode == "multiple" {
                if on { picked.remove(o.id) } else { picked.insert(o.id) }
            } else {
                picked = [o.id]
                custom = ""
            }
        } label: {
            HStack(alignment: .top, spacing: 8) {
                Image(systemName: q.mode == "multiple" ? (on ? "checkmark.square.fill" : "square") : (on ? "largecircle.fill.circle" : "circle"))
                    .foregroundStyle(on ? Color.accentColor : chrome.secondary)
                VStack(alignment: .leading, spacing: 2) {
                    HStack(spacing: 6) {
                        Text(o.label).font(.system(size: 12))
                        if q.recommended == o.id {
                            Text("Recommended").font(.system(size: 9, weight: .semibold)).foregroundStyle(Color.accentColor)
                                .padding(.horizontal, 5).padding(.vertical, 1)
                                .background(Color.accentColor.opacity(0.14), in: Capsule())
                        }
                    }
                    if let d = o.description, !d.isEmpty {
                        Text(d).font(.system(size: 11)).foregroundStyle(chrome.secondary)
                    }
                }
                Spacer(minLength: 0)
            }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityAddTraits(on ? .isSelected : [])
    }

    private var canSubmit: Bool {
        !picked.isEmpty || !custom.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    private func submit() {
        guard canSubmit else { return }
        let text = custom.trimmingCharacters(in: .whitespacesAndNewlines)
        ai.answer(sessionID, item: id, choices: text.isEmpty || q.mode == "multiple" ? Array(picked) : [], text: text)
    }

    private var answered: String {
        switch q.status {
        case "answered":
            let labels = (q.answer?.choices ?? []).compactMap { c in q.options?.first { $0.id == c }?.label ?? c }
            var s = (labels + [q.answer?.text ?? ""].filter { !$0.isEmpty }).joined(separator: ", ")
            if let by = q.answer?.by, by != "desktop" { s += " (\(by))" }
            return "Answered: " + s
        case "dismissed": return "Skipped"
        default: return "No longer needed"
        }
    }
}

private struct PlanCard: View {
    let steps: [AIPlanStep]
    @Environment(\.chrome) private var chrome

    var body: some View {
        Card(tint: nil) {
            Text("Plan").font(.system(size: 11, weight: .semibold)).foregroundStyle(chrome.secondary)
            ForEach(Array(steps.enumerated()), id: \.offset) { _, s in
                HStack(alignment: .top, spacing: 7) {
                    Image(systemName: icon(s.status)).foregroundStyle(color(s.status)).frame(width: 14)
                    Text(s.title).font(.system(size: 12))
                        .strikethrough(s.status == "skipped")
                        .foregroundStyle(s.status == "done" || s.status == "skipped" ? chrome.secondary : chrome.foreground)
                }
                .accessibilityElement(children: .combine)
                .accessibilityValue(s.status.replacingOccurrences(of: "_", with: " "))
            }
        }
    }

    private func icon(_ s: String) -> String {
        switch s {
        case "done": return "checkmark.circle.fill"
        case "in_progress": return "circle.dotted.circle"
        case "failed": return "xmark.circle"
        case "skipped": return "minus.circle"
        default: return "circle"
        }
    }

    private func color(_ s: String) -> Color {
        switch s {
        case "done": return .green
        case "in_progress": return .accentColor
        case "failed": return .red
        default: return chrome.tertiary
        }
    }
}

private struct ResultCard: View {
    let result: AIResult
    @Environment(\.chrome) private var chrome

    var body: some View {
        Card(tint: tint) {
            HStack(spacing: 6) {
                Image(systemName: icon).foregroundStyle(tint)
                Text(title).font(.system(size: 12, weight: .semibold))
            }
            MarkdownText(text: result.summary, streaming: false)
            if let d = result.downgraded, !d.isEmpty {
                Text(d).font(.system(size: 11)).foregroundStyle(.orange)
            }
            ForEach(Array((result.checks ?? []).enumerated()), id: \.offset) { _, c in
                HStack(alignment: .top, spacing: 6) {
                    Image(systemName: c.passed && c.valid ? "checkmark" : (c.passed ? "questionmark" : "xmark"))
                        .foregroundStyle(c.passed && c.valid ? .green : (c.passed ? .orange : .red)).frame(width: 12)
                    VStack(alignment: .leading, spacing: 1) {
                        Text(c.description).font(.system(size: 11))
                        if let e = c.evidence, !e.isEmpty {
                            Text(e).font(.system(size: 10, design: .monospaced)).foregroundStyle(chrome.secondary).lineLimit(3)
                        }
                        if !c.valid { Text("Not backed by a command it ran").font(.system(size: 10)).foregroundStyle(.orange) }
                    }
                }
            }
        }
        .accessibilityElement(children: .combine)
    }

    private var title: String {
        switch result.outcome {
        case "verified": return "Done and verified"
        case "success": return "Done"
        case "partial": return "Partly done"
        case "unverified": return "Done, not verified"
        case "failed": return "Could not finish"
        case "cancelled": return "Stopped"
        default: return result.outcome.capitalized
        }
    }

    private var tint: Color {
        switch result.outcome {
        case "verified", "success": return .green
        case "partial", "unverified": return .orange
        case "failed": return .red
        default: return .gray
        }
    }

    private var icon: String {
        switch result.outcome {
        case "verified": return "checkmark.seal.fill"
        case "success": return "checkmark.circle.fill"
        case "failed": return "xmark.octagon.fill"
        case "cancelled": return "stop.circle"
        default: return "exclamationmark.circle.fill"
        }
    }
}
