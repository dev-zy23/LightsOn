package cli

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/rivo/tview"
	"github.com/rivo/uniseg"
)

func comparisonSettings() Settings {
	return Settings{TextByteLimit: 65536, DiffLineLimit: 2000, DiffOutputLineLimit: 1000, DiffMatchWorkLimit: 8000000, DiffContextLines: 1, DiffSplitMinimumColumns: 64, InlineDiffMaxTokens: 1024, InlineDiffWorkLimit: 1048576}
}

func comparisonEvent(kind ChangeKind, before, after *string) ChangeEvent {
	event := ChangeEvent{Path: "notes.txt", Kind: kind}
	if before != nil {
		event.Before = &FileRecord{Path: event.Path, Bytes: int64(len(*before)), Text: before}
	}
	if after != nil {
		event.After = &FileRecord{Path: event.Path, Bytes: int64(len(*after)), Text: after}
	}
	return event
}

func TestComparisonAddedAndDeletedEmptySide(t *testing.T) {
	text := "第一行\n第二行\n"
	for _, test := range []struct {
		name       string
		event      ChangeEvent
		hunk, kind string
	}{
		{"added", comparisonEvent(Added, nil, &text), "@@ -0,0 +1,2 @@", "added"},
		{"deleted", comparisonEvent(Deleted, &text, nil), "@@ -1,2 +0,0 @@", "removed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := BuildComparison(test.event, comparisonSettings())
			if !c.Comparable || c.Truncated || len(c.Rows) != 3 || c.Rows[0].Hunk != test.hunk {
				t.Fatalf("bad model: %+v", c)
			}
			for index, row := range c.Rows[1:] {
				cell, absent := row.After, row.Before
				if test.kind == "removed" {
					cell, absent = row.Before, row.After
				}
				if cell.Line != index+1 || cell.Kind != test.kind || absent.Line != 0 {
					t.Fatalf("invented line: %+v", row)
				}
			}
			plain := RenderComparisonPlain(c, 100, false)
			if !strings.Contains(plain, " │ ") || !strings.Contains(plain, test.hunk) {
				t.Fatalf("missing split layout: %s", plain)
			}
		})
	}
}

func TestComparisonEqualByteReplacementIsPaired(t *testing.T) {
	old, new := "bright\n", "lights\n"
	event := comparisonEvent(Modified, &old, &new)
	if event.Delta() != 0 {
		t.Fatal("fixture is not equal length")
	}
	c := BuildComparison(event, comparisonSettings())
	if !c.Comparable || len(c.Rows) != 2 {
		t.Fatalf("lost equal-size modification: %+v", c)
	}
	row := c.Rows[1]
	if row.Before.Line != 1 || row.After.Line != 1 || row.Before.Kind != "removed" || row.After.Kind != "added" || row.Before.Text != "bright" || row.After.Text != "lights" {
		t.Fatalf("replacement not aligned: %+v", row)
	}
	colored := RenderComparison(c, 100, false, false)
	if !strings.Contains(colored, "#ffe9ec") || !strings.Contains(colored, "#e3f6e9") {
		t.Fatalf("changed lines not marked: %s", colored)
	}
	plain := RenderComparison(c, 100, false, true)
	if strings.Contains(plain, "#ffe9ec") || strings.Contains(plain, "[::b]") || !strings.Contains(plain, "- bright") || !strings.Contains(plain, "+ lights") {
		t.Fatalf("NoColor lost structure: %s", plain)
	}
}

func TestComparisonInsertionHasIndependentSourceLineNumbers(t *testing.T) {
	old, new := "A\nC\n", "A\nB\nC\n"
	c := BuildComparison(comparisonEvent(Modified, &old, &new), comparisonSettings())
	if len(c.Rows) != 4 {
		t.Fatalf("unexpected insertion rows: %+v", c.Rows)
	}
	if row := c.Rows[1]; row.Before.Line != 1 || row.After.Line != 1 {
		t.Fatalf("leading context: %+v", row)
	}
	if row := c.Rows[2]; row.Before.Line != 0 || row.After.Line != 2 || row.After.Kind != "added" {
		t.Fatalf("insertion borrowed old line: %+v", row)
	}
	if row := c.Rows[3]; row.Before.Line != 2 || row.After.Line != 3 || row.Before.Kind != "context" {
		t.Fatalf("following line numbers: %+v", row)
	}
	unified := RenderComparisonUnified(c, 100, true, true)
	if strings.Contains(unified, " │ ") || !strings.Contains(unified, "1 1   A") || !strings.Contains(unified, "  2 + B") || !strings.Contains(unified, "2 3   C") {
		t.Fatalf("wrong unified numbering: %s", unified)
	}
}

