package cli

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

func largeComparisonSettings() Settings {
	settings := comparisonSettings()
	settings.TextByteLimit = 4 << 20
	settings.DiffLineLimit = 20000
	settings.DiffMatchWorkLimit = 8000000
	return settings
}

func changedComparisonText(spans []ComparisonSpan) string {
	var text strings.Builder
	for _, span := range spans {
		if span.Changed {
			text.WriteString(span.Text)
		}
	}
	return text.String()
}

func TestComparisonLargeYAMLFindsMiddleAndFinalChangesWithOriginalLineNumbers(t *testing.T) {
	const count = 8968
	lines := make([]string, count)
	padding := strings.Repeat("x", 280)
	for index := range lines {
		lines[index] = fmt.Sprintf("row_%05d: 100 # %s\n", index, padding)
	}
	old := strings.Join(lines, "")
	if len(old) < 2500000 || len(old) > 3000000 {
		t.Fatal("fixture must exercise a roughly 2.55 MiB file")
	}
	lines[4500] = strings.Replace(lines[4500], ": 100 #", ": 200 #", 1)
	lines[count-1] = strings.Replace(lines[count-1], ": 100 #", ": 300 #", 1)
	new := strings.Join(lines, "")
	settings := largeComparisonSettings()
	event := comparisonEvent(Modified, &old, &new)
	c := BuildComparison(event, settings)
	if !c.Comparable || c.Truncated || c.InlineLimited || c.BeforeLines != count || c.AfterLines != count {
		t.Fatalf("large saved YAML did not receive an exact comparison: %+v", c.Notes)
	}
	changes := map[int]string{}
	hunks := map[string]bool{}
	for _, row := range c.Rows {
		if row.Hunk != "" {
			hunks[row.Hunk] = true
		}
		if row.Before.Kind == "removed" {
			if row.Before.Line != row.After.Line || changedComparisonText(row.Before.Spans) != "100" {
				t.Fatalf("wrong old source position or word highlight: %+v", row)
			}
			changes[row.After.Line] = changedComparisonText(row.After.Spans)
		}
	}
	if len(changes) != 2 || changes[4501] != "200" || changes[8968] != "300" ||
		!hunks["@@ -4500,3 +4500,3 @@"] || !hunks["@@ -8967,2 +8967,2 @@"] {
		t.Fatalf("late changes disappeared or hunk offsets changed: changes=%v hunks=%v", changes, hunks)
	}
	var raw []string
	for _, line := range DescribeChange(event, settings) {
		if line.Kind == "added" || line.Kind == "removed" || strings.HasPrefix(line.Text, "@@") {
			raw = append(raw, line.Text)
		}
	}
	output := strings.Join(raw, "\n")
	for _, expected := range []string{"@@ -4500,3 +4500,3 @@", "@@ -8967,2 +8967,2 @@", "-row_04500: 100", "+row_04500: 200", "-row_08967: 100", "+row_08967: 300"} {
		if !strings.Contains(output, expected) {
			t.Fatalf("raw/JSON comparison lost %q", expected)
		}
	}
}

func TestComparisonRepeatedCandidatesDeclineWithoutInventedHighlights(t *testing.T) {
	old := "head-old\n" + strings.Repeat("  repeated: value\n", 5000) + "tail-old\n"
	new := "head-new\n" + strings.Repeat("  repeated: value\n", 5000) + "tail-new\n"
	settings := largeComparisonSettings()
	event := comparisonEvent(Modified, &old, &new)
	c := BuildComparison(event, settings)
	notes := strings.Join(c.Notes, "\n")
	if c.Comparable || !c.Truncated || len(c.Rows) != 0 || !strings.Contains(notes, "内容不同") || !strings.Contains(notes, "精确对比超过工作上限") {
		t.Fatalf("over-budget text was falsely compared: rows=%d notes=%s", len(c.Rows), notes)
	}
	if rendered := RenderComparison(c, 100, false, false); strings.Contains(rendered, "#ffe9ec") || strings.Contains(rendered, "#e3f6e9") {
		t.Fatal("uncomputed differences were assigned red/green word highlights")
	}
	var rawNotes []string
	for _, line := range DescribeChange(event, settings) {
		if line.Kind == "added" || line.Kind == "removed" {
			t.Fatal("raw output invented line changes after match budget refusal")
		}
		rawNotes = append(rawNotes, line.Text)
	}
	if !strings.Contains(strings.Join(rawNotes, "\n"), "精确对比超过工作上限") {
		t.Fatal("raw output silently omitted the exact comparison")
	}
}

