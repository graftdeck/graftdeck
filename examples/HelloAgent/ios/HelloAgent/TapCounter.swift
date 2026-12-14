/// What the screen says about the taps so far.
struct TapCounter {
    private(set) var taps = 0

    mutating func tap() { taps += 1 }

    var status: String {
        taps == 0 ? "Built without a Mac" : "Tapped \(taps) time\(taps == 1 ? "" : "s")"
    }
}
