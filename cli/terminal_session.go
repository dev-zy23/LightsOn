//go:build darwin && cgo

package cli

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/vt"
	"github.com/creack/pty"
	"github.com/gdamore/tcell/v2"
	"golang.org/x/sys/unix"
)

type TerminalOptions struct {
	Directory, ControlSocket, FallbackShell         string
	Width, Height, ScrollbackLines, ReadBufferBytes int
	InputByteLimit, InputQueueLimit, CellLimit      int
	StopTimeout, PollInterval                       time.Duration
	OnUpdate                                        func()
}

type TerminalCell struct {
	Rune      rune
	Combining []rune
	Style     tcell.Style
	Width     int
}

// TerminalSnapshot is immutable after publication. Repeated Snapshot calls
// return the same allocation until output, size, or lifecycle state changes.
type TerminalSnapshot struct {
	Width, Height, CursorX, CursorY, ScrollbackLines int
	ScrollOffset                                     int
	Cells                                            []TerminalCell
	CursorVisible, AltScreen, Exited                 bool
	Error                                            string
	Revision                                         uint64
}

type terminalInput struct {
	data  []byte
	key   *tcell.EventKey
	paste bool
}

type TerminalSession struct {
	ctx      context.Context
	cancel   context.CancelFunc
	options  TerminalOptions
	master   *os.File
	process  *os.Process
	pid      int
	emulator *vt.Emulator
	pipe     io.Closer
	inputs   chan terminalInput
	writes   chan []byte
	readDone chan struct{}
	done     chan struct{}
	workers  sync.WaitGroup
	closeIO  sync.Once
	mu       sync.Mutex
	errorMu  sync.Mutex
	maxWidth int
	revision uint64
	snapshot *TerminalSnapshot
	exited   bool
	problem  error
}

func StartTerminalSession(ctx context.Context, options TerminalOptions) (*TerminalSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if options.ReadBufferBytes <= 0 || options.InputByteLimit <= 0 || options.InputQueueLimit <= 0 || options.ScrollbackLines <= 0 ||
		options.StopTimeout <= 0 || options.PollInterval <= 0 || options.PollInterval > options.StopTimeout {
		return nil, fmt.Errorf("内嵌终端的资源或时间配置无效")
	}
	if err := terminalDimensions(options.Width, options.Height, options.CellLimit); err != nil {
		return nil, err
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = options.FallbackShell
	}
	if shell == "" {
		return nil, fmt.Errorf("未设置用户的 shell")
	}
	if !filepath.IsAbs(shell) {
		var err error
		shell, err = exec.LookPath(shell)
		if err != nil {
			return nil, err
		}
	}
	master, slave, err := pty.Open()
	if err != nil {
		return nil, fmt.Errorf("无法创建内嵌终端：%w", err)
	}
	fail := func(err error) (*TerminalSession, error) { slave.Close(); master.Close(); return nil, err }
	if err := pty.Setsize(master, &pty.Winsize{Cols: uint16(options.Width), Rows: uint16(options.Height)}); err != nil {
		return fail(err)
	}
	// creack returns a blocking os.NewFile. Re-wrap a duplicated descriptor
	// after enabling O_NONBLOCK so Go registers it with kqueue; merely changing
	// the original descriptor's flag leaves Read returning EAGAIN on macOS.
	fd, err := unix.Dup(int(master.Fd()))
	if err != nil {
		return fail(err)
	}
	unix.CloseOnExec(fd)
	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return fail(err)
	}
	pollable := os.NewFile(uintptr(fd), master.Name())
	master.Close()
	master = pollable
	process, err := os.StartProcess(shell, []string{filepath.Base(shell), "-i"}, &os.ProcAttr{
		Dir: options.Directory, Env: terminalEnvironment(os.Environ(), options.ControlSocket),
		Files: []*os.File{slave, slave, slave}, Sys: &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0},
	})
	if err != nil {
		return fail(fmt.Errorf("无法启动用户的 shell：%w", err))
	}
	slave.Close()
	inner, cancel := context.WithCancel(ctx)
	s := &TerminalSession{ctx: inner, cancel: cancel, options: options, master: master, process: process, pid: process.Pid,
		emulator: vt.NewEmulator(options.Width, options.Height), inputs: make(chan terminalInput, options.InputQueueLimit),
		writes: make(chan []byte, options.InputQueueLimit), readDone: make(chan struct{}), done: make(chan struct{}),
		maxWidth: options.Width, revision: 1}
	s.emulator.SetScrollbackSize(min(options.ScrollbackLines, max(1, (options.CellLimit-options.Width*options.Height)/options.Width)))
	// Close the public input pipe rather than racing Emulator.Close's closed
	// field with the blocking response reader. All emulator state uses s.mu.
	s.pipe = s.emulator.InputPipe().(io.Closer)
	s.workers.Add(4)
	go s.readOutput()
	go s.readResponses()
	go s.processInput()
	go s.writeInput()
	go s.supervise()
	return s, nil
}

