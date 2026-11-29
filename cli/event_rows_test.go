package cli

import (
	"strings"
	"testing"

	"github.com/rivo/uniseg"
)

func eventRowsPath(t *testing.T, rows *eventListRows, id int64) string {
	t.Helper()
	start, ok := rows.FirstRow(id)
	if !ok {
		t.Fatalf("missing event %d", id)
	}
	var path strings.Builder
	for row := start; row < rows.Len(); row++ {
		part, _ := rows.Row(row)
		if row > start && part.First {
			break
		}
		if !part.Metadata {
			path.WriteString(part.PathSegment)
		}
	}
	return path.String()
}

func TestEventRowsWrapCompleteUnicodePathsAndKeepMetadataSeparate(t *testing.T) {
	name := "目录/" + strings.Repeat("长文件e\u0301👩🏽‍💻", 8) + ".yaml"
	event := uiTestEvent(7, "/资料/"+name)
	var rows eventListRows
	rows.Update([]ChangeEvent{event}, []int{0}, []string{"/资料"}, nil, 24, 1)
	if got := eventRowsPath(t, &rows, 7); got != name {
		t.Fatalf("wrapped path was clipped or altered: %q", got)
	}
	first, _ := rows.Row(0)
	if !first.First || !first.Metadata || !strings.Contains(first.Text, "+新增") || strings.Contains(first.Text, ".yaml") {
		t.Fatalf("metadata/path hierarchy lost: %+v", first)
	}
	for index := 0; index < rows.Len(); index++ {
		row, ok := rows.Row(index)
		if !ok || row.EventIndex != 0 || uniseg.StringWidth(row.Text) > 24 {
			t.Fatalf("invalid physical row %d: %+v", index, row)
		}
		if index > 0 && row.First {
			t.Fatal("continuation became a separate selectable record")
		}
	}
}

func TestEventRowsStableIDSelectionAfterFilteringTrimmingAndResize(t *testing.T) {
	events := []ChangeEvent{uiTestEvent(10, "/资料/一.txt"), uiTestEvent(20, "/资料/"+strings.Repeat("长", 40)+".yml"), uiTestEvent(30, "/资料/三.txt")}
	var rows eventListRows
	rows.Update(events, []int{0, 1, 2}, []string{"/资料"}, nil, 20, 1)
	start, _ := rows.FirstRow(20)
	for row := start; row < start+3; row++ {
		part, _ := rows.Row(row)
		if part.EventIndex != 1 {
			t.Fatal("wrapped rows no longer identify their logical record")
		}
	}
	rows.Update(events[1:], []int{0, 1}, []string{"/资料"}, nil, 36, 2)
	start, ok := rows.FirstRow(20)
	part, exists := rows.Row(start)
	if !ok || !exists || start != 0 || part.EventIndex != 0 || !part.First {
		t.Fatal("history trimming or resize broke selection by stable event ID")
	}
	if _, old := rows.FirstRow(10); old {
		t.Fatal("trimmed event remained in selection map")
	}
	rows.Update(events[1:], []int{1}, []string{"/资料"}, nil, 36, 3)
	if _, hidden := rows.FirstRow(20); hidden || len(rows.layouts) != 1 {
		t.Fatal("filtered records retained wrapped rows")
	}
}

func TestEventRowsReuseLayoutsAndIgnoreMetricRefreshes(t *testing.T) {
	events := []ChangeEvent{uiTestEvent(1, "/资料/one.txt"), uiTestEvent(2, "/资料/two.txt")}
	var rows eventListRows
	calls := 0
	hidden := func(string) bool { calls++; return false }
	rows.Update(events, []int{0}, []string{"/资料"}, hidden, 40, 1)
	layout := rows.layouts[1]
	if rows.Update(events, []int{0}, []string{"/资料"}, hidden, 40, 1) || calls != 1 {
		t.Fatal("unchanged/metric refresh reprocessed file records")
	}
	rows.Update(events, []int{0, 1}, []string{"/资料"}, hidden, 40, 2)
	if rows.layouts[1] != layout || len(rows.items) != 2 {
		t.Fatal("new events rewrapped unchanged records or expanded a per-line row map")
	}
	rows.Update(nil, nil, nil, nil, 40, 3)
	if rows.Len() != 0 || len(rows.layouts) != 0 || len(rows.first) != 0 {
		t.Fatal("cleared history retained layout references")
	}
	for _, item := range rows.items[:cap(rows.items)] {
		if item.layout != nil {
			t.Fatal("spare row-span capacity retained an old layout")
		}
	}
}

func TestEventRowsCleanControlsWithoutTreatingFilenameAsMarkup(t *testing.T) {
	event := uiTestEvent(5, "/资料/[red]文件\x1b[2J\n.txt")
	var rows eventListRows
	rows.Update([]ChangeEvent{event}, []int{0}, []string{"/资料"}, func(string) bool { return true }, 18, 1)
	path := eventRowsPath(t, &rows, 5)
	if path != "[隐藏] "+CleanText("[red]文件\x1b[2J\n.txt") || strings.ContainsAny(path, "\x1b\n\r") {
		t.Fatalf("unsafe or changed filename: %q", path)
	}
	if !strings.Contains(path, "[red]") {
		t.Fatal("literal markup-looking filename was removed")
	}
}

func TestEventRowsDistinguishMultipleRootsAndDirectoryChanges(t *testing.T) {
	first := uiTestEvent(1, "/工作/项目/main.go")
	second := uiTestEvent(2, "/生活/素材/片段")
	second.After.IsDirectory = true
	var rows eventListRows
	rows.Update([]ChangeEvent{first, second}, []int{-1, 0, 1, 99}, []string{"/工作/项目", "/生活/素材"}, nil, 30, 1)
	if eventRowsPath(t, &rows, 1) != "项目/main.go" || eventRowsPath(t, &rows, 2) != "素材/片段" {
		t.Fatal("multiple monitored locations became ambiguous")
	}
	start, _ := rows.FirstRow(2)
	metadata, _ := rows.Row(start)
	if !strings.HasSuffix(metadata.Text, "—") {
		t.Fatal("directory metadata size was presented as contained file capacity")
	}
	rows.Update([]ChangeEvent{first}, []int{0}, []string{"/工作/项目", "/备份/项目"}, nil, 30, 2)
	if eventRowsPath(t, &rows, 1) != first.Path {
		t.Fatal("same-named roots must retain enough path to distinguish them")
	}
}

func TestEventRowsVeryNarrowPaneNeverDropsGraphemes(t *testing.T) {
	name := "中👩🏽‍💻e\u0301.txt"
	event := uiTestEvent(1, "/资料/"+name)
	var rows eventListRows
	rows.Update([]ChangeEvent{event}, []int{0}, []string{"/资料"}, nil, 1, 1)
	if eventRowsPath(t, &rows, 1) != name {
		t.Fatal("narrow panes discarded part of a filename")
	}
	if _, ok := rows.Row(-1); ok {
		t.Fatal("negative row accepted")
	}
	if _, ok := rows.Row(rows.Len()); ok {
		t.Fatal("row past end accepted")
	}
}
