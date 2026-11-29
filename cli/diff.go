package cli

import (
	"fmt"
	"strings"
	"time"
)

func DescribeChange(event ChangeEvent, settings Settings) []DiffLine {
	lines := []DiffLine{{"heading", event.Kind.Symbol() + " " + event.Kind.Title() + "  " + event.Path}}
	if event.IsDirectory() {
		return append(lines, DiffLine{"note", "目录变更；文件变更在列表中逐项记录。"})
	}
	beforeSize, afterSize := "不存在", "不存在"
	if event.Before != nil {
		beforeSize = FormatBytes(event.Before.Bytes)
	}
	if event.After != nil {
		afterSize = FormatBytes(event.After.Bytes)
	}
	lines = append(lines, DiffLine{"note", fmt.Sprintf("大小  %s → %s  (%+d B)", beforeSize, afterSize, event.Delta())})
	fileTime := func(record *FileRecord) string {
		if record == nil {
			return "不存在"
		}
		return time.Unix(0, record.ModifiedNS).Format("2006-01-02 15:04:05.000")
	}
	lines = append(lines, DiffLine{"note", "修改时间  " + fileTime(event.Before) + " → " + fileTime(event.After)})
	if event.Before != nil && event.After != nil && (event.Before.Device != event.After.Device || event.Before.Inode != event.After.Inode) {
		lines = append(lines, DiffLine{"note", "文件身份已替换，可能是原子保存或同名文件替换。"})
	}
	if event.Note != "" {
		lines = append(lines, DiffLine{"note", event.Note})
	}
	if (event.Before != nil && event.Before.IsSymlink) || (event.After != nil && event.After.IsSymlink) {
		return append(lines, DiffLine{"note", "符号链接：不读取目标内容。"})
	}
	var old, new *string
	if event.Before != nil {
		old = event.Before.Text
	}
	if event.After != nil {
		new = event.After.Text
	}
	empty := ""
	if event.Kind == Added {
		old = &empty
	}
	if event.Kind == Deleted {
		new = &empty
	}
	if old == nil || new == nil {
		note := "没有可比较的文本快照。"
		if event.After != nil && event.After.TextNote != "" {
			note = event.After.TextNote
		} else if event.Before != nil && event.Before.TextNote != "" {
			note = event.Before.TextNote
		}
		lines = append(lines, DiffLine{"note", note})
		if event.Kind == Modified && old == nil && new != nil {
			if !comparisonTextAllowed(*new, settings) {
				return append(lines, DiffLine{"note", "当前文本超过预览上限，仅显示文件信息；缺少修改前文本，未生成内容差异。"})
			}
			lines = append(lines, DiffLine{"note", "未保留修改前文本；以下为当前内容，不作为新增行。"})
			for i, line := range diffTextLines(*new) {
				if i >= settings.DiffOutputLineLimit {
					lines = append(lines, DiffLine{"note", "当前内容预览已达到显示上限；这不是完整文本差异。"})
					break
				}
				lines = append(lines, DiffLine{"context", "  " + strings.TrimSuffix(line, "\n")})
			}
		}
		return lines
	}
	if *old == *new {
		return append(lines, DiffLine{"note", "文本内容相同；变化来自时间、文件身份或其他文件信息。"})
	}
	if !comparisonTextAllowed(*old, settings) || !comparisonTextAllowed(*new, settings) {
		return append(lines, DiffLine{"note", "超过文本字节或行数比较上限，仅显示文件信息；没有对截断文本生成差异。"})
	}
	a, b := diffTextLines(*old), diffTextLines(*new)
	groups, allowed := comparisonGroups(a, b, settings.DiffContextLines, settings.DiffMatchWorkLimit)
	if !allowed {
		return append(lines, DiffLine{"note", comparisonWorkNote()})
	}
	remaining := max(0, settings.DiffOutputLineLimit)
	appendLine := func(kind, text string) bool {
		if remaining == 0 {
			return false
		}
		lines = append(lines, DiffLine{kind, text})
		remaining--
		return true
	}
	truncated := false
	if len(groups) > 0 {
		truncated = !appendLine("heading", "--- 修改前") || !appendLine("heading", "+++ 修改后")
	}
groupsLoop:
	for _, group := range groups {
		if truncated || len(group) == 0 {
			break
		}
		first, last := group[0], group[len(group)-1]
		if !appendLine("heading", "@@ -"+comparisonRange(first.I1, last.I2)+" +"+comparisonRange(first.J1, last.J2)+" @@") {
			truncated = true
			break
		}
		for _, op := range group {
			if op.Tag == 'e' {
				for index := op.I1; index < op.I2; index++ {
					if !appendLine("context", " "+strings.TrimSuffix(a[index], "\n")) {
						truncated = true
						break groupsLoop
					}
				}
				continue
			}
			if op.Tag != 'i' {
				for index := op.I1; index < op.I2; index++ {
					if !appendLine("removed", "-"+strings.TrimSuffix(a[index], "\n")) {
						truncated = true
						break groupsLoop
					}
				}
			}
			if op.Tag != 'd' {
				for index := op.J1; index < op.J2; index++ {
					if !appendLine("added", "+"+strings.TrimSuffix(b[index], "\n")) {
						truncated = true
						break groupsLoop
					}
				}
			}
		}
	}
	if truncated {
		lines = append(lines, DiffLine{"note", "已达到差异显示上限；未显示的内容没有被判为相同。"})
	}
	if strings.HasSuffix(*old, "\n") != strings.HasSuffix(*new, "\n") {
		note := "文件末尾移除换行。"
		if strings.HasSuffix(*new, "\n") {
			note = "文件末尾新增换行。"
		}
		lines = append(lines, DiffLine{"note", note})
	}
	return lines
}

// The diff writer needs line endings; a trailing newline does not add a blank
// line. End-of-file newline changes are described separately above.
func diffTextLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.SplitAfter(text, "\n")
	last := len(lines) - 1
	if lines[last] == "" {
		return lines[:last]
	}
	lines[last] += "\n"
	return lines
}
