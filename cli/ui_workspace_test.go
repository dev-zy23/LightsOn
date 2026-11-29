package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
)

func TestUIRootFormDoesNotRepurposePathKeys(t *testing.T) {
	options := uiTestOptions()
	u, _ := uiTestScreen(t, options, 100, 24, nil)
	quit := false
	u.quit = func() { quit = true }
	uiTestKey(u, tcell.KeyRune, 'r')
	uiTestKey(u, tcell.KeyRune, 'a')
	if !u.pathEntryOpen || u.app.GetFocus() != u.pathInput {
		t.Fatal("r then a must open the separate directory settings field")
	}
	for _, r := range "q123hHpds? 中文路径" {
		uiTestKey(u, tcell.KeyRune, r)
	}
	uiTestKey(u, tcell.KeyTab, 0)
	if quit || u.page != 0 || u.showHelp || u.dialog != nil || u.app.GetFocus() != u.pathInput {
		t.Fatal("editing a path must not invoke quit, page, help or focus shortcuts")
	}
	if u.pathInput.GetText() != "q123hHpds? 中文路径" {
		t.Fatal("path text changed unexpectedly")
	}
	uiTestKey(u, tcell.KeyEsc, 0)
	if u.pathEntryOpen || u.dialog == nil {
		t.Fatal("Escape must return to directory management")
	}
	uiTestKey(u, tcell.KeyEsc, 0)
	uiTestKey(u, tcell.KeyRune, 'q')
	if !quit {
		t.Fatal("main UI quit shortcut must remain available")
	}
}

func TestUIRootFormUsesScopedBackendAndPreservesSelectionOnFailure(t *testing.T) {
	base := t.TempDir()
	first, second := filepath.Join(base, "一 q 12 "), filepath.Join(base, "二'目录")
	for _, path := range []string{first, second} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	first, _ = filepath.EvalSymlinks(first)
	second, _ = filepath.EvalSymlinks(second)
	var actual []string
	options := uiTestOptions()
	options.Roots = nil
	options.ManageRoots = func(_ context.Context, action string, paths []string) ([]string, error) {
		if len(paths) > 0 && strings.HasSuffix(paths[0], "missing") {
			return slices.Clone(actual), errors.New("目录不存在")
		}
		if action == "add" {
			actual = append(actual, paths...)
		} else if action == "remove" {
			actual = slices.DeleteFunc(actual, func(path string) bool { return slices.Contains(paths, path) })
		}
		return slices.Clone(actual), nil
	}
	u, _ := uiTestScreen(t, options, 100, 24, nil)
	uiTestKey(u, tcell.KeyRune, 'r')
	uiTestKey(u, tcell.KeyRune, 'a')
	for _, path := range []string{first, second} {
		u.pathInput.SetText(path)
		uiTestKey(u, tcell.KeyEnter, 0)
		u.preferenceWorkers.Wait()
		u.app.ForceDraw()
	}
	if !slices.Equal(u.options.Roots, []string{first, second}) || !u.pathEntryOpen {
		t.Fatalf("directory settings must remain open for additional locations: %q", u.options.Roots)
	}
	u.pathInput.SetText(filepath.Join(base, "missing"))
	uiTestKey(u, tcell.KeyEnter, 0)
	u.preferenceWorkers.Wait()
	u.app.ForceDraw()
	if !slices.Equal(u.options.Roots, []string{first, second}) || !strings.Contains(u.notice, "no such file") {
		t.Fatalf("failed path must preserve selection and show the reason: %s", u.notice)
	}
	u.submitRootChange("remove", []string{first}, "")
	u.preferenceWorkers.Wait()
	u.app.ForceDraw()
	if !slices.Equal(u.options.Roots, []string{second}) {
		t.Fatal("stop monitoring must only remove the requested selection")
	}
	if _, err := os.Stat(first); err != nil {
		t.Fatal("stopping monitoring must not remove user folders")
	}
}

func TestUITerminalStaysInsidePageAndKeepsSessionOnReturn(t *testing.T) {
	terminalTestOptions(t)
	options := uiTestOptions()
	options.ControlSocket = "/tmp/test-control.sock"
	u, screen := uiTestScreen(t, options, 100, 24, nil)
	uiTestKey(u, tcell.KeyRune, ':')
	session := u.terminalSession
	if session == nil {
		t.Fatalf("embedded terminal failed: %s", u.notice)
	}
	t.Cleanup(func() { _ = session.Close() })
	awaitTerminal(t, session, func(s *TerminalSnapshot) bool { return strings.Contains(terminalTestText(s), "READY>") })
	u.app.ForceDraw()
	if !u.terminalOpen || u.app.GetFocus() != u.terminalPane || !strings.Contains(uiTestText(screen), "开灯 CLI") || !strings.Contains(uiTestText(screen), "返回开灯") {
		t.Fatal("terminal must stay within the existing application chrome")
	}
	quit := false
	u.quit = func() { quit = true }
	ctrlC := tcell.NewEventKey(tcell.KeyCtrlC, 0, tcell.ModNone)
	if forwarded := u.handleKey(ctrlC); forwarded == nil || forwarded == ctrlC || forwarded.Key() != tcell.KeyCtrlC {
		t.Fatal("tview requires a replacement Ctrl+C event to avoid stopping the application")
	}
	uiTestKey(u, tcell.KeyCtrlC, 0)
	uiTestKey(u, tcell.KeyRune, 'q')
	if quit || !u.terminalOpen {
		t.Fatal("native terminal keys must bypass application shortcuts")
	}
	u.leaveTerminal()
	if u.terminalOpen || u.terminalSession != session {
		t.Fatal("return button must preserve the shell session")
	}
	uiTestKey(u, tcell.KeyRune, ':')
	if u.terminalSession != session {
		t.Fatal("reopening must preserve the current shell")
	}
	if _, err := session.Write([]byte("\x15exit\r")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-session.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("terminal did not exit")
	}
	uiTestKey(u, tcell.KeyF64, 0)
	if u.terminalOpen || u.terminalSession != nil {
		t.Fatal("exit must return to the app without replacing its window")
	}
}
