import LocalAuthentication
import SwiftUI

struct ContentView: View {
    @State private var counter = TapCounter()
    @State private var lock = "Locked"

    var body: some View {
        VStack(spacing: 28) {
            Image(systemName: counter.taps == 0 ? "hand.tap.fill" : "checkmark.seal.fill")
                .font(.system(size: 84))
                .foregroundStyle(counter.taps == 0 ? Color.blue : Color.green)
            Text("Hello, agent")
                .font(.largeTitle.bold())
            Text(counter.status)
                .font(.title2)
                .foregroundStyle(counter.taps == 0 ? Color.secondary : Color.green)
                .accessibilityIdentifier("status")
            Button("Tap me") {
                counter.tap()
                print("HelloAgent: tapped \(counter.taps) time(s)")
            }
            .font(.title2.bold())
            .buttonStyle(.borderedProminent)
            .controlSize(.large)
            .accessibilityIdentifier("tap")
            Button("Unlock") { unlock() }
                .buttonStyle(.bordered)
                .accessibilityIdentifier("unlock")
            Text(lock)
                .accessibilityIdentifier("lock")
        }
        .padding(32)
    }

    private func unlock() {
        let context = LAContext()
        var error: NSError?
        guard context.canEvaluatePolicy(.deviceOwnerAuthenticationWithBiometrics, error: &error) else {
            lock = "No biometrics (\(error?.code ?? 0))"
            return
        }
        context.evaluatePolicy(.deviceOwnerAuthenticationWithBiometrics, localizedReason: "Unlock the demo") { ok, err in
            // A failure names its domain and description too: a test log then says why, not only a code.
            let e = err as NSError?
            Task { @MainActor in
                lock = ok ? "Unlocked" : "Failed (\(e?.code ?? 0)) \(e?.domain ?? ""): \(e?.localizedDescription ?? "")"
            }
        }
    }
}
