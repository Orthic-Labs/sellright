import XCTest
@testable import SellRightAdmin

@MainActor
private final class TestCredentials: SessionCredentialStore {
    var values: [String: String] = [:]
    func read(_ key: String) throws -> String? { values[key] }
    func write(_ value: String, for key: String) throws { values[key] = value }
    func remove(_ key: String) throws { values.removeValue(forKey: key) }
}

@MainActor
private final class TestPush: SessionPushManaging {
    var identity: String?
    func setSession(identity: String?, client: APIClient?) { self.identity = identity }
    func revoke(client: APIClient) async {}
    func retireLegacySession(client: APIClient) throws {}
}

@MainActor
final class EnrollmentTests: XCTestCase {
    private let me = "GET /v1/admin/me"
    private let dashboard = "GET /v1/admin/dashboard"
    private let required = #"{"error":{"code":"TOTP_ENROLLMENT_REQUIRED","message":"set up a second factor","param":null,"requestId":"r"}}"#

    private func identity(_ enrollmentRequired: Bool) -> String {
        #"{"email":"owner@example.com","totpEnrollmentRequired":\#(enrollmentRequired),"stores":[{"storeId":"store-one","slug":"one","name":"One","currency":"USD","role":"owner","permissions":null}]}"#
    }

    private func signIn(_ server: StubServer, push: TestPush, enrollmentRequired: Bool) async throws -> AppSession {
        let account = #""stores":[{"storeId":"store-one","slug":"one","name":"One","currency":"USD","role":"owner"}]"#
        await server.on("POST /v1/admin/login", .answer(200,
            #"{"token":"secret-token","totpEnrollmentRequired":\#(enrollmentRequired),"admin":{"email":"Owner@example.com"},\#(account)}"#))
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "SellRight.EnrollmentTests.\(UUID().uuidString)"))
        let session = AppSession(defaults: defaults, credentials: TestCredentials(),
                                 transport: { try await server.reply(to: $0) }, push: push)
        _ = try await session.login(serverAddress: "https://admin.shop.example/admin/orders", email: "owner@example.com", password: "password")
        return session
    }

    func testSignInWithoutASecondFactorLeadsToTheSetup() async throws {
        let server = StubServer(), push = TestPush()
        let session = try await signIn(server, push: push, enrollmentRequired: true)
        XCTAssertEqual(session.phase, .needsEnrollment)
        XCTAssertNil(push.identity, "notifications wait for a usable session")

        await server.on(me, .answer(200, identity(true)), .answer(200, identity(false)))
        await session.recheckEnrollment()
        XCTAssertEqual(session.phase, .needsEnrollment)
        XCTAssertNotNil(session.profileError)
        await session.recheckEnrollment()
        XCTAssertEqual(session.phase, .loggedIn)
        XCTAssertNil(session.profileError)
        XCTAssertNotNil(push.identity)
    }

    func testWebAddressCarriesNothingButTheOrigin() async throws {
        let session = try await signIn(StubServer(), push: TestPush(), enrollmentRequired: true)
        XCTAssertEqual(session.webAdminURL?.absoluteString, "https://admin.shop.example")
    }

    func testSessionEndedByTheSetupAsksForANewSignIn() async throws {
        let server = StubServer()
        let session = try await signIn(server, push: TestPush(), enrollmentRequired: true)
        await server.on(me, .answer(401, #"{"error":{"code":"NOT_AUTHENTICATED","message":"not authenticated","param":null,"requestId":"r"}}"#))
        await session.recheckEnrollment()
        XCTAssertEqual(session.phase, .loggedOut)
        XCTAssertEqual(session.profileError, "Sign in again with your new second step.")
    }

    func testRequirementAddedLaterIsNoticedOnAnyRequest() async throws {
        let server = StubServer(), push = TestPush()
        let session = try await signIn(server, push: push, enrollmentRequired: false)
        XCTAssertEqual(session.phase, .loggedIn)
        await server.on(dashboard, .answer(403, required))
        do {
            let _: Dashboard = try await session.api.get("/v1/admin/dashboard")
            XCTFail("the request was refused")
        } catch {
            XCTAssertEqual((error as? APIError)?.code, ServerError.enrollmentRequired)
        }
        XCTAssertEqual(session.phase, .needsEnrollment)
        XCTAssertNil(push.identity)
    }

    func testRefundsAreScopedToServerAccountAndStore() async throws {
        let session = try await signIn(StubServer(), push: TestPush(), enrollmentRequired: false)
        XCTAssertEqual(session.refundScope(orderCode: "1001"),
                       RefundScope(server: "https://admin.shop.example", account: "owner@example.com", storeID: "store-one", orderCode: "1001"))
        XCTAssertTrue(session.canRefund)
    }
}
