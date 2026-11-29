//go:build darwin && cgo

package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/vt"
	"github.com/gdamore/tcell/v2"
	"golang.org/x/sys/unix"
)

func terminalTestOptions(t *testing.T) TerminalOptions {
	t.Helper()
	directory := t.TempDir()
	t.Setenv("HOME", directory)
	t.Setenv("ZDOTDIR", directory)
	t.Setenv("SHELL", "/bin/zsh")
	t.Setenv("TERM", "xterm-256color")
	if err := os.WriteFile(filepath.Join(directory, ".zshrc"), []byte("PROMPT='READY> '\nRPROMPT=''\nHISTFILE=''\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return TerminalOptions{Directory: directory, FallbackShell: "/bin/zsh", ControlSocket: "/tmp/test-control.sock",
		Width: 100, Height: 24, ScrollbackLines: 50, ReadBufferBytes: 4096,
		InputByteLimit: 65536, InputQueueLimit: 64, CellLimit: 262144,
		StopTimeout: time.Second, PollInterval: time.Millisecond}
}

func terminalTestText(snapshot *TerminalSnapshot) string {
	var text strings.Builder
	for y := 0; y < snapshot.Height; y++ {
		for x := 0; x < snapshot.Width; x++ {
			cell := snapshot.Cells[y*snapshot.Width+x]
			if cell.Width != 0 {
				text.WriteRune(cell.Rune)
				for _, r := range cell.Combining {
					text.WriteRune(r)
				}
			}
		}
		text.WriteByte('\n')
	}
	return text.String()
}

func awaitTerminal(t *testing.T, session *TerminalSession, check func(*TerminalSnapshot) bool) *TerminalSnapshot {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snapshot := session.Snapshot()
		if check(snapshot) {
			return snapshot
		}
		if snapshot.Exited {
			t.Fatalf("terminal exited early: %s\n%s", snapshot.Error, terminalTestText(snapshot))
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("terminal condition not observed:\n%s", terminalTestText(session.Snapshot()))
	return nil
}

func openTestTerminal(t *testing.T, options TerminalOptions) *TerminalSession {
	t.Helper()
	session, err := StartTerminalSession(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	awaitTerminal(t, session, func(s *TerminalSnapshot) bool { return strings.Contains(terminalTestText(s), "READY>") })
	return session
}

func writeTestTerminal(t *testing.T, session *TerminalSession, text string) {
	t.Helper()
	if n, err := session.Write([]byte(text)); err != nil || n != len(text) {
		t.Fatalf("write %q: %d, %v", text, n, err)
	}
}

func TestTerminalSessionRealShellPipelineAndWindowSize(t *testing.T) {
	options := terminalTestOptions(t)
	session := openTestTerminal(t, options)
	writeTestTerminal(t, session, "printf '%s%s\\n' PIPE LINE_OK | tr A-Z a-z\r")
	awaitTerminal(t, session, func(s *TerminalSnapshot) bool { return strings.Contains(terminalTestText(s), "pipeline_ok") })
	if err := session.Resize(64, 18); err != nil {
		t.Fatal(err)
	}
	writeTestTerminal(t, session, "stty size\r")
	snapshot := awaitTerminal(t, session, func(s *TerminalSnapshot) bool { return strings.Contains(terminalTestText(s), "18 64") })
	if snapshot.Width != 64 || snapshot.Height != 18 {
		t.Fatalf("wrong grid size: %d x %d", snapshot.Width, snapshot.Height)
	}
	if err := session.Resize(100000, 1); err == nil || session.Snapshot().Width != 64 {
		t.Fatal("oversized resize changed the terminal")
	}
	writeTestTerminal(t, session, "exit\r")
	select {
	case <-session.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("shell did not exit")
	}
	if snapshot := session.Snapshot(); !snapshot.Exited || snapshot.Error != "" {
		t.Fatalf("exit status: %#v", snapshot)
	}
}

func TestTerminalSessionNativeCompletionAndControlC(t *testing.T) {
	options := terminalTestOptions(t)
	if err := os.Mkdir(filepath.Join(options.Directory, "OnlyFolderUnique"), 0700); err != nil {
		t.Fatal(err)
	}
	session := openTestTerminal(t, options)
	writeTestTerminal(t, session, "cd OnlyFo")
	if err := session.SendKey(tcell.NewEventKey(tcell.KeyTab, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if err := session.SendKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0)); err != nil {
		t.Fatal(err)
	}
	writeTestTerminal(t, session, "pwd\r")
	awaitTerminal(t, session, func(s *TerminalSnapshot) bool { return strings.Contains(terminalTestText(s), "/OnlyFolderUnique") })
	writeTestTerminal(t, session, "/bin/sleep 30\r")
	deadline := time.Now().Add(5 * time.Second)
	foreground := 0
	for time.Now().Before(deadline) {
		if info, err := unix.SysctlKinfoProc("kern.proc.pid", session.PID()); err == nil {
			foreground = int(info.Eproc.Tpgid)
			if foreground > 0 && foreground != session.PID() {
				break
			}
		}
		time.Sleep(time.Millisecond)
	}
	if foreground == session.PID() || foreground <= 0 {
		t.Fatal("sleep did not receive its own foreground job group")
	}
	if err := session.SendKey(tcell.NewEventKey(tcell.KeyCtrlC, 0, 0)); err != nil {
		t.Fatal(err)
	}
	writeTestTerminal(t, session, "printf '%s%s\\n' STILL _ALIVE\r")
	awaitTerminal(t, session, func(s *TerminalSnapshot) bool { return strings.Contains(terminalTestText(s), "STILL_ALIVE") })
	if err := unix.Kill(session.PID(), 0); err != nil {
		t.Fatalf("control-C killed the shell: %v", err)
	}
}

func TestTerminalSessionCloseKillsForegroundJob(t *testing.T) {
	session := openTestTerminal(t, terminalTestOptions(t))
	writeTestTerminal(t, session, "/bin/sleep 30\r")
	deadline := time.Now().Add(5 * time.Second)
	foreground := 0
	for time.Now().Before(deadline) {
		if info, err := unix.SysctlKinfoProc("kern.proc.pid", session.PID()); err == nil {
			foreground = int(info.Eproc.Tpgid)
			if foreground > 0 && foreground != session.PID() {
				break
			}
		}
		time.Sleep(time.Millisecond)
	}
	if foreground <= 0 || foreground == session.PID() {
		t.Fatal("foreground sleep not observed")
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	if err := unix.Kill(session.PID(), 0); err != unix.ESRCH {
		t.Fatalf("shell still present: %v", err)
	}
	if err := unix.Kill(-foreground, 0); err != unix.ESRCH {
		t.Fatalf("foreground job still present: %v", err)
	}
}

func TestTerminalSessionNativeFullscreenApplications(t *testing.T) {
	options := terminalTestOptions(t)
	var content strings.Builder
	for index := 0; index < 100; index++ {
		fmt.Fprintf(&content, "line %03d 中文\n", index)
	}
	if err := os.WriteFile(filepath.Join(options.Directory, "large.txt"), []byte(content.String()), 0600); err != nil {
		t.Fatal(err)
	}
	session := openTestTerminal(t, options)
	for _, command := range []string{"/usr/bin/less -R large.txt", "/usr/bin/vim -u NONE -i NONE -n large.txt"} {
		program := strings.Fields(command)[0]
		if _, err := os.Stat(program); err != nil {
			t.Logf("native application unavailable: %s", program)
			continue
		}
		writeTestTerminal(t, session, command+"\r")
		awaitTerminal(t, session, func(s *TerminalSnapshot) bool {
			return s.AltScreen && strings.Contains(terminalTestText(s), "line 000 中文")
		})
		if strings.Contains(command, "/vim ") {
			writeTestTerminal(t, session, ":q!\r")
		} else if err := session.SendKey(tcell.NewEventKey(tcell.KeyRune, 'q', 0)); err != nil {
			t.Fatal(err)
		}
		awaitTerminal(t, session, func(s *TerminalSnapshot) bool { return !s.AltScreen && strings.Contains(terminalTestText(s), "READY>") })
	}
}

func TestTerminalSessionSnapshotsStylesUnicodeAlternateScreenAndHistory(t *testing.T) {
	session := &TerminalSession{emulator: vt.NewEmulator(20, 3), revision: 1}
	session.emulator.SetScrollbackSize(5)
	if _, err := session.emulator.Write([]byte("\x1b[31m中文 e\u0301\x1b[0m")); err != nil {
		t.Fatal(err)
	}
	first := session.Snapshot()
	if first.Cells[0].Rune != '中' || first.Cells[0].Width != 2 || first.Cells[1].Width != 0 || first.Cells[5].Rune != 'e' || string(first.Cells[5].Combining) != "\u0301" {
		t.Fatalf("wide/combining cells: %#v", first.Cells[:7])
	}
	fg, _, _ := first.Cells[0].Style.Decompose()
	if fg == tcell.ColorDefault {
		t.Fatal("ANSI foreground style was lost")
	}
	if session.Snapshot() != first {
		t.Fatal("idle snapshot allocated a fresh grid")
	}
	_, _ = session.emulator.Write([]byte("\x1b[?1049hALT"))
	session.revision++
	if snapshot := session.SnapshotAt(4); !snapshot.AltScreen || snapshot.ScrollOffset != 0 || !strings.Contains(terminalTestText(snapshot), "ALT") {
		t.Fatal("alternate screen not displayed")
	}
	_, _ = session.emulator.Write([]byte("\x1b[?1049l"))
	session.revision++
	if snapshot := session.Snapshot(); snapshot.AltScreen || !strings.Contains(terminalTestText(snapshot), "中文") {
		t.Fatal("main screen did not return")
	}
	for index := 0; index < 20; index++ {
		_, _ = session.emulator.Write([]byte(fmt.Sprintf("\r\nline-%02d", index)))
	}
	session.revision++
	live := session.Snapshot()
	old := session.SnapshotAt(99)
	if live.ScrollbackLines > 5 || old.ScrollOffset != live.ScrollbackLines || old.CursorVisible || terminalTestText(old) == terminalTestText(live) {
		t.Fatalf("history bounds/viewport: live=%#v old=%#v", live, old)
	}
}

func TestTerminalSessionInputLimitsRejectWholeInput(t *testing.T) {
	session := &TerminalSession{ctx: context.Background(), options: TerminalOptions{InputByteLimit: 4}, inputs: make(chan terminalInput, 1)}
	if n, err := session.Write([]byte("12345")); n != 0 || err == nil || len(session.inputs) != 0 {
		t.Fatalf("oversized write was partly accepted: %d, %v", n, err)
	}
	if err := session.Paste("12345"); err == nil || len(session.inputs) != 0 {
		t.Fatal("oversized paste was partly accepted")
	}
	data := []byte("ok")
	if _, err := session.Write(data); err != nil {
		t.Fatal(err)
	}
	data[0] = 'X'
	if _, err := session.Write([]byte("next")); err == nil || len(session.inputs) != 1 {
		t.Fatal("full input queue did not reject the complete input")
	}
	if got := string((<-session.inputs).data); got != "ok" {
		t.Fatalf("queued input changed with caller buffer: %q", got)
	}
}

func TestTerminalSessionControlAndModifiedKeysKeepNativeBytes(t *testing.T) {
	session := &TerminalSession{ctx: context.Background(), options: TerminalOptions{InputByteLimit: 64}, inputs: make(chan terminalInput, 8)}
	for _, tc := range []struct {
		key  *tcell.EventKey
		want string
	}{
		{tcell.NewEventKey(tcell.KeyCtrlC, 0, 0), "\x03"},
		{tcell.NewEventKey(tcell.KeyEsc, 0, 0), "\x1b"},
		{tcell.NewEventKey(tcell.KeyTab, 0, 0), "\t"},
		{tcell.NewEventKey(tcell.KeyRune, 'a', tcell.ModCtrl), "\x01"},
		{tcell.NewEventKey(tcell.KeyLeft, 0, tcell.ModCtrl), "\x1b[1;5D"},
		{tcell.NewEventKey(tcell.KeyF5, 0, tcell.ModShift), "\x1b[15;2~"},
	} {
		if err := session.SendKey(tc.key); err != nil {
			t.Fatal(err)
		}
		if got := string((<-session.inputs).data); got != tc.want {
			t.Errorf("%s = %q; want %q", tc.key.Name(), got, tc.want)
		}
	}
}

func TestTerminalSessionNonReadingChildDoesNotBlockSnapshotOrClose(t *testing.T) {
	options := terminalTestOptions(t)
	session := openTestTerminal(t, options)
	writeTestTerminal(t, session, "stty -echo -icanon; /bin/sleep 30\r")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if info, err := unix.SysctlKinfoProc("kern.proc.pid", session.PID()); err == nil && int(info.Eproc.Tpgid) != session.PID() {
			break
		}
		time.Sleep(time.Millisecond)
	}
	large := strings.Repeat("x", options.InputByteLimit)
	for index := 0; index < options.InputQueueLimit; index++ {
		if err := session.Paste(large); err != nil {
			break
		}
	}
	// Wait for the queue to reach the PTY rather than measuring only the time
	// before the asynchronous worker has started consuming the large paste.
	deadline = time.Now().Add(time.Second)
	for len(session.writes) == 0 && time.Now().Before(deadline) {
		select {
		case <-session.Done():
			deadline = time.Time{}
		default:
			time.Sleep(time.Millisecond)
		}
	}
	snapshotDone := make(chan struct{})
	go func() { session.Snapshot(); close(snapshotDone) }()
	select {
	case <-snapshotDone:
	case <-time.After(time.Second):
		t.Fatal("snapshot blocked on PTY backpressure")
	}
	closed := make(chan struct{})
	go func() { _ = session.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not unblock terminal input/output workers")
	}
}
