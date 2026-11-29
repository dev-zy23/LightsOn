package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func uiTestOptions() UIOptions {
	return UIOptions{Roots: []string{"/资料"}, NoColor: true, Settings: Settings{
		EventLimit: 2000, EventByteLimit: 32 << 20, DiffLineLimit: 2000, DiffOutputLineLimit: 1000, DiffMatchWorkLimit: 8000000,
		TextByteLimit: 128 << 10, ReadBufferBytes: 65536, MinimumColumns: 60, MinimumRows: 18,
		SplitMinimumColumns: 110, DiffSplitMinimumColumns: 64, InlineDiffMaxTokens: 1024, InlineDiffWorkLimit: 1048576, VisibilityRuleLimit: 512, PreferenceByteLimit: 262144, RenderIntervalSeconds: 0.2,
		WatchRootLimit: 32, ScanWorkerLimit: 2, CommandOutputByteLimit: 65536, CommandInputByteLimit: 65536,
		ControlDirectory: "/tmp", ControlTimeoutSeconds: 10, ShellPath: "/bin/zsh", ShellStopTimeoutSeconds: 3,
		TerminalScrollbackLines: 1000, TerminalInputByteLimit: 65536, TerminalInputQueueLimit: 64, TerminalCellLimit: 262144,
		TextRetryLimit: 3, TextRetryIntervalSeconds: 1,
	}}
}

func uiTestEvent(id int64, path string) ChangeEvent {
	text := "原始文字\n"
	return ChangeEvent{ID: id, ObservedAt: time.Unix(id, 0), Kind: Added, Path: path,
		After: &FileRecord{Path: path, Bytes: int64(len(text)), Text: &text}}
}

func uiTestScreen(t *testing.T, options UIOptions, width, height int, requests chan<- PerformanceRequest) (*userInterface, tcell.SimulationScreen) {
	t.Helper()
	u := newUserInterface(context.Background(), options, requests, func() {})
	screen := tcell.NewSimulationScreen("UTF-8")
	u.app.SetScreen(screen)
	screen.SetSize(width, height)
	u.app.ForceDraw()
	t.Cleanup(func() { u.app.Stop() })
	return u, screen
}

func uiTestText(screen tcell.SimulationScreen) string {
	cells, width, height := screen.GetContents()
	var output strings.Builder
	for row := 0; row < height; row++ {
		for column := 0; column < width; {
			cell := cells[row*width+column]
			if len(cell.Runes) == 0 {
				output.WriteByte(' ')
			} else {
				for _, r := range cell.Runes {
					output.WriteRune(r)
				}
			}
			_, _, _, cellWidth := screen.GetContent(column, row)
			column += max(1, cellWidth)
		}
		output.WriteByte('\n')
	}
	return output.String()
}

func uiTestKey(u *userInterface, key tcell.Key, r rune) {
	if event := u.handleKey(tcell.NewEventKey(key, r, tcell.ModNone)); event != nil {
		if focused := u.app.GetFocus(); focused != nil {
			if handler := focused.InputHandler(); handler != nil {
				handler(event, func(p tview.Primitive) { u.app.SetFocus(p) })
			}
		}
	}
	u.app.ForceDraw()
}

