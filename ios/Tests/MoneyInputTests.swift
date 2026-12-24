import XCTest
@testable import SellRightAdmin

final class MoneyInputTests: XCTestCase {
    private let us = Locale(identifier: "en_US")
    private let germany = Locale(identifier: "de_DE")
    private let france = Locale(identifier: "fr_FR")
    private let india = Locale(identifier: "en_IN")

    private func assertCents(_ text: String, _ locale: Locale, _ cents: Int, line: UInt = #line) {
        do {
            XCTAssertEqual(try Money.parse(text, locale: locale), cents, text, line: line)
        } catch {
            XCTFail("\(text) was refused: \(error)", line: line)
        }
    }

    private func assertRefused(_ text: String, _ locale: Locale, _ reason: MoneyInputError, line: UInt = #line) {
        XCTAssertThrowsError(try Money.parse(text, locale: locale), text, line: line) {
            XCTAssertEqual($0 as? MoneyInputError, reason, text, line: line)
        }
    }

    func testPlainAmounts() {
        assertCents("49.99", us, 4999)
        assertCents("12.5", us, 1250)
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
        XCTAssertThrowsError(try Money.parse("10.01", locale: us, limit: 1000)) {
            XCTAssertEqual($0 as? MoneyInputError, .tooLarge)
        }
    }

    func testDigitsOfOtherScripts() {
        assertCents("\u{0661}\u{0662}", us, 1200)
    }

    func testEditorTextReadsBackUnchanged() throws {
        for locale in [us, germany, france, india] {
            for cents in [0, 5, 50, 1299, 129_900, Money.maximum] {
                XCTAssertEqual(try Money.parse(Money.inputText(cents: cents, locale: locale), locale: locale), cents)
            }
        }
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
