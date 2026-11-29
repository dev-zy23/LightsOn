package cli

import (
	"fmt"
	"path/filepath"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type uiPreferenceResult struct {
	message string
	err     error
}

type uiAction struct {
	label, description string
	key                rune
	run                func()
}

func (u *userInterface) eventVisible(event ChangeEvent) bool {
	store := u.options.Visibility
	return store == nil || store.ShowHidden() || !store.IsHidden(event.Path)
}

func (u *userInterface) rebuildVisible() {
	u.eventRevision++
	u.visible = u.visible[:0]
	u.hiddenCount = 0
	store := u.options.Visibility
	showHidden := store != nil && store.ShowHidden()
	for index, event := range u.history.events {
		hidden := store != nil && store.IsHidden(event.Path)
		if hidden {
			u.hiddenCount++
		}
		if !hidden || showHidden {
			u.visible = append(u.visible, index)
		}
	}
}

func (u *userInterface) showDialog(title, description string, actions []uiAction) {
	u.showHelp = false
	u.dialogNote = tview.NewTextView().SetDynamicColors(true).SetTextColor(tcell.ColorDefault).
		SetText(uiSafeLines(title + "\n" + description))
	u.dialogNote.SetBackgroundColor(tcell.ColorDefault)
	u.dialog = tview.NewList().ShowSecondaryText(true).SetMainTextColor(tcell.ColorDefault).
		SetSecondaryTextColor(tcell.ColorDefault).SetSelectedTextColor(tcell.ColorDefault).
		SetSelectedBackgroundColor(tcell.ColorDefault)
	u.dialog.SetSelectedStyle(tcell.StyleDefault.Reverse(true))
	u.dialog.SetBackgroundColor(tcell.ColorDefault)
	for _, action := range actions {
		u.dialog.AddItem(uiSafe(action.label), uiSafe(action.description), action.key, action.run)
	}
	u.layout()
	u.app.SetFocus(u.dialog)
	u.requestPerformance()
}

func (u *userInterface) closeDialog() {
	u.dialog = nil
	u.switchPage(u.page)
}

// Preference writes run off the terminal draw/input goroutine. The store keeps
// its read lock separate from disk I/O; a draw never waits for fsync.
func (u *userInterface) changeVisibility(message string, change func() error) {
	if u.preferenceBusy {
		u.notice = "正在保存隐藏设置，请稍候。"
		return
	}
	u.preferenceBusy = true
	u.preferenceWorkers.Add(1)
	u.closeDialog()
	go func() {
		defer u.preferenceWorkers.Done()
		result := &uiPreferenceResult{message: message, err: change()}
		select {
		case <-u.ctx.Done():
			return
		default:
		}
		u.inbox.Lock()
		u.inbox.preferenceResult = result
		u.inbox.dirty = true
		u.inbox.Unlock()
	}()
}

func (u *userInterface) visibilityAvailable() bool {
	if u.options.Visibility != nil {
		return true
	}
	u.notice = "请先监控目录，才能设置隐藏规则。"
	if u.options.VisibilityError != "" {
		u.notice = u.options.VisibilityError
	}
	return false
}

func (u *userInterface) showHideDialog() {
	if !u.visibilityAvailable() {
		return
	}
	event := u.selectedEvent()
	if event == nil {
		u.showVisibilityManager()
		return
	}
	path, directory := event.Path, event.Path
	if !event.IsDirectory() {
		directory = filepath.Dir(path)
	}
	actions := []uiAction{{label: "隐藏整个文件夹（含子目录）", description: directory, key: '1', run: func() {
		u.hidePath(directory, true)
	}}}
	if !event.IsDirectory() {
		actions = append(actions, uiAction{label: "只隐藏这个文件", description: path, key: '2', run: func() {
			u.hidePath(path, false)
		}})
	}
	actions = append(actions, uiAction{label: "选择上级文件夹", description: "选择更大的隐藏范围，包含它的所有子目录。", key: '3', run: func() {
		u.showAncestorDialog(directory)
	}})
	actions = append(actions, uiAction{label: "返回", key: '0', run: u.closeDialog})
	u.showDialog("隐藏所选路径", "只从交互列表隐藏，后台继续记录；H 可以取消隐藏。", actions)
}

func (u *userInterface) showAncestorDialog(directory string) {
	var actions []uiAction
	for path := filepath.Clean(directory); ; path = filepath.Dir(path) {
		inside := false
		for _, root := range u.options.Roots {
			inside = inside || pathWithin(path, root)
		}
		if !inside {
			break
		}
		selected := path
		actions = append(actions, uiAction{label: "隐藏文件夹 · " + filepath.Base(selected), description: selected, run: func() {
			u.hidePath(selected, true)
		}})
		if filepath.Dir(path) == path {
			break
		}
	}
	actions = append(actions, uiAction{label: "返回", key: '0', run: u.showHideDialog})
	u.showDialog("选择隐藏范围", "选择一个文件夹并回车，它及其子目录的记录将被隐藏。", actions)
}

func (u *userInterface) hidePath(path string, directory bool) {
	store := u.options.Visibility
	write := store.HideFile
	if directory {
		write = store.HideDirectory
	}
	u.changeVisibility("已隐藏 · H 管理，v 显示隐藏记录", func() error {
		if err := write(path); err != nil {
			return err
		}
		if store.ShowHidden() {
			return store.SetShowHidden(false)
		}
		return nil
	})
}

func (u *userInterface) toggleHidden() {
	if !u.visibilityAvailable() {
		return
	}
	show := !u.options.Visibility.ShowHidden()
	message := "已收起隐藏记录"
	if show {
		message = "正在显示全部记录，隐藏项带 [隐藏] 标记"
	}
	u.changeVisibility(message, func() error { return u.options.Visibility.SetShowHidden(show) })
}

func (u *userInterface) showVisibilityManager() {
	if !u.visibilityAvailable() {
		return
	}
	var actions []uiAction
	for _, rule := range u.options.Visibility.Rules() {
		rule := rule
		kind := "文件"
		if rule.Kind == "directory" {
			kind = "文件夹"
		}
		actions = append(actions, uiAction{label: "取消隐藏 · " + kind + " · " + filepath.Base(rule.Path), description: rule.Path, run: func() {
			u.changeVisibility("已取消隐藏", func() error { return u.options.Visibility.Remove(rule) })
		}})
	}
	if len(actions) == 0 {
		actions = append(actions, uiAction{label: "尚无隐藏规则", description: "选中一条变更记录后按 h。", run: u.closeDialog})
	} else {
		actions = append(actions, uiAction{label: "取消全部隐藏", key: 'a', run: func() {
			u.changeVisibility("已取消全部隐藏", u.options.Visibility.Clear)
		}})
	}
	actions = append(actions, uiAction{label: "返回", key: '0', run: u.closeDialog})
	u.showDialog("管理隐藏规则", "选中一条规则并回车，即可恢复显示；原始记录仍保留。", actions)
}

func (u *userInterface) showStatusDialog() {
	s := u.watchStatus
	info := fmt.Sprintf("已索引 %d 项：当前记录的文件和文件夹数，不是变更次数。\n\n待核对 %d 个目录：等待检查是否有变化；归零后继续监听。\n\n读取提示累计 %d 次：读取受限、路径消失或事件需要重新核对等，可能重复计数。",
		s.EntryCount, s.PendingDirectories, s.IssueCount)
	if len(u.options.Roots) == 0 {
		info = "当前只监控系统性能，没有扫描文件夹。"
	}
	if s.LastIssue != "" {
		info += "\n最近读取提示：" + s.LastIssue
	}
	if u.options.VisibilityError != "" {
		info += "\n隐藏设置：" + u.options.VisibilityError
	}
	info += "\n\n自动定位最新：有新记录时选中最新一行。\n停留当前记录：后台继续监控，阅读位置不跳动；End 回到最新。"
	if u.options.Visibility != nil {
		info += fmt.Sprintf("\n\n隐藏规则 %d 条；隐藏仅影响交互列表，不影响后台读取和原始记录。", len(u.options.Visibility.Rules()))
	}
	u.showHelp = true
	u.dialog = nil
	u.help.SetText(uiSafeLines(info))
	u.layout()
	u.app.SetFocus(u.help)
	u.requestPerformance()
}
