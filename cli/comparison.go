package cli

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/rivo/uniseg"
)

type ComparisonCell struct {
	Line  int // One-based source line. Zero is an absent cell, never an invented line.
	Text  string
	Kind  string // context, added or removed
	Spans []ComparisonSpan
}

type ComparisonRow struct {
	Before, After ComparisonCell
	Hunk          string
}

// Comparison is a bounded, width-independent model. Build once per selected
// event; resizing or switching between split/unified views only renders it.
type Comparison struct {
	Path                    string
	BeforeLabel, AfterLabel string
	BeforeLines, AfterLines int
	MinColumns              int
	Rows                    []ComparisonRow
	Notes                   []string
	Comparable              bool
	Truncated               bool
	InlineLimited           bool
}

func BuildComparison(event ChangeEvent, settings Settings) Comparison {
	c := Comparison{Path: event.Path, BeforeLabel: "修改前", AfterLabel: "修改后", MinColumns: settings.DiffSplitMinimumColumns}
	c.Notes = comparisonMetadataNotes(event)
	if event.Before == nil {
		c.BeforeLabel += " · 不存在"
	}
	if event.After == nil {
		c.AfterLabel += " · 不存在"
	}
	if event.IsDirectory() {
		c.Notes = append(c.Notes, "目录不是文本；子文件变更单独记录，此处不合计子树容量。")
		return c
	}
	if (event.Before != nil && event.Before.IsSymlink) || (event.After != nil && event.After.IsSymlink) {
		c.Notes = append(c.Notes, "符号链接：不读取目标内容。")
		return c
	}
	var old, new *string
	if event.Before != nil {
		old = event.Before.Text
	}
	if event.After != nil {
		new = event.After.Text
	}
	empty := ""
	if event.Kind == Added && event.Before == nil {
		old = &empty
	}
	if event.Kind == Deleted && event.After == nil {
		new = &empty
	}
	if old == nil && event.Before != nil {
		c.BeforeLabel += " · 无快照"
	}
	if new == nil && event.After != nil {
		c.AfterLabel += " · 无快照"
	}
	if old == nil || new == nil {
		c.Notes = append(c.Notes, "缺少可比较的文本快照；不将当前内容虚构成新增或删除。")
		for _, record := range []*FileRecord{event.Before, event.After} {
			if record != nil && record.TextNote != "" {
				c.Notes = append(c.Notes, record.TextNote)
			}
		}
		if old != nil {
			c.preview(*old, true, settings)
		} else if new != nil {
			c.preview(*new, false, settings)
		}
		return c
	}
	if !c.allowText(*old, settings) || !c.allowText(*new, settings) {
		return c
	}
	c.Comparable = true
	a, b := diffTextLines(*old), diffTextLines(*new)
	c.BeforeLines, c.AfterLines = len(a), len(b)
	if *old == *new {
		if event.Kind == Added && event.Before == nil {
			c.Notes = append(c.Notes, "新增空文本文件；没有文本行可供对比。")
		} else if event.Kind == Deleted && event.After == nil {
			c.Notes = append(c.Notes, "删除空文本文件；没有文本行可供对比。")
		} else {
			c.Notes = append(c.Notes, "已保留的前后文本内容相同。")
		}
		return c
	}
	if event.Kind == Modified && strings.HasSuffix(*old, "\n") != strings.HasSuffix(*new, "\n") {
		note := "文件末尾移除换行。"
		if strings.HasSuffix(*new, "\n") {
			note = "文件末尾新增换行。"
		}
		c.Notes = append(c.Notes, note)
	}
	context := max(0, min(settings.DiffContextLines, max(1, settings.DiffLineLimit)))
	groups, allowed := comparisonGroups(a, b, context, settings.DiffMatchWorkLimit)
	if !allowed {
		c.Comparable, c.Truncated = false, true
		c.Notes = append(c.Notes, comparisonWorkNote())
		return c
	}
	remaining := max(0, settings.DiffOutputLineLimit)
	inlineWork := settings.InlineDiffWorkLimit
	appendRow := func(row ComparisonRow, cost int) bool {
		if cost > remaining {
			c.Truncated = true
			return false
		}
		c.Rows = append(c.Rows, row)
		remaining -= cost
		return true
	}
	cell := func(lines []string, index int, kind string) ComparisonCell {
		return ComparisonCell{Line: index + 1, Text: strings.TrimSuffix(lines[index], "\n"), Kind: kind}
	}
groupsLoop:
	for _, group := range groups {
		if len(group) == 0 {
			continue
		}
		first, last := group[0], group[len(group)-1]
		hunk := "@@ -" + comparisonRange(first.I1, last.I2) + " +" + comparisonRange(first.J1, last.J2) + " @@"
		if !appendRow(ComparisonRow{Hunk: hunk}, 1) {
			break
		}
		for _, op := range group {
			for index := 0; index < max(op.I2-op.I1, op.J2-op.J1); index++ {
				row := ComparisonRow{}
				if op.Tag == 'e' {
					row.Before = cell(a, op.I1+index, "context")
					row.After = cell(b, op.J1+index, "context")
				} else {
					if op.Tag != 'i' && op.I1+index < op.I2 {
						row.Before = cell(a, op.I1+index, "removed")
					}
					if op.Tag != 'd' && op.J1+index < op.J2 {
						row.After = cell(b, op.J1+index, "added")
					}
				}
				cost := 1
				if row.Before.Kind == "removed" && row.After.Kind == "added" {
					cost = 2
				}
				if !appendRow(row, cost) {
					break groupsLoop
				}
				stored := &c.Rows[len(c.Rows)-1]
				if stored.Before.Kind == "removed" && stored.After.Kind == "added" {
					var exact bool
					stored.Before.Spans, stored.After.Spans, exact = comparisonInline(stored.Before.Text, stored.After.Text, settings.InlineDiffMaxTokens, &inlineWork)
					c.InlineLimited = c.InlineLimited || !exact
				} else {
					for _, cell := range []*ComparisonCell{&stored.Before, &stored.After} {
						if cell.Kind == "removed" || cell.Kind == "added" {
							cell.Spans = []ComparisonSpan{{Text: cell.Text, Changed: true}}
						}
					}
				}
			}
		}
	}
	if c.Truncated {
		c.Notes = append(c.Notes, fmt.Sprintf("已达到 %d 行差异输出上限；未显示的内容没有被判为相同。", settings.DiffOutputLineLimit))
	}
	if c.InlineLimited {
		c.Notes = append(c.Notes, "部分行的单词比较超过处理上限，仅以 +/− 标示变化行，不推测文字颜色。")
	}
	if len(c.Rows) == 0 && !c.Truncated {
		c.Notes = append(c.Notes, "文本行内容相同；仅末尾换行状态变化。")
	}
	return c
}

