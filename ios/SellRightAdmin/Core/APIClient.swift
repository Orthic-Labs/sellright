import Foundation

enum APIError: LocalizedError {
    case invalidURL
    case http(status: Int, error: ServerError)
    case decoding(Error)
    case transport(Error)

    var errorDescription: String? {
        switch self {
        case .invalidURL: return "Invalid server URL"
        case let .http(status, error): return Self.text(status: status, error: error)
        case let .decoding(err): return "Unexpected server response: \(err.localizedDescription)"
        case let .transport(err): return err.localizedDescription
        }
    }

    var status: Int? {
        if case let .http(status, _) = self { return status }
        return nil
    }

    var code: String? {
        if case let .http(_, error) = self { return error.code }
        return nil
    }

    var isUnauthorized: Bool { status == 401 }

    /// The sign-in challenge is spent: only the password starts a new one.
    var endsLoginChallenge: Bool {
        code == ServerError.challengeExpired || code == ServerError.challengeExhausted
    }

    /// The server read the request and refused it. Timeouts, lost connections and server faults prove nothing.
    var isRefusal: Bool {
        guard let status else { return false }
        return (400..<500).contains(status) && ![408, 425, 499].contains(status)
    }

    /// The store turned the request away at the door: signed out, not permitted, or too large. It answers so before any route
    /// does its work, never after.
    var isTurnedAway: Bool {
        guard let status, code != nil else { return false }
        return [401, 403, 413].contains(status)
    }

    /// What a diagnostic record may hold: never the message, which can name a customer.
    var diagnosticLabel: String {
        switch self {
        case .invalidURL: return "invalid_url"
        case let .http(status, error): return "http_\(status) \(error.code ?? "")"
        case .decoding: return "decoding"
        case let .transport(err): return "transport \((err as NSError).code)"
        }
    }

    private static func text(status: Int, error: ServerError) -> String {
        var text: String
        switch error.code {
        case "NOT_AUTHENTICATED":
            text = "Your session has ended. Sign in again."
        case "INTERNAL_ERROR":
            text = "The store's server had a problem. Try again in a moment."
        case "SERVICE_BUSY":
            text = "The store's server is busy. Try again in a moment."
        case "VALIDATION_ERROR":
            text = error.param.map { "The server did not accept the value of \u{201C}\($0)\u{201D}." } ?? "The server did not accept this request."
        default:
            text = error.message.isEmpty ? "Request failed (HTTP \(status))." : error.message.prefix(1).uppercased() + String(error.message.dropFirst())
        }
        if status >= 500, let id = error.requestId { text += " Reference: \(id)" }
        return text
    }
}

/// Thin async client for the SellRight admin REST API (/v1/admin/*).
/// Bearer-token auth (CSRF-exempt on the server), store selection via the
/// x-store-slug header — the same contract the web admin SPA uses.
struct APIClient: Sendable {
    var baseURL: URL
    var token: String?
    var storeSlug: String?
    typealias Transport = @Sendable (URLRequest) async throws -> (Data, URLResponse)
    var transport: Transport? = nil
    /// Captures the originating profile + credential revision, never live UI state.
    var onUnauthorized: (@Sendable () async -> Void)? = nil
    /// The server now wants a second factor before it serves this account again.
    var onEnrollmentRequired: (@Sendable () async -> Void)? = nil

    /// Shared with the tests, so they read payloads exactly as the app does.
    static let decoder: JSONDecoder = {
        let d = JSONDecoder()
        // The API emits Date.toISOString() — fractional seconds — but be
        // lenient and accept plain ISO8601 too.
        // Format styles are Sendable, so the @Sendable decoding closure can hold them.
        let fractional = Date.ISO8601FormatStyle(includingFractionalSeconds: true)
        let plain = Date.ISO8601FormatStyle()
        d.dateDecodingStrategy = .custom { decoder in
            let s = try decoder.singleValueContainer().decode(String.self)
            if let date = (try? fractional.parse(s)) ?? (try? plain.parse(s)) { return date }
            throw DecodingError.dataCorrupted(.init(
                codingPath: decoder.codingPath,
                debugDescription: "Unrecognized date: \(s)"
            ))
        }
        return d
    }()

    private static var urlSession: URLSession {
        #if DEBUG
        if Demo.isOn { return Demo.urlSession }
        #endif
        return .shared
    }

    func get<Out: Decodable>(_ path: String, query: [URLQueryItem] = []) async throws -> Out {
        try await send(path: path, method: "GET", query: query, body: nil as Never?)
    }

    func post<In: Encodable, Out: Decodable>(_ path: String, body: In) async throws -> Out {
        try await send(path: path, method: "POST", query: [], body: body)
    }

    func post<Out: Decodable>(_ path: String) async throws -> Out {
        try await send(path: path, method: "POST", query: [], body: nil as Never?)
    }

    func patch<In: Encodable, Out: Decodable>(_ path: String, body: In) async throws -> Out {
        try await send(path: path, method: "PATCH", query: [], body: body)
    }

    func delete<Out: Decodable>(_ path: String) async throws -> Out {
        try await send(path: path, method: "DELETE", query: [], body: nil as Never?)
    }

    private func send<In: Encodable, Out: Decodable>(
        path: String, method: String, query: [URLQueryItem], body: In?
    ) async throws -> Out {
        guard var components = URLComponents(url: baseURL.appending(path: path), resolvingAgainstBaseURL: false) else {
            throw APIError.invalidURL
        }
        if !query.isEmpty { components.queryItems = query }
        guard let url = components.url else { throw APIError.invalidURL }

        var request = URLRequest(url: url)
        request.httpMethod = method
        // Native authentication is bearer-only; do not share browser/session cookies across profiles.
        request.httpShouldHandleCookies = false
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        if let token { request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization") }
        if let storeSlug { request.setValue(storeSlug, forHTTPHeaderField: "x-store-slug") }
        if let body {
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
            request.httpBody = try JSONEncoder().encode(body)
        }

        let data: Data
        let response: URLResponse
        do {
            if let transport {
                (data, response) = try await transport(request)
            } else {
                (data, response) = try await Self.urlSession.data(for: request)
            }
        } catch {
            throw APIError.transport(error)
        }

        let status = (response as? HTTPURLResponse)?.statusCode ?? 0
        guard (200..<300).contains(status) else {
            // Login/2FA clients have no token, so their 401 never expires a profile.
            if status == 401, token != nil { await onUnauthorized?() }
            let refused = (try? Self.decoder.decode(ServerError.self, from: data)) ?? ServerError(message: "")
            if status == 403, token != nil, refused.code == ServerError.enrollmentRequired { await onEnrollmentRequired?() }
            throw APIError.http(status: status, error: refused)
        }
        do {
            return try Self.decoder.decode(Out.self, from: data)
        } catch {
            throw APIError.decoding(error)
        }
    }
}

/// Empty JSON object for endpoints whose success body we don't consume.
struct EmptyResponse: Decodable {}
