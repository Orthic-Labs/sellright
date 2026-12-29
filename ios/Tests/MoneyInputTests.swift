import XCTest
@testable import SellRightAdmin

final class MoneyInputTests: XCTestCase {
    private let us = Locale(identifier: "en_US")
    private let germany = Locale(identifier: "de_DE")
    private let france = Locale(identifier: "fr_FR")
    private let india = Locale(identifier: "en_IN")

    private func assertCents(_ text: String, _ locale: Locale, _ cents: Int, line: UInt = #line) {
        do {
            XCTAssertEqual(try Money.parse(text, currency: "USD", locale: locale), cents, text, line: line)
        } catch {
            XCTFail("\(text) was refused: \(error)", line: line)
        }
    }

    private func assertRefused(_ text: String, _ locale: Locale, _ reason: MoneyInputError, line: UInt = #line) {
        XCTAssertThrowsError(try Money.parse(text, currency: "USD", locale: locale), text, line: line) {
            XCTAssertEqual($0 as? MoneyInputError, reason, text, line: line)
        }
    }

    func testPlainAmounts() {
        assertCents("49.99", us, 4999)
        assertCents("12.5", us, 1250)
        assertCents("12.50", us, 1250)
        assertCents("12,50", germany, 1250)
        assertCents("12", us, 1200)
        assertCents(".50", us, 50)
        assertCents("0", us, 0)
        assertCents("  7.05 ", us, 705)
        assertCents("49,99", germany, 4999)
        assertCents("49,99", france, 4999)
    }

    func testGroupingFollowsTheLocale() {
        assertCents("1,299.00", us, 129_900)
        assertCents("1,234,567.89", us, 123_456_789)
        assertCents("1.299,00", germany, 129_900)
        assertCents("1 299,00", france, 129_900)
        assertCents("1\u{202F}299,00", france, 129_900)
        assertCents("12,34,567.89", india, 123_456_789)
        for text in ["12,99.00", "1,2,3", ",100", "1,,000", "1299,000.0,0", "1,000,00"] {
            assertRefused(text, us, .malformed)
        }
    }

    func testSeparatorsOfAnotherLocaleAreNotGuessed() {
        assertRefused("1.299,00", us, .malformed)
        assertRefused("12,50", us, .malformed)
        assertRefused("1,299.00", germany, .malformed)
        assertRefused("1,299", germany, .tooPrecise)
        assertRefused("12.50", germany, .malformed)
    }

    func testTheWholeTextMustBeOneAmount() {
        for text in ["12..50", "49.99abc", "abc", "$5", "-5", "+5", "1e3", "12.", ".", "4 9", "1.2.3", "0x10", "½"] {
            assertRefused(text, us, .malformed)
        }
        assertRefused("", us, .empty)
        assertRefused("   ", us, .empty)
    }

    func testNothingIsRounded() {
        assertRefused("3.149", us, .tooPrecise)
        assertRefused("0.001", us, .tooPrecise)
        assertRefused("5.000", us, .tooPrecise)
    }

    func testAmountsBeyondTheServersLimitAreRefused() {
        assertCents("21474836.47", us, Money.maximum)
        assertRefused("21474836.48", us, .tooLarge)
        assertRefused("92233720368547758.08", us, .tooLarge)
        assertRefused(String(repeating: "9", count: 400), us, .tooLarge)
        XCTAssertThrowsError(try Money.parse("10.01", currency: "USD", locale: us, limit: 1000)) {
            XCTAssertEqual($0 as? MoneyInputError, .tooLarge)
        }
    }

    func testDigitsOfOtherScripts() {
        assertCents("\u{0661}\u{0662}", us, 1200)
    }

    func testEditorTextReadsBackUnchanged() throws {
        for locale in [us, germany, france, india] {
            for currency in ["USD", "JPY", "KWD"] {
                for cents in [0, 5, 50, 1299, 129_900, Money.maximum] {
                    let text = Money.inputText(cents: cents, currency: currency, locale: locale)
                    XCTAssertEqual(try Money.parse(text, currency: currency, locale: locale), cents, text)
                }
            }
        }
    }

    /// A refund typed as 10 yen must not become 1,000 yen.
    func testCurrenciesWithoutCentsAndWithThreePlaces() throws {
        XCTAssertEqual(try Money.parse("10", currency: "JPY", locale: us), 10)
        XCTAssertEqual(try Money.parse("1,000", currency: "JPY", locale: us), 1000)
        XCTAssertThrowsError(try Money.parse("10.5", currency: "JPY", locale: us)) { XCTAssertEqual($0 as? MoneyInputError, .tooPrecise) }
        XCTAssertEqual(try Money.parse("1.5", currency: "KWD", locale: us), 1500)
        XCTAssertEqual(Money.inputText(cents: 1000, currency: "JPY", locale: us), "1000")
        XCTAssertEqual(Money.inputText(cents: 5, currency: "KWD", locale: us), "0.005")
        XCTAssertFalse(Money.exact(cents: 1000, currency: "JPY").contains("10.00"))
        XCTAssertTrue(Money.format(cents: 1000, currency: "JPY").filter(\.isNumber) == "1000")
        for text in [Money.exact(cents: 1505, currency: "KWD"), Money.format(cents: 1505, currency: "KWD")] {
            XCTAssertTrue(text.contains("1.505") || text.contains("1,505"), text)
        }
        let fils = Money.exact(cents: 5, currency: "KWD")
        XCTAssertTrue(fils.contains("0.005") || fils.contains("0,005"), fils)
        XCTAssertTrue(Money.exact(cents: 1000, currency: "USD").filter(\.isNumber) == "1000")
    }

    func testStockCounts() {
        XCTAssertEqual(StockInput.parse("0"), 0)
        XCTAssertEqual(StockInput.parse(" 12 "), 12)
        XCTAssertEqual(StockInput.parse("2147483647"), 2_147_483_647)
        for text in ["", "-1", "1.5", "1,000", "12a", "2147483648", String(repeating: "9", count: 60)] {
            XCTAssertNil(StockInput.parse(text), text)
        }
    }
}
