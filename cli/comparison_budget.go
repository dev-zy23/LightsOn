package cli

import "github.com/pmezard/go-difflib/difflib"

func comparisonTextAllowed(text string, settings Settings) bool {
	return (settings.TextByteLimit <= 0 || len(text) <= settings.TextByteLimit) &&
		comparisonLineCount(text) <= max(1, settings.DiffLineLimit)
}

// comparisonGroups trims known-equal ends, retaining requested context. Returned
// opcodes address the original full slices, so source line numbers stay exact.
// The preflight guard estimates equal-line candidate work; it is not a CPU
// instruction or elapsed-time guarantee. Production settings require a budget.
func comparisonGroups(a, b []string, context, workLimit int) ([][]difflib.OpCode, bool) {
	context = max(0, min(context, max(len(a), len(b))))
	prefix := 0
	for prefix < min(len(a), len(b)) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < min(len(a), len(b))-prefix && a[len(a)-suffix-1] == b[len(b)-suffix-1] {
		suffix++
	}
	start := max(0, prefix-context)
	endA, endB := min(len(a), len(a)-suffix+context), min(len(b), len(b)-suffix+context)
	left, right := a[start:endA], b[start:endB]
	if !comparisonWorkAllowed(left, right, workLimit) {
		return nil, false
	}
	// Popular repeated lines are still real content. Bound their matching work
	// rather than applying auto-junk heuristics that can obscure small changes.
	groups := difflib.NewMatcherWithJunk(left, right, false, nil).GetGroupedOpCodes(context)
	for _, group := range groups {
		for index := range group {
			group[index].I1 += start
			group[index].I2 += start
			group[index].J1 += start
			group[index].J2 += start
		}
	}
	return groups, true
}

func comparisonWorkAllowed(a, b []string, limit int) bool {
	if limit <= 0 || len(a) > limit || len(b) > limit-len(a) {
		return false
	}
	remaining := limit - len(a) - len(b)
	counts := make(map[string]int, len(b))
	for _, line := range b {
		counts[line]++
	}
	for _, line := range a {
		matches := counts[line]
		if matches > remaining {
			return false
		}
		remaining -= matches
	}
	return true
}

func comparisonWorkNote() string {
	return "已保存的前后文本内容不同；精确对比超过工作上限，仅显示文件信息，未推测变化行或文字颜色。"
}
