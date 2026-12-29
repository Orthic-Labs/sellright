import XCTest

/// Rendered checks against Debug-only demo fixtures: no network or notification prompt.
/// Screenshots remain in the result bundle even when tests pass.
@MainActor
final class SellRightScreensJourney: XCTestCase {
    private var app: XCUIApplication!

    func testLaunchSmoke() {
        launch()
        wait(tab("Home"))
        wait(app.navigationBars["Example Store"])
        wait(text("EX-1042"))
        shot("01-launch")
    }

    /// Dashboard & orders use generic fixtures; catalog tabs expose their unavailable states.
    func testAdminJourney() {
        launch()

        wait(tab("Home"))
        wait(app.navigationBars["Example Store"])
        wait(text("EX-1042"))
        shot("02-home")

        app.selectAdminTab("Orders")
        wait(app.navigationBars["Orders"])
        wait(text("EX-1041"))
        shot("03-orders")

        app.selectAdminTab("Products")
        wait(app.navigationBars["Products"])
        wait(text("Couldn't load products"))
        shot("04-products-unavailable")

        app.selectAdminTab("Customers")
        wait(app.navigationBars["Customers"])
        wait(text("Couldn't load customers"))
        shot("05-customers-unavailable")

        app.selectAdminTab("Settings")
        wait(app.navigationBars["Settings"])
        wait(text("Signed in as, owner@example.com"))
        wait(text("Server, demo.sellright.invalid"))
        shot("06-settings")
    }

    private func launch() {
        continueAfterFailure = false
        app = XCUIApplication()
        app.launchArguments = [
            "-SellRightDemo",
            "-serverURL", "",
            "-storeProfiles.v1", "",
            "-activeStoreProfile.v1", "",
            "-pushRegistrations.v1", "",
        ]
        app.launch()
    }

    private func tab(_ name: String) -> XCUIElement {
        app.buttons[name].firstMatch
    }

    private func text(_ label: String) -> XCUIElement {
        app.staticTexts[label].firstMatch
    }

    @discardableResult
    private func wait(_ element: XCUIElement, timeout: TimeInterval = 10,
                      file: StaticString = #filePath, line: UInt = #line) -> XCUIElement {
        XCTAssertTrue(element.waitForExistence(timeout: timeout), "Not found: \(element)", file: file, line: line)
        return element
    }

    private func shot(_ name: String) {
        let attachment = XCTAttachment(screenshot: app.screenshot())
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
    }
}

// The iPad tab strip exposes clipped items to accessibility even when the
// next-page arrow covers them. Use the sidebar for those destinations.
@MainActor
extension XCUIApplication {
    func selectAdminTab(_ name: String) {
        let app = self
        let tabButton = app.tabBars.buttons.matching(NSPredicate(format: "label == %@", name)).firstMatch
        let symbolIdentifiers = [
            "Home": "house",
            "Orders": "shippingbox",
            "Products": "tag",
            "Customers": "person.2",
            "Settings": "gearshape",
        ]
        let topButton = app.buttons.matching(NSPredicate(
            format: "label == %@ AND identifier == %@", name, symbolIdentifiers[name] ?? ""
        )).firstMatch
        let sidebarCell = app.collectionViews.cells.matching(NSPredicate(format: "label == %@", name)).firstMatch
        let control: XCUIElement
        if tabButton.waitForExistence(timeout: 2), tabButton.isHittable {
            control = tabButton
        } else {
            let hasTopButton = topButton.waitForExistence(timeout: 2)
            let nextPage = app.buttons["Next Page"]
            let clippedByOverflow = hasTopButton && nextPage.exists && topButton.frame.intersects(nextPage.frame)
            if hasTopButton && topButton.isHittable && !clippedByOverflow {
                control = topButton
            } else if sidebarCell.waitForExistence(timeout: 1), sidebarCell.isHittable {
                control = sidebarCell
            } else {
                let sidebarToggle = app.buttons.matching(NSPredicate(format: "identifier == %@", "ToggleSideBar")).firstMatch
                XCTAssertTrue(sidebarToggle.waitForExistence(timeout: 10))
                XCTAssertTrue(sidebarToggle.isHittable, "Sidebar toggle is not hittable.")
                sidebarToggle.tap()
                XCTAssertTrue(sidebarCell.waitForExistence(timeout: 10))
                control = sidebarCell
            }
        }
        let hittable = XCTNSPredicateExpectation(predicate: NSPredicate(format: "hittable == true"), object: control)
        XCTAssertEqual(
            XCTWaiter.wait(for: [hittable], timeout: 5),
            .completed,
            "Tab or sidebar item is not hittable; inspect UI obstruction before selecting \(name)."
        )
        let fromSidebar = control.elementType == .cell
        control.tap()

        // iPad dismisses its transient sidebar on selection. Verify the
        // destination after dismissal, when the cell no longer exists.
        if fromSidebar {
            XCTAssertTrue(app.navigationBars[name].waitForExistence(timeout: 5), "Did not open \(name)")
            return
        }
        let selected = XCTNSPredicateExpectation(predicate: NSPredicate(format: "selected == true"), object: control)
        XCTAssertEqual(XCTWaiter.wait(for: [selected], timeout: 5), .completed, "Tab did not become selected: \(name)")
    }
}