// Metadata is derived directly from the saved records. No second matcher or
// filesystem read is needed, and unchanged fields are omitted.
func comparisonMetadataNotes(event ChangeEvent) []string {
	var notes []string
	before, after := event.Before, event.After
	if before == nil || after == nil || before.Bytes != after.Bytes {
		a, b := "不存在", "不存在"
		if before != nil {
			a = FormatBytes(before.Bytes)
		}
		if after != nil {
			b = FormatBytes(after.Bytes)
		}
		label := "大小"
		if event.IsDirectory() {
			label = "目录项自身大小"
		}
		notes = append(notes, label+"  "+a+" → "+b)
	}
	if before != nil && after != nil {
		for _, field := range []struct {
			name     string
			old, new int64
		}{
			{"修改时间", before.ModifiedNS, after.ModifiedNS},
			{"文件信息更新时间", before.ChangedNS, after.ChangedNS},
		} {
			if field.old == field.new {
				continue
			}
			a := time.Unix(0, field.old).Format("2006-01-02 15:04:05.000")
			b := time.Unix(0, field.new).Format("2006-01-02 15:04:05.000")
			note := field.name + "  " + a + " → " + b
			if a == b {
				note += "（显示时间相同，原始时间戳有变化）"
			}
			notes = append(notes, note)
		}
		if before.Device != after.Device || before.Inode != after.Inode {
			notes = append(notes, fmt.Sprintf("文件身份（设备:标识）  %d:%d → %d:%d", before.Device, before.Inode, after.Device, after.Inode))
		}
		if before.IsDirectory != after.IsDirectory || before.IsSymlink != after.IsSymlink {
			kind := func(record *FileRecord) string {
				if record.IsSymlink {
					return "符号链接"
				}
				if record.IsDirectory {
					return "目录"
				}
				return "文件"
			}
			notes = append(notes, "类型  "+kind(before)+" → "+kind(after))
		}
	}
	if event.Note != "" {
		notes = append(notes, event.Note)
	}
	return notes
}

