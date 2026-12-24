import Foundation
import Observation

enum RefundMode: String, Codable, CaseIterable {
    case full, lines, amount

    var title: String {
        switch self {
        case .full: return "Full"
        case .lines: return "By item"
        case .amount: return "Amount"
        }
    }
}

/// The order a refund belongs to, and who started it. An order has one open refund on this device whoever is signed in: another
/// account that could not see it could pay the customer twice.
struct RefundScope: Codable, Equatable {
    let server: String
    let account: String
    let storeID: String
    let orderCode: String

    /// What names the order. The account is not part of it.
    var order: [String] { [server, storeID, orderCode] }
}

/// Exactly what staff confirm.
struct RefundDraft: Codable, Equatable {
    let mode: RefundMode
    let amount: Int
    let lines: [RefundLineRequest]?
    let restock: Bool
    let reason: String?
}

/// One confirmed refund and the key that names it. It is saved before the first request and stays until the server has said
/// what became of it, so a repeat after a timeout or a restart is the same refund to the server and never a second one.
struct RefundIntent: Codable, Equatable {
    let scope: RefundScope
    let draft: RefundDraft
    let currency: String
    let idempotencyKey: String
    let confirmedAt: Date
    /// The refunds the order already had, to tell a new one apart when the order is read back.
    let knownRefundIDs: [String]
    var sends = 0
    /// Set once the server has answered that the refund exists.
    var refundID: String?

    var request: RefundRequest {
        RefundRequest(idempotencyKey: idempotencyKey, amount: draft.amount, lines: draft.lines,
                      restock: draft.restock, reason: draft.reason)
    }
}

enum RefundStoreError: Error {
    case anotherRefundIsOpen
}

/// The unresolved refunds of this device, in one file. A failed read or write throws: a refund that cannot be remembered
/// must not be sent.
@MainActor
final class RefundIntentStore {
    private let file: URL

    init(directory: URL? = nil) {
        let folder = directory ?? FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0]
        file = folder.appending(path: "refund-intents.v1.json")
    }

    func intent(for scope: RefundScope) throws -> RefundIntent? {
        try load().first { $0.scope.order == scope.order }
    }

    func save(_ intent: RefundIntent) throws {
        var all = try load()
        if let index = all.firstIndex(where: { $0.scope.order == intent.scope.order }) {
            guard all[index].idempotencyKey == intent.idempotencyKey else { throw RefundStoreError.anotherRefundIsOpen }
            all[index] = intent
        } else {
            all.append(intent)
        }
        try write(all)
    }

    /// Forgets this refund, and only this one: the order may have another by now.
    func remove(_ intent: RefundIntent) throws {
        var all = try load()
        all.removeAll { $0.scope.order == intent.scope.order && $0.idempotencyKey == intent.idempotencyKey }
        try write(all)
    }

    private func load() throws -> [RefundIntent] {
        guard FileManager.default.fileExists(atPath: file.path(percentEncoded: false)) else { return [] }
        return try JSONDecoder().decode([RefundIntent].self, from: Data(contentsOf: file))
    }

    private func write(_ all: [RefundIntent]) throws {
        try FileManager.default.createDirectory(at: file.deletingLastPathComponent(), withIntermediateDirectories: true)
        try JSONEncoder().encode(all).write(to: file, options: [.atomic, .completeFileProtectionUntilFirstUserAuthentication])
    }
}

/// Takes one order from the refund form to a known outcome.
@MainActor
@Observable
final class RefundFlow: Identifiable {
    enum Phase: Equatable {
        /// Nothing is under way; the form can be filled in.
        case editing
        case sending
        /// A request left this device and nothing proves what it did.
        case unknown
        /// The server recorded the refund; the payment provider has not confirmed it.
        case waiting
        case settled(Int)
    }

    nonisolated let id = UUID()
    let scope: RefundScope
    private let store: RefundIntentStore
    private let client: APIClient

    private(set) var phase: Phase = .editing
    private(set) var intent: RefundIntent?
    private(set) var order: OrderDetail
    private(set) var message: String?
    /// When the order was last read after a request whose outcome is open.
    private(set) var checkedAt: Date?
    private(set) var checking = false
    /// The saved refunds could not be read, so whether one is open is not known.
    private(set) var blocked = false
    /// The orders with a request under way, from any window of the app or a screen that was closed meanwhile.
    private static var sending: Set<[String]> = []

    init(order: OrderDetail, scope: RefundScope, store: RefundIntentStore, client: APIClient) {
        self.order = order
        self.scope = scope
        self.store = store
        self.client = client
        do {
            if let open = try store.intent(for: scope) {
                intent = open
                phase = open.refundID == nil ? .unknown : .waiting
            }
        } catch {
            blocked = true
            message = "Saved refunds on this device can't be read. Make this refund in the web admin."
        }
    }

