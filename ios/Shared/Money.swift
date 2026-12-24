import Foundation

/// Formats integer-cents amounts (the API's only money representation) into a
/// localized currency string. Never do float math on money — divide only at
/// the display boundary.
enum Money {
    static func format(cents: Int, currency: String) -> String {
        let formatter = NumberFormatter()
        formatter.numberStyle = .currency
        formatter.currencyCode = currency
        let amount = Decimal(cents) / 100
        return formatter.string(from: amount as NSDecimalNumber) ?? "\(currency) \(amount)"
    }

    /// Space-constrained variant for the Dynamic Island compact region, where a
    /// full "$1,299.00" doesn't fit: drops the decimals, and abbreviates past
    /// four figures ("$1.3k").
    static func compact(cents: Int, currency: String) -> String {
        let formatter = NumberFormatter()
        formatter.numberStyle = .currency
        formatter.currencyCode = currency
        formatter.maximumFractionDigits = 0
        let units = Decimal(cents) / 100

        if units >= 1000 {
            formatter.maximumFractionDigits = 1
            let thousands = units / 1000
            let base = formatter.string(from: thousands as NSDecimalNumber) ?? "\(thousands)"
            return "\(base)k"
        }
        return formatter.string(from: units as NSDecimalNumber) ?? "\(currency) \(units)"
    }

    /// The amount with both decimals and its currency code, for a screen that asks for a decision.
    static func exact(cents: Int, currency: String) -> String {
        let formatter = NumberFormatter()
        formatter.numberStyle = .currency
        formatter.currencyCode = currency
        formatter.minimumFractionDigits = 2
        formatter.maximumFractionDigits = 2
        let amount = Decimal(cents) / 100
        let text = formatter.string(from: amount as NSDecimalNumber) ?? "\(amount)"
        return text.contains(currency) ? text : "\(text) \(currency)"
    }

    /// The largest amount the server stores, in cents: its money columns are 32-bit integers.
    static let maximum = 2_147_483_647

    /// Reads a typed or pasted amount as cents, by the number rules of `locale`. The whole text must be one amount:
    /// at most one decimal separator with one or two digits after it, and grouping separators only where the locale
    /// puts them. Nothing is rounded, cut off or guessed.
    static func parse(_ text: String, locale: Locale = .current, limit: Int = maximum) throws -> Int {
        let input = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !input.isEmpty else { throw MoneyInputError.empty }

        let format = NumberFormatter()
        format.locale = locale
        format.numberStyle = .decimal
        let decimal: Character = separator(locale.decimalSeparator) ?? "."
        let grouping = separator(locale.groupingSeparator)

        var groups: [[Int]] = [[]]
        var fraction: [Int]?
        for character in input {
            if let value = digit(character) {
                if fraction == nil {
                    groups[groups.count - 1].append(value)
                } else {
                    fraction?.append(value)
                }
            } else if fraction == nil, canonical(character) == decimal {
                fraction = []
            } else if fraction == nil, let grouping, canonical(character) == grouping {
                groups.append([])
            } else {
                throw MoneyInputError.malformed
            }
        }

        if groups.count > 1 {
            let last = format.groupingSize
            let inner = format.secondaryGroupingSize > 0 ? format.secondaryGroupingSize : last
            let first = groups[0].count
            guard last > 0, first >= 1, first <= inner, groups[groups.count - 1].count == last,
                  groups.dropFirst().dropLast().allSatisfy({ $0.count == inner })
            else { throw MoneyInputError.malformed }
        }
        let whole = groups.flatMap { $0 }
        var cents = fraction ?? []
        // "12." and "." are unfinished; ".50" is not.
        guard fraction == nil ? !whole.isEmpty : !cents.isEmpty else { throw MoneyInputError.malformed }
        guard cents.count <= 2 else { throw MoneyInputError.tooPrecise }
        while cents.count < 2 { cents.append(0) }

        var total = 0
        for value in whole + cents {
            total = total * 10 + value
            // Checked at every digit, so a long number stops here and never overflows.
            guard total <= limit else { throw MoneyInputError.tooLarge }
        }
        return total
    }

    /// An amount as text for an editor. `parse` reads it back unchanged in the same locale.
    static func inputText(cents: Int, locale: Locale = .current) -> String {
        let magnitude = cents.magnitude
        let rest = magnitude % 100
        return "\(cents < 0 ? "-" : "")\(magnitude / 100)\(locale.decimalSeparator ?? ".")\(rest < 10 ? "0" : "")\(rest)"
    }

    /// The value of one decimal digit of any script; the number pad follows the keyboard's language.
    static func digit(_ character: Character) -> Int? {
        let scalars = character.unicodeScalars
        guard scalars.count == 1, let scalar = scalars.first, scalar.properties.numericType == .decimal,
              let value = scalar.properties.numericValue else { return nil }
        return Int(value)
    }

    private static func separator(_ text: String?) -> Character? {
        guard let text, text.count == 1, let character = text.first else { return nil }
        return canonical(character)
    }

    /// Locales group with several kinds of space and apostrophe; a keyboard types only the plain ones.
    private static func canonical(_ character: Character) -> Character {
        switch character {
        case " ", "\u{00A0}", "\u{2009}", "\u{202F}": return " "
        case "'", "\u{2019}": return "'"
        default: return character
        }
    }
}

enum MoneyInputError: Error, Equatable, LocalizedError {
    case empty
    case malformed
    case tooPrecise
    case tooLarge

    var errorDescription: String? {
        switch self {
        case .empty: return "Enter an amount."
        case .malformed: return "Enter one amount, like \(Money.inputText(cents: 4999))."
        case .tooPrecise: return "Use at most two decimal places."
        case .tooLarge: return "This amount is too large."
        }
    }
}
