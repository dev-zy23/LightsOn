package cli

import (
	"context"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type terminalSize struct{ width, height int }

// terminalPane paints terminal cells, never raw ANSI text. The real shell owns
// its PTY; all keyboard input reaches that shell instead of the app shortcuts.
type terminalPane struct {
	*tview.Box
	session      *TerminalSession
	resize       chan terminalSize
	lastSize     terminalSize
	scrollOffset int
	noColor      bool
	issue        func(error)
	changed      func()
}

func newTerminalPane(ctx context.Context, session *TerminalSession, noColor bool, issue func(error), changed func()) *terminalPane {
	pane := &terminalPane{Box: tview.NewBox(), session: session, resize: make(chan terminalSize, 1), noColor: noColor, issue: issue, changed: changed}
	pane.SetBackgroundColor(tcell.ColorDefault)
	go func() {
		for {
			select {
			case size := <-pane.resize:
				if err := session.Resize(size.width, size.height); err != nil && ctx.Err() == nil {
					issue(err)
				}
			case <-session.Done():
				return
			case <-ctx.Done():
				return
			}
		}
	}()
	return pane
}

func (p *terminalPane) Draw(screen tcell.Screen) {
	p.Box.DrawForSubclass(screen, p)
	x, y, width, height := p.GetInnerRect()
	if width <= 0 || height <= 0 {
		return
	}
	size := terminalSize{width, height}
	if size != p.lastSize {
		select {
		case p.resize <- size:
		default:
			select {
			case <-p.resize:
			default:
			}
			select {
			case p.resize <- size:
			default:
			}
		}
		p.lastSize = size
	}
	snapshot := p.session.SnapshotAt(p.scrollOffset)
	p.scrollOffset = snapshot.ScrollOffset
	for row := 0; row < min(height, snapshot.Height); row++ {
		for column := 0; column < min(width, snapshot.Width); {
			cell := snapshot.Cells[row*snapshot.Width+column]
			if cell.Width == 0 {
				column++
				continue
			}
			if column+cell.Width > width {
				break
			}
			style := cell.Style
			if p.noColor {
				style = style.Foreground(tcell.ColorDefault).Background(tcell.ColorDefault)
			}
			screen.SetContent(x+column, y+row, cell.Rune, cell.Combining, style)
			column += max(1, cell.Width)
		}
	}
	if p.HasFocus() && snapshot.CursorVisible && snapshot.ScrollOffset == 0 && snapshot.CursorX < width && snapshot.CursorY < height {
		screen.ShowCursor(x+snapshot.CursorX, y+snapshot.CursorY)
	} else {
		screen.HideCursor()
	}
}

func (p *terminalPane) scroll(lines int) {
	snapshot := p.session.Snapshot()
	p.scrollOffset = max(0, min(snapshot.ScrollbackLines, p.scrollOffset+lines))
	p.changed()
}

func (p *terminalPane) InputHandler() func(*tcell.EventKey, func(tview.Primitive)) {
	return p.WrapInputHandler(func(event *tcell.EventKey, _ func(tview.Primitive)) {
		_, _, _, height := p.GetInnerRect()
		if event.Modifiers()&tcell.ModShift != 0 && !p.session.Snapshot().AltScreen {
			switch event.Key() {
			case tcell.KeyPgUp:
				p.scroll(max(1, height-1))
				return
			case tcell.KeyPgDn:
				p.scroll(-max(1, height-1))
				return
			}
		}
		p.scrollOffset = 0
		if err := p.session.SendKey(event); err != nil {
			p.issue(err)
		}
	})
}

func (p *terminalPane) PasteHandler() func(string, func(tview.Primitive)) {
	return p.WrapPasteHandler(func(text string, _ func(tview.Primitive)) {
		p.scrollOffset = 0
		if err := p.session.Paste(text); err != nil {
			p.issue(err)
		}
	})
}

func (p *terminalPane) MouseHandler() func(tview.MouseAction, *tcell.EventMouse, func(tview.Primitive)) (bool, tview.Primitive) {
	return p.WrapMouseHandler(func(action tview.MouseAction, event *tcell.EventMouse, focus func(tview.Primitive)) (bool, tview.Primitive) {
		x, y := event.Position()
		if !p.InRect(x, y) {
			return false, nil
		}
		focus(p)
		_, _, _, height := p.GetInnerRect()
		switch action {
		case tview.MouseScrollUp:
			p.scroll(max(1, height/4))
		case tview.MouseScrollDown:
			p.scroll(-max(1, height/4))
		}
		return true, nil
	})
}