func TestUINarrowScreenAndPageFocus(t *testing.T) {
	options := uiTestOptions()
	options.History = []ChangeEvent{uiTestEvent(1, "/资料/示例/中文文件.txt")}
	u, screen := uiTestScreen(t, options, 60, 18, nil)
	if text := uiTestText(screen); !strings.Contains(text, "文件变更") || !strings.Contains(text, "示例") {
		t.Fatalf("narrow view lost Chinese paths: %s", text)
	}
	if u.app.GetFocus() != u.eventTable {
		t.Fatal("changes must focus its list")
	}
	uiTestKey(u, tcell.KeyEnter, 0)
	if u.page != 1 || u.app.GetFocus() != u.comparison {
		t.Fatal("Enter must focus the comparison view")
	}
	uiTestKey(u, tcell.KeyEsc, 0)
	if u.page != 0 || u.app.GetFocus() != u.eventTable {
		t.Fatal("Escape must return to the list")
	}
	uiTestKey(u, tcell.KeyRune, '3')
	if u.page != 2 || u.app.GetFocus() != u.processTable {
		t.Fatal("performance must focus its process table")
	}
	uiTestKey(u, tcell.KeyRune, '?')
	if !u.showHelp || u.app.GetFocus() != u.help {
		t.Fatal("help must receive navigation keys")
	}
	screen.SetSize(30, 8)
	u.app.ForceDraw()
	if !u.small || !strings.Contains(uiTestText(screen), "终端太小") {
		t.Fatal("small terminals need a resize hint")
	}
	if width := tview.TaggedStringWidth(uiSafe("[red]中文")); width != 9 {
		t.Fatalf("escaped CJK text has wrong cell width: %d", width)
	}
}

func TestUIMonitorStartsOnPerformancePage(t *testing.T) {
	options := uiTestOptions()
	options.Roots = nil
	requests := make(chan PerformanceRequest, 1)
	u, screen := uiTestScreen(t, options, 60, 18, requests)
	if u.page != 2 || u.app.GetFocus() != u.processTable {
		t.Fatal("monitor must start on the performance page with process focus")
	}
	if !strings.Contains(uiTestText(screen), "系统监控") || !strings.Contains(u.location.GetText(true), "本机") {
		t.Fatal("monitor must identify the local machine without an empty watch location")
	}
	if strings.Contains(u.status.GetText(true), "0项") {
		t.Fatal("monitor must not show filesystem baseline counters")
	}
	if request := <-requests; !request.IncludeProcesses {
		t.Fatal("initial monitor page must request process metrics")
	}
	uiTestKey(u, tcell.KeyRune, '1')
	if u.page != 0 || u.app.GetFocus() != u.eventTable {
		t.Fatal("monitor must retain manual page switching")
	}
	if text := uiTestText(screen); !strings.Contains(text, "未选择目录") || strings.Contains(text, "正在建立基线") {
		t.Fatalf("monitor must explain that no directory is being watched: %s", text)
	}
	if !strings.Contains(u.detail.GetText(true), "lightson watch") {
		t.Fatal("monitor must explain how to start watching files")
	}
}

func TestUIStableSelectionAndPauseDoesNotDiscardEvents(t *testing.T) {
	options := uiTestOptions()
	options.History = []ChangeEvent{uiTestEvent(1, "/资料/一.txt"), uiTestEvent(2, "/资料/二.txt"), uiTestEvent(3, "/资料/三.txt")}
	u, _ := uiTestScreen(t, options, 120, 24, nil)
	if u.selectedID != 3 {
		t.Fatal("initial history must select its newest entry")
	}
	uiTestKey(u, tcell.KeyUp, 0)
	if u.following || u.selectedID != 2 {
		t.Fatalf("Up should freeze on stable ID 2; following=%v ID=%d", u.following, u.selectedID)
	}
	u.inbox.Lock()
	u.inbox.events.add([]ChangeEvent{uiTestEvent(4, "/资料/四.txt")})
	u.inbox.dirty = true
	u.inbox.Unlock()
	u.app.ForceDraw()
	if u.selectedID != 2 || u.unseen != 1 || len(u.history.events) != 4 {
		t.Fatal("background events must be retained without moving paused selection")
	}
	uiTestKey(u, tcell.KeyEnd, 0)
	if !u.following || u.selectedID != 4 || u.unseen != 0 {
		t.Fatal("End must resume following the newest entry")
	}
}

