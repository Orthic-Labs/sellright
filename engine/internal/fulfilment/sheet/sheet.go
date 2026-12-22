// Package sheet writes one worksheet as an .xlsx file, and cells as CSV. It knows as much of either format as the order
// exports need: text, numbers, a header row, column widths and a dollar format.
package sheet

import (
	"archive/zip"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
)

const ContentType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

type kind int

const (
	empty kind = iota
	words
	count
	money
)

// Cell is a value. The zero Cell is empty.
type Cell struct {
	kind kind
	text string
	n    int64
}

func Text(s string) Cell     { return Cell{kind: words, text: s} }
func Number(n int64) Cell    { return Cell{kind: count, n: n} }
func Money(cents int64) Cell { return Cell{kind: money, n: cents} }

// formula is a text a spreadsheet would run instead of show.
var formula = regexp.MustCompile(`^[=+\-@\t\r]`)

// Guarded makes such a text harmless with a leading apostrophe.
func (c Cell) Guarded() Cell {
	if c.kind == words && formula.MatchString(c.text) {
		c.text = "'" + c.text
	}
	return c
}

// CSV is the cell as text: guarded, and an amount always with two decimals.
func (c Cell) CSV() string {
	switch c.kind {
	case words:
		return c.Guarded().text
	case count:
		return strconv.FormatInt(c.n, 10)
	case money:
		sign, n := "", c.n
		if n < 0 {
			sign, n = "-", -n
		}
		return fmt.Sprintf("%s%d.%02d", sign, n/100, n%100)
	}
	return ""
}

// CSV quotes a field that holds one of special.
func CSV(field, special string) string {
	if strings.ContainsAny(field, special) {
		return `"` + strings.ReplaceAll(field, `"`, `""`) + `"`
	}
	return field
}

// Column is a column's heading. Width 0 leaves the default; Dollars shows its numbers as dollars.
type Column struct {
	Header  string
	Width   int
	Dollars bool
}

type Options struct {
	Creator string
	// Heading makes the first row bold on grey and keeps it in view.
	Heading bool
}

// Book is a file being written, row by row.
type Book struct {
	zip     *zip.Writer
	out     io.Writer
	columns []Column
	heading bool
	row     int
}

const (
	xmlHead = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"
	main    = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"`
	rels    = `xmlns="http://schemas.openxmlformats.org/package/2006/relationships"`
	office  = `http://schemas.openxmlformats.org/officeDocument/2006/relationships`
)

// The cell formats, by their position in styles.xml.
const (
	plainStyle    = 0
	headingStyle  = 1
	dollarStyle   = 2
	dollarHeading = 3
)

