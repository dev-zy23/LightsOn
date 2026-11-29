package cli

import (
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// RunUI owns terminal presentation. Watchers and samplers continue independently
// when the user pauses following or reads an older event.
func RunUI(ctx context.Context, options UIOptions, updates <-chan WatchUpdate, metrics <-chan MetricsSnapshot, requests chan<- PerformanceRequest, cancel context.CancelFunc) error {
	if ctx.Err() != nil {
		return nil
	}
	runCtx, stop := context.WithCancel(ctx)
	u := newUserInterface(runCtx, options, requests, func() {
		if cancel != nil {
			cancel()
		}
		stop()
	})
	screen, err := tcell.NewScreen()
	if err != nil {
		stop()
		return err
	}
	screen = NewPasteScreen(screen)
	if err = screen.Init(); err != nil {
		screen.Fini()
		stop()
		return err
	}
	u.app.SetScreen(screen)
	screen.EnablePaste()
	screen.EnableMouse()
	finished := make(chan struct{})
	var worker sync.WaitGroup
	u.startComparisonWorker(runCtx, &worker)
	worker.Add(1)
	go func() {
		defer worker.Done()
		ticker := time.NewTicker(seconds(options.Settings.RenderIntervalSeconds))
		defer ticker.Stop()
		for {
			select {
			case update, ok := <-updates:
				if !ok {
					updates = nil
					continue
				}
				u.inbox.Lock()
				u.inbox.events.add(update.Events)
				if update.Status.Phase != "" {
					status := update.Status
					u.inbox.status = &status
				}
				if update.RootsChanged {
					roots := slices.Clone(update.Roots)
					u.inbox.roots = &roots
				}
				if update.Notice != "" {
					notice := update.Notice
					u.inbox.notice = &notice
				}
				u.inbox.dirty = true
				u.inbox.Unlock()
			case sample, ok := <-metrics:
				if !ok {
					metrics = nil
					continue
				}
				u.inbox.Lock()
				u.inbox.metrics = &sample
				u.inbox.dirty = true
				u.inbox.Unlock()
			case <-ticker.C:
				u.inbox.Lock()
				if u.inbox.dirty && !u.inbox.wakePending && u.inbox.screen != nil {
					// PostEvent is nonblocking. A full terminal queue already has work
					// which will draw and drain the inbox; never accumulate UI jobs.
					u.inbox.wakePending = u.inbox.screen.PostEvent(tcell.NewEventKey(tcell.KeyF64, 0, tcell.ModNone)) == nil
				}
				u.inbox.Unlock()
			case <-runCtx.Done():
				select {
				case <-u.started:
					u.app.Stop()
				case <-finished:
				}
				return
			case <-finished:
				return
			}
		}
	}()
	defer func() {
		stop()
		close(finished)
		if u.terminalSession != nil {
			_ = u.terminalSession.Close()
		}
		worker.Wait()
		u.preferenceWorkers.Wait()
	}()
	return u.app.Run()
}

const uiHelpText = `键盘操作

Tab / 1 2 3    切换页面
↑ ↓ / j k      选择记录、滚动内容
PgUp / PgDn    翻页
Enter / →      查看所选文件对比
d              切换左右并排 / 统一对比
h              隐藏所选文件或文件夹
H              管理隐藏规则、取消隐藏
v              显示 / 收起已隐藏记录
s              查看监控状态与读取提示
r              管理监听目录，可添加多个
:              页面内终端；原生 Shell 按键，exit / Ctrl+D 返回
p              停留当前记录 / 恢复自动定位最新
Home / End     最早 / 最新记录（变更页）
c m n i        进程按 CPU / 内存 / 名称 / PID 排序
?              打开或关闭帮助
q / Ctrl+C     退出并恢复终端

状态说明
已索引：已记录的文件和文件夹总数，不是变更次数。
待核对：等待读取的目录数，收到变化时可能短暂上升。
读取提示：本次运行累计读取异常次数；详情见 s。
停留当前记录：后台继续监控，不再自动跳到最新一行。
隐藏只影响交互列表，后台继续记录；H 可随时恢复。
大小未变表示字节数相同，内容仍可能发生变化。`

// UI history budgets count retained structs and string payloads conservatively;
// they are not a hard cap on the Go heap or total process RSS.
type uiEventBuffer struct {
	events   []ChangeEvent
	bytes    int
	settings Settings
}

func newUIEventBuffer(settings Settings) uiEventBuffer { return uiEventBuffer{settings: settings} }
func uiEventBytes(event ChangeEvent) int {
	size := int(unsafe.Sizeof(event)) + len(event.Path) + len(event.Note)
	for _, record := range []*FileRecord{event.Before, event.After} {
		if record != nil {
			size += int(unsafe.Sizeof(*record)) + len(record.Path) + len(record.TextNote)
			if record.Text != nil {
				size += len(*record.Text)
			}
		}
	}
	return size
}
func (b *uiEventBuffer) add(events []ChangeEvent) {
	for _, event := range events {
		if uiEventBytes(event) > b.settings.EventByteLimit {
			continue
		}
		b.events = append(b.events, event)
		b.bytes += uiEventBytes(event)
		remove := 0
		for len(b.events)-remove > b.settings.EventLimit || b.bytes > b.settings.EventByteLimit {
			b.bytes -= uiEventBytes(b.events[remove])
			remove++
		}
		if remove > 0 {
			remaining := copy(b.events, b.events[remove:])
			clear(b.events[remaining:])
			b.events = b.events[:remaining]
		}
	}
}

type uiInbox struct {
	sync.Mutex
	events             uiEventBuffer
	status             *WatchStatus
	metrics            *MetricsSnapshot
	preferenceResult   *uiPreferenceResult
	workspaceResult    *uiWorkspaceResult
	roots              *[]string
	notice             *string
	comparison         *comparisonResult
	screen             tcell.Screen
	dirty, wakePending bool
}

type userInterface struct {
	ctx                                                                                   context.Context
	options                                                                               UIOptions
	requests                                                                              chan<- PerformanceRequest
	quit                                                                                  func()
	app                                                                                   *tview.Application
	root, content, changes, performance                                                   *tview.Flex
	heading, tabs, location, status, footer, detail, comparison, statistics, help, resize *tview.TextView
	eventTable, processTable                                                              *tview.Table
	history                                                                               uiEventBuffer
	visible                                                                               []int
	hiddenCount                                                                           int
	comparisonModel                                                                       *Comparison
	comparisonEventID                                                                     int64
	renderedComparisonID                                                                  int64
	renderedComparisonWidth                                                               int
	renderedUnified                                                                       bool
	diffUnified                                                                           bool
	dialog                                                                                *tview.List
	dialogNote                                                                            *tview.TextView
	notice                                                                                string
	preferenceBusy                                                                        bool
	preferenceWorkers                                                                     sync.WaitGroup
	selectedID                                                                            int64
	following                                                                             bool
	unseen                                                                                int
	page, width, height                                                                   int
	showHelp, small, rebuilding                                                           bool
	processSort                                                                           string
	lastRequest                                                                           PerformanceRequest
	requestSent                                                                           bool
	watchStatus                                                                           WatchStatus
	metric                                                                                *MetricsSnapshot
	processes                                                                             []ProcessMetric
	inbox                                                                                 uiInbox
	started                                                                               chan struct{}
	startOnce                                                                             sync.Once
	pathPanel                                                                             *tview.Flex
	pathNote                                                                              *tview.TextView
	pathInput                                                                             *tview.InputField
	pathBase                                                                              string
	pathEntryOpen, rootBusy                                                               bool
	terminalSession                                                                       *TerminalSession
	terminalPane                                                                          *terminalPane
	terminalRoot                                                                          *tview.Flex
	terminalOpen                                                                          bool
	eventRows                                                                             eventListRows
	eventRevision                                                                         uint64
	comparisonJobs                                                                        chan comparisonRequest
	comparisonPendingID                                                                   int64
}

func newUserInterface(ctx context.Context, options UIOptions, requests chan<- PerformanceRequest, quit func()) *userInterface {
	_, environmentNoColor := os.LookupEnv("NO_COLOR")
	options.NoColor = options.NoColor || environmentNoColor
	u := &userInterface{ctx: ctx, options: options, requests: requests, quit: quit, app: tview.NewApplication(),
		following: true, processSort: "cpu", history: newUIEventBuffer(options.Settings), started: make(chan struct{})}
	if len(options.Roots) == 0 {
		u.page = 2
	}
	u.inbox.events = newUIEventBuffer(options.Settings)
	u.history.add(options.History)
	u.rebuildVisible()
	if len(u.visible) > 0 {
		u.selectedID = u.history.events[u.visible[len(u.visible)-1]].ID
	}
	u.notice = options.VisibilityError
	newText := func(scroll bool) *tview.TextView {
		view := tview.NewTextView().SetDynamicColors(true).SetWrap(false).SetScrollable(scroll).SetTextColor(tcell.ColorDefault)
		view.SetBackgroundColor(tcell.ColorDefault)
		return view
	}
	u.heading, u.tabs, u.location, u.status, u.footer = newText(false), newText(false), newText(false), newText(false), newText(false)
	u.detail, u.comparison, u.statistics, u.help, u.resize = newText(true), newText(true), newText(false), newText(true), newText(false)
	u.help.SetWrap(true)
	u.eventTable = tview.NewTable().SetFixed(1, 0).SetSelectable(true, false).SetContent(&eventTableContent{ui: u})
	u.processTable = tview.NewTable().SetFixed(1, 0).SetSelectable(true, false).SetContent(&processTableContent{ui: u})
	for _, table := range []*tview.Table{u.eventTable, u.processTable} {
		table.SetBackgroundColor(tcell.ColorDefault)
		table.SetSelectedStyle(tcell.StyleDefault.Reverse(true))
	}
	for _, box := range []*tview.Box{u.eventTable.Box, u.detail.Box, u.comparison.Box, u.processTable.Box} {
		box.SetBorder(!options.ASCII).SetBorderColor(tcell.ColorDefault).SetTitleColor(tcell.ColorDefault).SetBackgroundColor(tcell.ColorDefault)
	}
	u.eventTable.SetTitle(" 文件变更 ")
	u.detail.SetTitle(" 所选文件 ")
	u.comparison.SetTitle(" 内容对比 ")
	u.processTable.SetTitle(" 进程资源 ")
	u.eventTable.SetSelectionChangedFunc(func(row, _ int) {
		if !u.rebuilding && row > 0 {
			u.ensureEventRows()
			item, ok := u.eventRows.Row(row - 1)
			if !ok {
				return
			}
			u.selectedID = u.history.events[item.EventIndex].ID
			u.refreshDetail()
		}
	})
	u.changes = tview.NewFlex()
	u.performance = tview.NewFlex().SetDirection(tview.FlexRow)
	u.content = tview.NewFlex()
	u.root = tview.NewFlex().SetDirection(tview.FlexRow)
	for _, flex := range []*tview.Flex{u.root, u.content, u.changes, u.performance} {
		flex.SetBackgroundColor(tcell.ColorDefault)
	}
	for _, view := range []*tview.TextView{u.heading, u.tabs, u.location, u.status} {
		u.root.AddItem(view, 1, 0, false)
	}
	u.root.AddItem(u.content, 0, 1, true).AddItem(u.footer, 1, 0, false)
	u.help.SetText(uiSafeLines(uiHelpText))
	u.app.SetRoot(u.root, true).SetFocus(u.eventTable).SetInputCapture(u.handleKey).EnablePaste(true).EnableMouse(true)
	if u.page == 2 {
		u.app.SetFocus(u.processTable)
	}
	u.app.SetBeforeDrawFunc(func(screen tcell.Screen) bool {
		u.inbox.Lock()
		u.inbox.screen = screen
		u.inbox.Unlock()
		u.startOnce.Do(func() { close(u.started) })
		u.drainInbox()
		width, height := screen.Size()
		if width != u.width || height != u.height {
			u.width, u.height = width, height
			u.layout()
			u.syncSelection()
			u.refreshStatistics()
			u.renderComparison(false)
		}
		u.refreshChrome()
		u.requestPerformance()
		return false
	})
	u.syncSelection()
	u.refreshDetail()
	return u
}

func uiSafe(text string) string {
	return tview.Escape(strings.NewReplacer("\n", "\\n", "\r", "\\r").Replace(CleanText(text)))
}
func uiSafeLines(text string) string {
	lines := strings.Split(text, "\n")
	for index := range lines {
		lines[index] = uiSafe(lines[index])
	}
	return strings.Join(lines, "\n")
}
func (u *userInterface) colored(text, color string) string {
	if u.options.NoColor {
		return uiSafe(text)
	}
	return "[" + color + "]" + uiSafe(text) + "[-]"
}
func (u *userInterface) layout() {
	u.small = u.width < u.options.Settings.MinimumColumns || u.height < u.options.Settings.MinimumRows
	u.content.Clear()
	if u.small {
		u.resize.SetText(uiSafeLines(fmt.Sprintf("终端太小，请放大窗口。\n至少 %d 列 × %d 行；当前 %d × %d", u.options.Settings.MinimumColumns, u.options.Settings.MinimumRows, u.width, u.height)))
		u.content.AddItem(u.resize, 0, 1, false)
		return
	}
	if u.terminalOpen {
		u.content.AddItem(u.terminalRoot, 0, 1, true)
		return
	}
	if u.pathEntryOpen {
		u.content.AddItem(u.pathPanel, 0, 1, true)
		return
	}
	if u.showHelp {
		u.content.AddItem(u.help, 0, 1, false)
		return
	}
	if u.dialog != nil {
		panel := tview.NewFlex().SetDirection(tview.FlexRow).
			AddItem(u.dialogNote, 3, 0, false).AddItem(u.dialog, 0, 1, true)
		panel.SetBackgroundColor(tcell.ColorDefault)
		u.content.AddItem(panel, 0, 1, true)
		return
	}
	switch u.page {
	case 0:
		u.changes.Clear().AddItem(u.eventTable, 0, 1, true)
		if u.width >= u.options.Settings.SplitMinimumColumns {
			u.changes.AddItem(u.detail, 0, 1, false)
		}
		u.content.AddItem(u.changes, 0, 1, true)
	case 1:
		u.content.AddItem(u.comparison, 0, 1, true)
	case 2:
		statisticsRows := DashboardHeight(u.width, u.height-5)
		u.performance.Clear().AddItem(u.statistics, statisticsRows, 0, false).AddItem(u.processTable, 0, 1, true)
		u.content.AddItem(u.performance, 0, 1, true)
	}
}

func (u *userInterface) refreshChrome() {
	u.heading.SetText(u.colored("开灯 CLI · LightsOn CLI "+u.options.Version, "aqua"))
	labels := []string{"文件变更", "内容对比", "性能监控"}
	var tabs []string
	for index, label := range labels {
		text := fmt.Sprintf(" %d %s ", index+1, label)
		if index == u.page {
			tabs = append(tabs, u.colored("["+strings.TrimSpace(text)+"]", "aqua"))
		} else {
			tabs = append(tabs, uiSafe(text))
		}
	}
	u.tabs.SetText(strings.Join(tabs, "  "))
	location := strings.Join(u.options.Roots, " · ")
	if len(u.options.Roots) == 0 {
		location = "本机"
	}
	u.location.SetText(uiSafe("位置 " + location))
	follow := "自动定位最新"
	if !u.following {
		follow = fmt.Sprintf("停留当前记录 · 新增%d条", u.unseen)
	}
	phase := u.watchStatus.Phase
	if phase == "" {
		phase = "准备"
	}
	status := fmt.Sprintf("%s · 已索引%d项 · 待核对%d目录 · 读取提示%d次 · %s", phase,
		u.watchStatus.EntryCount, u.watchStatus.PendingDirectories, u.watchStatus.IssueCount, follow)
	if u.width < 100 {
		status = fmt.Sprintf("%s · 待核对%d · 提示%d · %s", phase, u.watchStatus.PendingDirectories, u.watchStatus.IssueCount, follow)
	}
	if u.options.Visibility != nil {
		status += fmt.Sprintf(" · 已隐藏%d条", u.hiddenCount)
		if u.options.Visibility.ShowHidden() {
			status += "（已显示）"
		}
	}
	if len(u.options.Roots) == 0 {
		status = "系统监控"
		if u.metric != nil && !u.metric.Timestamp.IsZero() {
			status += " · 最近采样 " + u.metric.Timestamp.Format("15:04:05")
		}
	}
	u.status.SetText(uiSafe(status))
	footer := "r目录 :终端 1/2/3切页 h隐藏 ?帮助 q退出"
	if u.width >= 100 {
		footer = "r 目录  : 终端  1/2/3 切页  Enter 对比  d 模式  h 隐藏  H 管理  v 显隐  p 停留  ? 帮助  q 退出"
	}
	if u.page == 2 {
		footer = "r目录 :终端 1/2/3切页 c/m/n/i排序 s状态 ?帮助 q退出"
	}
	if u.dialog != nil {
		footer = "↑↓ 选择  Enter 确认  Esc 返回  q 退出"
	} else if u.showHelp {
		footer = "↑↓ / PgUp / PgDn 滚动  Esc 返回  q 退出"
	}
	if u.pathEntryOpen {
		footer = "Enter添加 Esc返回 Ctrl+C退出"
		if u.rootBusy {
			footer = "正在保存监听目录 · Esc返回，后台继续处理"
		}
	}
	if u.terminalOpen {
		footer = "Shell 原生按键 · exit/Ctrl+D退出终端 · 点击返回保留会话 · Shift+PgUp/PgDn历史"
	}
	if u.notice != "" {
		footer = u.notice
	}
	u.footer.SetText(uiSafe(footer))
}

func (u *userInterface) drainInbox() {
	u.inbox.Lock()
	events, status, metric, preference, workspace := u.inbox.events.events, u.inbox.status, u.inbox.metrics, u.inbox.preferenceResult, u.inbox.workspaceResult
	roots, notice := u.inbox.roots, u.inbox.notice
	comparison := u.inbox.comparison
	u.inbox.events = newUIEventBuffer(u.options.Settings)
	u.inbox.status = nil
	u.inbox.metrics = nil
	u.inbox.preferenceResult = nil
	u.inbox.workspaceResult = nil
	u.inbox.roots = nil
	u.inbox.notice = nil
	u.inbox.comparison = nil
	u.inbox.dirty = false
	u.inbox.wakePending = false
	u.inbox.Unlock()
	if workspace != nil {
		u.applyWorkspaceResult(workspace)
	}
	if roots != nil {
		u.options.Roots = slices.Clone(*roots)
		u.rebuildVisible()
		u.syncSelection()
		u.refreshDetail()
		u.refreshRootForm("")
	}
	if notice != nil {
		u.notice = *notice
	}
	if preference != nil {
		u.preferenceBusy = false
		if preference.err != nil {
			u.notice = "隐藏设置未保存：" + preference.err.Error()
		} else {
			u.notice = preference.message
		}
		u.rebuildVisible()
		u.syncSelection()
		u.refreshDetail()
	}
	if status != nil {
		u.watchStatus = *status
		if u.selectedEvent() == nil {
			u.refreshDetail()
		}
	}
	if len(events) > 0 {
		ids := make(map[int64]struct{}, len(u.history.events))
		for _, event := range u.history.events {
			ids[event.ID] = struct{}{}
		}
		fresh := events[:0]
		for _, event := range events {
			if _, exists := ids[event.ID]; !exists {
				fresh = append(fresh, event)
				ids[event.ID] = struct{}{}
			}
		}
		if !u.following {
			for _, event := range fresh {
				if u.eventVisible(event) {
					u.unseen++
				}
			}
		}
		previousSelection := u.selectedID
		u.history.add(fresh)
		u.rebuildVisible()
		u.syncSelection()
		if u.selectedID != previousSelection {
			u.refreshDetail()
		}
	}
	if metric != nil {
		u.metric = metric
		u.sortProcesses()
		u.refreshStatistics()
	}
	u.applyComparison(comparison)
}

func (u *userInterface) syncSelection() {
	index := -1
	for position, row := range u.visible {
		event := u.history.events[row]
		if event.ID == u.selectedID {
			index = position
			break
		}
	}
	if u.following {
		index = len(u.visible) - 1
	}
	if index < 0 && len(u.visible) > 0 {
		index = 0
	}
	u.rebuilding = true
	if index >= 0 {
		u.selectedID = u.history.events[u.visible[index]].ID
		if u.page == 0 && !u.showHelp && u.dialog == nil && !u.pathEntryOpen && !u.terminalOpen && u.width > 0 {
			u.ensureEventRows()
			if row, ok := u.eventRows.FirstRow(u.selectedID); ok {
				u.eventTable.Select(row+1, 0)
			}
		}
	} else {
		u.selectedID = 0
	}
	u.rebuilding = false
}
func (u *userInterface) selectedEvent() *ChangeEvent {
	for index := range u.history.events {
		if u.history.events[index].ID == u.selectedID {
			return &u.history.events[index]
		}
	}
	return nil
}
func (u *userInterface) refreshDetail() {
	if u.page == 2 || u.showHelp || u.dialog != nil || u.pathEntryOpen || u.terminalOpen {
		return
	}
	event := u.selectedEvent()
	if event == nil {
		u.comparisonModel = nil
		u.comparisonPendingID = 0
		u.renderedComparisonWidth = 0
		message := "正在建立基线；完成后记录文件变更。"
		if u.watchStatus.BaselineReady {
			message = "尚无文件变更。"
		}
		if len(u.options.Roots) == 0 {
			message = "未选择监控目录。按 r 设置，或按 : 在页面内终端查找后用 lightson add 路径 添加。也可使用 lightson watch 目录。"
		} else if len(u.history.events) > 0 && len(u.visible) == 0 {
			message = "记录已隐藏。按 v 显示隐藏记录，或按 H 取消隐藏。"
		}
		u.detail.SetText(uiSafe(message))
		u.comparison.SetText(uiSafe(message))
		return
	}
	if u.comparisonModel != nil && u.comparisonEventID == event.ID {
		u.renderComparison(false)
		return
	}
	if u.comparisonJobs != nil {
		u.requestComparison(*event)
		return
	}
	model := BuildComparison(*event, u.options.Settings)
	u.comparisonModel = &model
	u.comparisonEventID = event.ID
	u.renderComparison(true)
}

func (u *userInterface) renderComparison(reset bool) {
	if u.comparisonModel == nil || u.page == 2 || u.showHelp || u.dialog != nil || u.pathEntryOpen || u.terminalOpen {
		return
	}
	if !reset && u.renderedComparisonID == u.comparisonEventID && u.renderedComparisonWidth == u.width && u.renderedUnified == u.diffUnified {
		return
	}
	render := RenderComparison
	mode := "左右对比"
	if u.diffUnified {
		render, mode = RenderComparisonUnified, "统一对比"
	}
	u.detail.SetTitle(" " + mode + " · Enter 放大 ")
	u.comparison.SetTitle(" " + mode + " · d 切换 ")
	for _, item := range []struct {
		view  *tview.TextView
		width int
	}{{u.detail, u.width - u.width/2 - u.borderColumns()}, {u.comparison, u.width - u.borderColumns()}} {
		row, column := item.view.GetScrollOffset()
		item.view.SetText(render(*u.comparisonModel, max(8, item.width), u.options.ASCII, u.options.NoColor))
		if reset {
			item.view.ScrollToBeginning()
		} else {
			item.view.ScrollTo(row, column)
		}
	}
	u.renderedComparisonID, u.renderedComparisonWidth, u.renderedUnified = u.comparisonEventID, u.width, u.diffUnified
}

func (u *userInterface) switchPage(page int) {
	u.page = (page + 3) % 3
	u.showHelp = false
	u.dialog = nil
	u.pathEntryOpen = false
	u.terminalOpen = false
	u.layout()
	u.syncSelection()
	u.refreshDetail()
	switch u.page {
	case 0:
		u.app.SetFocus(u.eventTable)
	case 1:
		u.app.SetFocus(u.comparison)
	case 2:
		u.app.SetFocus(u.processTable)
	}
	u.requestPerformance()
}
func (u *userInterface) requestPerformance() {
	request := PerformanceRequest{IncludeProcesses: u.page == 2 && !u.showHelp && u.dialog == nil && !u.pathEntryOpen && !u.terminalOpen && !u.small, Sort: u.processSort}
	if u.requestSent && request == u.lastRequest {
		return
	}
	select {
	case <-u.ctx.Done():
	case u.requests <- request:
		u.lastRequest = request
		u.requestSent = true
	default:
	}
}
func (u *userInterface) handleKey(event *tcell.EventKey) *tcell.EventKey {
	if event.Key() == tcell.KeyF64 {
		u.refreshTerminalState()
		return nil
	}
	if u.terminalOpen {
		// tview stops on the original Ctrl+C event. A replacement preserves
		// the native control key for the child PTY without stopping the app.
		if event.Key() == tcell.KeyCtrlC {
			return tcell.NewEventKey(event.Key(), event.Rune(), event.Modifiers())
		}
		return event
	}
	if event.Key() == tcell.KeyCtrlC {
		u.quit()
		return nil
	}
	if u.pathEntryOpen {
		if event.Key() == tcell.KeyEsc {
			u.pathEntryOpen = false
			u.showRootManager()
			return nil
		}
		return event
	}
	if event.Key() == tcell.KeyRune && event.Rune() == 'q' {
		u.quit()
		return nil
	}
	u.notice = ""
	if u.dialog != nil {
		if event.Key() == tcell.KeyEsc || event.Key() == tcell.KeyLeft {
			u.closeDialog()
			return nil
		}
		return event
	}
	if event.Key() == tcell.KeyTab {
		u.switchPage(u.page + 1)
		return nil
	}
	if event.Key() == tcell.KeyBacktab {
		u.switchPage(u.page - 1)
		return nil
	}
	if event.Key() == tcell.KeyRune {
		switch event.Rune() {
		case 'r':
			u.showRootManager()
			return nil
		case ':':
			u.openUserShell()
			return nil
		case '1', '2', '3':
			u.switchPage(int(event.Rune() - '1'))
			return nil
		case '?':
			u.showHelp = !u.showHelp
			if u.showHelp {
				u.help.SetText(uiSafeLines(uiHelpText))
			}
			u.layout()
			if u.showHelp {
				u.app.SetFocus(u.help)
			} else {
				u.refreshDetail()
				switch u.page {
				case 0:
					u.app.SetFocus(u.eventTable)
				case 1:
					u.app.SetFocus(u.comparison)
				case 2:
					u.app.SetFocus(u.processTable)
				}
			}
			u.requestPerformance()
			return nil
		case 'p':
			u.following = !u.following
			if u.following {
				u.unseen = 0
				u.syncSelection()
				u.refreshDetail()
			}
			return nil
		case 'h':
			if u.page != 2 && !u.showHelp {
				u.showHideDialog()
				return nil
			}
		case 'H':
			u.showVisibilityManager()
			return nil
		case 'v':
			u.toggleHidden()
			return nil
		case 's':
			u.showStatusDialog()
			return nil
		case 'd':
			if u.page != 2 && !u.showHelp {
				u.diffUnified = !u.diffUnified
				u.renderComparison(true)
				return nil
			}
		case 'c', 'm', 'n', 'i':
			if u.page == 2 && !u.showHelp {
				u.processSort = map[rune]string{'c': "cpu", 'm': "memory", 'n': "name", 'i': "pid"}[event.Rune()]
				u.sortProcesses()
				u.requestPerformance()
				u.refreshStatistics()
				return nil
			}
		case 'j':
			event = tcell.NewEventKey(tcell.KeyDown, 0, tcell.ModNone)
		case 'k':
			event = tcell.NewEventKey(tcell.KeyUp, 0, tcell.ModNone)
		}
	}
	if event.Key() == tcell.KeyEsc || event.Key() == tcell.KeyLeft {
		if u.showHelp {
			u.showHelp = false
			u.switchPage(u.page)
		} else {
			u.switchPage(0)
		}
		return nil
	}
	if !u.showHelp && u.page == 0 {
		switch event.Key() {
		case tcell.KeyPgUp, tcell.KeyPgDn:
			u.scrollEventRows(event.Key())
			return nil
		case tcell.KeyEnter, tcell.KeyRight:
			u.switchPage(1)
			return nil
		case tcell.KeyUp, tcell.KeyHome:
			u.following = false
		case tcell.KeyEnd:
			u.following = true
			u.unseen = 0
			u.syncSelection()
			u.refreshDetail()
			return nil
		}
	}
	return event
}

func (u *userInterface) sortProcesses() {
	if u.metric == nil {
		return
	}
	u.processes = append(u.processes[:0], u.metric.Processes...)
	sort.SliceStable(u.processes, func(i, j int) bool {
		a, b := u.processes[i], u.processes[j]
		switch u.processSort {
		case "memory":
			if a.MemoryBytes != b.MemoryBytes {
				return a.MemoryBytes > b.MemoryBytes
			}
		case "name":
			if a.Name != b.Name {
				return a.Name < b.Name
			}
		case "pid":
			return a.PID < b.PID
		default:
			av, bv := -1.0, -1.0
			if a.CPUPercent != nil {
				av = *a.CPUPercent
			}
			if b.CPUPercent != nil {
				bv = *b.CPUPercent
			}
			if av != bv {
				return av > bv
			}
		}
		return a.PID < b.PID
	})
}
func uiPercent(value *float64) string {
	if value == nil || math.IsNaN(*value) || math.IsInf(*value, 0) || *value < 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f%%", *value)
}
func uiBytes(value uint64) string {
	if value > math.MaxInt64 {
		return fmt.Sprintf("%.1f EiB", float64(value)/(1<<60))
	}
	return FormatBytes(int64(value))
}
func (u *userInterface) refreshStatistics() {
	u.statistics.SetText(RenderDashboard(u.metric, u.width, DashboardHeight(u.width, u.height-5), u.options.ASCII, u.options.NoColor, u.processSort))
}

// Virtual table content creates cells only for visible rows. It does not build
// another widget tree or duplicate retained file text for every event.
type eventTableContent struct {
	tview.TableContentReadOnly
	ui *userInterface
}

func (c *eventTableContent) GetRowCount() int {
	c.ui.ensureEventRows()
	return max(2, c.ui.eventRows.Len()+1)
}
func (c *eventTableContent) GetColumnCount() int { return 1 }
func (c *eventTableContent) GetCell(row, column int) *tview.TableCell {
	if column != 0 {
		return nil
	}
	if row == 0 {
		return tview.NewTableCell("时间 · 变化 · 大小 / 文件路径").SetSelectable(false).SetTextColor(tcell.ColorDefault)
	}
	if row == 1 && len(c.ui.visible) == 0 {
		text := "正在建立基线"
		if c.ui.watchStatus.BaselineReady {
			text = "尚无文件变更"
		}
		if len(c.ui.options.Roots) == 0 {
			text = "未选择目录"
		} else if len(c.ui.history.events) > 0 {
			text = "记录已隐藏 · H 管理"
		}
		return tview.NewTableCell(uiSafe(text)).SetSelectable(false).SetTextColor(tcell.ColorDefault)
	}
	c.ui.ensureEventRows()
	item, ok := c.ui.eventRows.Row(row - 1)
	if !ok {
		return nil
	}
	event := c.ui.history.events[item.EventIndex]
	text := uiSafe(item.Text)
	if item.Metadata && !c.ui.options.NoColor {
		color := "yellow"
		switch event.Kind {
		case Added:
			color = "green"
		case Deleted:
			color = "red"
		}
		label := event.Kind.Symbol() + event.Kind.Title()
		if before, after, found := strings.Cut(item.Text, label); found {
			text = uiSafe(before) + c.ui.colored(label, color) + uiSafe(after)
		}
	}
	return tview.NewTableCell(text).SetExpansion(1).SetMaxWidth(c.ui.eventPaneWidth()).
		SetSelectable(item.First).SetTextColor(tcell.ColorDefault)
}

type processTableContent struct {
	tview.TableContentReadOnly
	ui *userInterface
}

func (c *processTableContent) GetRowCount() int    { return len(c.ui.processes) + 1 }
func (c *processTableContent) GetColumnCount() int { return 4 }
func (c *processTableContent) GetCell(row, column int) *tview.TableCell {
	if row == 0 {
		return tview.NewTableCell([]string{"进程", "CPU", "常驻内存", "PID"}[column]).SetSelectable(false).SetTextColor(tcell.ColorDefault)
	}
	if row < 1 || row > len(c.ui.processes) {
		return nil
	}
	process := c.ui.processes[row-1]
	value := []string{process.Name, uiPercent(process.CPUPercent), uiBytes(process.MemoryBytes), fmt.Sprint(process.PID)}[column]
	cell := tview.NewTableCell(uiSafe(value)).SetTextColor(tcell.ColorDefault)
	if column == 0 {
		_, _, width, _ := c.ui.processTable.GetInnerRect()
		cell.SetExpansion(1).SetMaxWidth(max(8, width-30))
	} else {
		cell.SetAlign(tview.AlignRight)
	}
	return cell
}
