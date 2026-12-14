import XCTest
@testable import HelloAgent

final class TapCounterTests: XCTestCase {
    func testStartsWithNoTaps() {
        let counter = TapCounter()
        XCTAssertEqual(counter.taps, 0)
        XCTAssertEqual(counter.status, "Built without a Mac")
    }

    func testOneTapIsSingular() {
        var counter = TapCounter()
        counter.tap()
        XCTAssertEqual(counter.status, "Tapped 1 time")
    }

    func testThreeTapsArePlural() {
        var counter = TapCounter()
        for _ in 0..<3 { counter.tap() }
        XCTAssertEqual(counter.status, "Tapped 3 times")
    }
}
