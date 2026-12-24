import Foundation
import Observation

// Codable mirrors of the server's admin JSON (engine/internal/server/openapi.json).
// All money values are integer cents.

struct StoreAccess: Codable, Identifiable, Hashable {
    let storeId: String
    let slug: String
    let name: String
    let currency: String
    let role: String
    /// What an owner granted this account beyond its role. Owners and managers have no list; they hold everything.
    var permissions: StorePermissions?

    var id: String { storeId }

    /// Mirrors the server's rule, which still decides: owners and managers may, staff need the permission granted.
    func allows(_ permission: String) -> Bool {
        switch role {
        case "owner", "manager": return true
        case "staff": return permissions?.granted.contains(permission) ?? false
        default: return false
        }
    }

    static func canWrite(role: String?) -> Bool {
        guard let role else { return false }
        return ["owner", "manager", "staff"].contains(role)
    }
}

/// The names a store grants. The server sends an object; only a value of exactly `true` grants anything.
struct StorePermissions: Codable, Hashable {
    static let refunds = "refunds"
    static let cancelOrders = "cancel_orders"

    let granted: Set<String>

    private struct Name: CodingKey {
        let stringValue: String
        var intValue: Int? { nil }
        init(stringValue: String) { self.stringValue = stringValue }
        init?(intValue: Int) { nil }
    }

    init(granted: Set<String>) { self.granted = granted }

    init(from decoder: Decoder) throws {
        guard let values = try? decoder.container(keyedBy: Name.self) else {
            granted = []
            return
        }
        var names: Set<String> = []
        for key in values.allKeys where (try? values.decode(Bool.self, forKey: key)) == true {
            names.insert(key.stringValue)
        }
        granted = names
    }

    func encode(to encoder: Encoder) throws {
        var values = encoder.container(keyedBy: Name.self)
        for name in granted { try values.encode(true, forKey: Name(stringValue: name)) }
    }
}

struct LoginRequest: Encodable {
    let email: String
    let password: String
    var totp: String?
    /// The app authenticates with a bearer token, so it asks the API to return it in the body
    /// (cookie clients never get it there).
    var returnToken: Bool = true
}

struct LoginResponse: Decodable {
    var token: String?
    var csrfToken: String?
    var twoFactorRequired: Bool?
    /// Step 1 of an account with a second factor (#333): redeemed once at /v1/admin/login/2fa.
    var challengeToken: String?
    var expiresInSeconds: Int?
    var methods: [String]?
    var totpEnrollmentRequired: Bool?
    var admin: AdminIdentity?
    var stores: [StoreAccess]?
}

/// Step 2: the challenge from step 1 plus a TOTP or recovery code.
struct LoginSecondStepRequest: Encodable {
    let challengeToken: String
    let code: String
    var returnToken: Bool = true
}

struct AdminIdentity: Codable, Hashable {
    let email: String
}

struct MeResponse: Decodable {
    let email: String
    let stores: [StoreAccess]
    /// The account must set up a second factor first; until then the server refuses every store request.
    var totpEnrollmentRequired: Bool?

    var admin: AdminIdentity { AdminIdentity(email: email) }
}

// MARK: - Dashboard

struct Dashboard: Decodable {
    let store: DashboardStore
    let revenue: Int
    let orders: Int
    let aov: Int
    let pendingFulfillment: Int
    let customers: Int
    let lowStock: Int
    let recentOrders: [OrderSummary]
}

struct DashboardStore: Decodable {
    let slug: String
    let name: String
    let currency: String
}

// MARK: - Orders

struct Page<Item: Decodable>: Decodable {
    let items: [Item]
    let total: Int
    let page: Int
    let pageSize: Int
}

/// Shared by admin lists: only successful responses commit their requested page.
@MainActor
@Observable
final class PaginatedList<Item: Decodable> {
    private(set) var items: [Item] = []
    private(set) var total = 0
    private(set) var page = 0
    private(set) var loading = false
    private(set) var errorMessage: String?
    private var requestID = UUID()
    private var failedReplacement = true

    var hasMore: Bool { items.count < total }

