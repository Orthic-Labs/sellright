import XCTest
@testable import SellRightAdmin

final class OrderActionsTests: XCTestCase {
    private func access(_ role: String, granted: Set<String> = []) -> StoreAccess {
        StoreAccess(storeId: "s", slug: "shop", name: "Shop", currency: "USD", role: role, permissions: StorePermissions(granted: granted))
    }

    private func actions(_ role: String = "owner", granted: Set<String> = [],
                         _ edit: (inout [String: Any]) -> Void = { _ in }) throws -> OrderActions {
        OrderActions(order: try Fixture.order(edit), access: access(role, granted: granted))
    }

    /// Sets a value on every line.
    private func lines(_ order: inout [String: Any], _ name: String, _ value: Any) {
        let rows = order["lines"] as? [[String: Any]] ?? []
        order["lines"] = rows.map { row -> [String: Any] in
            var changed = row
            changed[name] = value
            return changed
        }
    }

    func testRealOrderPageDecodes() throws {
        let order = try Fixture.order()
        XCTAssertEqual(order.code, "1001")
        XCTAssertEqual(order.lines.map(\.quantity), [2, 1, 3])
        XCTAssertEqual(order.lines[0].refundAmount(for: 2), 9800)
        XCTAssertEqual(order.payments.first?.state, "captured")
        XCTAssertEqual(order.refunds?.count, 0)
        XCTAssertEqual(order.shippingAddress?.lines,
                       ["Ann <b> Buyer", "A & B", "1 Road", "Flat 2", "Town, CA 90001", "US"])
        XCTAssertEqual(order.shippingAddress?.phone, "+1 555 0100")
    }

    func testOrderWithoutAnAddress() throws {
        XCTAssertNil(try Fixture.order { $0["shippingAddress"] = NSNull() }.shippingAddress)
        XCTAssertNil(try Fixture.order { $0.removeValue(forKey: "shippingAddress") }.shippingAddress)
        let empty = try Fixture.order { $0["shippingAddress"] = [String: Any]() }
        XCTAssertEqual(empty.shippingAddress?.lines, [])
        // An imported address can hold anything; what is not text is left out.
        let odd = try Fixture.order { $0["shippingAddress"] = ["city": "Town", "line1": 5, "country": " "] as [String: Any] }
        XCTAssertEqual(odd.shippingAddress?.lines, ["Town"])
    }

    func testShippedOrder() throws {
        let owner = try actions()
        XCTAssertEqual(owner.nextStep, .markDelivered)
        XCTAssertTrue(owner.canMarkDelivered)
        XCTAssertFalse(owner.canShip)
        XCTAssertTrue(owner.canRefund)
        XCTAssertFalse(owner.canCancel, "a paid order is refunded, not cancelled")
        XCTAssertEqual(owner.refundableBalance, 14_700)
    }

    func testPartlyShippedOrderStillHasItemsToShip() throws {
        let partly = try actions { lines(&$0, "fulfilledQty", 1) }
        XCTAssertEqual(partly.nextStep, .ship(units: 3))
        XCTAssertTrue(partly.canShip)
        XCTAssertTrue(partly.canMarkDelivered)
        let cancelled = try actions {
            lines(&$0, "fulfilledQty", 0)
            lines(&$0, "cancelledQty", 1)
            $0["fulfillments"] = [[String: Any]]()
        }
        XCTAssertEqual(cancelled.nextStep, .ship(units: 3))
        XCTAssertFalse(cancelled.canMarkDelivered)
    }

    func testPreOrderWaits() throws {
        let waiting = try actions {
            lines(&$0, "fulfilledQty", 0)
            lines(&$0, "isPreOrder", true)
            $0["fulfillments"] = [[String: Any]]()
        }
        XCTAssertEqual(waiting.nextStep, .awaitPreOrder(units: 6))
        XCTAssertFalse(waiting.canShip)
    }

    func testUnpaidOrderCanOnlyBeCancelled() throws {
        let unpaid: (inout [String: Any]) -> Void = {
            $0["state"] = "PendingPayment"
            $0["payments"] = [[String: Any]]()
            $0["fulfillments"] = [[String: Any]]()
        }
        let owner = try actions("owner", unpaid)
        XCTAssertEqual(owner.nextStep, .awaitPayment)
        XCTAssertTrue(owner.canCancel)
        XCTAssertFalse(owner.canRefund)
        XCTAssertFalse(owner.canFulfill)
        XCTAssertFalse(try actions("staff", unpaid).canCancel)
        XCTAssertTrue(try actions("staff", granted: [StorePermissions.cancelOrders], unpaid).canCancel)
    }

    func testPermissionsLimitActions() throws {
        let staff = try actions("staff")
        XCTAssertTrue(staff.canMarkDelivered)
        XCTAssertFalse(staff.canRefund)
        XCTAssertTrue(try actions("staff", granted: [StorePermissions.refunds]).canRefund)
        XCTAssertFalse(try actions("read_only", granted: [StorePermissions.refunds]).hasActions)
        XCTAssertFalse(OrderActions(order: try Fixture.order(), access: nil).hasActions)
    }

    func testRefundsReduceTheBalance() throws {
        let part = try actions {
            $0["state"] = "PartiallyRefunded"
            $0["refunds"] = [Fixture.refund(id: "a", amount: 4000), Fixture.refund(id: "b", state: "Pending", amount: 700),
                             Fixture.refund(id: "c", state: "Failed", amount: 9000)]
        }
        XCTAssertEqual(part.refundableBalance, 10_000)
        XCTAssertTrue(part.canRefund)
        let all = try actions {
            $0["state"] = "Refunded"
            $0["refunds"] = [Fixture.refund(id: "a", amount: 14_700)]
        }
        XCTAssertFalse(all.canRefund)
        XCTAssertEqual(all.nextStep, .nothing)
        let reserved = try actions { $0["refunds"] = [Fixture.refund(id: "a", state: "Pending", amount: 14_700)] }
        XCTAssertFalse(reserved.canRefund)
    }

    func testSeveralPaymentsAreRefundedElsewhere() throws {
        let two = try actions {
            let rows = $0["payments"] as? [[String: Any]] ?? []
            $0["payments"] = rows + rows
        }
        XCTAssertFalse(two.canRefund)
        XCTAssertNotNil(two.refundNote)
    }
}