func TestUIEscapesMarkupAndControlCharacters(t *testing.T) {
	options := uiTestOptions()
	options.History = []ChangeEvent{uiTestEvent(1, "/资料/[red]文件\x1b[2J.txt")}
	u, screen := uiTestScreen(t, options, 100, 24, nil)
	u.switchPage(1)
	u.comparison.SetText(uiSafeLines("[red]中文[white]\n正文\x1b[2J文字"))
	u.app.ForceDraw()
	text := uiTestText(screen)
	if !strings.Contains(text, "[red]中文[white]") || !strings.Contains(text, "正文") {
		t.Fatalf("markup must remain visible literal text: %s", text)
	}
	if strings.Contains(text, "\x1b") {
		t.Fatal("untrusted content retained an escape control")
	}
	cells, _, _ := screen.GetContents()
	for _, cell := range cells {
		foreground, _, _ := cell.Style.Decompose()
		if foreground == tcell.ColorRed {
			t.Fatal("NO_COLOR UI allowed user text to inject red styling")
		}
	}
}

func TestUIComparisonScrollsWithoutLosingLinePrefixes(t *testing.T) {
	options := uiTestOptions()
	options.History = []ChangeEvent{uiTestEvent(1, "/资料/正文.txt")}
	u, _ := uiTestScreen(t, options, 60, 18, nil)
	u.switchPage(1)
	lines := make([]string, 50)
	for index := range lines {
		lines[index] = "+ 新增内容"
	}
	u.comparison.SetText(uiSafeLines(strings.Join(lines, "\n")))
	u.app.ForceDraw()
	uiTestKey(u, tcell.KeyPgDn, 0)
	row, _ := u.comparison.GetScrollOffset()
	if row == 0 {
		t.Fatal("PageDown did not scroll comparison content")
	}
	if strings.Contains(u.comparison.GetText(true), "+ +") {
		t.Fatal("renderer duplicated diff prefixes")
	}
	u.following = false
	u.inbox.Lock()
	u.inbox.events.add([]ChangeEvent{uiTestEvent(2, "/资料/后台新增.txt")})
	u.inbox.dirty = true
	u.inbox.Unlock()
	u.app.ForceDraw()
	if after, _ := u.comparison.GetScrollOffset(); after != row {
		t.Fatalf("background events reset a paused comparison scroll: %d -> %d", row, after)
	}
}

func TestUIProcessRequestsOnlyWhileVisibleAndDoNotBlock(t *testing.T) {
	requests := make(chan PerformanceRequest, 8)
	u, _ := uiTestScreen(t, uiTestOptions(), 100, 24, requests)
	<-requests // Initial list page explicitly disables expensive process samples.
	uiTestKey(u, tcell.KeyRune, '3')
	if request := <-requests; !request.IncludeProcesses || request.Sort != "cpu" {
		t.Fatalf("wrong active request: %+v", request)
	}
	uiTestKey(u, tcell.KeyRune, 'm')
	if request := <-requests; request.Sort != "memory" {
		t.Fatalf("wrong sort: %+v", request)
	}
	uiTestKey(u, tcell.KeyTab, 0)
	if request := <-requests; request.IncludeProcesses {
		t.Fatal("background page still requested process sampling")
	}
	u.requests = make(chan PerformanceRequest) // No receiver: this must remain nonblocking.
	u.requestSent = false
	u.requestPerformance()
}

func TestUIHistoryBudgetReleasesTrimmedRecords(t *testing.T) {
	settings := uiTestOptions().Settings
	settings.EventLimit = 2
	buffer := newUIEventBuffer(settings)
	for id := int64(1); id <= 10; id++ {
		buffer.add([]ChangeEvent{uiTestEvent(id, "/资料/记录.txt")})
	}
	if len(buffer.events) != 2 || buffer.events[0].ID != 9 || buffer.events[1].ID != 10 {
		t.Fatal("history count cap lost newest-last order")
	}
	for _, event := range buffer.events[len(buffer.events):cap(buffer.events)] {
		if event.Before != nil || event.After != nil || event.Path != "" {
			t.Fatal("trimmed slice retained old text")
		}
	}
	large := uiTestEvent(11, "/资料/大型文本.txt")
	text := strings.Repeat("x", 4096)
	large.After.Text = &text
	buffer.settings.EventByteLimit = 1024
	buffer.add([]ChangeEvent{large})
	if buffer.bytes > buffer.settings.EventByteLimit || len(buffer.events) != 2 {
		t.Fatal("oversized event exceeded the payload budget or evicted valid records")
	}
}

