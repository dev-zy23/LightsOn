package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/rivo/tview"
	"github.com/rivo/uniseg"
)

// comparisonWrapCell keeps source spans while wrapping by visible grapheme
// width. Only the first visual row retains the real source line number.
func comparisonWrapCell(cell ComparisonCell, width int, ascii bool) []ComparisonCell {
	if cell.Line == 0 || width <= 0 {
		return nil
	}
	spans := cell.Spans
	var source strings.Builder
	for _, span := range spans {
		source.WriteString(span.Text)
	}
	colored := len(spans) > 0 && source.String() == cell.Text
	if !colored {
		spans = []ComparisonSpan{{Text: cell.Text}}
	}
	var rows []ComparisonCell
	var body, run strings.Builder
	var pieces []ComparisonSpan
	used := 0
	changed, hasRun := false, false
	flushRun := func() {
		if hasRun && run.Len() > 0 {
			pieces = append(pieces, ComparisonSpan{Text: run.String(), Changed: changed})
		}
		run.Reset()
		hasRun = false
	}
	flushRow := func() {
		flushRun()
		row := ComparisonCell{Text: body.String(), Kind: cell.Kind}
		if len(rows) == 0 {
			row.Line = cell.Line
		}
		if colored {
			row.Spans = pieces
		}
		rows = append(rows, row)
		body.Reset()
		pieces = nil
		used = 0
	}
	write := func(text string, change bool) {
		if hasRun && changed != change {
			flushRun()
		}
		changed = change
		hasRun = true
		run.WriteString(text)
		body.WriteString(text)
	}
	for _, span := range spans {
		clusters := uniseg.NewGraphemes(span.Text)
		for clusters.Next() {
			// A control's visible escape remains one unit, as does a complete
			// emoji/combining cluster. Do not wrap inside either representation.
			text := comparisonClean(clusters.Str())
			columns := uniseg.StringWidth(text)
			if used > 0 && used+columns > width {
				flushRow()
			}
			if columns > width {
				// Only extremely narrow internal panes reach this fallback. A
				// visible marker is safer than a split emoji or control escape.
				write(comparisonClip(text, width, ascii), false)
				used = width
				flushRow()
				continue
			}
			write(text, span.Changed)
			used += columns
		}
	}
	if body.Len() > 0 || len(rows) == 0 {
		flushRow()
	}
	return rows
}

func comparisonWrapText(text string, width int, ascii bool) []string {
	rows := comparisonWrapCell(ComparisonCell{Line: 1, Text: text}, width, ascii)
	result := make([]string, 0, len(rows))
	for _, row := range rows {
		result = append(result, row.Text)
	}
	return result
}

func renderComparisonWrapped(c Comparison, width int, ascii, noColor, markup, unified bool) string {
	if width <= 0 {
		return ""
	}
	digits := len(strconv.Itoa(max(1, max(c.BeforeLines, c.AfterLines))))
	geometryMinimum := 2*(digits+3+8) + 3
	minimum := c.MinColumns
	if minimum <= 0 {
		minimum = geometryMinimum
	}
	unified = unified || width < max(minimum, geometryMinimum)
	separator, continuation := " │ ", "↳"
	if ascii {
		separator, continuation = " | ", ">"
	}
	leftWidth := (width - 3) / 2
	rightWidth := width - 3 - leftWidth
	var lines []string
	encode := func(text string) string {
		if markup {
			return tview.Escape(text)
		}
		return text
	}
	appendText := func(text, kind string) {
		for _, part := range comparisonWrapText(text, width, ascii) {
			lines = append(lines, comparisonStyle(encode(part), kind, markup && !noColor))
		}
	}
	if c.Path != "" {
		appendText(c.Path, "heading")
	}
	if len(c.Rows) > 0 {
		if unified {
			arrow := " → "
			if ascii {
				arrow = " -> "
			}
			appendText(c.BeforeLabel+arrow+c.AfterLabel, "heading")
		} else {
			a, b := comparisonWrapText(c.BeforeLabel, leftWidth, ascii), comparisonWrapText(c.AfterLabel, rightWidth, ascii)
			for index := 0; index < max(len(a), len(b)); index++ {
				left, right := "", ""
				if index < len(a) {
					left = a[index]
				}
				if index < len(b) {
					right = b[index]
				}
				lines = append(lines, comparisonStyle(encode(comparisonPad(left, leftWidth, ascii))+separator+encode(comparisonPad(right, rightWidth, ascii)), "heading", markup && !noColor))
			}
		}
	}
	marker := func(cell ComparisonCell) string {
		if cell.Kind == "added" {
			return "+"
		}
		if cell.Kind == "removed" {
			return "-"
		}
		return " "
	}
	splitParts := func(cell ComparisonCell, columns int) []string {
		if cell.Line == 0 {
			return nil
		}
		prefix := fmt.Sprintf("%*d %s ", digits, cell.Line, marker(cell))
		bodyWidth := columns - uniseg.StringWidth(prefix)
		if bodyWidth <= 0 {
			return []string{comparisonCellText(cell, prefix, columns, ascii, markup, !noColor, true)}
		}
		rows := comparisonWrapCell(cell, bodyWidth, ascii)
		result := make([]string, 0, len(rows))
		for index, row := range rows {
			p := prefix
			if index > 0 {
				p = strings.Repeat(" ", digits) + " " + continuation + " "
			}
			result = append(result, comparisonCellText(row, p, columns, ascii, markup, !noColor, true))
		}
		return result
	}
	unifiedParts := func(old, new, cell ComparisonCell) {
		a, b := "", ""
		if old.Line > 0 {
			a = strconv.Itoa(old.Line)
		}
		if new.Line > 0 {
			b = strconv.Itoa(new.Line)
		}
		prefix := fmt.Sprintf("%*s %*s %s ", digits, a, digits, b, marker(cell))
		bodyWidth := width - uniseg.StringWidth(prefix)
		if bodyWidth <= 0 {
			lines = append(lines, comparisonCellText(cell, prefix, width, ascii, markup, !noColor, false))
			return
		}
		for index, row := range comparisonWrapCell(cell, bodyWidth, ascii) {
			p := prefix
			if index > 0 {
				p = strings.Repeat(" ", digits) + " " + strings.Repeat(" ", digits) + " " + continuation + " "
			}
			lines = append(lines, comparisonCellText(row, p, width, ascii, markup, !noColor, false))
		}
	}
	for _, row := range c.Rows {
		if row.Hunk != "" {
			appendText(row.Hunk, "heading")
			continue
		}
		if !unified {
			a, b := splitParts(row.Before, leftWidth), splitParts(row.After, rightWidth)
			for index := 0; index < max(len(a), len(b)); index++ {
				left, right := strings.Repeat(" ", leftWidth), strings.Repeat(" ", rightWidth)
				if index < len(a) {
					left = a[index]
				}
				if index < len(b) {
					right = b[index]
				}
				lines = append(lines, left+separator+right)
			}
		} else if row.Before.Kind == "removed" || row.After.Kind == "added" {
			if row.Before.Line > 0 {
				unifiedParts(row.Before, ComparisonCell{}, row.Before)
			}
			if row.After.Line > 0 {
				unifiedParts(ComparisonCell{}, row.After, row.After)
			}
		} else if row.Before.Line > 0 {
			unifiedParts(row.Before, row.After, row.Before)
		} else if row.After.Line > 0 {
			unifiedParts(row.Before, row.After, row.After)
		}
	}
	for _, note := range c.Notes {
		if note != "" {
			appendText(note, "note")
		}
	}
	return strings.Join(lines, "\n")
}
