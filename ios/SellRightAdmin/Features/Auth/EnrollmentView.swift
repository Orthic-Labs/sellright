import SwiftUI

/// Shown when the store requires a second step at sign-in and the account has none. The setup itself is in the web
/// admin; this opens its address without a token, so the browser asks for the password itself.
struct EnrollmentView: View {
    @Environment(\.palette) private var palette
    @Environment(AppSession.self) private var session
    @State private var checking = false

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    Text("Your store requires two-factor authentication, and this account doesn't have it yet. Until it does, the app can't show orders, products or customers.")
                        .fixedSize(horizontal: false, vertical: true)
                    if let email = session.admin?.email {
                        LabeledContent("Account", value: email)
                    }
                }
                Section {
                    if let address = session.webAdminURL {
                        Link(destination: address) {
                            Label("Open the web admin", systemImage: "safari")
                        }
                        .accessibilityHint("Opens \(address.host() ?? "your store") in the browser")
                        .accessibilityIdentifier("enrollment.openWebAdmin")
                    }
                } header: {
                    Text("1. Set it up in the browser")
                } footer: {
                    Text("Sign in there and choose \u{201C}Set up an authenticator app\u{201D}. This app can't sign in with a passkey. If your shop opens instead of the admin, go to the address you use for the admin on a computer.")
                }
                Section {
                    Button {
                        Task { await check() }
                    } label: {
                        if checking { ProgressView() } else { Text("I've set it up") }
                    }
                    .disabled(checking)
                    .accessibilityIdentifier("enrollment.check")
                } header: {
                    Text("2. Come back here")
                } footer: {
                    Text("Finishing the setup can sign this app out. Sign in again with your password and the code from your authenticator app.")
                }
                if let message = session.profileError {
                    Section {
                        Label(message, systemImage: "exclamationmark.circle")
                            .foregroundStyle(palette.danger)
                            .accessibilityIdentifier("enrollment.message")
                    }
                }
                Section {
                    Button("Sign out", role: .destructive) { Task { await session.logout() } }
                        .disabled(checking)
                        .accessibilityIdentifier("enrollment.signOut")
                }
            }
            .navigationTitle("Two-factor setup")
            .navigationBarTitleDisplayMode(.inline)
        }
    }

    private func check() async {
        checking = true
        defer { checking = false }
        await session.recheckEnrollment()
        if let message = session.profileError { announce(message) }
    }
}
