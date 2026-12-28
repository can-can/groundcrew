import SwiftUI

@main
struct CheckApp: App {
    var body: some Scene {
        WindowGroup {
            ContentView()
        }
    }
}

struct ContentView: View {
    @State private var taps = 0

    var body: some View {
        VStack(spacing: 24) {
            Text(taps == 0 ? "Not tapped" : "Tapped \(taps)")
                .font(.largeTitle)
                .accessibilityIdentifier("status")
            Button("Tap") {
                taps += 1
            }
            .font(.title)
            .buttonStyle(.borderedProminent)
            .accessibilityIdentifier("tap")
        }
    }
}
