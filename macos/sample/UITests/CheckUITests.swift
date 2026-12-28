import XCTest

final class CheckUITests: XCTestCase {
    @MainActor
    func testTapChangesTheText() {
        continueAfterFailure = false
        let app = XCUIApplication()
        app.launch()

        let status = app.staticTexts["status"]
        XCTAssertTrue(status.waitForExistence(timeout: 60))
        XCTAssertEqual(status.label, "Not tapped")

        let button = app.buttons["tap"]
        XCTAssertTrue(button.waitForExistence(timeout: 10))
        button.tap()

        let changed = expectation(for: NSPredicate(format: "label == %@", "Tapped 1"), evaluatedWith: status)
        wait(for: [changed], timeout: 10)
    }
}
