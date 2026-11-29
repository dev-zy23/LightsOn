package cli

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type pasteEventScreen struct {
	tcell.Screen
	events    []tcell.Event
	initCount atomic.Int32
	initErr   error
}

func (s *pasteEventScreen) Init() error {
	s.initCount.Add(1)
	return s.initErr
}

func (s *pasteEventScreen) PollEvent() tcell.Event {
	if len(s.events) == 0 {
		return nil
	}
	event := s.events[0]
	s.events = s.events[1:]
	return event
}

func TestPasteScreenKeepsControlJOutsidePaste(t *testing.T) {
	before, after := tcell.NewEventKey(tcell.KeyCtrlJ, 0, tcell.ModCtrl), tcell.NewEventKey(tcell.KeyCtrlJ, 0, tcell.ModCtrl)
	start, end := tcell.NewEventPaste(true), tcell.NewEventPaste(false)
	base := &pasteEventScreen{events: []tcell.Event{before, start, tcell.NewEventKey(tcell.KeyCtrlJ, 0, tcell.ModCtrl), end, after}}
	screen := NewPasteScreen(base)
	if got := screen.PollEvent(); got != before {
		t.Fatal("changed normal Ctrl-J before paste")
	}
	if screen.PollEvent() != start {
		t.Fatal("changed paste-start event")
	}
	if got := screen.PollEvent().(*tcell.EventKey); got.Key() != tcell.KeyEnter {
		t.Fatalf("paste LF remained %s", got.Name())
	}
	if screen.PollEvent() != end || screen.PollEvent() != after {
		t.Fatal("changed paste-end or normal Ctrl-J after paste")
	}
}

func TestPasteScreenNormalizesCRLFPairsAcrossNonTextEvents(t *testing.T) {
	start, end := tcell.NewEventPaste(true), tcell.NewEventPaste(false)
	wake, resize := tcell.NewEventKey(tcell.KeyF64, 0, 0), tcell.NewEventResize(100, 24)
	base := &pasteEventScreen{events: []tcell.Event{start, tcell.NewEventKey(tcell.KeyEnter, 0, 0), wake, resize,
		tcell.NewEventKey(tcell.KeyCtrlJ, 0, 0), tcell.NewEventKey(tcell.KeyRune, 'x', 0), end}}
	screen := NewPasteScreen(base)
	for _, want := range []tcell.Event{start, base.events[1], wake, resize, base.events[5], end} {
		if got := screen.PollEvent(); got != want {
			t.Fatalf("got %T; expected preserved %T", got, want)
		}
	}
	if screen.PollEvent() != nil {
		t.Fatal("expected end of screen events")
	}
}

func TestPasteScreenDoesNotPairLineEndingsAcrossPasteBoundaries(t *testing.T) {
	base := &pasteEventScreen{events: []tcell.Event{
		tcell.NewEventPaste(true), tcell.NewEventKey(tcell.KeyEnter, 0, 0), tcell.NewEventPaste(false),
		tcell.NewEventPaste(true), tcell.NewEventKey(tcell.KeyCtrlJ, 0, 0), tcell.NewEventPaste(false),
	}}
	screen := NewPasteScreen(base)
	lineEndings := 0
	for event := screen.PollEvent(); event != nil; event = screen.PollEvent() {
		if key, ok := event.(*tcell.EventKey); ok && key.Key() == tcell.KeyEnter {
			lineEndings++
		}
	}
	if lineEndings != 2 {
		t.Fatalf("independent pastes produced %d line endings", lineEndings)
	}
}

func TestPasteScreenInitChecksErrorOnce(t *testing.T) {
	problem := errors.New("test terminal unavailable")
	base := &pasteEventScreen{initErr: problem}
	screen := NewPasteScreen(base)
	var workers sync.WaitGroup
	for index := 0; index < 8; index++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if err := screen.Init(); err != problem {
				t.Errorf("lost initialization error: %v", err)
			}
		}()
	}
	workers.Wait()
	if got := base.initCount.Load(); got != 1 {
		t.Fatalf("underlying screen initialized %d times", got)
	}
}

type pasteCaptureBox struct {
	*tview.Box
	accept func(string)
}

func (p *pasteCaptureBox) PasteHandler() func(string, func(tview.Primitive)) {
	return p.WrapPasteHandler(func(text string, _ func(tview.Primitive)) { p.accept(text) })
}

func TestPasteScreenPreservesMultilineTextThroughTviewCollector(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"LF", "one\ntwo\n", "one\ntwo\n"},
		{"CR", "one\rtwo\r", "one\ntwo\n"},
		{"CRLF", "one\r\ntwo\r\n", "one\ntwo\n"},
		{"mixed", "a\r\nb\nc\rd\r\n\n", "a\nb\nc\nd\n\n"},
		{"unicode and tab", "甲\t乙\r\n  丙\n", "甲\t乙\n  丙\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := tcell.NewSimulationScreen("UTF-8")
			screen := NewPasteScreen(base)
			if err := screen.Init(); err != nil {
				t.Fatal(err)
			}
			base.SetSize(80, 24)
			app := tview.NewApplication()
			app.SetScreen(screen).EnablePaste(true)
			captured := make(chan string, 1)
			widget := &pasteCaptureBox{Box: tview.NewBox(), accept: func(text string) { captured <- text; app.Stop() }}
			app.SetRoot(widget, true).SetFocus(widget)
			finished := make(chan error, 1)
			go func() { finished <- app.Run() }()
			base.PostEventWait(tcell.NewEventPaste(true))
			for _, r := range tc.input {
				base.PostEventWait(tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone))
			}
			base.PostEventWait(tcell.NewEventPaste(false))
			select {
			case got := <-captured:
				if got != tc.want {
					t.Errorf("paste %q became %q; want %q", tc.input, got, tc.want)
				}
			case <-time.After(5 * time.Second):
				app.Stop()
				t.Error("paste was not delivered")
			}
			select {
			case err := <-finished:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("application did not release its event loop")
			}
		})
	}
}