    /// Invalidates an in-flight request as soon as the store/search/filter changes,
    /// before the view's debounce finishes.
    func invalidate() {
        requestID = UUID()
        items = []
        total = 0
        page = 0
        loading = false
        errorMessage = nil
        failedReplacement = true
    }

    func retry(fetch: (Int) async throws -> Page<Item>) async {
        guard !loading else { return }
        await load(replacing: failedReplacement, fetch: fetch)
    }

    func load(replacing: Bool, fetch: (Int) async throws -> Page<Item>) async {
        guard replacing || (hasMore && !loading) else { return }
        let requestedPage = replacing ? 1 : page + 1
        let id = UUID()
        requestID = id
        loading = true
        errorMessage = nil
        defer { if requestID == id { loading = false } }
        do {
            let result = try await fetch(requestedPage)
            try Task.checkCancellation()
            guard requestID == id else { return }
            items = replacing ? result.items : items + result.items
            total = result.total
            page = requestedPage
        } catch {
            guard requestID == id, !Task.isCancelled, !(error is CancellationError) else { return }
            failedReplacement = replacing
            errorMessage = error.localizedDescription
        }
    }
}

enum OrderStateFilter: String, CaseIterable {
    case paid = "Paid"
    case pendingPayment = "PendingPayment"
    case shipped = "Shipped"
    case delivered = "Delivered"
    case cancelled = "Cancelled"
    case refunded = "Refunded"

    var title: String { self == .pendingPayment ? "Payment pending" : rawValue }
}

struct OrderSummary: Decodable, Identifiable {
    let code: String
    let state: String
    let grandTotal: Int
    let currency: String
    let placedAt: Date?
    var createdAt: Date?
    var email: String?
    var isPreOrder: Bool?

    var id: String { code }
}

struct OrderDetail: Decodable {
    let code: String
    let state: String
    let isPreOrder: Bool
    let currency: String
    let subtotal: Int
    let discountTotal: Int
    let shippingTotal: Int
    let taxTotal: Int
    let grandTotal: Int
    let placedAt: Date?
    let createdAt: Date
    let customer: OrderCustomer?
    let lines: [OrderLine]
    let payments: [OrderPayment]
    let fulfillments: [OrderFulfillment]
    let events: [OrderEvent]
    var refunds: [OrderRefund]?
    /// Absent for an order that was never given one, such as a digital order.
    var shippingAddress: OrderAddress?
}

/// Where an order goes. Shown on the order page only: it never enters a push, a diagnostic record or a map.
/// Imported orders can hold any JSON here, so a field that is not text is left out instead of failing the order.
struct OrderAddress: Decodable, Equatable {
    var fullName: String?
    var company: String?
    var line1: String?
    var line2: String?
    var city: String?
    var province: String?
    var postalCode: String?
    var country: String?
    var phone: String?

    private enum CodingKeys: String, CodingKey {
        case fullName, company, line1, line2, city, province, postalCode, country, phone
    }

    init(from decoder: Decoder) throws {
        guard let fields = try? decoder.container(keyedBy: CodingKeys.self) else { return }
        func text(_ key: CodingKeys) -> String? {
            guard let value = try? fields.decode(String.self, forKey: key) else { return nil }
            let trimmed = value.trimmingCharacters(in: .whitespacesAndNewlines)
            return trimmed.isEmpty ? nil : trimmed
        }
        fullName = text(.fullName)
        company = text(.company)
        line1 = text(.line1)
        line2 = text(.line2)
        city = text(.city)
        province = text(.province)
        postalCode = text(.postalCode)
        country = text(.country)
        phone = text(.phone)
    }

    /// The address as on a label, without the phone number. Empty when there is nothing to send to.
    var lines: [String] {
        let region = [province, postalCode].compactMap { $0 }.joined(separator: " ")
        let town = [city, region.isEmpty ? nil : region].compactMap { $0 }.joined(separator: ", ")
        return [fullName, company, line1, line2, town.isEmpty ? nil : town, country].compactMap { $0 }
    }
}

struct OrderRefund: Decodable, Identifiable {
    let id: String
    let state: String // "Pending" | "Settled" | "Failed"
    let amount: Int
    let createdAt: Date
    var reason: String?
}

