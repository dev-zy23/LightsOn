package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type uiWorkspaceResult struct {
	roots        []string
	rootsChanged bool
	input        string
	err          error
}

func monitoredRootsText(roots []string) string {
	if len(roots) == 0 {
		return "尚未设置监听目录。按 r 添加，或在终端使用 lightson add 路径。"
	}
	return "监听目录（包含子目录）：\n" + strings.Join(roots, "\n")
}

func (u *userInterface) showRootManager() {
	actions := []uiAction{
		{label: "添加监听目录", description: "输入一个文件夹路径，可重复添加。", key: 'a', run: u.openAddRoot},
		{label: "使用终端查找目录", description: "使用原来的 shell；lightson add . 添加当前位置，exit 返回。", key: ':', run: u.openUserShell},
	}
	for _, root := range u.options.Roots {
		root := root
		actions = append(actions, uiAction{label: "停止监听 · " + filepath.Base(root), description: root, run: func() {
			u.closeDialog()
			u.submitRootChange("remove", []string{root}, "")
		}})
	}
	actions = append(actions, uiAction{label: "返回", key: '0', run: u.closeDialog})
	u.showDialog("监听目录", fmt.Sprintf("已选 %d 个；停止监听只移除设置，不删除文件。", len(u.options.Roots)), actions)
}

func (u *userInterface) openAddRoot() {
	if u.pathInput == nil {
		directory, err := os.Getwd()
		if err != nil {
			directory, err = os.UserHomeDir()
		}
		if err != nil {
			u.notice = "无法取得路径位置：" + err.Error()
			return
		}
		u.pathBase = directory
		u.pathNote = tview.NewTextView().SetDynamicColors(true).SetWrap(true).SetTextColor(tcell.ColorDefault)
		u.pathNote.SetBackgroundColor(tcell.ColorDefault)
		u.pathInput = tview.NewInputField().SetLabel("文件夹 ").SetLabelColor(tcell.ColorDefault).
			SetFieldTextColor(tcell.ColorDefault).SetFieldBackgroundColor(tcell.ColorDefault)
		u.pathInput.SetBackgroundColor(tcell.ColorDefault)
		u.pathInput.SetAcceptanceFunc(func(text string, _ rune) bool { return len(text) <= u.options.Settings.CommandInputByteLimit })
		u.pathInput.SetDoneFunc(func(key tcell.Key) {
			if key == tcell.KeyEnter {
				u.submitRootChange("add", nil, u.pathInput.GetText())
			}
		})
		u.pathPanel = tview.NewFlex().SetDirection(tview.FlexRow).
			AddItem(u.pathNote, 0, 1, false).AddItem(u.pathInput, 1, 0, true)
		u.pathPanel.SetBackgroundColor(tcell.ColorDefault)
	}
	u.dialog, u.showHelp, u.pathEntryOpen = nil, false, true
	u.refreshRootForm("")
	u.layout()
	u.app.SetFocus(u.pathInput)
	u.requestPerformance()
}

func (u *userInterface) refreshRootForm(message string) {
	if u.pathNote == nil {
		return
	}
	text := "添加监听目录\n\n输入一个文件夹路径，支持 ~、引号和 Finder 拖入路径。\n相对路径基于：" + u.pathBase + "\n\n" + monitoredRootsText(u.options.Roots)
	if message != "" {
		text += "\n\n" + message
	}
	u.pathNote.SetText(uiSafeLines(text))
}

func (u *userInterface) submitRootChange(action string, paths []string, input string) {
	if u.rootBusy {
		u.notice = "正在更新监听目录，请稍候。"
		return
	}
	if u.options.ManageRoots == nil {
		u.notice = "当前会话无法修改监听目录。"
		return
	}
	if action == "add" && (input == "" || len(input) > u.options.Settings.CommandInputByteLimit) {
		u.notice = "请输入有效长度的文件夹路径。"
		return
	}
	u.rootBusy = true
	if action == "add" {
		u.pathInput.SetText("")
	}
	manage, directory := u.options.ManageRoots, u.pathBase
	u.preferenceWorkers.Add(1)
	go func() {
		defer u.preferenceWorkers.Done()
		result := &uiWorkspaceResult{input: input}
		if action == "add" {
			var path string
			path, result.err = folderInputPath(input, directory)
			paths = []string{path}
		}
		if result.err == nil {
			result.roots, result.err = manage(u.ctx, action, paths)
			result.rootsChanged = true
		}
		u.inbox.Lock()
		u.inbox.workspaceResult, u.inbox.dirty = result, true
		u.inbox.Unlock()
	}()
}

func (u *userInterface) applyWorkspaceResult(result *uiWorkspaceResult) {
	u.rootBusy = false
	if result.rootsChanged {
		u.options.Roots = slices.Clone(result.roots)
		u.rebuildVisible()
		u.syncSelection()
		u.refreshDetail()
	}
	message := "监听设置已保存。"
	if result.err != nil {
		message = "需要处理：" + result.err.Error()
		if u.pathEntryOpen && u.pathInput.GetText() == "" {
			u.pathInput.SetText(result.input)
		}
	}
	u.notice = message
	u.refreshRootForm(message)
}