func TestComparisonTrimsLargeIdenticalEndsBeforeMatchingBudget(t *testing.T) {
	old := strings.Repeat("same\n", 9000) + "value: 100\n"
	new := strings.Repeat("same\n", 9000) + "value: 200\n"
	settings := largeComparisonSettings()
	settings.DiffMatchWorkLimit = 8 // The remaining two-line windows cost five.
	c := BuildComparison(comparisonEvent(Modified, &old, &new), settings)
	if !c.Comparable || c.Truncated || len(c.Rows) != 3 || c.Rows[2].Before.Line != 9001 || c.Rows[2].After.Line != 9001 {
		t.Fatalf("known-equal prefix consumed work budget or offsets were lost: %+v", c)
	}
	if changedComparisonText(c.Rows[2].Before.Spans) != "100" || changedComparisonText(c.Rows[2].After.Spans) != "200" {
		t.Fatal("trimmed matching did not preserve exact numeric token highlighting")
	}
}

func TestComparisonGroupsReconstructCompleteNewText(t *testing.T) {
	random := rand.New(rand.NewSource(17))
	pool := []string{"\n", "same\n", "alpha\n", "beta\n", "gamma\n"}
	for example := 0; example < 150; example++ {
		a, b := make([]string, random.Intn(30)), make([]string, random.Intn(30))
		for index := range a {
			a[index] = pool[random.Intn(len(pool))]
		}
		for index := range b {
			b[index] = pool[random.Intn(len(pool))]
		}
		groups, allowed := comparisonGroups(a, b, random.Intn(4), 100000)
		if !allowed {
			t.Fatal("small fixture unexpectedly exceeded matching budget")
		}
		var reconstructed []string
		cursor := 0
		for _, group := range groups {
			for _, op := range group {
				if op.Tag == 'e' {
					continue
				}
				if op.I1 < cursor || op.I2 > len(a) || op.J1 < 0 || op.J2 > len(b) {
					t.Fatalf("invalid original indices in example %d: %+v", example, op)
				}
				reconstructed = append(reconstructed, a[cursor:op.I1]...)
				if op.Tag != 'd' {
					reconstructed = append(reconstructed, b[op.J1:op.J2]...)
				}
				cursor = op.I2
			}
		}
		reconstructed = append(reconstructed, a[cursor:]...)
		if !slices.Equal(reconstructed, b) {
			t.Fatalf("trimmed/grouped diff missed content in example %d:\na=%q\nb=%q\nreconstructed=%q", example, a, b, reconstructed)
		}
	}
}

func TestDescribeChangeInputLimitAndPreviewTruncationAreExplicit(t *testing.T) {
	settings := comparisonSettings()
	settings.DiffLineLimit = 2
	old, new := "one\ntwo\nthree", "one\ntwo\nchanged"
	for _, line := range DescribeChange(comparisonEvent(Modified, &old, &new), settings) {
		if line.Kind == "added" || line.Kind == "removed" {
			t.Fatal("no-final-newline file exceeded line limit but was compared")
		}
	}
	settings = comparisonSettings()
	settings.DiffOutputLineLimit = 1
	event := comparisonEvent(Modified, nil, &new)
	event.Before = &FileRecord{TextNote: "未保留旧内容"}
	var notes []string
	for _, line := range DescribeChange(event, settings) {
		if line.Kind == "added" || line.Kind == "removed" {
			t.Fatal("partial preview became an invented diff")
		}
		notes = append(notes, line.Text)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "预览已达到显示上限") {
		t.Fatal("preview output was silently truncated")
	}
}