func TestComparisonUnequalReplacementLeavesMissingCellsBlank(t *testing.T) {
	old, new := "old1\nold2\nold3\n", "new1\n"
	c := BuildComparison(comparisonEvent(Modified, &old, &new), comparisonSettings())
	if len(c.Rows) != 4 || c.Rows[1].After.Line != 1 || c.Rows[2].After.Line != 0 || c.Rows[3].After.Line != 0 || c.Rows[3].Before.Line != 3 {
		t.Fatalf("replacement alignment: %+v", c.Rows)
	}
}

func TestComparisonMissingSnapshotDoesNotInventAddedLines(t *testing.T) {
	new := "current content\n"
	event := comparisonEvent(Modified, nil, &new)
	event.Before = &FileRecord{Path: event.Path, Bytes: int64(len(new)), TextNote: "快照已按预算清理"}
	c := BuildComparison(event, comparisonSettings())
	if c.Comparable || len(c.Rows) != 1 || c.Rows[0].Before.Line != 0 || c.Rows[0].After.Kind != "context" {
		t.Fatalf("unknown old text became a diff: %+v", c)
	}
	if !strings.Contains(c.BeforeLabel, "无快照") || !strings.Contains(strings.Join(c.Notes, "\n"), "不将当前内容虚构") {
		t.Fatalf("missing caveat: %+v", c)
	}
	for _, row := range c.Rows {
		if row.Before.Kind == "removed" || row.After.Kind == "added" {
			t.Fatal("invented changed lines")
		}
	}
	output := RenderComparisonUnified(c, 60, false, true)
	if strings.Contains(output, "+ current") || strings.Contains(output, "- current") {
		t.Fatalf("preview looked like a change: %s", output)
	}
}

func TestComparisonBinaryDirectoryAndUnchangedText(t *testing.T) {
	binary := ChangeEvent{Path: "movie.mp4", Kind: Modified, Before: &FileRecord{Bytes: 10, TextNote: "仅比较文件信息"}, After: &FileRecord{Bytes: 20, TextNote: "二进制文件"}}
	c := BuildComparison(binary, comparisonSettings())
	if c.Comparable || len(c.Rows) != 0 || !strings.Contains(strings.Join(c.Notes, "\n"), "二进制") {
		t.Fatalf("binary had text diff: %+v", c)
	}
	folder := binary
	folder.After.IsDirectory = true
	c = BuildComparison(folder, comparisonSettings())
	if len(c.Rows) != 0 || !strings.Contains(strings.Join(c.Notes, "\n"), "目录") {
		t.Fatalf("directory had text diff: %+v", c)
	}
	text := "same\n"
	c = BuildComparison(comparisonEvent(Modified, &text, &text), comparisonSettings())
	if !c.Comparable || len(c.Rows) != 0 || !strings.Contains(strings.Join(c.Notes, "\n"), "文本内容相同") {
		t.Fatalf("same text presented as changed: %+v", c)
	}
}

func TestComparisonChangedContextAndOutputBudgets(t *testing.T) {
	lines := make([]string, 20)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %02d", i+1)
	}
	old := strings.Join(lines, "\n") + "\n"
	lines[9] = "changed line 10"
	new := strings.Join(lines, "\n") + "\n"
	s := comparisonSettings()
	c := BuildComparison(comparisonEvent(Modified, &old, &new), s)
	if len(c.Rows) != 4 || c.Rows[1].Before.Line != 9 || c.Rows[2].Before.Line != 10 || c.Rows[3].Before.Line != 11 {
		t.Fatalf("not limited to changed context: %+v", c.Rows)
	}
	s.DiffOutputLineLimit = 3
	c = BuildComparison(comparisonEvent(Modified, &old, &new), s)
	if !c.Truncated || len(c.Rows) > 3 {
		t.Fatalf("output budget ignored: %+v", c)
	}
	weight := 0
	for _, row := range c.Rows {
		weight++
		if row.Before.Kind == "removed" && row.After.Kind == "added" {
			weight++
		}
	}
	if weight > s.DiffOutputLineLimit {
		t.Fatalf("unified output exceeds budget: %d", weight)
	}
	s = comparisonSettings()
	s.DiffLineLimit = 5
	c = BuildComparison(comparisonEvent(Modified, &old, &new), s)
	if !c.Truncated || c.Comparable || len(c.Rows) != 0 {
		t.Fatalf("oversized input was misleadingly prefix-diffed: %+v", c)
	}
}

