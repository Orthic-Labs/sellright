import SwiftUI

struct ProductDetailView: View {
    @Environment(AppSession.self) private var session
    let productId: String
    let productName: String

    @State private var product: ProductDetail?
    @State private var errorMessage: String?
    @State private var editingVariant: VariantDetail?

    var body: some View {
        List {
            if let product {
                Section {
                    LabeledContent("Status") { StatusBadge(text: product.status) }
                    LabeledContent("Slug", value: product.slug)
                    if let description = product.description, !description.isEmpty {
                        Text(description).font(.subheadline).foregroundStyle(.secondary).lineLimit(4)
                    }
                }
                Section("Variants") {
                    ForEach(product.variants) { variant in
                        Button {
                            editingVariant = variant
                        } label: {
                            VariantRow(variant: variant, currency: currency)
                        }
                        .buttonStyle(.plain)
                        .disabled(!session.canWrite)
                    }
                }
            } else if let errorMessage {
                ContentUnavailableView("Couldn't load product", systemImage: "wifi.slash", description: Text(errorMessage))
            } else {
                ProgressView().frame(maxWidth: .infinity)
            }
        }
        .navigationTitle(productName)
        .navigationBarTitleDisplayMode(.inline)
        .sheet(item: $editingVariant) { variant in
            let identity = session.sessionIdentity
            VariantEditSheet(
                model: VariantEditModel(variant: variant, productID: productId, currency: currency, client: session.api),
                currency: currency
            ) { await load(expectedIdentity: identity) }
        }
        .refreshable { await load() }
        .task { await load() }
    }

    private var currency: String { session.activeStore?.currency ?? "USD" }

    private func load(expectedIdentity: String? = nil) async {
        let identity = expectedIdentity ?? session.sessionIdentity
        guard session.sessionIdentity == identity else { return }
        let client = session.api
        errorMessage = nil
        do {
            let loaded: ProductDetail = try await client.get("/v1/admin/products/\(productId)")
            guard session.sessionIdentity == identity else { return }
            product = loaded
        } catch {
            guard session.sessionIdentity == identity else { return }
            errorMessage = error.localizedDescription
        }
    }
}

private struct VariantRow: View {
    @Environment(\.palette) private var palette
    let variant: VariantDetail
    let currency: String

    var body: some View {
        HStack {
            VStack(alignment: .leading, spacing: 3) {
                Text(variant.name).font(.subheadline.weight(.medium))
                Text(variant.sku).font(.caption).foregroundStyle(.secondary)
            }
            Spacer()
            VStack(alignment: .trailing, spacing: 3) {
                HStack(spacing: 4) {
                    if let sale = variant.salePrice {
                        Text(Money.format(cents: sale, currency: currency))
                            .font(.subheadline.weight(.semibold))
                        Text(Money.format(cents: variant.price, currency: currency))
                            .font(.caption).strikethrough().foregroundStyle(.secondary)
                    } else {
                        Text(Money.format(cents: variant.price, currency: currency))
                            .font(.subheadline.weight(.semibold))
                    }
                }
                Text(variant.fulfillmentType == "physical" ? "\(variant.available) available" : variant.fulfillmentType.replacingOccurrences(of: "_", with: " "))
                    .font(.caption)
                    .foregroundStyle(variant.enabled ? palette.textMuted : palette.danger)
            }
        }
        .opacity(variant.enabled ? 1 : 0.5)
        .contentShape(Rectangle())
    }
}

struct VariantEditSheet: View {
    @Environment(\.palette) private var palette
    @Environment(AppSession.self) private var session
    @Environment(\.dismiss) private var dismiss
    let currency: String
    let onDone: () async -> Void

    @State private var model: VariantEditModel
    @State private var confirmDiscard = false

    init(model: VariantEditModel, currency: String, onDone: @escaping () async -> Void) {
        self.currency = currency
        self.onDone = onDone
        _model = State(initialValue: model)
    }