func terminalEnvironment(environment []string, socket string) []string {
	result := make([]string, 0, len(environment)+1)
	for _, variable := range environment {
		key, _, _ := strings.Cut(variable, "=")
		if key != "LIGHTSON_CONTROL_SOCKET" {
			result = append(result, variable)
		}
	}
	return append(result, "LIGHTSON_CONTROL_SOCKET="+socket)
}

func terminalDimensions(width, height, limit int) error {
	if width <= 0 || height <= 0 || width > math.MaxUint16 || height > math.MaxUint16 || limit <= 0 || width > limit/height {
		return fmt.Errorf("终端尺寸 %d × %d 超出允许范围", width, height)
	}
	return nil
}

func (s *TerminalSession) notify() {
	if s.options.OnUpdate != nil {
		s.options.OnUpdate()
	}
}

func (s *TerminalSession) fail(err error) {
	if err != nil && s.ctx.Err() == nil {
		s.errorMu.Lock()
		s.problem = errors.Join(s.problem, err)
		s.errorMu.Unlock()
		s.cancel()
		// Unblock any VT-generated reply immediately; the supervisor retains
		// the PTY long enough to identify and stop its foreground job group.
		_ = s.pipe.Close()
		s.notify()
	}
}

func (s *TerminalSession) stopIO() {
	s.closeIO.Do(func() {
		_ = s.pipe.Close()
		_ = s.master.Close()
	})
}

func (s *TerminalSession) readOutput() {
	defer s.workers.Done()
	defer close(s.readDone)
	buffer := make([]byte, s.options.ReadBufferBytes)
	for {
		n, err := s.master.Read(buffer)
		if n > 0 {
			s.mu.Lock()
			_, parseErr := s.emulator.Write(buffer[:n])
			s.revision++
			s.mu.Unlock()
			s.notify()
			if parseErr != nil {
				s.fail(parseErr)
				return
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, unix.EIO) && !errors.Is(err, os.ErrClosed) {
				s.fail(fmt.Errorf("读取终端输出失败：%w", err))
			}
			return
		}
	}
}