const styles = xmlHead + `<styleSheet ` + main + `><numFmts count="1"><numFmt numFmtId="164" formatCode="&quot;$&quot;#,##0.00"/></numFmts>` +
	`<fonts count="2"><font><sz val="11"/><name val="Calibri"/></font><font><b/><sz val="11"/><name val="Calibri"/></font></fonts>` +
	`<fills count="3"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill><fill><patternFill patternType="solid"><fgColor rgb="FFE5E7EB"/></patternFill></fill></fills>` +
	`<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders><cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
	`<cellXfs count="4"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/>` +
	`<xf numFmtId="0" fontId="1" fillId="2" borderId="0" xfId="0" applyFont="1" applyFill="1" applyAlignment="1"><alignment vertical="center"/></xf>` +
	`<xf numFmtId="164" fontId="0" fillId="0" borderId="0" xfId="0" applyNumberFormat="1"/>` +
	`<xf numFmtId="164" fontId="1" fillId="2" borderId="0" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyAlignment="1"><alignment vertical="center"/></xf></cellXfs></styleSheet>`

// New starts a file and writes the heading row.
func New(w io.Writer, name string, columns []Column, o Options) (*Book, error) {
	b := &Book{zip: zip.NewWriter(w), columns: columns, heading: o.Heading}
	for _, part := range [...][2]string{
		{"[Content_Types].xml", xmlHead + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
			`<Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>` +
			`<Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>` +
			`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>` +
			`<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/></Types>`},
		{"_rels/.rels", xmlHead + `<Relationships ` + rels + `><Relationship Id="rId1" Type="` + office + `/officeDocument" Target="xl/workbook.xml"/>` +
			`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/></Relationships>`},
		{"docProps/core.xml", xmlHead + `<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:creator>` +
			escape(o.Creator) + `</dc:creator></cp:coreProperties>`},
		{"xl/workbook.xml", xmlHead + `<workbook ` + main + ` xmlns:r="` + office + `"><sheets><sheet name="` + escape(name) + `" sheetId="1" r:id="rId1"/></sheets></workbook>`},
		{"xl/_rels/workbook.xml.rels", xmlHead + `<Relationships ` + rels + `><Relationship Id="rId1" Type="` + office + `/worksheet" Target="worksheets/sheet1.xml"/>` +
			`<Relationship Id="rId2" Type="` + office + `/styles" Target="styles.xml"/></Relationships>`},
		{"xl/styles.xml", styles},
	} {
		f, err := b.zip.Create(part[0])
		if err != nil {
			return nil, err
		}
		if _, err := io.WriteString(f, part[1]); err != nil {
			return nil, err
		}
	}
	var err error
	if b.out, err = b.zip.Create("xl/worksheets/sheet1.xml"); err != nil {
		return nil, err
	}
	head := xmlHead + `<worksheet ` + main + `>`
	if o.Heading {
		head += `<sheetViews><sheetView workbookViewId="0"><pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews>`
	}
	cols := ""
	for i, c := range columns {
		if c.Width > 0 {
			cols += fmt.Sprintf(`<col min="%d" max="%d" width="%d" customWidth="1"/>`, i+1, i+1, c.Width)
		}
	}
	if cols != "" {
		head += "<cols>" + cols + "</cols>"
	}
	if _, err := io.WriteString(b.out, head+"<sheetData>"); err != nil {
		return nil, err
	}
	names := make([]Cell, len(columns))
	for i, c := range columns {
		names[i] = Text(c.Header)
	}
	return b, b.Row(names)
}

// Row adds a row.
func (b *Book) Row(cells []Cell) error {
	b.row++
	var s strings.Builder
	fmt.Fprintf(&s, `<row r="%d">`, b.row)
	for i, c := range cells {
		style := plainStyle
		if b.row == 1 && b.heading {
			if style = headingStyle; b.columns[i].Dollars {
				style = dollarHeading
			}
		} else if b.row > 1 && b.columns[i].Dollars {
			style = dollarStyle
		}
		at := fmt.Sprintf(`<c r="%s%d" s="%d"`, letters(i), b.row, style)
		switch c.kind {
		case words:
			s.WriteString(at + ` t="inlineStr"><is><t xml:space="preserve">` + escape(c.text) + `</t></is></c>`)
		case count:
			s.WriteString(at + `><v>` + strconv.FormatInt(c.n, 10) + `</v></c>`)
		case money:
			s.WriteString(at + `><v>` + jsval.Number(float64(c.n)/100) + `</v></c>`)
		}
	}
	s.WriteString("</row>")
	_, err := io.WriteString(b.out, s.String())
	return err
}

func (b *Book) Close() error {
	if _, err := io.WriteString(b.out, "</sheetData></worksheet>"); err != nil {
		return err
	}
	return b.zip.Close()
}

// letters names a column: A, Z, AA.
func letters(i int) string {
	s := string(rune('A' + i%26))
	if i >= 26 {
		return letters(i/26-1) + s
	}
	return s
}

var markup = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

// escape also drops the characters XML cannot hold; one of them would make the whole file unreadable.
func escape(s string) string {
	return markup.Replace(strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0xFFFE || r == 0xFFFF {
			return -1
		}
		return r
	}, s))
}