func TestUIUnknownMetricsAreNotInventedAsZero(t *testing.T) {
	u, screen := uiTestScreen(t, uiTestOptions(), 110, 24, nil)
	u.switchPage(2)
	u.app.ForceDraw()
	if !strings.Contains(uiTestText(screen), "正在读取本机性能") {
		t.Fatal("missing initial sample must remain a loading state")
	}
	u.metric = &MetricsSnapshot{}
	u.refreshStatistics()
	u.app.ForceDraw()
	if text := u.statistics.GetText(true); !strings.Contains(text, "CPU") || !strings.Contains(text, "—") || strings.Contains(text, "0.0%") {
		t.Fatal("unknown metrics should show a dash")
	}
	used, total := uint64(2<<30), uint64(8<<30)
	u.metric.MemoryUsedBytes, u.metric.MemoryTotalBytes = &used, &total
	u.refreshStatistics()
	if text := u.statistics.GetText(true); !strings.Contains(text, uiBytes(used)) || !strings.Contains(text, uiBytes(total)) {
		t.Fatal("valid pointer-valued memory metrics were not displayed")
	}
}

func TestUIHiddenRecordsRemainInHistoryAndCanBeRestored(t *testing.T) {
	options := uiTestOptions()
	store, err := OpenVisibilityStore(filepath.Join(t.TempDir(), VisibilityPreferencesFilename), VisibilityLimits{512, 262144})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.HideDirectory("/资料/忽略"); err != nil {
		t.Fatal(err)
	}
	options.Visibility = store
	options.History = []ChangeEvent{uiTestEvent(1, "/资料/忽略/a.txt"), uiTestEvent(2, "/资料/关注/b.txt")}
	u, _ := uiTestScreen(t, options, 120, 30, nil)
	if len(u.visible) != 1 || u.hiddenCount != 1 || u.selectedID != 2 {
		t.Fatal("hidden events must be filtered without replacing raw history")
	}
	u.following = false
	u.inbox.Lock()
	u.inbox.events.add([]ChangeEvent{uiTestEvent(3, "/资料/忽略/c.txt")})
	u.inbox.dirty = true
	u.inbox.Unlock()
	u.app.ForceDraw()
	if len(u.history.events) != 3 || len(u.visible) != 1 || u.unseen != 0 || u.hiddenCount != 2 {
		t.Fatal("hidden background changes must still be collected without a visible unread badge")
	}
	uiTestKey(u, tcell.KeyRune, 'v')
	u.preferenceWorkers.Wait()
	u.app.ForceDraw()
	if len(u.visible) != 3 || !store.ShowHidden() || u.hiddenCount != 2 {
		t.Fatal("temporarily showing hidden events must preserve their rules and count")
	}
	if err = store.Clear(); err != nil {
		t.Fatal(err)
	}
	u.rebuildVisible()
	u.syncSelection()
	if len(u.visible) != 3 || u.hiddenCount != 0 {
		t.Fatal("removing rules must recover retained records")
	}
}