func (c *Comparison) allowText(text string, settings Settings) bool {
	if !comparisonTextAllowed(text, settings) {
		c.Truncated = true
		c.Notes = append(c.Notes, "超过文本字节或行数比较上限，仅显示文件信息；没有对截断文本生成差异。")
		return false
	}
	return true
}

func (c *Comparison) preview(text string, before bool, settings Settings) {
	if !c.allowText(text, settings) {
		return
	}
	lines := diffTextLines(text)
	if before {
		c.BeforeLines = len(lines)
	} else {
		c.AfterLines = len(lines)
	}
	for index, line := range lines {
		if index >= max(0, settings.DiffOutputLineLimit) {
			c.Truncated = true
			c.Notes = append(c.Notes, "快照预览已截断；这不是完整内容差异。")
			break
		}
		cell := ComparisonCell{Line: index + 1, Text: strings.TrimSuffix(line, "\n"), Kind: "context"}
		row := ComparisonRow{}
		if before {
			row.Before = cell
		} else {
			row.After = cell
		}
		c.Rows = append(c.Rows, row)
	}
}

func comparisonLineCount(text string) int {
	if text == "" {
		return 0
	}
	count := strings.Count(text, "\n")
	if !strings.HasSuffix(text, "\n") {
		count++
	}
	return count
}

func comparisonRange(start, end int) string {
	count := end - start
	if count == 0 {
		return fmt.Sprintf("%d,0", start)
	}
	if count == 1 {
		return strconv.Itoa(start + 1)
	}
	return fmt.Sprintf("%d,%d", start+1, count)
}

// RenderComparison returns escaped tview markup, not ANSI escapes. Give it
// directly to a DynamicColors TextView; do not escape the returned value again.
func RenderComparison(c Comparison, width int, ascii, noColor bool) string {
	return renderComparison(c, width, ascii, noColor, true, false)
}

func RenderComparisonUnified(c Comparison, width int, ascii, noColor bool) string {
	return renderComparison(c, width, ascii, noColor, true, true)
}

// RenderComparisonPlain is also safe for terminal logs and has no tview tags.
func RenderComparisonPlain(c Comparison, width int, ascii bool) string {
	return renderComparison(c, width, ascii, true, false, false)
}

func renderComparison(c Comparison, width int, ascii, noColor, markup, unified bool) string {
	return renderComparisonWrapped(c, width, ascii, noColor, markup, unified)
}

func comparisonStyle(text, kind string, color bool) string {
	if !color {
		return text
	}
	switch kind {
	case "added":
		return "[#11592b:#e3f6e9:b]" + text + "[-:-:-]"
	case "removed":
		return "[#790d23:#ffe9ec:b]" + text + "[-:-:-]"
	case "heading":
		return "[::b]" + text + "[-:-:-]"
	default:
		return text
	}
}

// Escape terminal controls and bidi formatting before measuring cells. Keep
// joiners needed by normal emoji/script grapheme clusters, then clip by cluster.
func comparisonClean(text string) string {
	var out strings.Builder
	for _, r := range text {
		switch {
		case r == '\t':
			out.WriteString("    ")
		case unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || (unicode.Is(unicode.Cf, r) && r != '\u200c' && r != '\u200d'):
			fmt.Fprintf(&out, "\\u%04x", r)
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

func comparisonClip(text string, width int, ascii bool) string {
	if width <= 0 {
		return ""
	}
	text = comparisonClean(text)
	if uniseg.StringWidth(text) <= width {
		return text
	}
	marker := "…"
	if ascii {
		marker = "..."
	}
	if len(marker) > width && ascii {
		return strings.Repeat(".", width)
	}
	available := width - uniseg.StringWidth(marker)
	var out strings.Builder
	used := 0
	clusters := uniseg.NewGraphemes(text)
	for clusters.Next() {
		part := clusters.Str()
		size := uniseg.StringWidth(part)
		if used+size > available {
			break
		}
		out.WriteString(part)
		used += size
	}
	out.WriteString(marker)
	return out.String()
}

func comparisonPad(text string, width int, ascii bool) string {
	text = comparisonClip(text, width, ascii)
	return text + strings.Repeat(" ", max(0, width-uniseg.StringWidth(text)))
}
