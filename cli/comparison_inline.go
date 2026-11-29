package cli

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/pmezard/go-difflib/difflib"
	"github.com/rivo/tview"
	"github.com/rivo/uniseg"
)

var comparisonNumber = regexp.MustCompile(`^[+-]?(?:(?:[0-9]{1,3}(?:,[0-9]{3})+|[0-9]+)(?:\.[0-9]+)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?`)

// ComparisonSpan belongs to source text, never to line numbers or column fill.
type ComparisonSpan struct {
	Text    string
	Changed bool
}

func comparisonAppendSpan(spans []ComparisonSpan, text string, changed bool) []ComparisonSpan {
	if text == "" {
		return spans
	}
	if len(spans) > 0 && spans[len(spans)-1].Changed == changed {
		spans[len(spans)-1].Text += text
		return spans
	}
	return append(spans, ComparisonSpan{Text: text, Changed: changed})
}

func comparisonTokens(text string) []string {
	var result []string
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			result = append(result, word.String())
			word.Reset()
		}
	}
	clusters := uniseg.NewGraphemes(text)
	for clusters.Next() {
		part := clusters.Str()
		r, _ := utf8.DecodeRuneInString(part)
		// Unspaced CJK stays at visible-character boundaries. Latin words,
		// identifiers and numbers remain whole, including combining marks.
		isCJK := unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
		isWord := !isCJK && (unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || r == '_')
		if isWord {
			word.WriteString(part)
		} else {
			flush()
			result = append(result, part)
		}
	}
	flush()
	return comparisonMergeNumbers(text, result)
}

func comparisonMergeNumbers(text string, tokens []string) []string {
	result := make([]string, 0, len(tokens))
	position := 0
	for index := 0; index < len(tokens); {
		token := tokens[index]
		r, _ := utf8.DecodeRuneInString(token)
		candidate := r >= '0' && r <= '9' || r == '.' || r == '-' || r == '+'
		if (r == '-' || r == '+') && index > 0 {
			previous, _ := utf8.DecodeLastRuneInString(tokens[index-1])
			candidate = unicode.IsSpace(previous) || strings.ContainsRune("=([{,:;!?*/%+-&|^~<>", previous)
		}
		if candidate {
			literal := comparisonNumber.FindString(text[position:])
			length, next := 0, index
			for length < len(literal) && next < len(tokens) {
				length += len(tokens[next])
				next++
			}
			// Never split an identifier or an emoji/combining-character token.
			if literal != "" && length == len(literal) {
				result = append(result, literal)
				index, position = next, position+length
				continue
			}
		}
		result = append(result, token)
		index++
		position += len(token)
	}
	return result
}

// Match whole words and numbers, retaining shared words around them. Budget
// exhaustion leaves text uncolored instead of guessing which tokens changed.
func comparisonInline(before, after string, maximum int, work *int) ([]ComparisonSpan, []ComparisonSpan, bool) {
	a, b := comparisonTokens(before), comparisonTokens(after)
	start := 0
	for start < min(len(a), len(b)) && a[start] == b[start] {
		start++
	}
	aEnd, bEnd := len(a), len(b)
	for aEnd > start && bEnd > start && a[aEnd-1] == b[bEnd-1] {
		aEnd--
		bEnd--
	}
	old, new := a[start:aEnd], b[start:bEnd]
	if len(old) > maximum || len(new) > maximum || (len(old) > 0 && len(new) > *work/len(old)) {
		return nil, nil, false
	}
	*work -= len(old) * len(new)
	left := comparisonAppendSpan(nil, strings.Join(a[:start], ""), false)
	right := comparisonAppendSpan(nil, strings.Join(b[:start], ""), false)
	// Popular-token filtering would over-mark repeated spaces and letters.
	for _, op := range difflib.NewMatcherWithJunk(old, new, false, nil).GetOpCodes() {
		left = comparisonAppendSpan(left, strings.Join(old[op.I1:op.I2], ""), op.Tag != 'e')
		right = comparisonAppendSpan(right, strings.Join(new[op.J1:op.J2], ""), op.Tag != 'e')
	}
	left = comparisonAppendSpan(left, strings.Join(a[aEnd:], ""), false)
	right = comparisonAppendSpan(right, strings.Join(b[bEnd:], ""), false)
	return left, right, true
}

// Clip once over the complete visible body. Style only changed source runs;
// prefix, ellipsis, separators and alignment spaces keep the default style.
func comparisonCellText(cell ComparisonCell, prefix string, width int, ascii, markup, color, pad bool) string {
	encode := func(text string) string {
		if markup {
			return tview.Escape(text)
		}
		return text
	}
	if !markup || !color || len(cell.Spans) == 0 {
		text := comparisonClip(prefix+cell.Text, width, ascii)
		if pad {
			text = comparisonPad(text, width, ascii)
		}
		return encode(text)
	}
	prefix = comparisonClip(prefix, width, ascii)
	remaining := max(0, width-uniseg.StringWidth(prefix))
	full := comparisonClean(cell.Text)
	marker := ""
	if uniseg.StringWidth(full) > remaining {
		marker = "…"
		if ascii {
			marker = strings.Repeat(".", min(3, remaining))
		}
		if remaining == 0 {
			marker = ""
		}
		remaining -= uniseg.StringWidth(marker)
	}
	var out strings.Builder
	out.WriteString(encode(prefix))
	used := uniseg.StringWidth(prefix)
	for _, span := range cell.Spans {
		var visible strings.Builder
		exhausted := false
		clusters := uniseg.NewGraphemes(comparisonClean(span.Text))
		for clusters.Next() {
			text := clusters.Str()
			columns := uniseg.StringWidth(text)
			if columns > remaining {
				exhausted = true
				break
			}
			visible.WriteString(text)
			remaining -= columns
			used += columns
		}
		text := encode(visible.String())
		if span.Changed && text != "" {
			text = comparisonStyle(text, cell.Kind, true)
		}
		out.WriteString(text)
		if exhausted || remaining == 0 {
			break
		}
	}
	out.WriteString(encode(marker))
	used += uniseg.StringWidth(marker)
	if pad {
		out.WriteString(strings.Repeat(" ", max(0, width-used)))
	}
	return out.String()
}
