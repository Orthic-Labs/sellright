import Accessibility
import SwiftUI

/// A refund in two steps: choose, then confirm exactly what will happen. `RefundFlow` owns everything after that, and
/// reopening the sheet finds a refund whose outcome is still open.
struct RefundSheet: View {
    @Environment(\.palette) private var palette
    @Environment(AppSession.self) private var session
    @Environment(\.dismiss) private var dismiss
    let flow: RefundFlow
    let storeName: String
    let onDone: () async -> Void

    @State private var mode: RefundMode = .full
    @State private var quantities: [String: Int] = [:]
    @State private var amountText = ""
    @State private var restock = false
    @State private var reason = ""
    @State private var reviewing: RefundDraft?

    var body: some View {
        NavigationStack {
            Form {
                if flow.blocked {
                    EmptyView()
                } else if let intent = flow.intent {
                    openRefund(intent)
                } else if let reviewing {
                    review(reviewing)
                } else {
                    choices
                }
                if let message = flow.message {
                    Section {
                        Label(message, systemImage: "exclamationmark.circle")
                            .foregroundStyle(palette.danger)
                            .accessibilityIdentifier("refund.message")
                    }
                }
            }
            .navigationTitle("Refund \(flow.scope.orderCode)")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(flow.intent == nil ? "Cancel" : "Close") { dismiss() }
                        .disabled(flow.phase == .sending)
                }
                ToolbarItem(placement: .confirmationAction) {
                    if flow.intent == nil, reviewing == nil, !flow.blocked {
                        Button("Review") { reviewing = draft }
                            .disabled(draft == nil)
                            .accessibilityIdentifier("refund.review")
                    }
                }
            }
        }
        .presentationDetents([.medium, .large])
        .interactiveDismissDisabled(flow.phase == .sending)
        .onChange(of: flow.message) { _, message in
            if let message { announce(message) }
        }
    }

    // MARK: - Choose

    @ViewBuilder
    private var choices: some View {
        Section {
            Picker("Refund type", selection: $mode) {
                ForEach(modes, id: \.self) { Text($0.title).tag($0) }
            }
            .pickerStyle(.segmented)
        }

        switch mode {
        case .full:
            Section {
                LabeledContent("Refund", value: money(balance))
            } footer: {
                Text("Everything that is left to refund on this order.")
            }
        case .lines:
            Section("Items") {
                ForEach(refundableLines) { line in
                    RefundLineRow(line: line, currency: currency, quantity: Binding(
                        get: { quantities[line.id] ?? 0 },
                        set: { quantities[line.id] = $0 }
                    ))
                }
            }
            Section {
                LabeledContent("Refund total", value: money(linesTotal)).fontWeight(.semibold)
            } footer: {
                Text(linesTotal > balance
                    ? "This is more than the \(money(balance)) left to refund. Choose fewer items, or refund an amount."
                    : "Shipping is not included. \(money(balance)) is left to refund.")
            }
        case .amount:
            Section {
                TextField("Amount", text: $amountText, prompt: Text(Money.inputText(cents: balance)))
                    .keyboardType(.decimalPad)
                    .accessibilityLabel("Refund amount in \(currency)")
                    .accessibilityIdentifier("refund.amount")
            } header: {
                Text("Amount in \(currency)")
            } footer: {
                Text(amountHint)
            }
        }

        Section {
            if mode != .amount {
                Toggle("Put shipped items back in stock", isOn: $restock)
            }
            TextField("Reason (optional)", text: $reason)
                .accessibilityLabel("Reason, optional")
        }
    }

    // MARK: - Confirm

    @ViewBuilder
    private func review(_ draft: RefundDraft) -> some View {
        Section("Confirm refund") {
            LabeledContent("Amount", value: money(draft.amount)).fontWeight(.semibold)
            StackedDetail(title: "Goes to", value: destination)
            StackedDetail(title: "Stock", value: stockText(draft))
            if let lines = draft.lines { StackedDetail(title: "Items", value: itemsText(lines)) }
            if let reason = draft.reason { StackedDetail(title: "Reason", value: reason) }
            StackedDetail(title: "Order", value: "\(flow.scope.orderCode) · \(storeName)")
        }
        Section {
            Button("Refund \(money(draft.amount))", role: .destructive) { Task { await confirm(draft) } }
                .disabled(flow.phase != .editing || !session.canRefund)
                .accessibilityIdentifier("refund.confirm")
            Button("Change") { reviewing = nil }
                .accessibilityIdentifier("refund.change")
        } footer: {
            Text("A refund can't be undone.")
        }
    }

    // MARK: - Sent, outcome open

    @ViewBuilder
    private func openRefund(_ intent: RefundIntent) -> some View {
        Section {
            switch flow.phase {
            case .sending:
                HStack(spacing: 12) {
                    ProgressView()
                    Text("Sending the refund. Keep the app open.")
                }
                .accessibilityElement(children: .combine)
            case .waiting:
                Text("The store recorded this refund. The payment provider hasn't confirmed it yet, so don't refund it a second time.")
            default:
                Text("This refund was sent, but the answer never arrived. It may have gone through.")
            }
            LabeledContent("Amount", value: Money.exact(cents: intent.draft.amount, currency: intent.currency))
            StackedDetail(title: "Stock", value: stockText(intent.draft))
            LabeledContent("Confirmed", value: intent.confirmedAt.formatted(date: .abbreviated, time: .shortened))
        }

        if flow.phase != .sending {
            if flow.checkedAt != nil {
                Section("On the order since then") {
                    if flow.newRefunds.isEmpty {
                        Text("No new refund")
                    }
                    ForEach(flow.newRefunds) { refund in
                        LabeledContent(refund.state, value: Money.exact(cents: refund.amount, currency: intent.currency))
                    }
                }
            }
            Section {
                Button("Check the order") { Task { await check() } }
                    .disabled(flow.checking)
                Button("Finish this refund") { Task { await sendAgain() } }
                    .disabled(flow.checking || !session.canRefund)
                    .accessibilityIdentifier("refund.finish")
                Button("Start a different refund", role: .destructive) {
                    flow.startOver()
                    reviewing = nil
                }
                .disabled(!flow.canStartOver)
            } footer: {
                Text("Finish sends the same refund again. If the first one went through, the store answers with that one and no more money moves.")
            }
        }
    }

    // MARK: - Actions

    private func confirm(_ draft: RefundDraft) async {
        guard session.canRefund else { return }
        reviewing = nil
        await follow(mode: draft.mode) { await flow.confirm(draft) }
    }

    private func sendAgain() async {
        guard session.canRefund, let mode = flow.intent?.draft.mode else { return }
        await follow(mode: mode) { await flow.sendAgain() }
    }

    private func check() async {
        guard let mode = flow.intent?.draft.mode else { return }
        await follow(mode: mode) { await flow.check() }
    }

    private func follow(mode: RefundMode, _ step: () async -> Void) async {
        let identity = session.sessionIdentity
        await step()
        if case let .settled(amount) = flow.phase {
            Diagnostics.record("order_refunded", ["mode": mode.rawValue])
            announce("Refunded \(money(amount))")
        }
        guard session.sessionIdentity == identity else { return }
        await onDone()
        guard session.sessionIdentity == identity, case .settled = flow.phase else { return }
        dismiss()
    }

    // MARK: - Values

    private var currency: String { flow.order.currency }
    private var balance: Int { OrderActions(order: flow.order, access: session.activeStore).refundableBalance ?? 0 }
    private var refundableLines: [OrderLine] { flow.order.lines.filter { $0.refundableQty > 0 } }
    private var modes: [RefundMode] { refundableLines.isEmpty ? [.full, .amount] : RefundMode.allCases }

    private var destination: String {
        let paid = flow.order.payments.first(where: { $0.state == "captured" || $0.state == "Settled" })
        return paid?.refundDestination ?? "Original payment"
    }

    private var selected: [RefundLineRequest] {
        refundableLines.compactMap { line in
            let units = min(quantities[line.id] ?? 0, line.refundableQty)
            return units > 0 ? RefundLineRequest(orderLineId: line.id, quantity: units) : nil
        }
    }

    private var linesTotal: Int {
        var total = 0
        for line in refundableLines {
            let units = min(quantities[line.id] ?? 0, line.refundableQty)
            total += line.refundAmount(for: units) ?? 0
        }
        return total
    }

    private var amountHint: String {
        let left = "\(money(balance)) is left to refund."
        do {
            let cents = try Money.parse(amountText)
            return cents > balance ? "\(money(cents)) is more than the \(money(balance)) left to refund." : "Refunds \(money(cents)). \(left)"
        } catch MoneyInputError.empty {
            return left
        } catch {
            return "\(error.localizedDescription) \(left)"
        }
    }

    /// What Review would confirm. nil while the form is not a valid refund.
    private var draft: RefundDraft? {
        let amount: Int
        var lines: [RefundLineRequest]?
        var kind = mode
        switch mode {
        case .full:
            amount = balance
        case .lines:
            amount = linesTotal
            lines = selected
        case .amount:
            guard let cents = try? Money.parse(amountText) else { return nil }
            amount = cents
            // The server closes the order for the whole balance, so it is confirmed as what it is.
            if cents == balance { kind = .full }
        }
        guard amount > 0, amount <= balance else { return nil }
        let why = reason.trimmingCharacters(in: .whitespacesAndNewlines)
        return RefundDraft(mode: kind, amount: amount, lines: lines, restock: mode == .amount ? false : restock,
                           reason: why.isEmpty ? nil : why)
    }

    private func money(_ cents: Int) -> String { Money.exact(cents: cents, currency: currency) }

    private func stockText(_ draft: RefundDraft) -> String {
        if draft.mode == .amount { return "Not changed" }
        let shipped = draft.restock ? "Shipped items go back in stock." : "Shipped items don't go back in stock."
        return "\(shipped) Items not shipped yet are cancelled."
    }

    private func itemsText(_ lines: [RefundLineRequest]) -> String {
        lines.map { chosen in
            let line = flow.order.lines.first(where: { $0.id == chosen.orderLineId })
            let name = line?.name ?? "Item"
            return "\(chosen.quantity) × \(name)"
        }
        .joined(separator: "\n")
    }
}