struct OrderCustomer: Decodable {
    let id: String
    let email: String
    let firstName: String?
    let lastName: String?
    let phone: String?

    var displayName: String {
        let full = [firstName, lastName].compactMap { $0 }.joined(separator: " ")
        return full.isEmpty ? email : full
    }
}

struct OrderLine: Decodable, Identifiable {
    /// order_line id — what refund `lines[].orderLineId` keys on.
    let id: String
    let sku: String
    let name: String
    let quantity: Int
    let unitPrice: Int
    let lineTotal: Int
    let fulfilledQty: Int
    let refundedQty: Int

    var cancelledQty: Int?
    var isPreOrder: Bool?
    /// Units the server still accepts for a refund, and the cash for 1, 2, … of them. No amounts means the server
    /// cannot prove what a unit was worth, so the line is not offered.
    var refundAvailableQuantity: Int?
    var refundCashAmounts: [Int]?

    /// Units still to ship.
    var openQty: Int { max(quantity - fulfilledQty - (cancelledQty ?? 0), 0) }

    var refundableQty: Int {
        guard let amounts = refundCashAmounts, let available = refundAvailableQuantity else { return 0 }
        return min(max(available, 0), amounts.count)
    }

    /// What the server pays back for `units` of this line. nil when it would refuse that number.
    func refundAmount(for units: Int) -> Int? {
        if units == 0 { return 0 }
        guard units > 0, units <= refundableQty, let amounts = refundCashAmounts else { return nil }
        return amounts[units - 1]
    }
}

struct OrderPayment: Decodable, Identifiable {
    let method: String
    let amount: Int
    let state: String
    let providerRef: String?
    let createdAt: Date

    var id: String { "\(method)-\(createdAt.timeIntervalSince1970)" }
}

struct OrderFulfillment: Decodable, Identifiable {
    let id: String
    let state: String
    let trackingCode: String?
    let carrier: String?
    let createdAt: Date
}

struct OrderEvent: Decodable, Identifiable {
    let action: String
    let fromState: String?
    let toState: String?
    let actor: String?
    let at: Date

    var id: String { "\(action)-\(at.timeIntervalSince1970)" }
}

struct FulfillRequest: Encodable {
    let state: String // "Shipped" | "Delivered"
    var trackingCode: String?
    var carrier: String?
}

struct FulfillResponse: Decodable {
    let code: String
    let fulfillment: String
}

struct RefundLineRequest: Codable, Equatable {
    let orderLineId: String
    let quantity: Int
}

/// The body of a refund. The server requires the key and treats the same key as the same refund for good.
struct RefundRequest: Encodable {
    let idempotencyKey: String
    /// Always sent, so the server never refunds another amount than the one that was confirmed.
    let amount: Int
    let lines: [RefundLineRequest]?
    let restock: Bool
    let reason: String?
}

struct RefundResponse: Decodable {
    let code: String
    let state: String
    let refundId: String
    let refundState: String // "Pending" | "Settled" | "Failed"
    let refunded: Int
}

struct CancelRequest: Encodable {
    var reason: String?
}

struct CancelResponse: Decodable {
    let code: String
    let state: String
}

// MARK: - Push

struct DeviceRegistration: Encodable {
    let token: String
    /// "apns" (alert token) or "live_activity" (push-to-start token).
    let kind: String
    let environment: String
    var topics: [String]?
}

struct DeviceRegistrationResponse: Decodable {
    let ok: Bool
    let topics: [String]
}

// MARK: - Customers

struct CustomerSummary: Decodable, Identifiable {
    let id: String
    let email: String
    let firstName: String?
    let lastName: String?
    let createdAt: Date
    let orders: Int
    let spent: Int

    var displayName: String {
        let full = [firstName, lastName].compactMap { $0 }.joined(separator: " ")
        return full.isEmpty ? email : full
    }
}

struct CustomerDetail: Decodable {
    let id: String
    let email: String
    let firstName: String?
    let lastName: String?
    let phone: String?
    let emailVerified: Bool
    let createdAt: Date
    let orderCount: Int
    let spent: Int
    let addresses: [CustomerAddress]
    let orders: [OrderSummary]

