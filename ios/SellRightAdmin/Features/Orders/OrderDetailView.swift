import SwiftUI
import UIKit
import UniformTypeIdentifiers

struct OrderDetailView: View {
    @Environment(\.palette) private var palette
    @Environment(AppSession.self) private var session
    let code: String

    @State private var order: OrderDetail?
    @State private var errorMessage: String?
    @State private var showFulfillSheet = false
    @State private var refund: RefundFlow?
    /// A refund sent from this device whose outcome is still open.
    @State private var openRefund: RefundIntent?
    @State private var addressCopied = false
    @State private var showCancelConfirm = false
    @State private var actionError: String?

    var body: some View {
        List {
            if let order {
                if let errorMessage {
                    Section {
                        Label("Couldn't refresh: \(errorMessage)", systemImage: "exclamationmark.circle")
                            .foregroundStyle(palette.danger)
                    }
                }
                Section {
                    HStack {
                        Text(Money.format(cents: order.grandTotal, currency: order.currency))
                            .font(.title2.weight(.bold))
                        Spacer()
                        StatusBadge(text: order.state)
                    }
                    if let placedAt = order.placedAt {
                        LabeledContent("Placed", value: placedAt.formatted(date: .abbreviated, time: .shortened))
                    }
                    if order.isPreOrder {
                        Label("Pre-order", systemImage: "clock.badge.exclamationmark")
                            .foregroundStyle(palette.warning)
                    }
                }

                openRefundNotice
                nextStep

                if let customer = order.customer {
                    Section("Customer") {
                        LabeledContent("Name", value: customer.displayName)
                        LabeledContent("Email", value: customer.email)
                        if let phone = customer.phone {
                            LabeledContent("Phone", value: phone)
                        }
                    }
                }

                shipTo(order.shippingAddress)

                Section("Items") {
                    ForEach(order.lines) { line in
                        HStack(alignment: .top) {
                            VStack(alignment: .leading, spacing: 2) {
                                Text(line.name).font(.subheadline)
                                Text(line.sku).font(.caption).foregroundStyle(.secondary)
                            }
                            Spacer()
                            VStack(alignment: .trailing, spacing: 2) {
                                Text("\(line.quantity) × \(Money.format(cents: line.unitPrice, currency: order.currency))")
                                    .font(.caption).foregroundStyle(.secondary)
                                Text(Money.format(cents: line.lineTotal, currency: order.currency))
                                    .font(.subheadline.weight(.medium))
                            }
                        }
                    }
                }

                Section("Totals") {
                    LabeledContent("Subtotal", value: Money.format(cents: order.subtotal, currency: order.currency))
                    if order.discountTotal != 0 {
                        LabeledContent("Discount", value: "−" + Money.format(cents: order.discountTotal, currency: order.currency))
                    }
                    LabeledContent("Shipping", value: Money.format(cents: order.shippingTotal, currency: order.currency))
                    LabeledContent("Tax", value: Money.format(cents: order.taxTotal, currency: order.currency))
                    LabeledContent("Total", value: Money.format(cents: order.grandTotal, currency: order.currency))
                        .fontWeight(.semibold)
                }

                if !order.payments.isEmpty {
                    Section("Payments") {
                        ForEach(order.payments) { payment in
                            VStack(alignment: .leading, spacing: 2) {
                                HStack {
                                    Text(payment.method)
                                    Spacer()
                                    Text(Money.format(cents: payment.amount, currency: order.currency))
                                }
                                .font(.subheadline)
                                Text(payment.state).font(.caption).foregroundStyle(.secondary)
                            }
                        }
                    }
                }

                refundHistory(order)

                if !order.fulfillments.isEmpty {
                    Section("Fulfillment") {
                        ForEach(order.fulfillments) { fulfillment in
                            VStack(alignment: .leading, spacing: 2) {
                                StatusBadge(text: fulfillment.state)
                                if let tracking = fulfillment.trackingCode {
                                    Text("\(fulfillment.carrier ?? "Tracking"): \(tracking)")
                                        .font(.caption)
                                        .textSelection(.enabled)
                                }
                            }
                        }
                    }
                }

                if !order.events.isEmpty {
                    Section("Activity") {
                        ForEach(order.events) { event in
                            VStack(alignment: .leading, spacing: 2) {
                                Text(eventTitle(event)).font(.subheadline)
                                Text(event.at.formatted(date: .abbreviated, time: .shortened))
                                    .font(.caption).foregroundStyle(.secondary)
                            }
                        }
                    }
                }
            } else if let errorMessage {
                ContentUnavailableView("Couldn't load order", systemImage: "wifi.slash", description: Text(errorMessage))
            } else {
                ProgressView().frame(maxWidth: .infinity)
            }
        }
        .navigationTitle(code)
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            if let actions, actions.hasActions {
                ToolbarItem(placement: .topBarTrailing) {
                    Menu {
                        if actions.canFulfill {
                            Button("Fulfill…", systemImage: "shippingbox") { showFulfillSheet = true }
                        }
                        if actions.canRefund {
                            Button("Refund…", systemImage: "arrow.uturn.backward.circle") { startRefund() }
                        }
                        if actions.canCancel {
                            Button("Cancel order…", systemImage: "xmark.circle", role: .destructive) { showCancelConfirm = true }
                        }
                    } label: {
                        Label("Order actions", systemImage: "ellipsis.circle")
                    }
                    .accessibilityIdentifier("order.actions")
                }
            }
        }
        .sheet(isPresented: $showFulfillSheet) {
            if let actions {
                let identity = session.sessionIdentity
                FulfillSheet(code: code, actions: actions) { await load(expectedIdentity: identity) }
            }
        }
        .sheet(item: $refund, onDismiss: { readOpenRefund() }) { flow in
            let identity = session.sessionIdentity
            RefundSheet(flow: flow, storeName: session.activeStore?.name ?? "") { await load(expectedIdentity: identity) }
        }
        .confirmationDialog("Cancel order \(code)?", isPresented: $showCancelConfirm, titleVisibility: .visible) {
            Button("Cancel order", role: .destructive) { Task { await cancelOrder() } }
            Button("Keep order", role: .cancel) {}
        } message: {
            Text("Releases reserved stock for unshipped items. This can't be undone.")
        }
        .alert("Action failed", isPresented: .init(get: { actionError != nil }, set: { if !$0 { actionError = nil } })) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(actionError ?? "")
        }
        .refreshable { await load() }
        .task { await load() }
    }

    private var actions: OrderActions? {
        order.map { OrderActions(order: $0, access: session.activeStore) }
    }

    @ViewBuilder
    private var openRefundNotice: some View {
        if openRefund != nil {
            Section {
                Label("A refund was sent for this order and its outcome isn't known yet.", systemImage: "exclamationmark.triangle")
                    .foregroundStyle(palette.warning)
                Button("Check refund") { startRefund() }
                    .accessibilityIdentifier("order.checkRefund")
            }
        }
    }

    @ViewBuilder
    private func refundHistory(_ order: OrderDetail) -> some View {
        if let refunds = order.refunds, !refunds.isEmpty {
            Section("Refunds") {
                ForEach(refunds) { item in
                    VStack(alignment: .leading, spacing: 2) {
                        LabeledContent(item.state, value: Money.format(cents: item.amount, currency: order.currency))
                        Text(item.createdAt.formatted(date: .abbreviated, time: .shortened))
                            .font(.caption).foregroundStyle(.secondary)
                    }
                }
            }
        }
    }

    /// What this order needs next, with the button for it when this account may do it.
    @ViewBuilder
    private var nextStep: some View {
        if let actions {
            Section("Next step") {
                switch actions.nextStep {
                case .awaitPayment:
                    Text("Waiting for payment")
                case let .ship(units):
                    if actions.canShip {
                        Button("Ship \(items(units))", systemImage: "shippingbox") { showFulfillSheet = true }
                            .accessibilityIdentifier("order.nextStep")
                    } else {
                        Text("\(items(units)) to ship")
                    }
                case let .awaitPreOrder(units):
                    Text("\(items(units)) to ship when the pre-order ends")
                case .markDelivered:
                    if actions.canMarkDelivered {
                        Button("Mark as delivered", systemImage: "checkmark.circle") { showFulfillSheet = true }
                            .accessibilityIdentifier("order.nextStep")
                    } else {
                        Text("On its way")
                    }
                case .nothing:
                    Text("Nothing to do")
                }
                if let note = actions.refundNote {
                    Text(note).font(.footnote).foregroundStyle(.secondary)
                }
            }
        }
    }

    private func items(_ units: Int) -> String { units == 1 ? "1 item" : "\(units) items" }

    @ViewBuilder
    private func shipTo(_ address: OrderAddress?) -> some View {
        let lines = address?.lines ?? []
        Section("Ship to") {
            if lines.isEmpty {
                Text("No shipping address. A digital order doesn't have one.")
                    .foregroundStyle(.secondary)
            } else {
                Text(verbatim: lines.joined(separator: "\n"))
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityLabel("Shipping address: \(lines.joined(separator: ", "))")
                    .accessibilityIdentifier("order.shippingAddress")
                if let phone = address?.phone {
                    StackedDetail(title: "Delivery phone", value: phone)
                }
                Button(addressCopied ? "Address copied" : "Copy address", systemImage: addressCopied ? "checkmark" : "doc.on.doc") {
                    copy(lines.joined(separator: "\n"))
                }
                .accessibilityLabel(addressCopied ? "Shipping address copied" : "Copy shipping address")
                .accessibilityIdentifier("order.copyAddress")
            }
        }
    }

    /// Stays on this device and leaves the clipboard after ten minutes.
    private func copy(_ address: String) {
        UIPasteboard.general.setItems([[UTType.utf8PlainText.identifier: address]],
                                      options: [.localOnly: true, .expirationDate: Date().addingTimeInterval(600)])
        addressCopied = true
        announce("Shipping address copied")
    }

    private func readOpenRefund() {
        guard let scope = session.refundScope(orderCode: code) else {
            openRefund = nil
            return
        }
        openRefund = try? RefundIntentStore().intent(for: scope)
    }

    private func startRefund() {
        guard let order, let scope = session.refundScope(orderCode: code) else { return }
        refund = RefundFlow(order: order, scope: scope, store: RefundIntentStore(), client: session.api)
    }

    private func cancelOrder() async {
        guard actions?.canCancel == true else { return }
        let client = session.api
        let identity = session.sessionIdentity
        do {
            let _: CancelResponse = try await client.post(
                "/v1/admin/orders/\(code)/cancel", body: CancelRequest(reason: nil)
            )
            Diagnostics.record("order_cancelled")
            guard session.sessionIdentity == identity else { return }
            // Cancelled is terminal — take it off the lock screen.
            await OrderActivityController.update(orderCode: code, status: "Cancelled", trackingCode: nil,
                                                 isCurrent: { session.sessionIdentity == identity })
            guard session.sessionIdentity == identity else { return }
            await load(expectedIdentity: identity)
        } catch {
            guard session.sessionIdentity == identity else { return }
            actionError = error.localizedDescription
            // The order may have been paid or cancelled elsewhere since it was opened.
            if (error as? APIError)?.status == 409 { await load(expectedIdentity: identity) }
        }
    }

    private func eventTitle(_ event: OrderEvent) -> String {
        if let from = event.fromState, let to = event.toState {
            return "\(event.action): \(from) → \(to)"
        }
        return event.action
    }

    private func load(expectedIdentity: String? = nil) async {
        let identity = expectedIdentity ?? session.sessionIdentity
        guard session.sessionIdentity == identity else { return }
        let client = session.api
        errorMessage = nil
        do {
            let loaded: OrderDetail = try await client.get("/v1/admin/orders/\(code)")
            guard session.sessionIdentity == identity else { return }
            order = loaded
            addressCopied = false
            readOpenRefund()
        } catch {
            guard session.sessionIdentity == identity else { return }
            errorMessage = error.localizedDescription
        }
    }
}

