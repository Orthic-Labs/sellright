import XCTest
@testable import SellRightAdmin

final class ServerErrorTests: XCTestCase {
    private func decode(_ json: String) throws -> ServerError {
        try APIClient.decoder.decode(ServerError.self, from: Data(json.utf8))
    }

    private func failure(_ status: Int, _ json: String) async throws -> APIError {
        let server = StubServer()
        await server.on("GET /v1/admin/me", .answer(status, json))
        do {
            let _: MeResponse = try await server.client.get("/v1/admin/me")
        } catch {
            return try XCTUnwrap(error as? APIError)
        }
        XCTFail("the request was answered")
        throw URLError(.badServerResponse)
    }

    func testEnvelope() throws {
        let full = try decode(#"{"error":{"code":"VALIDATION_ERROR","message":"invalid request","param":"idempotencyKey","requestId":"req-1"}}"#)
        XCTAssertEqual(full, ServerError(code: "VALIDATION_ERROR", message: "invalid request", param: "idempotencyKey", requestId: "req-1"))
        let short = try decode(#"{"error":{"code":"NOT_FOUND","message":"Order not found","param":null}}"#)
        XCTAssertNil(short.param)
        XCTAssertNil(short.requestId)
    }

    func testOlderServersSendText() throws {
        XCTAssertEqual(try decode(#"{"error":"Invalid credentials"}"#), ServerError(message: "Invalid credentials"))
        XCTAssertThrowsError(try decode(#"{"ok":false}"#))
    }

    func testClientKeepsStatusAndCode() async throws {
        let conflict = try await failure(409, #"{"error":{"code":"CONFLICT","message":"stock changed","param":null,"requestId":"r"}}"#)
        XCTAssertEqual(conflict.status, 409)
        XCTAssertEqual(conflict.code, "CONFLICT")
        XCTAssertEqual(conflict.errorDescription, "Stock changed")
        XCTAssertTrue(conflict.isRefusal)
        let page = try await failure(502, "<html>bad gateway</html>")
        XCTAssertEqual(page.status, 502)
        XCTAssertNil(page.code)
        XCTAssertFalse(page.isRefusal)
        XCTAssertEqual(page.errorDescription, "Request failed (HTTP 502).")
    }

    func testChallengeEndsByCodeNotByText() {
        func ends(_ code: String?, _ message: String) -> Bool {
            APIError.http(status: 401, error: ServerError(code: code, message: message)).endsLoginChallenge
        }
        XCTAssertTrue(ends("LOGIN_CHALLENGE_EXPIRED", "abgelaufen"))
        XCTAssertTrue(ends("LOGIN_CHALLENGE_EXHAUSTED", ""))
        XCTAssertFalse(ends("INVALID_CODE", "enter your password again"))
        XCTAssertFalse(ends(nil, "enter your password again"))
    }

    func testDiagnosticLabelLeavesTheMessageOut() {
        let error = APIError.http(status: 409, error: ServerError(code: "CONFLICT", message: "buyer@example.com already refunded"))
        XCTAssertEqual(Diagnostics.label(error), "http_409 CONFLICT")
        XCTAssertFalse(Diagnostics.label(APIError.transport(URLError(.timedOut))).contains("@"))
    }
}
