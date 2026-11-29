package cli

import "github.com/gdamore/tcell/v2"

func (u *userInterface) borderColumns() int {
	if u.options.ASCII {
		return 0
	}
	return 2
}

func (u *userInterface) eventPaneWidth() int {
	width := u.width
	if width >= u.options.Settings.SplitMinimumColumns {
		width /= 2
	}
	return max(2, width-u.borderColumns())
}

func (u *userInterface) ensureEventRows() {
	var hidden func(string) bool
	if u.options.Visibility != nil {
		hidden = u.options.Visibility.IsHidden
	}
	u.eventRows.Update(u.history.events, u.visible, u.options.Roots, hidden, u.eventPaneWidth(), u.eventRevision)
}

func (u *userInterface) scrollEventRows(key tcell.Key) {
	u.following = false
	u.ensureEventRows()
	row, column := u.eventTable.GetOffset()
	_, _, _, height := u.eventTable.GetInnerRect()
	step := max(1, height-2)
	if key == tcell.KeyPgUp {
		step = -step
	}
	u.eventTable.SetOffset(max(0, min(max(0, u.eventRows.Len()-height+1), row+step)), column)
}
