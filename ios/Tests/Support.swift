import Foundation
import XCTest
@testable import SellRightAdmin

/// The files in Tests/Fixtures.
enum Fixture {
    private final class Marker {}

    static func data(_ name: String) throws -> Data {
        let url = try XCTUnwrap(Bundle(for: Marker.self).url(forResource: name, withExtension: "json"), "no fixture \(name)")
        return try Data(contentsOf: url)
    }

    static func object(_ name: String) throws -> [String: Any] {
        try XCTUnwrap(JSONSerialization.jsonObject(with: data(name)) as? [String: Any])
    }

    /// An order page as the engine sent it, after `edit`. Order 1001: 147.00 paid, 6 units, all shipped.
    static func orderJSON(_ edit: (inout [String: Any]) -> Void = { _ in }) throws -> String {
        var order = try object("order-detail")
        edit(&order)
        return String(decoding: try JSONSerialization.data(withJSONObject: order), as: UTF8.self)
    }

    static func order(_ edit: (inout [String: Any]) -> Void = { _ in }) throws -> OrderDetail {
        try APIClient.decoder.decode(OrderDetail.self, from: Data(orderJSON(edit).utf8))
    }

    static func refund(id: String, state: String = "Settled", amount: Int) -> [String: Any] {
        ["id": id, "state": state, "amount": amount, "createdAt": "2026-07-17T10:00:00.000Z", "reason": NSNull()]
    }
}

/// Answers requests from a script and keeps what was sent.
actor StubServer {
    indirect enum Reply: Sendable {
        case answer(Int, String)
        case lost
        /// Given only after `release()`.
        case held(Reply)
    }

    struct Sent: Sendable {
        let call: String
        let body: Data
    }

    private(set) var sent: [Sent] = []
    private var replies: [String: [Reply]] = [:]

    /// `call` is "METHOD /path". Each reply is used once, and the last one from then on.
    func on(_ call: String, _ list: Reply...) { replies[call] = list }

    private var released: [CheckedContinuation<Void, Never>] = []

    func release() {
        released.forEach { $0.resume() }
        released = []
    }

    func waitForRequest(_ call: String) async {
        while !sent.contains(where: { $0.call == call }) || released.isEmpty { await Task.yield() }
    }

    func bodies(_ call: String) -> [Data] { sent.filter { $0.call == call }.map(\.body) }

    func reply(to request: URLRequest) async throws -> (Data, URLResponse) {
        guard let url = request.url else { throw URLError(.badURL) }
        let call = "\(request.httpMethod ?? "GET") \(url.path())"
        sent.append(Sent(call: call, body: request.httpBody ?? Data()))
        guard var list = replies[call], let next = list.first else {
            XCTFail("unexpected request \(call)")
            throw URLError(.unsupportedURL)
        }
        if list.count > 1 {
            list.removeFirst()
            replies[call] = list
        }
        var given = next
        if case let .held(later) = next {
            await withCheckedContinuation { released.append($0) }
            given = later
        }
        switch given {
        case .held: throw URLError(.unknown)
        case .lost: throw URLError(.timedOut)
        case let .answer(status, body):
            guard let response = HTTPURLResponse(url: url, statusCode: status, httpVersion: nil, headerFields: nil) else {
                throw URLError(.badServerResponse)
            }
            return (Data(body.utf8), response)
        }
    }

    nonisolated var client: APIClient {
        APIClient(baseURL: URL(string: "https://shop.example")!, token: "token", storeSlug: "shop",
                  transport: { try await self.reply(to: $0) })
    }
}

/// Compares two JSON objects whatever the order of their keys.
func assertSameJSON(_ left: Data, _ right: Data, file: StaticString = #filePath, line: UInt = #line) throws {
    let a = try JSONSerialization.jsonObject(with: left) as? NSDictionary
    let b = try JSONSerialization.jsonObject(with: right) as? NSDictionary
    XCTAssertNotNil(a, file: file, line: line)
    XCTAssertEqual(a, b, file: file, line: line)
}