/// Speaks a result to VoiceOver when it appears somewhere other than the focused control.
func announce(_ text: String) {
    AccessibilityNotification.Announcement(text).post()
}

/// A label above its value, for text that has to wrap at every type size.
struct StackedDetail: View {
    let title: String
    let value: String

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(title).font(.caption).foregroundStyle(.secondary)
            Text(value).fixedSize(horizontal: false, vertical: true)
        }
        .accessibilityElement(children: .combine)
    }
}

private struct RefundLineRow: View {
    let line: OrderLine
    let currency: String
    @Binding var quantity: Int

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(alignment: .top) {
                VStack(alignment: .leading, spacing: 2) {
                    Text(line.name).font(.subheadline)
                    Text(line.sku).font(.caption).foregroundStyle(.secondary)
                }
                Spacer()
                Text(Money.exact(cents: line.refundAmount(for: quantity) ?? 0, currency: currency))
                    .font(.subheadline.weight(quantity > 0 ? .semibold : .regular))
                    .foregroundStyle(quantity > 0 ? .primary : .secondary)
            }
            Stepper("Refund \(quantity) of \(line.refundableQty)", value: $quantity, in: 0...line.refundableQty)
                .font(.caption)
                .accessibilityLabel("Units of \(line.name) to refund")
                .accessibilityValue("\(quantity) of \(line.refundableQty)")
            if line.refundedQty > 0 {
                Text("\(line.refundedQty) already refunded").font(.caption2).foregroundStyle(.secondary)
            }
        }
        .padding(.vertical, 2)
    }
}