    var displayName: String {
        let full = [firstName, lastName].compactMap { $0 }.joined(separator: " ")
        return full.isEmpty ? email : full
    }
}

struct CustomerAddress: Decodable, Identifiable {
    let fullName: String?
    let line1: String?
    let line2: String?
    let city: String?
    let province: String?
    let postalCode: String?
    let country: String?
    let phone: String?

    var id: String { [fullName, line1, city, postalCode].compactMap { $0 }.joined(separator: "|") }

    var formatted: String {
        [fullName, line1, line2, [city, province, postalCode].compactMap { $0 }.joined(separator: " "), country]
            .compactMap { $0 }
            .filter { !$0.isEmpty }
            .joined(separator: "\n")
    }
}

// MARK: - Products

struct ProductSummary: Decodable, Identifiable, Hashable {
    let id: String
    let slug: String
    let name: String
    let status: String
    let assetPath: String?
    let variants: Int
    let minPrice: Int?
    let stock: Int
}

struct ProductDetail: Decodable {
    let id: String
    let slug: String
    let name: String
    let description: String?
    let status: String
    let assetPath: String?
    let variants: [VariantDetail]
}

struct VariantDetail: Decodable, Identifiable {
    let id: String
    let sku: String
    let name: String
    var price: Int
    var salePrice: Int?
    var enabled: Bool
    let fulfillmentType: String
    var onHand: Int
    let allocated: Int
    let available: Int
}

struct VariantPatch: Encodable {
    var price: Int?
    enum SalePriceUpdate {
        case unchanged
        case set(Int)
        case clear
    }
    var salePrice: SalePriceUpdate = .unchanged
    var enabled: Bool?

    var hasChanges: Bool {
        if case .unchanged = salePrice { return price != nil || enabled != nil }
        return true
    }

    private enum CodingKeys: String, CodingKey { case price, salePrice, enabled }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encodeIfPresent(price, forKey: .price)
        try container.encodeIfPresent(enabled, forKey: .enabled)
        switch salePrice {
        case .unchanged: break
        case .set(let value): try container.encode(value, forKey: .salePrice)
        case .clear: try container.encodeNil(forKey: .salePrice)
        }
    }
}

struct VariantPatchResponse: Decodable {
    let id: String
}

struct StockPatch: Encodable {
    let onHand: Int
    /// The count the editor was looking at. The server refuses with 409 when it is no longer the current one.
    let expectedOnHand: Int
}

struct StockPatchResponse: Decodable {
    let id: String
    let onHand: Int
    /// Set when more units are promised to orders than are on hand.
    var warning: String?
}

// MARK: - Errors

/// The server's answer to a refused request: {"error":{"code","message","param","requestId"}}. Servers before the
/// envelope sent {"error":"message"}, which has no code.
struct ServerError: Decodable, Equatable {
    var code: String?
    var message: String
    var param: String?
    var requestId: String?

    init(code: String? = nil, message: String, param: String? = nil, requestId: String? = nil) {
        self.code = code
        self.message = message
        self.param = param
        self.requestId = requestId
    }

    private enum Outer: String, CodingKey { case error }
    private enum Inner: String, CodingKey { case code, message, param, requestId }

    init(from decoder: Decoder) throws {
        let outer = try decoder.container(keyedBy: Outer.self)
        if let text = try? outer.decode(String.self, forKey: .error) {
            self.init(message: text)
            return
        }
        let inner = try outer.nestedContainer(keyedBy: Inner.self, forKey: .error)
        self.init(code: try inner.decodeIfPresent(String.self, forKey: .code),
                  message: try inner.decode(String.self, forKey: .message),
                  param: try inner.decodeIfPresent(String.self, forKey: .param),
                  requestId: try inner.decodeIfPresent(String.self, forKey: .requestId))
    }

    /// The codes this app acts on. Everything else is shown and never matched by its text.
    static let challengeExpired = "LOGIN_CHALLENGE_EXPIRED"
    static let challengeExhausted = "LOGIN_CHALLENGE_EXHAUSTED"
    static let enrollmentRequired = "TOTP_ENROLLMENT_REQUIRED"
}