    /// Refunds on the order that were not there when this one was confirmed.
    var newRefunds: [OrderRefund] {
        guard let intent else { return [] }
        return (order.refunds ?? []).filter { !intent.knownRefundIDs.contains($0.id) }
    }

    /// Sends a refund that was just confirmed. Every confirmation gets a key of its own.
    func confirm(_ draft: RefundDraft) async {
        guard phase == .editing, intent == nil, !blocked else { return }
        await send(RefundIntent(scope: scope, draft: draft, currency: order.currency,
                                idempotencyKey: UUID().uuidString.lowercased(), confirmedAt: Date(),
                                knownRefundIDs: (order.refunds ?? []).map(\.id)))
    }

    /// Sends the open refund again, unchanged and under its own key.
    func sendAgain() async {
        guard let intent, !checking, phase == .unknown || phase == .waiting else { return }
        await send(intent)
    }

    /// Reads the order again without sending anything. An order without the refund proves nothing: the first request may
    /// still be on its way. So reading ends the refund only when the server has named it and shows it settled or failed.
    func check() async {
        guard !checking, phase == .unknown || phase == .waiting else { return }
        message = nil
        let read = await readBack()
        if !read { message = "The order couldn't be read. Check your connection and try again." }
    }

    private func send(_ confirmed: RefundIntent) async {
        guard Self.sending.insert(scope.order).inserted else {
            message = "A refund of this order is being sent already. Wait for its answer, then check the order."
            return
        }
        defer { Self.sending.remove(scope.order) }
        var sent = confirmed
        do {
            // Another window or account may have started, repeated or finished one since this screen last looked.
            let open = try store.intent(for: scope)
            if let open, open.idempotencyKey != confirmed.idempotencyKey {
                intent = open
                phase = open.refundID == nil ? .unknown : .waiting
                message = "This order has another refund whose outcome isn't known yet."
                return
            }
            if confirmed.sends > 0, open == nil {
                intent = nil
                phase = .editing
                message = "This refund was finished elsewhere. Check the order before you make another."
                await readBack()
                return
            }
            sent = open ?? confirmed
            sent.sends += 1
            try store.save(sent)
        } catch {
            message = "This refund couldn't be saved on this device, so it was not sent."
            return
        }
        intent = sent
        phase = .sending
        message = nil
        checkedAt = nil
        do {
            let answer: RefundResponse = try await client.post("/v1/admin/orders/\(scope.orderCode)/refund", body: sent.request)
            await take(answer)
        } catch {
            await lose(error, first: sent.sends == 1)
        }
    }

    private func take(_ answer: RefundResponse) async {
        switch answer.refundState {
        case "Settled":
            finish(answer.refunded)
        case "Failed":
            await readBack()
            decline()
        default:
            intent?.refundID = answer.refundId
            if let intent { try? store.save(intent) } // without it a restart asks again under the same key
            await readBack()
            if phase == .sending { phase = .waiting }
        }
    }

    private func lose(_ error: Error, first: Bool) async {
        // Nothing was started when the store itself refused the only request ever sent: at the door, which needs no proof (and
        // somebody who is signed out could not read the order), or later, when the order shows no new refund. The store saves a
        // refund before it asks the provider, so an order read after its answer shows one that was started. The answer of
        // something in front of the store, without the store's code, says nothing; nor does a refused repeat.
        let refused = (error as? APIError).flatMap { first && $0.isRefusal && $0.code != nil ? $0 : nil }
        var nothingStarted = refused?.isTurnedAway ?? false
        if !nothingStarted {
            let read = await readBack()
            nothingStarted = refused != nil && read && newRefunds.isEmpty
        }
        if let refused, nothingStarted, phase == .sending {
            close()
            phase = .editing
            message = refused.localizedDescription
            return
        }
        guard phase == .sending else { return } // reading the order back settled it
        phase = intent?.refundID == nil ? .unknown : .waiting
        message = error.localizedDescription
    }

    /// Reads the order. Reports whether it now shows every refund the order has.
    @discardableResult
    private func readBack() async -> Bool {
        checking = true
        defer { checking = false }
        do {
            let fresh: OrderDetail = try await client.get("/v1/admin/orders/\(scope.orderCode)")
            order = fresh
            guard let refunds = fresh.refunds else { return false }
            checkedAt = Date()
            if let known = intent?.refundID, let row = refunds.first(where: { $0.id == known }) {
                if row.state == "Settled" { finish(row.amount) }
                if row.state == "Failed" { decline() }
            }
            return true
        } catch {
            return false
        }
    }

    private func finish(_ amount: Int) {
        close()
        phase = .settled(amount)
        message = nil
    }

    private func decline() {
        close()
        phase = .editing
        message = "The payment provider declined this refund. Nothing was refunded."
    }

    /// The outcome is known. If the file cannot be changed, the next visit repeats the same key, which refunds nothing new.
    private func close() {
        if let intent { try? store.remove(intent) }
        intent = nil
        checkedAt = nil
    }
}