    var body: some View {
        NavigationStack {
            Form {
                details
                if model.tracksStock {
                    stock
                } else {
                    Section {
                        Text("Fulfillment: \(model.variant.fulfillmentType.replacingOccurrences(of: "_", with: " ")). No stock is tracked.")
                            .foregroundStyle(.secondary)
                    }
                }
            }
            .navigationTitle(model.variant.sku)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Close") {
                        if model.hasUnsavedChanges { confirmDiscard = true } else { dismiss() }
                    }
                    .disabled(model.busy)
                }
            }
            .confirmationDialog("Discard unsaved changes?", isPresented: $confirmDiscard, titleVisibility: .visible) {
                Button("Discard changes", role: .destructive) { dismiss() }
                Button("Keep editing", role: .cancel) {}
            }
        }
        .presentationDetents([.medium, .large])
        .interactiveDismissDisabled(model.busy || model.hasUnsavedChanges)
    }

    private var details: some View {
        Section {
            LabeledContent("Price") {
                TextField("Price", text: $model.priceText, prompt: Text(Money.inputText(cents: 0, currency: currency)))
                    .keyboardType(.decimalPad).multilineTextAlignment(.trailing)
                    .accessibilityLabel("Price in \(currency)")
                    .accessibilityIdentifier("variant.price")
            }
            LabeledContent("Sale price") {
                TextField("Sale price", text: $model.salePriceText, prompt: Text("None"))
                    .keyboardType(.decimalPad).multilineTextAlignment(.trailing)
                    .accessibilityLabel("Sale price in \(currency), optional")
                    .accessibilityIdentifier("variant.salePrice")
            }
            Toggle("Enabled", isOn: $model.enabled)
            Button("Save price and availability") {
                Task {
                    await save {
                        await model.saveDetails()
                        return model.detailsNotice
                    }
                }
            }
            .disabled(!session.canWrite || !model.canSaveDetails)
            .accessibilityIdentifier("variant.saveDetails")
            notice(model.detailsNotice)
        } header: {
            Text("Price and availability (\(currency))")
        } footer: {
            Text(model.detailsProblem ?? pendingPrices)
        }
    }

    private var stock: some View {
        Section {
            LabeledContent("On hand") {
                TextField("On hand", text: $model.onHandText, prompt: Text("0"))
                    .keyboardType(.numberPad).multilineTextAlignment(.trailing)
                    .accessibilityLabel("On-hand stock")
                    .accessibilityIdentifier("variant.onHand")
            }
            Button("Save stock") {
                Task {
                    await save {
                        await model.saveStock()
                        return model.stockNotice
                    }
                }
            }
            .disabled(!session.canWrite || !model.canSaveStock)
            .accessibilityIdentifier("variant.saveStock")
            notice(model.stockNotice)
        } header: {
            Text("Stock")
        } footer: {
            Text(model.stockProblem ?? "\(model.variant.allocated) allocated to open orders. Stock is saved separately from the price.")
        }
    }

    @ViewBuilder
    private func notice(_ notice: VariantEditModel.Notice?) -> some View {
        if let notice {
            Label(notice.text, systemImage: notice.failed ? "exclamationmark.circle" : "checkmark.circle")
                .foregroundStyle(notice.failed ? palette.danger : palette.success)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    /// The amounts as they were read, before anything is saved.
    private var pendingPrices: String {
        guard let patch = try? model.patch(), patch.hasChanges else { return "No unsaved changes." }
        var parts: [String] = []
        if let price = patch.price { parts.append("price \(Money.exact(cents: price, currency: currency))") }
        switch patch.salePrice {
        case .unchanged: break
        case let .set(sale): parts.append("sale price \(Money.exact(cents: sale, currency: currency))")
        case .clear: parts.append("no sale price")
        }
        if let enabled = patch.enabled { parts.append(enabled ? "enabled" : "disabled") }
        return "Will save: " + parts.joined(separator: ", ") + "."
    }

    /// Runs one save and says how it ended.
    private func save(_ step: () async -> VariantEditModel.Notice?) async {
        guard session.canWrite else { return }
        let identity = session.sessionIdentity
        guard let result = await step() else { return }
        if !result.failed { Diagnostics.record("variant_updated") }
        announce(result.text)
        guard session.sessionIdentity == identity else { return }
        await onDone()
    }
}
