import Foundation
import Observation

/// Reads a stock count: digits only, within what the server stores.
enum StockInput {
    static func parse(_ text: String) -> Int? {
        let input = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !input.isEmpty else { return nil }
        var total = 0
        for character in input {
            guard let digit = Money.digit(character) else { return nil }
            total = total * 10 + digit
            guard total <= Money.maximum else { return nil }
        }
        return total
    }
}

/// The two edits of a variant. Price and availability are one request, stock is another: each is saved on its own, says
/// so on its own, and keeps what was typed until the server has accepted it.
@MainActor
@Observable
final class VariantEditModel {
    struct Notice: Equatable {
        let text: String
        let failed: Bool
    }

    /// As last read from the server, or as it last confirmed.
    private(set) var variant: VariantDetail
    var priceText: String
    var salePriceText: String
    var enabled: Bool
    var onHandText: String
    private(set) var busy = false
    private(set) var detailsNotice: Notice?
    private(set) var stockNotice: Notice?

    private let productID: String
    private let client: APIClient
    private let locale: Locale
    private let currency: String

    init(variant: VariantDetail, productID: String, currency: String, client: APIClient, locale: Locale = .current) {
        self.variant = variant
        self.productID = productID
        self.client = client
        self.locale = locale
        self.currency = currency
        priceText = Money.inputText(cents: variant.price, currency: currency, locale: locale)
        salePriceText = variant.salePrice.map { Money.inputText(cents: $0, currency: currency, locale: locale) } ?? ""
        enabled = variant.enabled
        onHandText = "\(variant.onHand)"
    }

    var tracksStock: Bool { variant.fulfillmentType == "physical" }

    // MARK: - Price and availability

    /// What saving would change. Throws the first amount that cannot be read.
    func patch() throws -> VariantPatch {
        var patch = VariantPatch()
        if priceText != priceInput(variant) {
            let price = try Money.parse(priceText, currency: currency, locale: locale)
            if price != variant.price { patch.price = price }
        }
        if salePriceText != saleInput(variant) {
            if salePriceText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                if variant.salePrice != nil { patch.salePrice = .clear }
            } else {
                let sale = try Money.parse(salePriceText, currency: currency, locale: locale)
                if sale != variant.salePrice { patch.salePrice = .set(sale) }
            }
        }
        if enabled != variant.enabled { patch.enabled = enabled }
        return patch
    }

    /// Why the prices cannot be saved as typed.
    var detailsProblem: String? {
        do {
            _ = try patch()
            return nil
        } catch {
            return error.localizedDescription
        }
    }

    var detailsChanged: Bool { (try? patch())?.hasChanges ?? true }
    var canSaveDetails: Bool { !busy && ((try? patch())?.hasChanges ?? false) }

    func saveDetails() async {
        guard !busy, let change = try? patch(), change.hasChanges else { return }
        busy = true
        defer { busy = false }
        detailsNotice = nil
        do {
            let _: VariantPatchResponse = try await client.patch("/v1/admin/variants/\(variant.id)", body: change)
        } catch {
            detailsNotice = Notice(text: error.localizedDescription, failed: true)
            return
        }
        if let price = change.price { variant.price = price }
        switch change.salePrice {
        case .unchanged: break
        case let .set(sale): variant.salePrice = sale
        case .clear: variant.salePrice = nil
        }
        if let saved = change.enabled { variant.enabled = saved }
        priceText = priceInput(variant)
        salePriceText = saleInput(variant)
        detailsNotice = Notice(text: "Price and availability saved.", failed: false)
    }

    // MARK: - Stock

    var onHand: Int? { StockInput.parse(onHandText) }
    var stockProblem: String? { onHand == nil ? "Enter a whole number of 0 or more." : nil }
    var stockChanged: Bool { onHand != variant.onHand }
    var canSaveStock: Bool { !busy && onHand != nil && stockChanged }

    func saveStock() async {
        guard !busy, tracksStock, let count = onHand, count != variant.onHand else { return }
        busy = true
        defer { busy = false }
        stockNotice = nil
        let seen = variant.onHand
        do {
            let saved: StockPatchResponse = try await client.patch(
                "/v1/admin/variants/\(variant.id)/stock", body: StockPatch(onHand: count, expectedOnHand: seen))
            variant.onHand = saved.onHand
            onHandText = "\(saved.onHand)"
            let done = "On-hand stock is now \(saved.onHand)."
            stockNotice = Notice(text: saved.warning.map { "\(done) \($0)" } ?? done, failed: false)
        } catch {
            guard (error as? APIError)?.status == 409 else {
                stockNotice = Notice(text: error.localizedDescription, failed: true)
                return
            }
            await explainConflict(typed: count, seen: seen)
        }
    }

    /// Somebody else changed the count. What was typed stays; saving again replaces the count shown here.
    private func explainConflict(typed: Int, seen: Int) async {
        guard let fresh = await current() else {
            stockNotice = Notice(text: "Stock changed since you opened it, and the new count couldn't be loaded. Your number was not saved.", failed: true)
            return
        }
        adopt(fresh)
        if fresh.onHand == typed {
            stockNotice = Notice(text: "On-hand stock is already \(typed).", failed: false)
        } else {
            stockNotice = Notice(text: "Stock changed from \(seen) to \(fresh.onHand) since you opened it. Your number, \(typed), was not saved. Save again to replace \(fresh.onHand).", failed: true)
        }
    }

    private func current() async -> VariantDetail? {
        do {
            let product: ProductDetail = try await client.get("/v1/admin/products/\(productID)")
            return product.variants.first { $0.id == variant.id }
        } catch {
            return nil
        }
    }

    /// Takes over the server's values, except in a field that was edited and not saved.
    private func adopt(_ fresh: VariantDetail) {
        if priceText == priceInput(variant) { priceText = priceInput(fresh) }
        if salePriceText == saleInput(variant) { salePriceText = saleInput(fresh) }
        if enabled == variant.enabled { enabled = fresh.enabled }
        if onHandText == "\(variant.onHand)" { onHandText = "\(fresh.onHand)" }
        variant = fresh
    }

    var hasUnsavedChanges: Bool { detailsChanged || (tracksStock && stockChanged) }

    private func priceInput(_ variant: VariantDetail) -> String { Money.inputText(cents: variant.price, currency: currency, locale: locale) }
    private func saleInput(_ variant: VariantDetail) -> String {
        variant.salePrice.map { Money.inputText(cents: $0, currency: currency, locale: locale) } ?? ""
    }
}