func (s *TerminalSession) readResponses() {
	defer s.workers.Done()
	buffer := make([]byte, s.options.ReadBufferBytes)
	for {
		n, err := s.emulator.Read(buffer)
		if n > 0 {
			data := append([]byte(nil), buffer[:n]...)
			select {
			case s.writes <- data:
			case <-s.ctx.Done():
				return
			default:
				s.fail(fmt.Errorf("终端写入队列已满，会话已停止；部分输入尚未送达 shell"))
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (s *TerminalSession) processInput() {
	defer s.workers.Done()
	for {
		select {
		case <-s.ctx.Done():
			return
		case input := <-s.inputs:
			s.mu.Lock()
			if input.key != nil {
				s.emulator.SendKey(terminalKey(input.key))
			} else if input.paste {
				s.emulator.Paste(string(input.data))
			} else {
				// All user input uses the same pipe as mode-aware keys so that
				// a raw Enter cannot overtake the preceding printable character.
				s.emulator.SendText(string(input.data))
			}
			s.mu.Unlock()
		}
	}
}

func (s *TerminalSession) writeInput() {
	defer s.workers.Done()
	for {
		select {
		case <-s.ctx.Done():
			return
		case data := <-s.writes:
			_ = s.master.SetWriteDeadline(time.Now().Add(s.options.StopTimeout))
			for len(data) > 0 {
				n, err := s.master.Write(data)
				if err != nil {
					s.fail(fmt.Errorf("写入终端失败：%w", err))
					return
				}
				data = data[n:]
			}
		}
	}
}

func (s *TerminalSession) enqueue(input terminalInput) error {
	if len(input.data) > s.options.InputByteLimit {
		return fmt.Errorf("单次终端输入超过 %d 字节，请分次输入", s.options.InputByteLimit)
	}
	if s.ctx.Err() != nil {
		return fmt.Errorf("终端已经结束")
	}
	select {
	case s.inputs <- input:
		return nil
	case <-s.ctx.Done():
		return fmt.Errorf("终端已经结束")
	default:
		return fmt.Errorf("终端输入队列已满，本次输入未发送，请稍后重试")
	}
}

func (s *TerminalSession) Write(data []byte) (int, error) {
	if len(data) > s.options.InputByteLimit {
		return 0, fmt.Errorf("单次终端输入超过 %d 字节，请分次输入", s.options.InputByteLimit)
	}
	if err := s.enqueue(terminalInput{data: append([]byte(nil), data...)}); err != nil {
		return 0, err
	}
	return len(data), nil
}

func (s *TerminalSession) Paste(text string) error {
	if len(text) > s.options.InputByteLimit {
		return fmt.Errorf("单次粘贴超过 %d 字节，请分次粘贴", s.options.InputByteLimit)
	}
	return s.enqueue(terminalInput{data: []byte(text), paste: true})
}

func (s *TerminalSession) SendKey(key *tcell.EventKey) error {
	if key == nil {
		return nil
	}
	// C0 bytes retain the actual control character received by tcell.
	if key.Key() >= 0 && key.Key() < tcell.KeyRune {
		data := []byte{byte(key.Key())}
		if key.Modifiers()&(tcell.ModAlt|tcell.ModMeta) != 0 {
			data = append([]byte{0x1b}, data...)
		}
		_, err := s.Write(data)
		return err
	}
	if key.Key() == tcell.KeyBackspace2 {
		_, err := s.Write([]byte{0x7f})
		return err
	}
	if key.Key() == tcell.KeyRune && key.Modifiers()&tcell.ModCtrl != 0 {
		r := key.Rune()
		if r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		if r == ' ' || (r >= '@' && r <= '_') || r == '?' {
			value := byte(r) & 0x1f
			if r == '?' {
				value = 0x7f
			}
			data := []byte{value}
			if key.Modifiers()&(tcell.ModAlt|tcell.ModMeta) != 0 {
				data = append([]byte{0x1b}, data...)
			}
			_, err := s.Write(data)
			return err
		}
		return fmt.Errorf("无法编码组合键 %s", key.Name())
	}
	if data := terminalModifiedKey(key); data != nil {
		_, err := s.Write(data)
		return err
	}
	if terminalKey(key).Code == 0 {
		return fmt.Errorf("无法转发终端按键 %s", key.Name())
	}
	return s.enqueue(terminalInput{key: key})
}

// x/vt handles application-cursor mode. Its v0.1 encoder does not yet encode
// modified navigation/function keys, so preserve their standard xterm sequence.
func terminalModifiedKey(key *tcell.EventKey) []byte {
	modifier := 1
	if key.Modifiers()&tcell.ModShift != 0 {
		modifier += 1
	}
	if key.Modifiers()&(tcell.ModAlt|tcell.ModMeta) != 0 {
		modifier += 2
	}
	if key.Modifiers()&tcell.ModCtrl != 0 {
		modifier += 4
	}
	if modifier == 1 || key.Key() == tcell.KeyRune || key.Key() == tcell.KeyBacktab {
		return nil
	}
	final := map[tcell.Key]rune{
		tcell.KeyUp: 'A', tcell.KeyDown: 'B', tcell.KeyRight: 'C', tcell.KeyLeft: 'D',
		tcell.KeyHome: 'H', tcell.KeyEnd: 'F', tcell.KeyF1: 'P', tcell.KeyF2: 'Q', tcell.KeyF3: 'R', tcell.KeyF4: 'S',
	}[key.Key()]
	if final != 0 {
		return []byte(fmt.Sprintf("\x1b[1;%d%c", modifier, final))
	}
	number := map[tcell.Key]int{
		tcell.KeyInsert: 2, tcell.KeyDelete: 3, tcell.KeyPgUp: 5, tcell.KeyPgDn: 6,
		tcell.KeyF5: 15, tcell.KeyF6: 17, tcell.KeyF7: 18, tcell.KeyF8: 19,
		tcell.KeyF9: 20, tcell.KeyF10: 21, tcell.KeyF11: 23, tcell.KeyF12: 24,
	}[key.Key()]
	if number != 0 {
		return []byte(fmt.Sprintf("\x1b[%d;%d~", number, modifier))
	}
	return nil
}

func terminalKey(key *tcell.EventKey) vt.KeyPressEvent {
	result := vt.KeyPressEvent{}
	if key.Modifiers()&tcell.ModShift != 0 {
		result.Mod |= vt.ModShift
	}
	if key.Modifiers()&(tcell.ModAlt|tcell.ModMeta) != 0 {
		result.Mod |= vt.ModAlt
	}
	if key.Modifiers()&tcell.ModCtrl != 0 {
		result.Mod |= vt.ModCtrl
	}
	if key.Key() == tcell.KeyRune {
		result.Code, result.Text = key.Rune(), string(key.Rune())
		return result
	}
	if key.Key() >= tcell.KeyF1 && key.Key() <= tcell.KeyF12 {
		result.Code = vt.KeyF1 + rune(key.Key()-tcell.KeyF1)
		return result
	}
	keys := map[tcell.Key]rune{
		tcell.KeyUp: vt.KeyUp, tcell.KeyDown: vt.KeyDown, tcell.KeyLeft: vt.KeyLeft, tcell.KeyRight: vt.KeyRight,
		tcell.KeyHome: vt.KeyHome, tcell.KeyEnd: vt.KeyEnd, tcell.KeyPgUp: vt.KeyPgUp, tcell.KeyPgDn: vt.KeyPgDown,
		tcell.KeyInsert: vt.KeyInsert, tcell.KeyDelete: vt.KeyDelete, tcell.KeyBacktab: vt.KeyTab,
	}
	result.Code = keys[key.Key()]
	if key.Key() == tcell.KeyBacktab {
		result.Mod |= vt.ModShift
	}
	return result
}

func (s *TerminalSession) Resize(width, height int) error {
	if err := terminalDimensions(width, height, s.options.CellLimit); err != nil {
		return err
	}
	s.mu.Lock()
	if s.exited || s.ctx.Err() != nil {
		s.mu.Unlock()
		return fmt.Errorf("终端已经结束")
	}
	if s.emulator.Width() == width && s.emulator.Height() == height {
		s.mu.Unlock()
		return nil
	}
	if err := pty.Setsize(s.master, &pty.Winsize{Cols: uint16(width), Rows: uint16(height)}); err != nil {
		s.mu.Unlock()
		return err
	}
	s.emulator.Resize(width, height)
	s.maxWidth = max(s.maxWidth, width)
	s.emulator.SetScrollbackSize(min(s.options.ScrollbackLines, max(1, (s.options.CellLimit-width*height)/s.maxWidth)))
	s.revision++
	s.mu.Unlock()
	s.notify()
	return nil
}

func (s *TerminalSession) Snapshot() *TerminalSnapshot { return s.SnapshotAt(0) }

// SnapshotAt shows an earlier main-screen viewport. Offset zero is live output;
// native alternate-screen applications always show their current screen.
func (s *TerminalSession) SnapshotAt(offset int) *TerminalSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.emulator.IsAltScreen() {
		offset = 0
	}
	offset = min(max(0, offset), s.emulator.ScrollbackLen())
	if s.snapshot != nil && s.snapshot.Revision == s.revision && s.snapshot.ScrollOffset == offset {
		return s.snapshot
	}
	position := s.emulator.CursorPosition()
	snapshot := &TerminalSnapshot{Width: s.emulator.Width(), Height: s.emulator.Height(), CursorX: position.X, CursorY: position.Y,
		CursorVisible: !s.emulator.CursorHidden() && offset == 0, AltScreen: s.emulator.IsAltScreen(), Exited: s.exited,
		Revision: s.revision, ScrollbackLines: s.emulator.ScrollbackLen()}
	snapshot.ScrollOffset = offset
	s.errorMu.Lock()
	if s.problem != nil {
		snapshot.Error = s.problem.Error()
	}
	s.errorMu.Unlock()
	snapshot.Cells = make([]TerminalCell, snapshot.Width*snapshot.Height)
	for y := 0; y < snapshot.Height; y++ {
		continuation := 0
		for x := 0; x < snapshot.Width; x++ {
			if x < continuation {
				snapshot.Cells[y*snapshot.Width+x] = TerminalCell{Width: 0}
				continue
			}
			row := snapshot.ScrollbackLines - offset + y
			var source *uv.Cell
			if row < snapshot.ScrollbackLines {
				source = s.emulator.ScrollbackCellAt(x, row)
			} else {
				source = s.emulator.CellAt(x, row-snapshot.ScrollbackLines)
			}
			cell := terminalCell(source)
			snapshot.Cells[y*snapshot.Width+x] = cell
			continuation = x + cell.Width
		}
	}
	s.snapshot = snapshot
	return snapshot
}

func terminalCell(cell *uv.Cell) TerminalCell {
	if cell == nil || cell.Content == "" {
		return TerminalCell{Rune: ' ', Width: 1, Style: tcell.StyleDefault}
	}
	main, size := utf8.DecodeRuneInString(cell.Content)
	style := tcell.StyleDefault.Foreground(terminalColor(cell.Style.Fg)).Background(terminalColor(cell.Style.Bg)).
		Bold(cell.Style.Attrs&uv.AttrBold != 0).Dim(cell.Style.Attrs&uv.AttrFaint != 0).
		Italic(cell.Style.Attrs&uv.AttrItalic != 0).Blink(cell.Style.Attrs&(uv.AttrBlink|uv.AttrRapidBlink) != 0).
		Reverse(cell.Style.Attrs&uv.AttrReverse != 0).StrikeThrough(cell.Style.Attrs&uv.AttrStrikethrough != 0).
		Underline(tcell.UnderlineStyle(cell.Style.Underline), terminalColor(cell.Style.UnderlineColor))
	if cell.Style.Attrs&uv.AttrConceal != 0 {
		return TerminalCell{Rune: ' ', Width: cell.Width, Style: style}
	}
	return TerminalCell{Rune: main, Combining: []rune(cell.Content[size:]), Width: cell.Width, Style: style}
}

func terminalColor(value color.Color) tcell.Color {
	if value == nil {
		return tcell.ColorDefault
	}
	r, g, b, _ := value.RGBA()
	return tcell.NewRGBColor(int32(r>>8), int32(g>>8), int32(b>>8))
}

func (s *TerminalSession) Close() error {
	s.cancel()
	<-s.done
	s.errorMu.Lock()
	defer s.errorMu.Unlock()
	return s.problem
}

func (s *TerminalSession) Done() <-chan struct{} { return s.done }
func (s *TerminalSession) PID() int              { return s.pid }

func (s *TerminalSession) supervise() {
	defer close(s.done)
	defer s.process.Release()
	ticker := time.NewTicker(s.options.PollInterval)
	defer ticker.Stop()
	groups := map[int]struct{}{s.pid: {}}
	reaped, stopping, killed := false, false, false
	var status unix.WaitStatus
	var deadline time.Time
	done := s.ctx.Done()
	for {
		if !reaped {
			pid, err := unix.Wait4(s.pid, &status, unix.WNOHANG, nil)
			if err != nil && err != unix.EINTR {
				s.fail(fmt.Errorf("等待终端退出失败：%w", err))
				reaped = true
			} else {
				reaped = pid == s.pid
			}
		}
		if reaped && !stopping {
			timer := time.NewTimer(s.options.StopTimeout)
			select {
			case <-s.readDone:
			case <-timer.C:
			case <-s.ctx.Done():
			}
			timer.Stop()
			break
		}
		if stopping {
			if reaped && !terminalGroupsAlive(groups) {
				break
			}
			if !time.Now().Before(deadline) {
				if killed {
					s.errorMu.Lock()
					s.problem = errors.Join(s.problem, fmt.Errorf("终端或其任务未能在停止期限内退出"))
					s.errorMu.Unlock()
					break
				}
				terminalSignalGroups(groups, unix.SIGKILL)
				killed = true
				deadline = time.Now().Add(s.options.StopTimeout)
			}
		}
		select {
		case <-done:
			done = nil
			stopping = true
			terminalForegroundGroups(groups, int(s.master.Fd()), s.pid)
			terminalSignalGroups(groups, unix.SIGTERM)
			terminalSignalGroups(groups, unix.SIGHUP)
			terminalSignalGroups(groups, unix.SIGCONT)
			s.stopIO()
			deadline = time.Now().Add(s.options.StopTimeout)
		case <-ticker.C:
		}
	}
	s.cancel()
	s.stopIO()
	s.workers.Wait()
	s.mu.Lock()
	s.exited = true
	if !stopping && status.Exited() && status.ExitStatus() != 0 {
		s.errorMu.Lock()
		s.problem = errors.Join(s.problem, fmt.Errorf("shell 退出状态码 %d", status.ExitStatus()))
		s.errorMu.Unlock()
	}
	s.revision++
	s.mu.Unlock()
	s.notify()
}

func terminalSignalGroups(groups map[int]struct{}, signal unix.Signal) {
	for group := range groups {
		if group > 0 && group != unix.Getpgrp() {
			_ = unix.Kill(-group, signal)
		}
	}
}

func terminalForegroundGroups(groups map[int]struct{}, terminal, shell int) {
	if group, err := unix.IoctlGetInt(terminal, unix.TIOCGPGRP); err == nil && group > 0 && group != unix.Getpgrp() {
		groups[group] = struct{}{}
	}
	// macOS can reject a master-side foreground ioctl from the outer
	// session. The child shell's native process record reports the same
	// controlling-terminal foreground group without launching ps.
	if process, err := unix.SysctlKinfoProc("kern.proc.pid", shell); err == nil {
		group := int(process.Eproc.Tpgid)
		if group > 0 && group != unix.Getpgrp() {
			groups[group] = struct{}{}
		}
	}
}

func terminalGroupsAlive(groups map[int]struct{}) bool {
	for group := range groups {
		if group > 0 && group != unix.Getpgrp() {
			if err := unix.Kill(-group, 0); err == nil || err == unix.EPERM {
				return true
			}
		}
	}
	return false
}
