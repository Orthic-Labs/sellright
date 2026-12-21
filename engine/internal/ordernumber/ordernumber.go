// Package ordernumber hands out sequential, store-configurable order codes.
//
// One row per store holds the format and the next number. The code is taken inside the transaction that inserts the
// order, whose lock on that row makes parallel orders distinct and consecutive. A rolled-back order returns its number.
// Existing codes are never rewritten: a taken candidate moves the counter past the highest matching code, and the unique
// (store_id, code) constraint is the final guard.
package ordernumber

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	DefaultNextNumber = 1001
	MaxNumber         = 999_999_999_999
	MaxMinDigits      = 12
	MaxAffixLength    = 16
)

type Format struct {
	Prefix, Suffix string
	MinDigits      int
}

type Numbering struct {
	Format
	NextNumber int64
}

// Default is the numbering of a store that has not configured one.
func Default() Numbering { return Numbering{NextNumber: DefaultNextNumber} }

// Code is prefix, zero-padded number, suffix. A number wider than the padding is never cut.
func (f Format) Code(n int64) string {
	s := strconv.FormatInt(n, 10)
	return f.Prefix + strings.Repeat("0", max(0, f.MinDigits-len(s))) + s + f.Suffix
}

// Pattern is an anchored Postgres pattern capturing the number of a code in this format. It matches any digit count, so
// a padded and an unpadded form of one number both count as taken.
func (f Format) Pattern() string { return "^" + escape(f.Prefix) + "([0-9]+)" + escape(f.Suffix) + "$" }

func escape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Parse returns the number inside code when it matches the format and is a safe integer.
func (f Format) Parse(code string) (int64, bool) {
	rest, ok := strings.CutPrefix(code, f.Prefix)
	if !ok {
		return 0, false
	}
	digits, ok := strings.CutSuffix(rest, f.Suffix)
	if !ok || digits == "" || strings.Trim(digits, "0123456789") != "" {
		return 0, false
	}
	v, ok := jsnum.Number(digits)
	if !ok {
		return 0, false
	}
	return jsnum.SafeInteger(v)
}