struct FulfillSheet: View {
    @Environment(\.palette) private var palette
    @Environment(AppSession.self) private var session
    @Environment(\.dismiss) private var dismiss
    let code: String
    let actions: OrderActions
    let onDone: () async -> Void

    @State private var state: String
    @State private var trackingCode = ""
    @State private var carrier = ""
    @State private var busy = false
    @State private var errorMessage: String?

    init(code: String, actions: OrderActions, onDone: @escaping () async -> Void) {
        self.code = code
        self.actions = actions
        self.onDone = onDone
        _state = State(initialValue: actions.canShip ? "Shipped" : "Delivered")
    }

    var body: some View {
        NavigationStack {
            Form {
                Picker("Status", selection: $state) {
                    if actions.canShip { Text("Shipped").tag("Shipped") }
                    if actions.canMarkDelivered { Text("Delivered").tag("Delivered") }
                }
                .pickerStyle(.segmented)
                Section("Tracking (optional)") {
                    TextField("Tracking code", text: $trackingCode)
                        .autocorrectionDisabled()
                        .textInputAutocapitalization(.characters)
                    TextField("Carrier", text: $carrier)
                }
                if let errorMessage {
                    Text(errorMessage).foregroundStyle(palette.danger)
                }
            }
            .navigationTitle("Fulfill \(code)")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") { dismiss() }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button("Save") { Task { await submit() } }
                        .disabled(busy || !session.canWrite)
                }
            }
        }
        .presentationDetents([.medium])
    }

    private func submit() async {
        guard session.canWrite else { return }
        let client = session.api
        let identity = session.sessionIdentity
        let fulfillmentState = state
        let fulfillmentTracking = trackingCode.isEmpty ? nil : trackingCode
        let fulfillmentCarrier = carrier.isEmpty ? nil : carrier
        busy = true
        errorMessage = nil
        defer { if session.sessionIdentity == identity { busy = false } }
        do {
            let _: FulfillResponse = try await client.post(
                "/v1/admin/orders/\(code)/fulfill",
                body: FulfillRequest(
                    state: fulfillmentState,
                    trackingCode: fulfillmentTracking,
                    carrier: fulfillmentCarrier
                )
            )
            Diagnostics.record("order_fulfilled", ["state": fulfillmentState])
            guard session.sessionIdentity == identity else { return }
            // Move this order's Live Activity forward (or end it on Delivered) so
            // the Island reflects what the operator just did.
            await OrderActivityController.update(
                orderCode: code,
                status: fulfillmentState,
                trackingCode: fulfillmentTracking,
                isCurrent: { session.sessionIdentity == identity }
            )
            guard session.sessionIdentity == identity else { return }
            await onDone()
            guard session.sessionIdentity == identity else { return }
            dismiss()
        } catch {
            guard session.sessionIdentity == identity else { return }
            errorMessage = error.localizedDescription
        }
    }
}
