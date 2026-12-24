import Foundation

/// What can be done with an order now, from the state and the quantities the server reported and the permissions the
/// account holds. The server decides again on every request; this only keeps the app from offering what it would refuse.
struct OrderActions: Equatable {
    enum NextStep: Equatable {
        case awaitPayment
        case ship(units: Int)
        case awaitPreOrder(units: Int)
        case markDelivered
        case nothing
    }

    let nextStep: NextStep
    /// Everything still open can leave now.
    let canShip: Bool
    /// The newest shipment is on its way.
    let canMarkDelivered: Bool
    let canRefund: Bool
    let canCancel: Bool
    /// Cash of the order's one payment that no refund has taken or reserved. nil when the app cannot tell.
    let refundableBalance: Int?
    /// Why a refund that looks possible has to be made somewhere else.
    let refundNote: String?

    var canFulfill: Bool { canShip || canMarkDelivered }
    var hasActions: Bool { canFulfill || canRefund || canCancel }

    init(order: OrderDetail, access: StoreAccess?) {
        let writes = StoreAccess.canWrite(role: access?.role)
        let paid = order.state == "Paid" || order.state == "PartiallyRefunded"
        let open = order.lines.filter { $0.openQty > 0 }
        let units = open.reduce(0) { $0 + $1.openQty }
        // Shipping the rest is all or nothing: one line still on pre-order stops it.
        let waiting = open.contains { $0.isPreOrder == true }
        // Newest first, as the server sends them.
        let newest = order.fulfillments.first { $0.state != "Cancelled" }
        let underway = paid && newest?.state == "Shipped"

        canShip = writes && paid && units > 0 && !waiting
        canMarkDelivered = writes && underway
        canCancel = writes && order.state == "PendingPayment" && access?.allows(StorePermissions.cancelOrders) == true

        if order.state == "PendingPayment" {
            nextStep = .awaitPayment
        } else if paid, units > 0 {
            nextStep = waiting ? .awaitPreOrder(units: units) : .ship(units: units)
        } else if underway {
            nextStep = .markDelivered
        } else {
            nextStep = .nothing
        }

        let captured = order.payments.filter { $0.state == "captured" || $0.state == "Settled" }
        var balance: Int?
        if captured.count == 1, let refunds = order.refunds {
            let taken = refunds.filter { $0.state != "Failed" }.reduce(0) { $0 + $1.amount }
            balance = max(captured[0].amount - taken, 0)
        }
        refundableBalance = balance
        let mayRefund = writes && paid && access?.allows(StorePermissions.refunds) == true
        canRefund = mayRefund && (balance ?? 0) > 0
        refundNote = mayRefund && captured.count > 1
            ? "This order has more than one payment. Refund it in the web admin, where you can choose which one."
            : nil
    }
}

extension OrderPayment {
    /// Where the money of a refund goes, in words for the confirmation screen.
    var refundDestination: String {
        switch method {
        case "stripe": return "The customer's original payment method, through Stripe"
        case "nmi": return "The customer's original card, through NMI"
        case "sezzle": return "The customer's Sezzle order"
        case "gift_card": return "The gift card that paid"
        case "manual", "cod": return "Recorded only. You pay the customer back yourself."
        default: return "Original payment (\(method))"
        }
    }
}
