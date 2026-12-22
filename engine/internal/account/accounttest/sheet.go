package accounttest

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

const sheetType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

type richText struct {
	T string   `xml:"t"`
	R []string `xml:"r>t"`
}

func (t richText) String() string { return t.T + strings.Join(t.R, "") }

// readSheet says what a reader of an .xlsx file sees: who made it, the columns' widths, a frozen header, and per cell its
// value with its format. Two files that differ in how they store it read the same.
func readSheet(file []byte) string {
	z, err := zip.NewReader(bytes.NewReader(file), int64(len(file)))
	if err != nil {
		return "not a sheet: " + err.Error()
	}
	read := func(name string, into any) {
		f, err := z.Open(name)
		if err != nil {
			return
		}
		defer f.Close()
		b, _ := io.ReadAll(f)
		if err := xml.Unmarshal(b, into); err != nil {
			panic(err)
		}
	}
	var core struct {
		Creator string `xml:"creator"`
	}
	var shared struct {
		Items []richText `xml:"si"`
	}
	var styles struct {
		Formats []struct {
			ID   int    `xml:"numFmtId,attr"`
			Code string `xml:"formatCode,attr"`
		} `xml:"numFmts>numFmt"`
		Fonts []struct {
			Bold *struct{} `xml:"b"`
		} `xml:"fonts>font"`
		Fills []struct {
			Color struct {
				RGB string `xml:"rgb,attr"`
			} `xml:"patternFill>fgColor"`
		} `xml:"fills>fill"`
		Cells []struct {
			Format int `xml:"numFmtId,attr"`
			Font   int `xml:"fontId,attr"`
			Fill   int `xml:"fillId,attr"`
		} `xml:"cellXfs>xf"`
	}
	var book struct {
		Sheets []struct {
			Name string `xml:"name,attr"`
		} `xml:"sheets>sheet"`
	}
	var sheet struct {
		Pane []struct {
			Rows  string `xml:"ySplit,attr"`
			State string `xml:"state,attr"`
		} `xml:"sheetViews>sheetView>pane"`
		Columns []struct {
			Min   int     `xml:"min,attr"`
			Max   int     `xml:"max,attr"`
			Width float64 `xml:"width,attr"`
		} `xml:"cols>col"`
		Rows []struct {
			Cells []struct {
				At     string   `xml:"r,attr"`
				Type   string   `xml:"t,attr"`
				Style  int      `xml:"s,attr"`
				Value  string   `xml:"v"`
				Inline richText `xml:"is"`
			} `xml:"c"`
		} `xml:"sheetData>row"`
	}
	read("docProps/core.xml", &core)
	read("xl/sharedStrings.xml", &shared)
	read("xl/styles.xml", &styles)
	read("xl/workbook.xml", &book)
	read("xl/worksheets/sheet1.xml", &sheet)
	var out strings.Builder
	fmt.Fprintf(&out, "sheet %v by %q\n", book.Sheets, strings.TrimPrefix(core.Creator, "ExcelJS"))
	for _, p := range sheet.Pane {
		fmt.Fprintf(&out, "%s %s\n", p.State, p.Rows)
	}
	for _, c := range sheet.Columns {
		if c.Width != 9.140625 { // the default, which one writer spells out
			for i := c.Min; i <= c.Max; i++ {
				fmt.Fprintf(&out, "%d:%g ", i, c.Width)
			}
		}
	}
	for _, r := range sheet.Rows {
		out.WriteString("\n")
		for _, c := range r.Cells {
			value := c.Value
			switch c.Type {
			case "s":
				i, _ := strconv.Atoi(value)
				value = strconv.Quote(shared.Items[i].String())
			case "inlineStr":
				value = strconv.Quote(c.Inline.String())
			case "str":
				value = strconv.Quote(value)
			}
			if value == "" {
				continue // an empty cell, or none
			}
			look := ""
			if x := styles.Cells; c.Style < len(x) {
				if f := x[c.Style].Font; f < len(styles.Fonts) && styles.Fonts[f].Bold != nil {
					look += " bold"
				}
				if f := x[c.Style].Fill; f < len(styles.Fills) && styles.Fills[f].Color.RGB != "" {
					look += " " + styles.Fills[f].Color.RGB
				}
				for _, f := range styles.Formats {
					if f.ID == x[c.Style].Format {
						look += " " + f.Code
					}
				}
			}
			out.WriteString(letters.FindString(c.At) + "=" + value + look + " | ")
		}
	}
	return out.String()
}

var letters = regexp.MustCompile(`^[A-Z]+`)
