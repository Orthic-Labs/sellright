package fulfilment

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
)

// Reading a tracking file and judging each row. Pure: the preview and the import use the same verdict, so they cannot
// disagree about which rows ship.

// TrackingRow is one row of a file, or what the warehouse says about one order.
type TrackingRow struct {
	Code, Tracking string
	Carrier        *string
}

// Verdict is what happens to a row.
type Verdict string

const (
	ready           Verdict = "ready"           // ships what is left on the order
	updateTracking  Verdict = "update_tracking" // everything shipped already: the number is corrected
	unknownOrder    Verdict = "unknown_order"
	missingTracking Verdict = "missing_tracking"
	missingCode     Verdict = "missing_code"
	alreadyShipped  Verdict = "already_shipped" // with this very number
	nothingToShip   Verdict = "nothing_to_ship"
	notShippable    Verdict = "not_shippable"
	duplicateInFile Verdict = "duplicate_in_file"
	interrupted     Verdict = "interrupted" // an earlier batch failed
)

func (v Verdict) importable() bool { return v == ready || v == updateTracking }

var space = regexp.MustCompile(`[` + jsval.SpaceClass + `]+`)

// normalCode compares order codes in upper case and drops the '#' that copying from an admin page brings.
func normalCode(v string) string {
	return jsval.Upper(jsnum.Trim(strings.TrimPrefix(jsnum.Trim(v), "#")))
}

func normalTracking(v string) string { return space.ReplaceAllString(v, "") }

var (
	upsShape   = regexp.MustCompile(`^1Z[0-9A-Z]{16}$`)
	uspsShape  = regexp.MustCompile(`^9[24]\d{18,20}$|^(94|93|92|95|420)\d{20,}$|^[A-Z]{2}\d{9}US$`) // before FedEx, whose 20 to 22 digits it overlaps
	fedexShape = regexp.MustCompile(`^\d{12}$|^\d{15}$|^\d{20,22}$`)
)

// carrierOf is the carrier a number's shape belongs to, or "".
func carrierOf(tracking string) string {
	switch x := jsval.Upper(normalTracking(tracking)); {
	case upsShape.MatchString(x):
		return "UPS"
	case uspsShape.MatchString(x):
		return "USPS"
	case fedexShape.MatchString(x):
		return "FedEx"
	}
	return ""
}

func resolveCarrier(tracking string, given *string) (carrier *string, source string) {
	if given != nil {
		if s := jsnum.Trim(*given); s != "" {
			return &s, "given"
		}
	}
	if s := carrierOf(tracking); s != "" {
		return &s, "detected"
	}
	return nil, "unknown"
}

func editDistance(a, b []uint16) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range a {
		last := row[0]
		row[0] = i + 1
		for j := range b {
			change := last
			if a[i] != b[j] {
				change++
			}
			last = row[j+1]
			row[j+1] = min(row[j+1]+1, row[j]+1, change)
		}
	}
	return row[len(b)]
}

// suggestCode is the closest known code within two edits, one for a short code; "" = none. The first of equals wins.
func suggestCode(code string, known []string) string {
	target := utf16.Encode([]rune(normalCode(code)))
	if len(target) == 0 {
		return ""
	}
	limit, best := 2, ""
	if len(target) <= 5 {
		limit = 1
	}
	for _, c := range known {
		if d := editDistance(target, utf16.Encode([]rune(jsval.Upper(c)))); d > 0 && d <= limit {
			best, limit = c, d-1
		}
	}
	return best
}

// Item is what a row would ship.
type Item struct {
	SKU      string `json:"sku"`
	Name     string `json:"name"`
	Quantity int64  `json:"quantity"`
}

type past struct {
	id, state string
	tracking  *string
}

// judge gives the verdict on a row whose order was found. shipments are not cancelled ones, newest first.
func judge(tracking string, state orderstate.State, trashed bool, left []Item, shipments []past) (Verdict, string, []Item) {
	none := []Item{}
	if trashed {
		return notShippable, "order is in the trash", none
	}
	if state == orderstate.PendingPayment {
		return notShippable, "not paid yet", none
	}
	if !state.InPaidLifecycle() {
		return notShippable, "not shippable (" + string(state) + ")", none
	}
	if slices.ContainsFunc(shipments, func(p past) bool {
		return p.state != pending && jsval.Upper(normalTracking(text(p.tracking))) == jsval.Upper(normalTracking(tracking))
	}) {
		return alreadyShipped, "this tracking number is already on the order", none
	}
	if len(left) > 0 {
		return ready, "ships remaining items", left
	}
	if len(shipments) > 0 {
		switch last := shipments[0]; last.state {
		case pending:
			return ready, "marks the pending shipment as shipped", none
		case shipped:
			number := "(none)"
			if last.tracking != nil {
				number = *last.tracking
			}
			return updateTracking, "replaces tracking " + number, none
		case delivered:
			return nothingToShip, "already delivered", none
		}
	}
	return nothingToShip, "nothing left to ship", none
}

