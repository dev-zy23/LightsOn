package cli

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/rivo/uniseg"
)

func TestComparisonWrapPreservesCleanGraphemesAndSpanIdentity(t *testing.T) {
	family := "👨‍👩‍👧‍👦"
	spans := []ComparisonSpan{{Text: "keep "}, {Text: "100200300400", Changed: true}, {Text: " 界" + family + "e\u0301\t\x1b[2J"}}
	var source strings.Builder
	for _, span := range spans {
		source.WriteString(span.Text)
	}
	cell := ComparisonCell{Line: 7, Text: source.String(), Kind: "added", Spans: spans}
	rows := comparisonWrapCell(cell, 8, false)
	var visible, changed strings.Builder
	for index, row := range rows {
		if index == 0 && row.Line != 7 || index > 0 && row.Line != 0 {
			t.Fatalf("source number repeated: %+v", rows)
		}
		if uniseg.StringWidth(row.Text) > 8 {
			t.Fatalf("wide wrapped line: %q", row.Text)
		}
		visible.WriteString(row.Text)
		for _, span := range row.Spans {
			if span.Changed {
				changed.WriteString(span.Text)
			}
		}
	}
	if visible.String() != comparisonClean(cell.Text) || changed.String() != "100200300400" {
		t.Fatalf("lost source or spans: %q / %q", visible.String(), changed.String())
	}
	if !strings.Contains(visible.String(), family) || !strings.Contains(visible.String(), "e\u0301") || !strings.Contains(visible.String(), "\\u001b") {
		t.Fatal("split cluster or control representation")
	}
}

func wrapTestModel() Comparison {
	old, new := strings.Repeat("1", 80), "new"
	return Comparison{BeforeLabel: "before", AfterLabel: "after", BeforeLines: 1, AfterLines: 1, MinColumns: 64,
		Rows: []ComparisonRow{{Before: ComparisonCell{Line: 1, Text: old, Kind: "removed", Spans: []ComparisonSpan{{Text: old, Changed: true}}},
			After: ComparisonCell{Line: 1, Text: new, Kind: "added", Spans: []ComparisonSpan{{Text: new, Changed: true}}}}}}
}

func TestComparisonWrapSplitAlignsUnequalVisualHeights(t *testing.T) {
	output := RenderComparisonPlain(wrapTestModel(), 84, true)
	lines := strings.Split(output, "\n")
	if len(lines) != 4 {
		t.Fatalf("expected caption and 3 aligned rows: %q", output)
	}
	var old strings.Builder
	for index, line := range lines[1:] {
		if len(line) != 84 || line[40:43] != " | " {
			t.Fatalf("split geometry: %q", line)
		}
		if index == 0 && line[:4] != "1 - " || index > 0 && line[:4] != "  > " {
			t.Fatalf("source/continuation prefix: %q", line)
		}
		old.WriteString(strings.TrimRight(line[4:40], " "))
		if index > 0 && strings.TrimSpace(line[43:]) != "" {
			t.Fatalf("short side repeated on continuation: %q", line)
		}
	}
	if old.String() != strings.Repeat("1", 80) {
		t.Fatalf("long word truncated: %q", old.String())
	}
}

func TestComparisonWrapUnifiedRetainsFullSource(t *testing.T) {
	output := RenderComparisonUnified(wrapTestModel(), 60, true, true)
	lines := strings.Split(output, "\n")
	if len(lines) != 4 {
		t.Fatalf("expected caption, 2 old rows and 1 new: %q", output)
	}
	if !strings.HasPrefix(lines[1], "1   - ") || !strings.HasPrefix(lines[2], "    > ") || !strings.HasPrefix(lines[3], "  1 + ") {
		t.Fatalf("unified prefixes: %q", output)
	}
	if lines[1][6:]+lines[2][6:] != strings.Repeat("1", 80) || lines[3][6:] != "new" {
		t.Fatalf("unified content truncated: %q", output)
	}
}

func TestComparisonWrapPathAndNotesDoNotTruncate(t *testing.T) {
	c := Comparison{Path: strings.Repeat("path/", 61), Notes: []string{strings.Repeat("description", 37)}}
	output := RenderComparisonPlain(c, 60, true)
	if strings.ReplaceAll(output, "\n", "") != c.Path+c.Notes[0] {
		t.Fatalf("path/note content lost: %q", output)
	}
	for _, line := range strings.Split(output, "\n") {
		if uniseg.StringWidth(line) > 60 {
			t.Fatal("metadata wrap overflow")
		}
	}
	if output := RenderComparison(c, 0, false, false); output != "" {
		t.Fatalf("zero width: %q", output)
	}
	for _, width := range []int{1, 2, 3, 7, 20} {
		for _, ascii := range []bool{false, true} {
			for _, line := range strings.Split(RenderComparison(wrapTestModel(), width, ascii, false), "\n") {
				if tview.TaggedStringWidth(line) > width {
					t.Fatalf("narrow width %d overflow: %q", width, line)
				}
			}
		}
	}
}

func TestComparisonWrapLongChangedWordOnlyColorsRealCharacters(t *testing.T) {
	old, new := "value = "+strings.Repeat("1", 80)+"; keep = true\n", "value = "+strings.Repeat("2", 80)+"; keep = true\n"
	c := BuildComparison(comparisonEvent(Modified, &old, &new), comparisonSettings())
	for _, render := range []func(Comparison, int, bool, bool) string{RenderComparison, RenderComparisonUnified} {
		for _, noColor := range []bool{false, true} {
			screen := inlineScreen(t, render(c, 84, false, noColor), 84)
			counts := map[rune]int{}
			for y := 0; y < 30; y++ {
				for x := 0; x < 84; x++ {
					main, _, style, _ := screen.GetContent(x, y)
					_, background, _ := style.Decompose()
					if background != tcell.ColorBlack {
						counts[main]++
					}
				}
			}
			if noColor {
				if len(counts) != 0 {
					t.Fatalf("NoColor colored wrapped content: %v", counts)
				}
			} else if len(counts) != 2 || counts['1'] != 80 || counts['2'] != 80 {
				t.Fatalf("word split lost highlight or colored prefix/padding: %v", counts)
			}
		}
	}
}

func TestComparisonWrapEmptyAndMissingCells(t *testing.T) {
	if rows := comparisonWrapCell(ComparisonCell{}, 20, false); len(rows) != 0 {
		t.Fatalf("absent cell invented a source row: %+v", rows)
	}
	rows := comparisonWrapCell(ComparisonCell{Line: 1, Kind: "added"}, 20, false)
	if len(rows) != 1 || rows[0].Line != 1 || rows[0].Text != "" {
		t.Fatalf("real empty line lost: %+v", rows)
	}
}
