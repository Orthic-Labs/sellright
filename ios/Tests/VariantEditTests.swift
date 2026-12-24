import XCTest
@testable import SellRightAdmin

@MainActor
final class VariantEditTests: XCTestCase {
    private let details = "PATCH /v1/admin/variants/v-1"
    private let stock = "PATCH /v1/admin/variants/v-1/stock"
    private let product = "GET /v1/admin/products/p-1"

    private func variantJSON(price: Int = 129_900, onHand: Int = 5) -> String {
        #"{"id":"v-1","sku":"SKU","name":"Blue","price":\#(price),"salePrice":null,"enabled":true,"fulfillmentType":"physical","onHand":\#(onHand),"allocated":1,"available":\#(onHand - 1)}"#
    }

    private func productReply(price: Int = 129_900, onHand: Int) -> StubServer.Reply {
        .answer(200, #"{"id":"p-1","slug":"p","name":"P","description":null,"status":"active","assetPath":null,"variants":[\#(variantJSON(price: price, onHand: onHand))]}"#)
    }

    private func model(_ server: StubServer) throws -> VariantEditModel {
        let variant = try APIClient.decoder.decode(VariantDetail.self, from: Data(variantJSON().utf8))
        return VariantEditModel(variant: variant, productID: "p-1", currency: "USD", client: server.client, locale: Locale(identifier: "en_US"))
    }

    private func body(_ data: Data) throws -> NSDictionary {
        try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? NSDictionary)
    }

    func testUnchangedEditorSavesNothing() async throws {
        let server = StubServer()
        let model = try model(server)
        XCTAssertFalse(model.hasUnsavedChanges)
        await model.saveDetails()
        await model.saveStock()
        let sent = await server.sent
        XCTAssertTrue(sent.isEmpty)
    }

    func testPriceAndStockAreSavedSeparately() async throws {
        let server = StubServer()
        await server.on(details, .answer(200, #"{"id":"v-1"}"#))
        await server.on(stock, .answer(500, #"{"error":{"code":"INTERNAL_ERROR","message":"x"}}"#))
        let model = try model(server)
        model.priceText = "1,199.00"
        model.onHandText = "9"
        await model.saveDetails()
        XCTAssertEqual(model.detailsNotice?.failed, false)
        XCTAssertNil(model.stockNotice)
        XCTAssertEqual(model.variant.price, 119_900)
        XCTAssertTrue(model.hasUnsavedChanges, "the stock is not saved yet")

        await model.saveStock()
        XCTAssertEqual(model.stockNotice?.failed, true)
        XCTAssertEqual(model.onHandText, "9")
        XCTAssertEqual(model.variant.onHand, 5)
        XCTAssertEqual(model.detailsNotice?.failed, false)
        let prices = await server.bodies(details)
        XCTAssertEqual(try prices.map { try body($0) }, [["price": 119_900]])
    }

    func testInvalidInputIsExplainedAndNeverSent() async throws {
        let server = StubServer()
        let model = try model(server)
        for text in ["", "12..50", "49.99abc", "99999999999"] {
            model.priceText = text
            XCTAssertNotNil(model.detailsProblem, text)
            XCTAssertFalse(model.canSaveDetails, text)
            await model.saveDetails()
        }
        for text in ["", "abc", "-1", "4294967296"] {
            model.onHandText = text
            XCTAssertNotNil(model.stockProblem, text)
            XCTAssertFalse(model.canSaveStock, text)
            XCTAssertTrue(model.hasUnsavedChanges, text)
            await model.saveStock()
        }
        let sent = await server.sent
        XCTAssertTrue(sent.isEmpty)
    }

    func testStockConflictKeepsTheDraftAndTheNextSaveNamesTheNewCount() async throws {
        let server = StubServer()
        await server.on(stock, .answer(409, #"{"error":{"code":"CONFLICT","message":"Stock changed since you opened it","param":null,"requestId":"r"}}"#),
                        .answer(200, #"{"id":"v-1","onHand":9,"warning":"More units are promised than on hand."}"#))
        await server.on(product, productReply(price: 100_000, onHand: 3))
        let model = try model(server)
        model.priceText = "1,250.00"
        model.onHandText = "9"
        await model.saveStock()
        XCTAssertEqual(model.stockNotice?.failed, true)
        XCTAssertEqual(model.onHandText, "9")
        XCTAssertEqual(model.priceText, "1,250.00")
        XCTAssertEqual(model.variant.onHand, 3)
        XCTAssertTrue(model.canSaveStock)

        await model.saveStock()
        XCTAssertEqual(model.stockNotice?.failed, false)
        XCTAssertEqual(model.stockNotice?.text.contains("promised"), true)
        XCTAssertEqual(model.variant.onHand, 9)
        let sent = await server.bodies(stock)
        XCTAssertEqual(try sent.map { try body($0) }, [["onHand": 9, "expectedOnHand": 5], ["onHand": 9, "expectedOnHand": 3]])
    }

    func testConflictWithoutAFreshCountKeepsTheOldBaseline() async throws {
        let server = StubServer()
        await server.on(stock, .answer(409, #"{"error":"Stock changed since you opened it"}"#))
        await server.on(product, .lost)
        let model = try model(server)
        model.onHandText = "9"
        await model.saveStock()
        XCTAssertEqual(model.stockNotice?.failed, true)
        XCTAssertEqual(model.variant.onHand, 5)
        XCTAssertEqual(model.onHandText, "9")
    }
}