func TestUIHideDialogPersistsAndDoesNotLoseAllHiddenSelection(t *testing.T) {
	options := uiTestOptions()
	path := filepath.Join(t.TempDir(), VisibilityPreferencesFilename)
	store, err := OpenVisibilityStore(path, VisibilityLimits{512, 262144})
	if err != nil {
		t.Fatal(err)
	}
	options.Visibility = store
	options.History = []ChangeEvent{uiTestEvent(1, "/资料/项目/a.txt")}
	u, screen := uiTestScreen(t, options, 120, 30, nil)
	uiTestKey(u, tcell.KeyRune, 'h')
	if u.dialog == nil || !strings.Contains(uiTestText(screen), "隐藏整个文件夹") {
		t.Fatal("h must offer a folder scope before hiding")
	}
	uiTestKey(u, tcell.KeyRune, '1')
	u.preferenceWorkers.Wait()
	u.app.ForceDraw()
	if len(u.visible) != 0 || u.selectedID != 0 || len(u.history.events) != 1 {
		t.Fatal("hiding the last visible event must leave a recoverable empty view")
	}
	if !strings.Contains(u.detail.GetText(true), "记录已隐藏") {
		t.Fatal("the empty view must explain how to restore hidden records")
	}
	reopened, err := OpenVisibilityStore(path, VisibilityLimits{512, 262144})
	if err != nil || !reopened.IsHidden("/资料/项目/nested/b.txt") || reopened.IsHidden("/资料/项目-old/b.txt") {
		t.Fatalf("hidden scope was not restored accurately: %v", err)
	}
	uiTestKey(u, tcell.KeyRune, 'H')
	if u.dialog == nil {
		t.Fatal("H must remain usable when everything is hidden")
	}
}

func TestUIStatusExplainsCountersAndSplitModeCanSwitch(t *testing.T) {
	options := uiTestOptions()
	options.History = []ChangeEvent{uiTestEvent(1, "/资料/notes.txt")}
	u, screen := uiTestScreen(t, options, 140, 34, nil)
	if !strings.Contains(u.comparison.GetText(true), "修改前") || !strings.Contains(u.comparison.GetText(true), "修改后") {
		t.Fatal("default comparison must identify the two versions")
	}
	uiTestKey(u, tcell.KeyRune, 'd')
	if !u.diffUnified || !strings.Contains(u.comparison.GetTitle(), "统一") {
		t.Fatal("d must enable unified comparison")
	}
	u.watchStatus = WatchStatus{EntryCount: 1234, PendingDirectories: 2, IssueCount: 3, LastIssue: "example access denied"}
	uiTestKey(u, tcell.KeyRune, 's')
	if !u.showHelp || !strings.Contains(u.help.GetText(true), "不是变更次数") || !strings.Contains(u.help.GetText(true), "后台继续监控") {
		t.Fatal("status details must distinguish scan counts from event counts and list following")
	}
	uiTestKey(u, tcell.KeyEsc, 0)
	uiTestKey(u, tcell.KeyRune, '?')
	if !strings.Contains(u.help.GetText(true), "键盘操作") {
		t.Fatal("keyboard help must still work after opening status details")
	}
	_ = screen
}

func TestUIComparisonCacheIsLazyOnPerformancePage(t *testing.T) {
	options := uiTestOptions()
	options.History = []ChangeEvent{uiTestEvent(1, "/资料/notes.txt")}
	u, _ := uiTestScreen(t, options, 140, 34, nil)
	first := u.comparisonModel
	u.refreshDetail()
	uiTestKey(u, tcell.KeyEnd, 0)
	if u.comparisonModel != first {
		t.Fatal("the same selected event must reuse its diff model")
	}
	uiTestKey(u, tcell.KeyRune, '3')
	u.inbox.Lock()
	u.inbox.events.add([]ChangeEvent{uiTestEvent(2, "/资料/new.txt")})
	u.inbox.dirty = true
	u.inbox.Unlock()
	u.app.ForceDraw()
	if u.selectedID != 2 || u.comparisonModel != first || u.comparisonEventID != 1 {
		t.Fatal("performance must keep receiving changes without building a hidden comparison")
	}
	uiTestKey(u, tcell.KeyRune, '1')
	if u.comparisonEventID != 2 || !strings.Contains(u.detail.GetText(true), "new.txt") {
		t.Fatal("returning to files must lazily build the latest selected comparison")
	}
}
