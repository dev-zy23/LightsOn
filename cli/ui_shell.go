package cli

import (
	"os"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func (u *userInterface) terminalChanged() {
	u.inbox.Lock()
	u.inbox.dirty = true
	u.inbox.Unlock()
}

// The PTY remains inside the existing page. Native shell keys never pass
// through application shortcuts; the return button only changes UI focus.
func (u *userInterface) openUserShell() {
	if u.ctx.Err() != nil {
		return
	}
	u.refreshTerminalState()
	if u.terminalSession == nil {
		directory, err := os.Getwd()
		if err != nil {
			directory, err = os.UserHomeDir()
		}
		if err != nil {
			u.notice = "无法取得终端位置：" + err.Error()
			return
		}
		s := u.options.Settings
		session, err := StartTerminalSession(u.ctx, TerminalOptions{Directory: directory, ControlSocket: u.options.ControlSocket,
			FallbackShell: s.ShellPath, Width: max(1, u.width), Height: max(1, u.height-6),
			ScrollbackLines: s.TerminalScrollbackLines, ReadBufferBytes: s.ReadBufferBytes,
			InputByteLimit: s.TerminalInputByteLimit, InputQueueLimit: s.TerminalInputQueueLimit, CellLimit: s.TerminalCellLimit,
			StopTimeout: seconds(s.ShellStopTimeoutSeconds), PollInterval: seconds(s.RenderIntervalSeconds), OnUpdate: u.terminalChanged})
		if err != nil {
			u.notice = "无法打开页面内终端：" + err.Error()
			return
		}
		u.terminalSession = session
		issue := func(err error) {
			u.inbox.Lock()
			message := "终端：" + err.Error()
			u.inbox.notice, u.inbox.dirty = &message, true
			u.inbox.Unlock()
		}
		u.terminalPane = newTerminalPane(u.ctx, session, u.options.NoColor, issue, u.terminalChanged)
		button := tview.NewButton("返回开灯").SetSelectedFunc(u.leaveTerminal)
		button.SetBackgroundColor(tcell.ColorDefault)
		button.SetLabelColor(tcell.ColorDefault)
		label := tview.NewTextView().SetText("终端 · Tab 补全，命令由原来的 Shell 执行").SetTextColor(tcell.ColorDefault)
		label.SetBackgroundColor(tcell.ColorDefault)
		toolbar := tview.NewFlex().AddItem(button, 12, 0, false).AddItem(label, 0, 1, false)
		toolbar.SetBackgroundColor(tcell.ColorDefault)
		u.terminalRoot = tview.NewFlex().SetDirection(tview.FlexRow).
			AddItem(toolbar, 1, 0, false).AddItem(u.terminalPane, 0, 1, true)
		u.terminalRoot.SetBackgroundColor(tcell.ColorDefault)
	}
	u.dialog, u.showHelp, u.pathEntryOpen, u.terminalOpen = nil, false, false, true
	u.notice = ""
	u.layout()
	u.app.SetFocus(u.terminalPane)
	u.requestPerformance()
}

func (u *userInterface) leaveTerminal() {
	u.terminalOpen = false
	u.switchPage(u.page)
	u.inbox.Lock()
	screen := u.inbox.screen
	u.inbox.Unlock()
	if screen != nil {
		screen.HideCursor()
	}
}

func (u *userInterface) refreshTerminalState() {
	if u.terminalSession == nil {
		return
	}
	select {
	case <-u.terminalSession.Done():
		session := u.terminalSession
		snapshot := session.Snapshot()
		if u.terminalOpen {
			u.leaveTerminal()
		}
		u.terminalSession, u.terminalPane, u.terminalRoot = nil, nil, nil
		u.notice = "终端已退出，监听继续运行。"
		if snapshot.Error != "" {
			u.notice = "终端已结束：" + snapshot.Error
		}
	default:
	}
}