func TestComparisonUnicodeWidthControlsAndMarkupSafety(t *testing.T) {
	old := "[red]中文\x1b[2J\u202e\n"
	new := strings.Repeat("中文🚀e\u0301", 30) + "\n"
	event := comparisonEvent(Modified, &old, &new)
	event.Path = "[green]文件\x1b[2J.txt"
	c := BuildComparison(event, comparisonSettings())
	for _, width := range []int{4, 20, 63, 64, 95, 120} {
		for _, output := range []string{RenderComparison(c, width, false, false), RenderComparison(c, width, false, true), RenderComparisonUnified(c, width, true, true)} {
			if !utf8.ValidString(output) || strings.ContainsRune(output, '\x1b') || strings.ContainsRune(output, '\u202e') {
				t.Fatalf("unsafe content at width %d: %q", width, output)
			}
			for _, line := range strings.Split(output, "\n") {
				if measured := tview.TaggedStringWidth(line); measured > width {
					t.Fatalf("terminal overflow %d>%d: %q", measured, width, line)
				}
			}
		}
		for _, line := range strings.Split(RenderComparisonPlain(c, width, false), "\n") {
			if uniseg.StringWidth(line) > width {
				t.Fatalf("plain text overflow: %q", line)
			}
		}
	}
	output := RenderComparison(c, 120, false, true)
	if !strings.Contains(output, "[green[]") || !strings.Contains(output, "[red[]") || !strings.Contains(output, "\\u001b") || !strings.Contains(output, "\\u202e") {
		t.Fatalf("untrusted markup or controls were not escaped: %s", output)
	}
	family := "👨‍👩‍👧‍👦"
	if value := comparisonClip("A"+family+"BC", 4, false); value != "A"+family+"…" {
		t.Fatalf("split emoji grapheme: %q", value)
	}
	if value := comparisonClip(strings.Repeat("e\u0301", 10), 4, false); value != strings.Repeat("e\u0301", 3)+"…" {
		t.Fatalf("split combining character: %q", value)
	}
}

func TestComparisonEmptyFileAndMetadataOnlyNotes(t *testing.T) {
	empty := ""
	for _, test := range []struct {
		kind          ChangeKind
		before, after *string
		expected      string
	}{
		{Added, nil, &empty, "新增空文本文件"}, {Deleted, &empty, nil, "删除空文本文件"},
	} {
		c := BuildComparison(comparisonEvent(test.kind, test.before, test.after), comparisonSettings())
		if !c.Comparable || len(c.Rows) != 0 || !strings.Contains(strings.Join(c.Notes, "\n"), test.expected) {
			t.Fatalf("empty file mislabeled: %+v", c)
		}
	}
	event := ChangeEvent{Path: "folder", Kind: Modified,
		Before: &FileRecord{IsDirectory: true, Device: 1, Inode: 2, Bytes: 64, ModifiedNS: 1_000_000_000, ChangedNS: 2_000_000_000},
		After:  &FileRecord{IsDirectory: true, Device: 1, Inode: 3, Bytes: 64, ModifiedNS: 3_000_000_000, ChangedNS: 4_000_000_000}}
	c := BuildComparison(event, comparisonSettings())
	notes := strings.Join(c.Notes, "\n")
	for _, expected := range []string{"修改时间", "文件信息更新时间", "文件身份", "不合计子树容量", ".000"} {
		if !strings.Contains(notes, expected) {
			t.Fatalf("missing %s: %s", expected, notes)
		}
	}
	if strings.Contains(notes, "大小  ") || len(c.Rows) != 0 {
		t.Fatalf("unchanged size or directory text was invented: %+v", c)
	}
	event.After = &FileRecord{IsDirectory: true, Device: 1, Inode: 2, Bytes: 64, ModifiedNS: event.Before.ModifiedNS, ChangedNS: event.Before.ChangedNS + 1}
	notes = strings.Join(BuildComparison(event, comparisonSettings()).Notes, "\n")
	if strings.Contains(notes, "修改时间  ") || strings.Contains(notes, "文件身份") || !strings.Contains(notes, "原始时间戳有变化") {
		t.Fatalf("unchanged fields shown or sub-millisecond change hidden: %s", notes)
	}
}

func TestComparisonBreakpointAndPlainRenderer(t *testing.T) {
	old, new := "old\n", "new\n"
	s := comparisonSettings()
	s.DiffSplitMinimumColumns = 90
	c := BuildComparison(comparisonEvent(Modified, &old, &new), s)
	if strings.Contains(RenderComparison(c, 89, false, true), " │ ") || !strings.Contains(RenderComparison(c, 90, false, true), " │ ") {
		t.Fatal("configured split breakpoint ignored")
	}
	plain := RenderComparisonPlain(c, 100, true)
	if !strings.Contains(plain, " | ") || strings.Contains(plain, "#ffe9ec") || strings.Contains(plain, "[::b]") {
		t.Fatalf("plain output contains markup: %s", plain)
	}
	if got := RenderComparison(c, 0, false, false); got != "" {
		t.Fatalf("zero-width render: %q", got)
	}
}
