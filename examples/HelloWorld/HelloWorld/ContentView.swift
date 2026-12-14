import SwiftUI

struct ContentView: View {
    @State private var username = ""
    @State private var password = ""
    @State private var signedInUsername: String?

    var body: some View {
        Text("Hello, World!")
            .font(.largeTitle)
            .padding()
            // The overlay keeps the label centered for existing live tests.
            .overlay(alignment: .bottom) {
                VStack(spacing: 12) {
                    TextField("Username", text: $username)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .accessibilityIdentifier("username")
                    SecureField("Password", text: $password)
                        .accessibilityIdentifier("password")
                    Button("Sign in") {
                        signedInUsername = password.isEmpty ? nil : username
                    }
                    .accessibilityIdentifier("signin")
                    if let signedInUsername {
                        Text("Welcome, \(signedInUsername)")
                            .accessibilityIdentifier("welcome")
                    }
                }
                .textFieldStyle(.roundedBorder)
                .frame(width: 240)
                .alignmentGuide(.bottom) { $0[.top] }
            }
    }
}
