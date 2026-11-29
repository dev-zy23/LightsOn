package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

func CaptureText(record FileRecord, settings Settings) FileRecord {
	record.Text = nil
	record.TextPending, record.TextRetryable = false, false
	if note := textCaptureReason(record, settings); note != "" {
		record.TextNote = note
		return record
	}
	fd, err := unix.Open(record.Path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		record.TextNote = "无法读取文本：" + err.Error()
		record.TextPending = true
		record.TextRetryable = errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EBUSY) ||
			errors.Is(err, unix.ETIMEDOUT) || errors.Is(err, unix.ENOENT)
		return record
	}
	file := os.NewFile(uintptr(fd), record.Path)
	defer file.Close()
	before, regular, err := scanFD(fd, record.Path)
	if err == nil && !regular {
		record.TextNote = "不是普通文件，只记录文件信息"
		return record
	}
	if err != nil || !before.MetadataEqual(record) {
		record.TextNote = "读取前文件已变化，等待核对"
		record.TextPending, record.TextRetryable = true, true
		return record
	}
	data := make([]byte, int(record.Bytes))
	if _, err = io.ReadFull(file, data); err != nil {
		record.TextNote = "文件未能完整读取：" + err.Error()
		record.TextPending, record.TextRetryable = true, true
		return record
	}
	after, _, err := scanFD(fd, record.Path)
	current, currentErr := ReadRecord(record.Path)
	if err != nil || currentErr != nil || !after.MetadataEqual(record) || !current.MetadataEqual(record) {
		record.TextNote = "读取期间文件变化，未保留不稳定文本"
		record.TextPending, record.TextRetryable = true, true
		return record
	}
	if !utf8.Valid(data) {
		record.TextNote = "非 UTF-8 文本，只比较文件信息"
		return record
	}
	for _, r := range string(data) {
		if (r < 32 && r != '\n' && r != '\r' && r != '\t') || (r >= 127 && r <= 159) {
			record.TextNote = "二进制或含控制字符，不生成文本对比"
			return record
		}
	}
	text := string(data)
	record.Text = &text
	record.TextNote = ""
	return record
}

func textCaptureReason(record FileRecord, settings Settings) string {
	if record.IsDirectory {
		return "目录变更"
	}
	if record.IsSymlink {
		return "符号链接：只跟踪链接本身，不读取目标"
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(record.Path), "."))
	name := strings.ToLower(filepath.Base(record.Path))
	allowed := false
	for _, item := range settings.TextExtensions {
		if item == ext {
			allowed = true
			break
		}
	}
	if !allowed {
		for _, item := range settings.TextNames {
			if item == name {
				allowed = true
				break
			}
		}
	}
	if !allowed {
		return "此类型仅比较大小、时间等文件信息"
	}
	if record.Bytes < 0 {
		return "文件大小尚未确认，暂不保存文本"
	}
	if record.Bytes > int64(settings.TextByteLimit) {
		return fmt.Sprintf("文件 %s，超过文本内容保存上限 %s；只记录文件信息", FormatBytes(record.Bytes), FormatBytes(int64(settings.TextByteLimit)))
	}
	return ""
}

func CleanText(value string) string {
	var out strings.Builder
	for _, r := range value {
		switch {
		case r == '\t':
			out.WriteString("    ")
		case r == '\n':
			out.WriteString("\\n")
		case r == '\r':
			out.WriteString("\\r")
		case r < 32 || (r >= 127 && r <= 159):
			fmt.Fprintf(&out, "\\u%04x", r)
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

func FormatBytes(value int64) string {
	const step = 1024
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	n := float64(value)
	index := 0
	for (n >= step || n <= -step) && index < len(units)-1 {
		n /= step
		index++
	}
	if index == 0 {
		return fmt.Sprintf("%d B", value)
	}
	return fmt.Sprintf("%.1f %s", n, units[index])
}
