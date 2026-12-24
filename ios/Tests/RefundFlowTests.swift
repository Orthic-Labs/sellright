import XCTest
@testable import SellRightAdmin

@MainActor
final class RefundFlowTests: XCTestCase {
    private let post = "POST /v1/admin/orders/1001/refund"
    private let get = "GET /v1/admin/orders/1001"
    private let scope = RefundScope(server: "https://shop.example", account: "owner@example.com", storeID: "store-one", orderCode: "1001")
    private let ten = RefundDraft(mode: .amount, amount: 1000, lines: nil, restock: false, reason: nil)
    private let twenty = RefundDraft(mode: .amount, amount: 2000, lines: nil, restock: false, reason: nil)

    private func folder() -> URL {
        FileManager.default.temporaryDirectory.appending(path: "refunds-\(UUID().uuidString)")
    }

    private func answer(_ state: String, amount: Int = 1000) -> StubServer.Reply {
        .answer(200, #"{"code":"1001","state":"PartiallyRefunded","refundId":"r-1","refundState":"\#(state)","refunded":\#(amount),"pending":0}"#)
    }

    private func refusal(_ status: Int, _ message: String, code: String = "CONFLICT") -> StubServer.Reply {
        .answer(status, #"{"error":{"code":"\#(code)","message":"\#(message)","param":null,"requestId":"req-1"}}"#)
    }

    private func order(refunds: [[String: Any]] = []) throws -> StubServer.Reply {
        .answer(200, try Fixture.orderJSON { $0["refunds"] = refunds })
    }

    /// A new flow over the same folder is what the app builds after a restart.
    private func flow(_ server: StubServer, _ folder: URL) throws -> RefundFlow {
        RefundFlow(order: try Fixture.order(), scope: scope, store: RefundIntentStore(directory: folder), client: server.client)
    }

    private func key(_ body: Data) throws -> String {
        let object = try XCTUnwrap(JSONSerialization.jsonObject(with: body) as? [String: Any])
        return try XCTUnwrap(object["idempotencyKey"] as? String)
    }

    // MARK: - What is sent

    func testBodiesAreTheOnesTheEngineIsTestedWith() throws {
        let fixture = try Fixture.object("refund-exchanges")
        let exchanges = try XCTUnwrap(fixture["exchanges"] as? [[String: Any]])
        let drafts = [
            "full": RefundDraft(mode: .full, amount: 6500, lines: nil, restock: false, reason: nil),
            "lines": RefundDraft(mode: .lines, amount: 2500,
                                 lines: [RefundLineRequest(orderLineId: "0000001e-0000-4000-8000-000000000001", quantity: 1)],
                                 restock: true, reason: "Changed her mind"),
            "amount": RefundDraft(mode: .amount, amount: 1250, lines: nil, restock: false, reason: "Late delivery"),
        ]
        XCTAssertEqual(Set(exchanges.compactMap { $0["name"] as? String }), Set(drafts.keys))
        for exchange in exchanges {
            let name = try XCTUnwrap(exchange["name"] as? String)
            let draft = try XCTUnwrap(drafts[name])
            let expected = try XCTUnwrap(exchange["request"] as? [String: Any])
            let intent = RefundIntent(scope: scope, draft: draft, currency: "USD",
                                      idempotencyKey: try XCTUnwrap(expected["idempotencyKey"] as? String),
                                      confirmedAt: Date(), knownRefundIDs: [])
            try assertSameJSON(JSONEncoder().encode(intent.request), JSONSerialization.data(withJSONObject: expected))

            let answer = try JSONSerialization.data(withJSONObject: try XCTUnwrap(exchange["answer"]))
            let decoded = try APIClient.decoder.decode(RefundResponse.self, from: answer)
            XCTAssertEqual(decoded.refunded, draft.amount)
            XCTAssertEqual(decoded.refundState, "Settled")
            XCTAssertEqual(decoded.refundId, fixture["refundId"] as? String)
        }
    }

    // MARK: - The life of a key

    func testSettledRefundIsForgotten() async throws {
        let server = StubServer(), folder = folder()
        await server.on(post, answer("Settled"))
        let flow = try flow(server, folder)
        await flow.confirm(ten)
        XCTAssertEqual(flow.phase, .settled(1000))
        XCTAssertNil(try RefundIntentStore(directory: folder).intent(for: scope))
        let bodies = await server.bodies(post)
        XCTAssertEqual(bodies.count, 1)
        XCTAssertFalse(try key(bodies[0]).isEmpty)
    }

    func testTimeoutAndRestartRepeatTheSameRefund() async throws {
        let server = StubServer(), folder = folder()
        await server.on(post, .lost, answer("Settled"))
        await server.on(get, .lost)
        let first = try flow(server, folder)
        await first.confirm(ten)
        XCTAssertEqual(first.phase, .unknown)
        XCTAssertNotNil(first.message)

        let second = try flow(server, folder)
        XCTAssertEqual(second.phase, .unknown)
        XCTAssertEqual(second.intent?.draft, ten)
        await second.sendAgain()
        XCTAssertEqual(second.phase, .settled(1000))
        let bodies = await server.bodies(post)
        XCTAssertEqual(bodies.count, 2)
        try assertSameJSON(bodies[0], bodies[1])
    }

    func testIntentIsSavedBeforeItIsSent() async throws {
        let server = StubServer()
        let file = folder()
        try Data().write(to: file) // a file where the folder should be: nothing can be saved
        let flow = try flow(server, file)
        await flow.confirm(ten)
        XCTAssertEqual(flow.phase, .editing)
        XCTAssertNil(flow.intent)
        XCTAssertNotNil(flow.message)
        let sent = await server.sent
        XCTAssertTrue(sent.isEmpty)
    }

    func testUnreadableSavedRefundsBlockNewOnes() async throws {
        let server = StubServer(), folder = folder()
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        try Data("not json".utf8).write(to: folder.appending(path: "refund-intents.v1.json"))
        let flow = try flow(server, folder)
        XCTAssertTrue(flow.blocked)
        await flow.confirm(ten)
        let sent = await server.sent
        XCTAssertTrue(sent.isEmpty)
    }

    func testServerFaultLeavesTheOutcomeOpen() async throws {
        let server = StubServer(), folder = folder()
        await server.on(post, .answer(500, #"{"error":{"code":"INTERNAL_ERROR","message":"x","requestId":"req-9"}}"#))
        await server.on(get, try order())
        let flow = try flow(server, folder)
        await flow.confirm(ten)
        XCTAssertEqual(flow.phase, .unknown)
        XCTAssertTrue(flow.newRefunds.isEmpty)
        XCTAssertNotNil(flow.checkedAt)
        XCTAssertNotNil(try RefundIntentStore(directory: folder).intent(for: scope))
    }

    /// The first request reaches the store after the app has given up on it and after an order read that did not show it.
    func testLateSuccessNeverLeadsToASecondRefund() async throws {
        let server = StubServer(), folder = folder()
        await server.on(post, .lost, answer("Settled"))
        await server.on(get, try order(), try order(), try order(refunds: [Fixture.refund(id: "r-1", amount: 1000)]))
        let first = try flow(server, folder)
        await first.confirm(ten)
        XCTAssertEqual(first.phase, .unknown)
        let key = try XCTUnwrap(first.intent?.idempotencyKey)

        await first.check()
        XCTAssertTrue(first.newRefunds.isEmpty)
        XCTAssertNotNil(first.checkedAt)
        await first.confirm(twenty)
        XCTAssertEqual(first.phase, .unknown, "an order without the refund does not prove that it failed")
        XCTAssertEqual(first.intent?.idempotencyKey, key)

        let second = try flow(server, folder)
        await second.confirm(twenty)
        XCTAssertEqual(second.intent?.idempotencyKey, key, "a restart keeps it too")

        await second.check()
        XCTAssertEqual(second.newRefunds.map(\.id), ["r-1"])
        XCTAssertEqual(second.phase, .unknown, "somebody else may have made that one")
        await second.confirm(twenty)
        var bodies = await server.bodies(post)
        XCTAssertEqual(bodies.count, 1)

        await second.sendAgain()
        XCTAssertEqual(second.phase, .settled(1000))
        bodies = await server.bodies(post)
        XCTAssertEqual(bodies.count, 2)
        try assertSameJSON(bodies[0], bodies[1])
    }

    func testAnotherAccountCannotStartASecondRefund() async throws {
        let server = StubServer(), folder = folder()
        await server.on(post, .lost, answer("Settled"))
        await server.on(get, try order())
        let first = try flow(server, folder)
        await first.confirm(ten)
        let colleague = RefundScope(server: scope.server, account: "colleague@example.com", storeID: scope.storeID, orderCode: scope.orderCode)
        let second = RefundFlow(order: try Fixture.order(), scope: colleague, store: RefundIntentStore(directory: folder), client: server.client)
        XCTAssertEqual(second.phase, .unknown)
        await second.confirm(twenty)
        await second.sendAgain()
        XCTAssertEqual(second.phase, .settled(1000))
        let bodies = await server.bodies(post)
        XCTAssertEqual(bodies.count, 2)
        try assertSameJSON(bodies[0], bodies[1])
        XCTAssertNil(try RefundIntentStore(directory: folder).intent(for: scope))
    }

    /// Two windows on one order: while one waits for its answer the other sends nothing, and the open refund is one for both.
    func testTwoWindowsShareOneRefund() async throws {
        let server = StubServer(), folder = folder()
        await server.on(post, .held(.answer(500, "{}")), answer("Settled"))
        await server.on(get, try order())
        let one = try flow(server, folder), two = try flow(server, folder)
        let waiting = Task { await one.confirm(ten) }
        await server.waitForRequest(post)
        let late = try flow(server, folder)
        XCTAssertEqual(late.phase, .unknown)
        await late.sendAgain()
        await two.confirm(twenty)
        var bodies = await server.bodies(post)
        XCTAssertEqual(bodies.count, 1, "one request at a time")
        XCTAssertNotNil(two.message)
        await server.release()
        await waiting.value
        XCTAssertEqual(one.phase, .unknown)

        await two.confirm(twenty)
        XCTAssertEqual(two.phase, .unknown, "the second window finds the open refund")
        XCTAssertEqual(two.intent?.draft, ten)
        await late.sendAgain()
        XCTAssertEqual(late.phase, .settled(1000))
        await one.sendAgain()
        XCTAssertEqual(one.phase, .editing, "finished elsewhere")
        XCTAssertNil(one.intent)
        bodies = await server.bodies(post)
        XCTAssertEqual(bodies.count, 2)
        try assertSameJSON(bodies[0], bodies[1])
    }

    /// The refusal of a held request: nothing else is sent before it, and it frees the order for the other window's own refund.
    func testARefusalFreesTheOrderForTheOtherWindow() async throws {
        let server = StubServer(), folder = folder()
        await server.on(post, .held(refusal(400, "no")), .lost, answer("Settled", amount: 2000))
        await server.on(get, try order())
        let one = try flow(server, folder), two = try flow(server, folder)
        let waiting = Task { await one.confirm(ten) }
        await server.waitForRequest(post)
        await two.confirm(twenty)
        var bodies = await server.bodies(post)
        XCTAssertEqual(bodies.count, 1, "one request at a time")
        await server.release()
        await waiting.value
        XCTAssertEqual(one.phase, .editing)
        XCTAssertNil(try RefundIntentStore(directory: folder).intent(for: scope))

        await two.confirm(twenty)
        XCTAssertEqual(two.phase, .unknown)
        await one.confirm(ten)
        XCTAssertEqual(one.intent?.draft, twenty, "the first window finds the second's refund and sends nothing")
        await two.sendAgain()
        XCTAssertEqual(two.phase, .settled(2000))
        bodies = await server.bodies(post)
        XCTAssertEqual(bodies.count, 3)
        XCTAssertNotEqual(try key(bodies[0]), try key(bodies[1]))
        try assertSameJSON(bodies[1], bodies[2])
    }

    /// Somebody who is signed out cannot read the order either, and must not be left with a refund that never started.
    func testBeingTurnedAwayStartsNothing() async throws {
        for (status, code) in [(401, "NOT_AUTHENTICATED"), (403, "TOTP_ENROLLMENT_REQUIRED"), (403, "PASSKEY_REVIEW_REQUIRED"), (413, "PAYLOAD_TOO_LARGE")] {
            let server = StubServer(), folder = folder()
            await server.on(post, refusal(status, "no", code: code), .lost, refusal(status, "no", code: code))
            await server.on(get, .lost)
            let flow = try flow(server, folder)
            await flow.confirm(ten)
            XCTAssertEqual(flow.phase, .editing, code)
            XCTAssertNil(try RefundIntentStore(directory: folder).intent(for: scope), code)
            XCTAssertNotNil(flow.message, code)

            await flow.confirm(ten)
            await flow.sendAgain()
            XCTAssertEqual(flow.phase, .unknown, "\(code): the request before it may have arrived")
        }
    }

    /// A finished refund that the file still holds is repeated under its own key, never made a second time.
    func testARecordThatCannotBeRemovedRepeatsTheSameRefund() async throws {
        let server = StubServer(), folder = folder()
        await server.on(post, .held(answer("Settled")), answer("Settled"))
        await server.on(get, try order())
        let first = try flow(server, folder)
        let waiting = Task { await first.confirm(ten) }
        await server.waitForRequest(post)
        let file = folder.appending(path: "refund-intents.v1.json")
        let saved = try Data(contentsOf: file)
        try FileManager.default.removeItem(at: folder)
        try Data().write(to: folder) // a file where the folder should be: nothing can be changed
        await server.release()
        await waiting.value
        XCTAssertEqual(first.phase, .settled(1000))

        try FileManager.default.removeItem(at: folder)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        try saved.write(to: file)
        let second = try flow(server, folder)
        XCTAssertEqual(second.phase, .unknown)
        await second.confirm(twenty)
        await second.sendAgain()
        XCTAssertEqual(second.phase, .settled(1000))
        let bodies = await server.bodies(post)
        XCTAssertEqual(bodies.count, 2)
        try assertSameJSON(bodies[0], bodies[1])
    }

    func testAnswersThatAreNotTheStoresReleaseNothing() async throws {
        for status in [400, 403, 404, 429, 460, 494] {
            let server = StubServer(), folder = folder()
            await server.on(post, .answer(status, "<html>blocked</html>"))
            await server.on(get, try order())
            let flow = try flow(server, folder)
            await flow.confirm(ten)
            XCTAssertEqual(flow.phase, .unknown, "\(status)")
            XCTAssertNotNil(try RefundIntentStore(directory: folder).intent(for: scope))
        }
        // The store's own refusal, when the order cannot be read to confirm it.
        let server = StubServer(), folder = folder()
        await server.on(post, refusal(404, "Refund attempt not found"))
        await server.on(get, .lost)
        let flow = try flow(server, folder)
        await flow.confirm(ten)
        XCTAssertEqual(flow.phase, .unknown)
    }

    func testAnotherRefundStartsOnceTheFirstIsKnown() async throws {
        let server = StubServer(), folder = folder()
        await server.on(post, answer("Pending", amount: 0), answer("Settled", amount: 2000))
        await server.on(get, try order(refunds: [Fixture.refund(id: "r-1", state: "Pending", amount: 1000)]),
                        try order(refunds: [Fixture.refund(id: "r-1", state: "Failed", amount: 1000)]))
        let flow = try flow(server, folder)
        await flow.confirm(ten)
        XCTAssertEqual(flow.phase, .waiting)
        await flow.confirm(twenty)
        var bodies = await server.bodies(post)
        XCTAssertEqual(bodies.count, 1, "the provider has not answered yet")

        await flow.check()
        XCTAssertEqual(flow.phase, .editing)
        await flow.confirm(twenty)
        XCTAssertEqual(flow.phase, .settled(2000))
        bodies = await server.bodies(post)
        XCTAssertEqual(bodies.count, 2)
        XCTAssertNotEqual(try key(bodies[0]), try key(bodies[1]))
    }

    func testRefusedRefundIsReleased() async throws {
        let server = StubServer(), folder = folder()
        await server.on(post, refusal(400, "refund amount must be positive"), answer("Settled"))
        await server.on(get, try order())
        let flow = try flow(server, folder)
        await flow.confirm(ten)
        XCTAssertEqual(flow.phase, .editing)
        XCTAssertNil(flow.intent)
        XCTAssertEqual(flow.message, "Refund amount must be positive")
        await flow.confirm(ten)
        let bodies = await server.bodies(post)
        XCTAssertNotEqual(try key(bodies[0]), try key(bodies[1]))
    }

    func testConflictIsARefusalOnlyWhenTheOrderShowsNoNewRefund() async throws {
        let refused = StubServer(), first = folder()
        await refused.on(post, refusal(409, "refund exceeds the payment"))
        await refused.on(get, try order())
        let nothing = try flow(refused, first)
        await nothing.confirm(ten)
        XCTAssertEqual(nothing.phase, .editing)
        XCTAssertNil(nothing.intent)

        let recorded = StubServer(), second = folder()
        await recorded.on(post, refusal(409, "refund exceeds the payment"))
        await recorded.on(get, try order(refunds: [Fixture.refund(id: "r-1", state: "Pending", amount: 1000)]))
        let open = try flow(recorded, second)
        await open.confirm(ten)
        XCTAssertEqual(open.phase, .unknown)
        XCTAssertNotNil(open.intent)
    }

    func testRefusalOfARepeatDoesNotReleaseTheFirstRequest() async throws {
        let server = StubServer(), folder = folder()
        await server.on(post, .lost, refusal(400, "no"))
        await server.on(get, try order())
        let flow = try flow(server, folder)
        await flow.confirm(ten)
        let key = flow.intent?.idempotencyKey
        await flow.sendAgain()
        XCTAssertEqual(flow.phase, .unknown)
        await flow.check()
        await flow.confirm(twenty)
        XCTAssertEqual(flow.intent?.idempotencyKey, key)
        let bodies = await server.bodies(post)
        XCTAssertEqual(bodies.count, 2)
    }

    func testPendingRefundIsFollowedUntilItSettles() async throws {
        let server = StubServer(), folder = folder()
        await server.on(post, answer("Pending", amount: 0))
        await server.on(get, try order(refunds: [Fixture.refund(id: "r-1", state: "Pending", amount: 1000)]),
                        try order(refunds: [Fixture.refund(id: "r-1", amount: 1000)]))
        let first = try flow(server, folder)
        await first.confirm(ten)
        XCTAssertEqual(first.phase, .waiting)

        let second = try flow(server, folder)
        XCTAssertEqual(second.phase, .waiting)
        await second.check()
        XCTAssertEqual(second.phase, .settled(1000))
        XCTAssertNil(try RefundIntentStore(directory: folder).intent(for: scope))
        let bodies = await server.bodies(post)
        XCTAssertEqual(bodies.count, 1, "looking sends nothing")
    }

    func testDeclinedRefundMovesNothingAndIsReleased() async throws {
        let server = StubServer(), folder = folder()
        await server.on(post, answer("Failed", amount: 0))
        await server.on(get, try order(refunds: [Fixture.refund(id: "r-1", state: "Failed", amount: 1000)]))
        let flow = try flow(server, folder)
        await flow.confirm(ten)
        XCTAssertEqual(flow.phase, .editing)
        XCTAssertNil(flow.intent)
        XCTAssertNotNil(flow.message)
    }

    func testOpenRefundsAreSeparatedByScopeAndNeverReplaced() throws {
        let store = RefundIntentStore(directory: folder())
        func intent(_ scope: RefundScope, _ key: String) -> RefundIntent {
            RefundIntent(scope: scope, draft: ten, currency: "USD", idempotencyKey: key, confirmedAt: Date(), knownRefundIDs: [])
        }
        let otherStore = RefundScope(server: scope.server, account: scope.account, storeID: "store-two", orderCode: "1001")
        let otherAccount = RefundScope(server: scope.server, account: "b@example.com", storeID: scope.storeID, orderCode: "1001")
        try store.save(intent(scope, "a"))
        try store.save(intent(otherStore, "b"))
        XCTAssertEqual(try store.intent(for: scope)?.idempotencyKey, "a")
        XCTAssertEqual(try store.intent(for: otherStore)?.idempotencyKey, "b")
        XCTAssertEqual(try store.intent(for: otherAccount)?.idempotencyKey, "a", "another account sees the order's open refund")
        XCTAssertThrowsError(try store.save(intent(scope, "c")))
        XCTAssertThrowsError(try store.save(intent(otherAccount, "d")))
        try store.remove(intent(scope, "c"))
        XCTAssertNotNil(try store.intent(for: scope), "only the refund that was meant is forgotten")
        try store.remove(intent(otherAccount, "a"))
        XCTAssertNil(try store.intent(for: scope))
        XCTAssertNotNil(try store.intent(for: otherStore))
    }
}