func text(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// fileInfo says how a file was read, so that staff can see which columns were used and which rows were left out.
type fileInfo struct {
	TitleSkipped bool     `json:"titleSkipped"` // the first line named no known column: the warehouse's export starts with a title
	Header       []string `json:"header"`       // null: no header, the columns are read by position
	Columns      struct {
		Order    string  `json:"order"`
		Tracking string  `json:"tracking"`
		Carrier  *string `json:"carrier"`
	} `json:"columns"`
	Skipped struct {
		Blank     int `json:"blank"`
		Amazon    int `json:"amazon"`
		Duplicate int `json:"duplicate"`
	} `json:"skipped"`
	SkippedRows []skippedRow `json:"skippedRows"` // the first 200
}

type skippedRow struct {
	Line     int    `json:"line"`
	Code     string `json:"code"`
	Tracking string `json:"tracking"`
	Reason   string `json:"reason"`
}

// The column names of the previous admin's importer, in order of preference, and this one's own.
func orderHeaders() []string {
	return []string{"order code", "orderid", "order_code", "order", "code", "order number", "order_number", "order id", "order_id"}
}
func trackingHeaders() []string {
	return []string{"shpack_trackingid", "tracking code", "tracking", "tracking_code", "tracking number", "tracking_number"}
}
func carrierHeaders() []string { return []string{"carrier", "provider"} }

var amazonOrder = regexp.MustCompile(`^\d{3}-\d{7}-\d{7}$`)

func delimiter(text string) rune {
	var sample []string
	for l := range strings.SplitSeq(text, "\n") {
		if jsnum.Trim(l) != "" {
			if sample = append(sample, l); len(sample) == 3 {
				break
			}
		}
	}
	s := strings.Join(sample, "\n")
	switch {
	case strings.Contains(s, "\t"):
		return '\t'
	case strings.Contains(s, ";") && !strings.Contains(s, ","):
		return ';'
	}
	return ','
}

// csvRecords reads quoted fields, which may hold the separator, doubled quotes and line breaks. encoding/csv refuses the
// stray quotes real files have.
func csvRecords(text string) (out [][]string) {
	separator := delimiter(text)
	var row []string
	var cell strings.Builder
	quoted := false
	field := func() { row = append(row, jsnum.Trim(cell.String())); cell.Reset() }
	line := func() {
		field()
		if slices.ContainsFunc(row, func(c string) bool { return c != "" }) {
			out = append(out, row)
		}
		row = nil
	}
	in := []rune(text)
	for i := 0; i < len(in); i++ {
		c := in[i]
		next := i+1 < len(in)
		switch {
		case quoted && c == '"' && next && in[i+1] == '"':
			cell.WriteRune('"')
			i++
		case quoted && c == '"':
			quoted = false
		case quoted:
			cell.WriteRune(c)
		case c == '"':
			quoted = true
		case c == separator:
			field()
		case c == '\n', c == '\r':
			if c == '\r' && next && in[i+1] == '\n' {
				i++
			}
			line()
		default:
			cell.WriteRune(c)
		}
	}
	line()
	return out
}

func column(header, names []string) int {
	for _, n := range names {
		if i := slices.IndexFunc(header, func(h string) bool { return jsnum.Lower(h) == n }); i >= 0 {
			return i
		}
	}
	return -1
}

// parseTrackingFile accepts the warehouse's "Product Shipment Datasheet" as it is, a file with this importer's simple
// headers, or order, tracking, carrier by position. Rows without an order or a number, orders of the Amazon shop and
// repeats of the same pair are left out and reported.
func parseTrackingFile(file string) ([]TrackingRow, fileInfo) {
	records := csvRecords(strings.TrimPrefix(file, "\uFEFF"))
	isHeader := func(i int) bool {
		return i < len(records) && (column(records[i], orderHeaders()) >= 0 || column(records[i], trackingHeaders()) >= 0 || column(records[i], carrierHeaders()) >= 0)
	}
	info := fileInfo{SkippedRows: []skippedRow{}}
	code, number, carrier, first := 0, 1, 2, 1
	info.Columns.Order, info.Columns.Tracking = "column 1", "column 2"
	third := "column 3"
	info.Columns.Carrier = &third
	at := -1
	if isHeader(0) {
		at = 0
	} else if isHeader(1) {
		at, info.TitleSkipped = 1, true
	}
	if at >= 0 {
		h := records[at]
		info.Header, records, first = h, records[at+1:], at+2
		code, number, carrier = column(h, orderHeaders()), column(h, trackingHeaders()), column(h, carrierHeaders())
		info.Columns.Order, info.Columns.Tracking, info.Columns.Carrier = "(not found)", "(not found)", nil
		if code >= 0 {
			info.Columns.Order = h[code]
		}
		if number >= 0 {
			info.Columns.Tracking = h[number]
		}
		if carrier >= 0 {
			info.Columns.Carrier = &h[carrier]
		}
	}
	rows, seen := []TrackingRow{}, map[string]bool{}
	for n, rec := range records {
		cell := func(i int) string {
			if i < 0 || i >= len(rec) {
				return ""
			}
			return rec[i]
		}
		r := TrackingRow{Code: cell(code), Tracking: cell(number)}
		if c := cell(carrier); c != "" {
			r.Carrier = &c
		}
		key, reason := jsval.Upper(r.Code)+":"+r.Tracking, ""
		switch {
		case r.Code == "" || r.Tracking == "":
			reason = "blank"
			info.Skipped.Blank++
		case amazonOrder.MatchString(r.Code):
			reason = "amazon"
			info.Skipped.Amazon++
		case seen[key]:
			reason = "duplicate"
			info.Skipped.Duplicate++
		}
		if reason != "" {
			if len(info.SkippedRows) < 200 {
				info.SkippedRows = append(info.SkippedRows, skippedRow{first + n, r.Code, r.Tracking, reason})
			}
			continue
		}
		seen[key] = true
		rows = append(rows, r)
	}
	return rows, info
}

// spread is {...own, ...raw} for a stored object whose names do not repeat own's.
func spread(own any, raw json.RawMessage) (json.RawMessage, error) {
	b, err := json.Marshal(own)
	if err != nil {
		return nil, err
	}
	rest, err := jsval.Canonical(ptr(string(raw)))
	if err != nil || len(rest) < 3 || rest[0] != '{' {
		return b, err
	}
	return slices.Concat(b[:len(b)-1], []byte(","), rest[1:]), nil
}

func ptr[T any](v T) *T { return &v }
