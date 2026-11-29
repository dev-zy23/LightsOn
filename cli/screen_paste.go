package cli

import (
	"sync"

	"github.com/gdamore/tcell/v2"
)

// NewPasteScreen adapts one application screen lifecycle for tview v0.42's
// paste collector, which drops native LF (Ctrl-J) events. Pasted CR, LF and
// CRLF become one semantic LF line ending; keys outside paste stay unchanged.
// PollEvent must have one consumer, as required by tcell.Screen.
func NewPasteScreen(screen tcell.Screen) tcell.Screen {
	return &pasteScreen{Screen: screen}
}

type pasteScreen struct {
	tcell.Screen
	initOnce            sync.Once
	initError           error
	pasting, previousCR bool
}

// SetScreen calls Init itself and discards its error. The owner can explicitly
// check Init first, then SetScreen without initializing the real TTY twice.
func (s *pasteScreen) Init() error {
	s.initOnce.Do(func() { s.initError = s.Screen.Init() })
	return s.initError
}

func (s *pasteScreen) PollEvent() tcell.Event {
	for {
		event := s.Screen.PollEvent()
		switch current := event.(type) {
		case nil:
			s.pasting, s.previousCR = false, false
		case *tcell.EventPaste:
			s.pasting, s.previousCR = current.Start(), false
		case *tcell.EventKey:
			if s.pasting {
				switch current.Key() {
				case tcell.KeyEnter:
					s.previousCR = true
				case tcell.KeyCtrlJ:
					paired := s.previousCR
					s.previousCR = false
					if paired {
						continue
					}
					return tcell.NewEventKey(tcell.KeyEnter, 0, current.Modifiers())
				default:
					// App wake keys and resize/mouse events are not clipboard
					// characters and must not split a CRLF pair.
					if current.Key() == tcell.KeyRune || current.Key() < tcell.KeyRune {
						s.previousCR = false
					}
				}
			}
		}
		return event
	}
}