// Validate returns what is wrong with a proposed configuration, or "". The numbers are as they arrived on the wire, so
// a fraction is refused, not cut. A prefix may not end and a suffix may not start with a digit: the number inside a code
// would be ambiguous.
func Validate(prefix, suffix string, minDigits, nextNumber float64) string {
	for _, a := range [...]struct{ name, value string }{{"prefix", prefix}, {"suffix", suffix}} {
		if jsnum.Len(a.value) > MaxAffixLength {
			return fmt.Sprintf("%s must be at most %d characters", a.name, MaxAffixLength)
		}
		for _, r := range a.value {
			if r >= 0x80 || !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || isDigit(byte(r)) || strings.ContainsRune("#_./-", r)) {
				return a.name + " may contain only letters, digits and # _ . / -"
			}
		}
	}
	if prefix != "" && isDigit(prefix[len(prefix)-1]) {
		return "prefix must not end with a digit"
	}
	if suffix != "" && isDigit(suffix[0]) {
		return "suffix must not start with a digit"
	}
	if n, ok := jsnum.SafeInteger(minDigits); !ok || n < 0 || n > MaxMinDigits {
		return fmt.Sprintf("minimum digits must be between 0 and %d", MaxMinDigits)
	}
	if n, ok := jsnum.SafeInteger(nextNumber); !ok || n < 1 || n > MaxNumber {
		return fmt.Sprintf("next number must be between 1 and %d", MaxNumber)
	}
	return ""
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// Candidates lists the codes a typed reference may stand for, exact match first: as typed and upper-cased, each with and
// without a leading '#'. Only for lookups that also prove ownership.
func Candidates(input string) []string {
	typed := jsnum.Trim(input)
	var out []string
	seen := map[string]bool{"": true, "#": true}
	for _, base := range [...]string{typed, upper(typed)} {
		bare := strings.TrimLeft(base, "#")
		for _, v := range [...]string{base, bare, "#" + bare} {
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	return out
}

// upper is String.prototype.toUpperCase.
func upper(s string) string { return cases.Upper(language.Und).String(s) }

const readSQL = "SELECT prefix, suffix, min_digits, next_number FROM order_number_sequence WHERE store_id = $1"

// Read returns the store's configuration, or the default when it has none.
func Read(ctx context.Context, tx *tenancy.Tx) (Numbering, error) { return read(ctx, tx, readSQL) }

// ReadForUpdate is Read that locks the row until the transaction ends.
func ReadForUpdate(ctx context.Context, tx *tenancy.Tx) (Numbering, error) {
	return read(ctx, tx, readSQL+" FOR UPDATE")
}

func read(ctx context.Context, tx *tenancy.Tx, sql string) (Numbering, error) {
	var n Numbering
	err := tx.QueryRow(ctx, sql, tx.StoreID()).Scan(&n.Prefix, &n.Suffix, &n.MinDigits, &n.NextNumber)
	if tenancy.NoRows(err) {
		return Default(), nil
	}
	return n, err
}

// Existing is an order code already in use. Number is a float because an imported code can hold any count of digits.
type Existing struct {
	Code   string
	Number float64
}

// HighestMatching returns the store's highest code in this format, or nil. Trashed orders count: they still own a code.
func HighestMatching(ctx context.Context, tx *tenancy.Tx, f Format) (*Existing, error) {
	var e Existing
	var number string
	err := tx.QueryRow(ctx, `SELECT code, n::text FROM (SELECT code, substring(code from $2::text)::numeric AS n FROM "order"
		WHERE store_id = $1 AND code ~ $2::text ORDER BY n DESC, code LIMIT 1) highest`, tx.StoreID(), f.Pattern()).Scan(&e.Code, &number)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	e.Number, _ = jsnum.Number(number)
	return &e, nil
}

// BumpPastExisting moves the counter past the highest existing code of the store's format, never backwards, and returns
// the resulting configuration. Used after an import and when a candidate is taken.
func BumpPastExisting(ctx context.Context, tx *tenancy.Tx) (Numbering, error) {
	if _, err := tx.Exec(ctx, `INSERT INTO order_number_sequence (store_id, next_number) VALUES ($1, $2)
		ON CONFLICT (store_id) DO NOTHING`, tx.StoreID(), DefaultNextNumber); err != nil {
		return Numbering{}, err
	}
	current, err := ReadForUpdate(ctx, tx)
	if err != nil {
		return Numbering{}, err
	}
	highest, err := HighestMatching(ctx, tx, current.Format)
	if err != nil || highest == nil || highest.Number < float64(current.NextNumber) {
		return current, err
	}
	if highest.Number >= MaxNumber {
		return Numbering{}, fmt.Errorf("order number space exhausted for format %s (highest %s)", current.Code(0), highest.Code)
	}
	current.NextNumber = int64(highest.Number) + 1
	_, err = tx.Exec(ctx, "UPDATE order_number_sequence SET next_number = $2, updated_at = now() WHERE store_id = $1", tx.StoreID(), current.NextNumber)
	return current, err
}

// Next takes the next number and returns its code. It must run in the transaction that inserts the order: the counter
// row stays locked until that transaction ends.
func Next(ctx context.Context, tx *tenancy.Tx) (string, error) {
	for range 3 {
		var n Numbering
		if err := tx.QueryRow(ctx, `INSERT INTO order_number_sequence AS q (store_id, next_number) VALUES ($1, $2)
			ON CONFLICT (store_id) DO UPDATE SET next_number = q.next_number + 1, updated_at = now()
			RETURNING q.prefix, q.suffix, q.min_digits, q.next_number - 1 AS next_number`,
			tx.StoreID(), DefaultNextNumber+1).Scan(&n.Prefix, &n.Suffix, &n.MinDigits, &n.NextNumber); err != nil {
			return "", err
		}
		if n.NextNumber > MaxNumber {
			return "", errors.New("order number space exhausted; change the order number format")
		}
		code := n.Code(n.NextNumber)
		var one int
		err := tx.QueryRow(ctx, `SELECT 1 FROM "order" WHERE store_id = $1 AND code = $2 LIMIT 1`, tx.StoreID(), code).Scan(&one)
		if tenancy.NoRows(err) {
			return code, nil
		}
		if err != nil {
			return "", err
		}
		if _, err := BumpPastExisting(ctx, tx); err != nil {
			return "", err
		}
	}
	return "", errors.New("could not allocate a free order code")
}

// With allocates a code and runs insert, the order insert and everything that must commit with it, in a savepoint. When
// the unique (store_id, code) constraint refuses the code because another writer committed it, the insert runs again
// with the next one, so it must not keep state between runs.
func With(ctx context.Context, tx *tenancy.Tx, insert func(ctx context.Context, sp *tenancy.Tx, code string) error) (string, error) {
	for attempt := 0; ; attempt++ {
		code, err := Next(ctx, tx)
		if err != nil {
			return "", err
		}
		err = locks.Savepoint(ctx, tx, func(ctx context.Context, sp *tenancy.Tx) error { return insert(ctx, sp, code) })
		if err == nil {
			return code, nil
		}
		if attempt >= 2 || !codeConflict(err) {
			return "", err
		}
	}
}

// codeConflict reports the unique (store_id, code) violation. The server message is the only place the constraint name
// is visible outside package tenancy; the quoted identifier is the same in every server language.
func codeConflict(err error) bool {
	return tenancy.SQLState(err) == "23505" && strings.Contains(tenancy.PgMessage(err), `"order_store_code"`)
}
