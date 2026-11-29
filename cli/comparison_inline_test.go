package cli

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func inlineChangedText(spans []ComparisonSpan) string {
	var out strings.Builder
	for _, span := range spans {
		if span.Changed {
			out.WriteString(span.Text)
		}
	}
	return out.String()
}

func TestInlineComparisonMarksWholeWordsAndNumbers(t *testing.T) {
	for _, test := range []struct{ old, new, removed, added string }{
		{"value = 100; keep = true", "value = 200; keep = true", "100", "200"},
		{"cost = 100.50", "cost = 200.50", "100.50", "200.50"},
		{"cost = -100", "cost = 100", "-100", "100"},
		{"value = 1,000", "value = 2,000", "1,000", "2,000"},
		{"value = 1e-4", "value = 1e-5", "1e-4", "1e-5"},
		{"file_count = bright", "file_total = lights", "file_countbright", "file_totallights"},
		{"a[red]", "a[resd]", "red", "resd"},
		{"窗前见物", "窗前开灯", "见物", "开灯"},
		{"e\u0301👨‍👩‍👧‍👦", "e\u0300👨‍👩‍👧‍👦", "e\u0301", "e\u0300"},
		{"x " + strings.Repeat("a ", 240) + "y", "q " + strings.Repeat("a ", 240) + "z", "xy", "qz"},
	} {
		work := 1048576
		old, new, exact := comparisonInline(test.old, test.new, 1024, &work)
		if !exact || inlineChangedText(old) != test.removed || inlineChangedText(new) != test.added {
			t.Fatalf("incorrect actual changes for %q -> %q: %+v / %+v", test.old, test.new, old, new)
		}
	}
}

func TestInlineBudgetDoesNotColorUnknownText(t *testing.T) {
	old, new := "prefix abc def suffix\n", "prefix XYZ UVW suffix\n"
	s := comparisonSettings()
	s.InlineDiffWorkLimit = 1
	c := BuildComparison(comparisonEvent(Modified, &old, &new), s)
	if !c.InlineLimited || len(c.Rows[1].Before.Spans) != 0 {
		t.Fatal("comparison over budget must not guess colored characters")
	}
	if output := RenderComparison(c, 100, false, false); strings.Contains(output, "#ffe9ec") || strings.Contains(output, "#e3f6e9") {
		t.Fatal("unknown intraline text was colored")
	}
}

func inlineScreen(t *testing.T, output string, width int) tcell.SimulationScreen {
	t.Helper()
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(screen.Fini)
	screen.SetSize(width, 30)
	view := tview.NewTextView().SetDynamicColors(true).SetWrap(false).SetTextColor(tcell.ColorWhite)
	view.SetBackgroundColor(tcell.ColorBlack)
	view.SetRect(0, 0, width, 30)
	view.SetText(output)
	view.Draw(screen)
	return screen
}

func TestInlineRenderedCellsOnlyColorActualChange(t *testing.T) {
	old, new := "value = 100; keep = true\n", "value = 200; keep = true\n"
	c := BuildComparison(comparisonEvent(Modified, &old, &new), comparisonSettings())
	for _, unified := range []bool{false, true} {
		for _, noColor := range []bool{false, true} {
			render := RenderComparison
			if unified {
				render = RenderComparisonUnified
			}
			screen := inlineScreen(t, render(c, 110, false, noColor), 110)
			colored := ""
			for y := 0; y < 30; y++ {
				for x := 0; x < 110; x++ {
					main, _, style, _ := screen.GetContent(x, y)
					_, background, _ := style.Decompose()
					if background != tcell.ColorBlack {
						colored += string(main)
					}
				}
			}
			want := "100200"
			if noColor {
				want = ""
			}
			if colored != want {
				t.Fatalf("unified=%v noColor=%v: colored cells %q, want %q", unified, noColor, colored, want)
			}
		}
	}
}

func TestInlineLiteralTagsStayLiteralAcrossSpans(t *testing.T) {
	old, new := "a[red] b[::b]\n", "a[resd] b[::xb]\n"
	c := BuildComparison(comparisonEvent(Modified, &old, &new), comparisonSettings())
	for _, noColor := range []bool{false, true} {
		for _, width := range []int{40, 100} {
			screen := inlineScreen(t, RenderComparison(c, width, false, noColor), width)
			var text strings.Builder
			for y := 0; y < 30; y++ {
				for x := 0; x < width; x++ {
					main, _, _, _ := screen.GetContent(x, y)
					text.WriteRune(main)
				}
				text.WriteByte('\n')
			}
			if !strings.Contains(text.String(), "a[red] b[::b]") || !strings.Contains(text.String(), "a[resd] b[::xb]") {
				t.Fatalf("literal source became terminal tags (width=%d noColor=%v):\n%s", width, noColor, text.String())
			}
		}
	}
}

func TestInlineClippingDoesNotSkipWideCharactersOrColorFill(t *testing.T) {
	cell := ComparisonCell{Line: 1, Text: "ab界Ztail", Kind: "removed", Spans: []ComparisonSpan{
		{Text: "ab"}, {Text: "界", Changed: true}, {Text: "Ztail"},
	}}
	output := comparisonCellText(cell, "1 - ", 8, false, true, true, true)
	screen := inlineScreen(t, output, 8)
	var visible strings.Builder
	for x := 0; x < 8; x++ {
		main, _, style, _ := screen.GetContent(x, 0)
		visible.WriteRune(main)
		_, background, _ := style.Decompose()
		if background != tcell.ColorBlack {
			t.Fatal("invisible changed character or generated padding was colored")
		}
	}
	if visible.String() != "1 - ab… " {
		t.Fatalf("clipping must retain a contiguous prefix, got %q", visible.String())
	}
}

func TestInlineWholeNewOrDeletedLineOnlyColorsSource(t *testing.T) {
	text := "new file\n"
	for _, event := range []ChangeEvent{comparisonEvent(Added, nil, &text), comparisonEvent(Deleted, &text, nil)} {
		c := BuildComparison(event, comparisonSettings())
		screen := inlineScreen(t, RenderComparison(c, 100, false, false), 100)
		var colored strings.Builder
		for y := 0; y < 30; y++ {
			for x := 0; x < 100; x++ {
				main, _, style, _ := screen.GetContent(x, y)
				_, background, _ := style.Decompose()
				if background != tcell.ColorBlack {
					colored.WriteRune(main)
				}
			}
		}
		if colored.String() != "new file" {
			t.Fatalf("line numbers, symbols or padding were colored: %q", colored.String())
		}
	}
}
