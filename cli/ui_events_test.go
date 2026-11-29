package cli

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
)

func leftEventText(screen tcell.SimulationScreen, columns int) string {
	_, height := screen.Size()
	var text strings.Builder
	for row := 0; row < height; row++ {
		for column := 0; column < columns; {
			main, combining, _, width := screen.GetContent(column, row)
			text.WriteRune(main)
			for _, r := range combining {
				text.WriteRune(r)
			}
			column += max(1, width)
		}
		text.WriteByte('\n')
	}
	return text.String()
}

func TestUIEventPathWrapsAndScrollsWithoutChangingSelectedFile(t *testing.T) {
	options := uiTestOptions()
	path := "/资料/" + strings.Repeat("很长的文件夹名/", 90) + "ExampleApp.yml"
	options.History = []ChangeEvent{uiTestEvent(1, path)}
	u, screen := uiTestScreen(t, options, 120, 18, nil)
	u.ensureEventRows()
	var reconstructed strings.Builder
	for row := 0; row < u.eventRows.Len(); row++ {
		item, _ := u.eventRows.Row(row)
		if !item.Metadata {
			reconstructed.WriteString(item.PathSegment)
		}
	}
	if reconstructed.String() != strings.TrimPrefix(path, "/资料/") {
		t.Fatal("left path wrapping must retain every character")
	}
	for range 20 {
		uiTestKey(u, tcell.KeyPgDn, 0)
	}
	if !strings.Contains(leftEventText(screen, 60), "ExampleApp.yml") || u.selectedID != 1 {
		t.Fatalf("path tail must be reachable without selecting a different file:\n%s", leftEventText(screen, 60))
	}
	screen.SetSize(80, 18)
	u.app.ForceDraw()
	if u.selectedID != 1 || u.eventRows.width != 78 {
		t.Fatal("resizing must rewrap paths and retain file selection")
	}
}
