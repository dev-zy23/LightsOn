package cli

import (
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rivo/uniseg"
)

// eventListRow is one physical table row. Only First is a selection anchor;
// every continuation still identifies its owning history entry. Text is plain,
// control-cleaned text: the UI must escape markup before constructing a cell.
type eventListRow struct {
	EventIndex  int
	First       bool
	Metadata    bool
	Text        string
	PathSegment string
}

type eventRowKey struct {
	path      string
	observed  time.Time
	kind      ChangeKind
	delta     int64
	directory bool
	hidden    bool
}

type eventRowLayout struct {
	key      eventRowKey
	metadata []string
	path     []string
	indent   string
}

type eventRowItem struct {
	index, first, end int
	layout            *eventRowLayout
}

// eventListRows caches wrapping per retained event and uses one span per event,
// rather than allocating a row map for every wrapped path line. Call Update
// with a new revision after history, visibility or root changes. Metric refreshes
// with the same revision/width do no formatting or path work.
type eventListRows struct {
	revision uint64
	width    int
	ready    bool
	roots    []string
	items    []eventRowItem
	layouts  map[int64]*eventRowLayout
	first    map[int64]int
	total    int
}

func (c *eventListRows) Update(events []ChangeEvent, visible []int, roots []string, hidden func(string) bool, width int, revision uint64) bool {
	width = max(2, width) // A complete wide grapheme needs at least two cells.
	contextChanged := c.width != width || !slices.Equal(c.roots, roots)
	if c.ready && c.revision == revision && !contextChanged {
		return false
	}
	if c.layouts == nil {
		c.layouts = make(map[int64]*eventRowLayout)
		c.first = make(map[int64]int)
	}
	if contextChanged {
		clear(c.layouts)
	}
	clear(c.first)
	oldLength := len(c.items)
	c.items = c.items[:0]
	c.total = 0
	for _, index := range visible {
		if index < 0 || index >= len(events) {
			continue
		}
		event := events[index]
		key := eventRowKey{path: event.Path, observed: event.ObservedAt, kind: event.Kind,
			delta: event.Delta(), directory: event.IsDirectory(), hidden: hidden != nil && hidden(event.Path)}
		layout := c.layouts[event.ID]
		if layout == nil || layout.key != key {
			layout = makeEventRowLayout(key, roots, width)
			c.layouts[event.ID] = layout
		}
		c.first[event.ID] = c.total
		end := c.total + len(layout.metadata) + len(layout.path)
		c.items = append(c.items, eventRowItem{index: index, first: c.total, end: end, layout: layout})
		c.total = end
	}
	// Drop all references to removed records, including spare slice capacity.
	if oldLength > len(c.items) {
		clear(c.items[len(c.items):oldLength])
	}
	for id := range c.layouts {
		if _, retained := c.first[id]; !retained {
			delete(c.layouts, id)
		}
	}
	c.roots = append(c.roots[:0], roots...)
	c.width, c.revision, c.ready = width, revision, true
	return true
}

func (c *eventListRows) Len() int { return c.total }

func (c *eventListRows) FirstRow(eventID int64) (int, bool) {
	row, ok := c.first[eventID]
	return row, ok
}

func (c *eventListRows) Row(row int) (eventListRow, bool) {
	if row < 0 || row >= c.total {
		return eventListRow{}, false
	}
	position := sort.Search(len(c.items), func(index int) bool { return c.items[index].end > row })
	item := c.items[position]
	part := row - item.first
	result := eventListRow{EventIndex: item.index, First: part == 0, Metadata: part < len(item.layout.metadata)}
	if result.Metadata {
		result.Text = item.layout.metadata[part]
	} else {
		result.PathSegment = item.layout.path[part-len(item.layout.metadata)]
		result.Text = item.layout.indent + result.PathSegment
	}
	return result, true
}

func makeEventRowLayout(key eventRowKey, roots []string, width int) *eventRowLayout {
	change := FormatBytes(key.delta)
	switch {
	case key.directory:
		change = "—"
	case key.kind == Modified && key.delta == 0:
		change = "大小未变"
	case key.delta > 0:
		change = "+" + change
	}
	metadata := key.observed.Format("15:04:05") + "  " + key.kind.Symbol() + key.kind.Title() + "  " + change
	path := eventDisplayPath(key.path, roots)
	if key.hidden {
		path = "[隐藏] " + path
	}
	indent := ""
	if width >= 4 {
		indent = "  "
	}
	return &eventRowLayout{key: key, metadata: wrapEventText(metadata, width),
		path: wrapEventText(CleanText(path), width-len(indent)), indent: indent}
}

func eventDisplayPath(path string, roots []string) string {
	selected, relative := "", ""
	for _, root := range roots {
		part, err := filepath.Rel(root, path)
		if err == nil && part != ".." && !strings.HasPrefix(part, ".."+string(filepath.Separator)) && len(root) > len(selected) {
			selected, relative = root, part
		}
	}
	if selected == "" {
		return path
	}
	if len(roots) == 1 {
		return relative
	}
	label := filepath.Base(selected)
	for _, other := range roots {
		if other != selected && filepath.Base(other) == label {
			return path // Same-named roots need their full path to stay distinct.
		}
	}
	return filepath.Join(label, relative)
}

// Keep grapheme clusters intact and retain every source byte. The minimum
// supported width is two, so normal CJK and emoji never need truncation.
func wrapEventText(text string, width int) []string {
	width = max(2, width)
	var rows []string
	graphemes := uniseg.NewGraphemes(text)
	start, used := 0, 0
	for graphemes.Next() {
		from, _ := graphemes.Positions()
		columns := uniseg.StringWidth(graphemes.Str())
		if used > 0 && used+columns > width {
			rows = append(rows, text[start:from])
			start, used = from, 0
		}
		used += columns
	}
	if start < len(text) || len(rows) == 0 {
		rows = append(rows, text[start:])
	}
	return rows
}
