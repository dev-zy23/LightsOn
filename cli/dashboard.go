package cli

import (
	"fmt"
	"math"
	"strings"

	"github.com/mattn/go-runewidth"
	"github.com/rivo/tview"
)

// These are terminal layout sizes, not sampling frequencies or retention limits.
const (
	DashboardWideColumns           = 104
	DashboardMediumAvailableRows   = 19
	DashboardDetailedAvailableRows = 25
	DashboardCompactRows           = 8
	DashboardMediumRows            = 13
	DashboardWideRows              = 17
	DashboardStackedRows           = 19
	DashboardMinProcessRows        = 4
	DashboardDetailedProcessRows   = 6
	DashboardColumnGap             = 2
	DashboardMaxTrendSamples       = 60
)

// DashboardHeight accepts the content height after the application's chrome.
func DashboardHeight(width, availableHeight int) int {
	if width <= 0 || availableHeight <= DashboardMinProcessRows {
		return 0
	}
	if availableHeight < DashboardDetailedAvailableRows {
		if availableHeight >= DashboardMediumAvailableRows {
			return min(DashboardMediumRows, availableHeight-DashboardDetailedProcessRows)
		}
		return min(DashboardCompactRows, availableHeight-DashboardMinProcessRows)
	}
	rows := DashboardStackedRows
	if width >= DashboardWideColumns {
		rows = DashboardWideRows
	}
	return min(rows, availableHeight-DashboardDetailedProcessRows)
}

type dashboardRow struct {
	text   string
	accent bool
}
type dashboardStyle struct{ ascii, noColor bool }

func (s dashboardStyle) label(chinese, english string) string {
	if s.ascii {
		return english
	}
	return chinese
}
func (s dashboardStyle) missing() string { return s.label("—", "--") }
func (s dashboardStyle) render(row dashboardRow) string {
	text := tview.Escape(row.text)
	if row.accent && !s.noColor {
		return "[aqua]" + text + "[-]"
	}
	return text
}

// RenderDashboard only formats a snapshot. It never samples, retains history, or starts work.
// Trends use valid samples rather than seconds: the snapshot carries no per-sample timestamps.
func RenderDashboard(metrics *MetricsSnapshot, width, height int, ascii, noColor bool, order string) string {
	if width <= 0 || height <= 0 {
		return ""
	}
	s := dashboardStyle{ascii, noColor}
	if metrics == nil {
		return s.render(dashboardRow{dashboardFit(s.label("正在读取本机性能…", "Waiting for system metrics..."), width, ascii), false})
	}
	var rows []dashboardRow
	if width >= DashboardWideColumns && height >= DashboardMediumRows {
		leftWidth := (width - DashboardColumnGap) / 2
		rightWidth := width - DashboardColumnGap - leftWidth
		var left, right []dashboardRow
		if height >= DashboardWideRows {
			left = dashboardResourceCards(metrics, leftWidth, s)
			right = dashboardIOCards(metrics, rightWidth, s)
		} else {
			left = dashboardMediumResources(metrics, leftWidth, s)
			right = dashboardMediumIO(metrics, rightWidth, s)
		}
		for index := range left {
			rows = append(rows, dashboardRow{s.render(left[index]) + strings.Repeat(" ", DashboardColumnGap) + s.render(right[index]), false})
		}
		lines := make([]string, 0, min(height, len(rows)))
		for _, row := range rows[:min(height, len(rows))] {
			lines = append(lines, row.text)
		}
		return strings.Join(lines, "\n")
	}
	if height >= DashboardStackedRows {
		rows = dashboardStacked(metrics, width, s)
	} else if height >= DashboardMediumRows {
		rows = dashboardMediumStacked(metrics, width, s)
	} else {
		rows = dashboardCompact(metrics, width, s)
	}
	lines := make([]string, 0, min(height, len(rows)))
	for _, row := range rows[:min(height, len(rows))] {
		row.text = dashboardFit(row.text, width, ascii)
		lines = append(lines, s.render(row))
	}
	return strings.Join(lines, "\n")
}

func dashboardFit(value string, width int, ascii bool) string {
	if width <= 0 {
		return ""
	}
	value = CleanText(value)
	marker := "…"
	if ascii {
		marker = "."
	}
	value = runewidth.Truncate(value, width, marker)
	return value + strings.Repeat(" ", max(0, width-runewidth.StringWidth(value)))
}

func dashboardBox(title string, body []dashboardRow, width int, s dashboardStyle) []dashboardRow {
	if width < 4 {
		return []dashboardRow{{dashboardFit(title, width, s.ascii), true}}
	}
	tl, tr, bl, br, horizontal, vertical := "┌", "┐", "└", "┘", "─", "│"
	if s.ascii {
		tl, tr, bl, br, horizontal, vertical = "+", "+", "+", "+", "-", "|"
	}
	heading := runewidth.Truncate(" "+CleanText(title)+" ", width-2, "")
	rows := []dashboardRow{{tl + heading + strings.Repeat(horizontal, width-2-runewidth.StringWidth(heading)) + tr, true}}
	for _, row := range body {
		rows = append(rows, dashboardRow{vertical + " " + dashboardFit(row.text, width-4, s.ascii) + " " + vertical, row.accent})
	}
	return append(rows, dashboardRow{bl + strings.Repeat(horizontal, width-2) + br, true})
}

func dashboardValid(value *float64) bool {
	return value != nil && !math.IsNaN(*value) && !math.IsInf(*value, 0) && *value >= 0
}
func dashboardPercent(value *float64, s dashboardStyle) string {
	if !dashboardValid(value) || *value > 100 {
		return s.missing()
	}
	return fmt.Sprintf("%.1f%%", *value)
}
func dashboardBar(percent float64, width int, ascii bool) string {
	if width <= 0 {
		return ""
	}
	if math.IsNaN(percent) || math.IsInf(percent, 0) {
		percent = 0
	}
	filled := int(math.Round(math.Max(0, math.Min(100, percent)) * float64(width) / 100))
	full, empty := "█", "░"
	if ascii {
		full, empty = "#", "-"
	}
	return "[" + strings.Repeat(full, filled) + strings.Repeat(empty, width-filled) + "]"
}
func dashboardMeter(label string, value *float64, width int, tail string, s dashboardStyle) string {
	prefix := label + " " + dashboardPercent(value, s)
	if !dashboardValid(value) || *value > 100 {
		return dashboardFit(prefix, width, s.ascii)
	}
	if tail != "" {
		tail = "  " + tail
	}
	barWidth := width - runewidth.StringWidth(prefix) - runewidth.StringWidth(tail) - 3
	if barWidth < 3 {
		tail = ""
		barWidth = width - runewidth.StringWidth(prefix) - 3
	}
	if barWidth < 1 {
		return dashboardFit(prefix, width, s.ascii)
	}
	return dashboardFit(prefix+" "+dashboardBar(*value, barWidth, s.ascii)+tail, width, s.ascii)
}
func dashboardMemoryPercent(m *MetricsSnapshot) *float64 {
	if m.MemoryUsedBytes == nil || m.MemoryTotalBytes == nil || *m.MemoryTotalBytes == 0 || *m.MemoryUsedBytes > *m.MemoryTotalBytes {
		return nil
	}
	value := 100 * float64(*m.MemoryUsedBytes) / float64(*m.MemoryTotalBytes)
	return &value
}
func dashboardBytes(value *uint64, s dashboardStyle) string {
	if value == nil {
		return s.missing()
	}
	return dashboardByteValue(float64(*value))
}
func dashboardByteValue(value float64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	unit := 0
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	if unit == 0 {
		return fmt.Sprintf("%.0f B", value)
	}
	return fmt.Sprintf("%.1f %s", value, units[unit])
}
func dashboardRate(value *float64, s dashboardStyle) string {
	if !dashboardValid(value) {
		return s.missing()
	}
	return dashboardByteValue(*value) + "/s"
}
func dashboardMemorySize(m *MetricsSnapshot, s dashboardStyle) string {
	return dashboardBytes(m.MemoryUsedBytes, s) + " / " + dashboardBytes(m.MemoryTotalBytes, s)
}
func dashboardSamples(history []float64) []float64 {
	history = history[max(0, len(history)-DashboardMaxTrendSamples):]
	values := make([]float64, 0, len(history))
	for _, value := range history {
		if !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 {
			values = append(values, value)
		}
	}
	return values
}
func dashboardSpark(samples []float64, width int, scale float64, s dashboardStyle) string {
	if width <= 0 {
		return ""
	}
	if len(samples) == 0 {
		return s.missing()
	}
	if scale <= 0 || math.IsNaN(scale) || math.IsInf(scale, 0) {
		scale = 1
	}
	glyphs := []rune("▁▂▃▄▅▆▇█")
	if s.ascii {
		glyphs = []rune(".:-=+*#@")
	}
	columns := min(width, len(samples))
	var out strings.Builder
	for column := 0; column < columns; column++ {
		start, end := column*len(samples)/columns, (column+1)*len(samples)/columns
		peak := samples[start]
		for _, value := range samples[start:end] {
			peak = max(peak, value)
		}
		level := int(math.Round(math.Max(0, math.Min(1, peak/scale)) * float64(len(glyphs)-1)))
		out.WriteRune(glyphs[level])
	}
	return out.String()
}
func dashboardTrend(label string, history []float64, width int, scale float64, s dashboardStyle) string {
	samples := dashboardSamples(history)
	prefix := fmt.Sprintf("%s(%d) ", label, len(samples))
	return dashboardFit(prefix+dashboardSpark(samples, max(0, width-runewidth.StringWidth(prefix)), scale, s), width, s.ascii)
}
func dashboardPeak(history []float64, first, second *float64) (*float64, float64) {
	var peak *float64
	for _, value := range dashboardSamples(history) {
		if peak == nil || value > *peak {
			copy := value
			peak = &copy
		}
	}
	if dashboardValid(first) && dashboardValid(second) {
		value := *first + *second
		if peak == nil || value > *peak {
			peak = &value
		}
	}
	if peak == nil {
		return nil, 1
	}
	scale := math.Exp2(math.Ceil(math.Log2(math.Max(1, *peak))))
	if math.IsInf(scale, 0) {
		scale = *peak
	}
	return peak, scale
}
func dashboardPressure(m *MetricsSnapshot, s dashboardStyle) string {
	switch m.Pressure {
	case "normal":
		return s.label("正常", "normal")
	case "warning":
		return s.label("偏高", "warning")
	case "critical":
		return s.label("紧张", "critical")
	}
	return s.missing()
}
func dashboardTemperature(value *float64, s dashboardStyle) string {
	if !dashboardValid(value) {
		return s.missing()
	}
	return fmt.Sprintf("%.1f%s", *value, s.label("°C", "C"))
}
func dashboardBattery(m *MetricsSnapshot, s dashboardStyle) string {
	value := dashboardPercent(m.BatteryPercent, s)
	if m.Charging != nil {
		if *m.Charging {
			value += " " + s.label("充电中", "charging")
		} else {
			value += " " + s.label("未充电", "not charging")
		}
	}
	return value
}

func dashboardResourceCards(m *MetricsSnapshot, width int, s dashboardStyle) []dashboardRow {
	inner := width - 4
	cpuBody := []dashboardRow{{dashboardMeter("CPU", m.CPUPercent, inner, "", s), false}, {"", false}, {dashboardTrend(s.label("有效样本→", "samples->"), m.CPUHistory, inner, 100, s), false}}
	gpuBody := []dashboardRow{{dashboardMeter("GPU", m.GPUPercent, inner, "", s), false}, {"", false}, {dashboardTrend(s.label("有效样本→", "samples->"), m.GPUHistory, inner, 100, s), false}}
	memoryBody := []dashboardRow{{dashboardMeter(s.label("内存", "RAM"), dashboardMemoryPercent(m), inner, "", s), false}, {dashboardMemorySize(m, s) + s.label(" · ", " / ") + dashboardPressure(m, s), false}, {dashboardTrend(s.label("有效样本→", "samples->"), m.MemoryHistory, inner, 100, s), false}}
	rows := dashboardBox("CPU / 0-100%", cpuBody, width, s)
	rows = append(rows, dashboardRow{strings.Repeat(" ", width), false})
	rows = append(rows, dashboardBox("GPU / 0-100%", gpuBody, width, s)...)
	rows = append(rows, dashboardRow{strings.Repeat(" ", width), false})
	return append(rows, dashboardBox(s.label("内存 / 0-100%", "Memory / 0-100%"), memoryBody, width, s)...)
}
func dashboardIORow(firstLabel string, first *float64, secondLabel string, second *float64, s dashboardStyle) string {
	return firstLabel + " " + dashboardRate(first, s) + "   " + secondLabel + " " + dashboardRate(second, s)
}
func dashboardIOCard(title, firstLabel string, first *float64, secondLabel string, second *float64, history []float64, width int, s dashboardStyle) []dashboardRow {
	peak, scale := dashboardPeak(history, first, second)
	axis := scale
	caption := s.label("峰 ", "peak ") + dashboardRate(peak, s) + "   " + s.label("自动轴0-", "auto 0-") + dashboardRate(&axis, s)
	if peak == nil {
		caption = s.label("自适应纵轴 · 等待读数", "Auto range / waiting for data")
	}
	return dashboardBox(title, []dashboardRow{{dashboardIORow(firstLabel, first, secondLabel, second, s), false}, {dashboardTrend(s.label("速率样本→", "sum samples->"), history, width-4, scale, s), false}, {caption, false}}, width, s)
}
func dashboardDeviceBody(m *MetricsSnapshot, s dashboardStyle) []dashboardRow {
	return []dashboardRow{
		{s.label("磁盘容量 ", "Capacity ") + dashboardBytes(m.DiskUsedBytes, s) + " / " + dashboardBytes(m.DiskTotalBytes, s), false},
		{"CPU " + dashboardTemperature(m.CPUTemperature, s) + "   GPU " + dashboardTemperature(m.GPUTemperature, s), false},
		{s.label("电池 ", "Battery ") + dashboardBattery(m, s) + "  " + dashboardTemperature(m.BatteryTemperature, s), false},
	}
}

func dashboardDeviceSummary(m *MetricsSnapshot, s dashboardStyle) string {
	capacity := s.missing()
	if m.DiskUsedBytes != nil && m.DiskTotalBytes != nil && *m.DiskTotalBytes > 0 {
		value := 100 * float64(*m.DiskUsedBytes) / float64(*m.DiskTotalBytes)
		capacity = dashboardPercent(&value, s)
	}
	return "CPU " + dashboardTemperature(m.CPUTemperature, s) + "  GPU " + dashboardTemperature(m.GPUTemperature, s) + "  " + s.label("电池 ", "Bat ") + dashboardPercent(m.BatteryPercent, s) + "  " + s.label("容量 ", "Disk ") + capacity
}

func dashboardMediumResources(m *MetricsSnapshot, width int, s dashboardStyle) []dashboardRow {
	inner := width - 4
	body := []dashboardRow{
		{dashboardMeter("CPU", m.CPUPercent, inner, "", s), false},
		{dashboardTrend(s.label("有效样本→", "samples->"), m.CPUHistory, inner, 100, s), false},
		{"", false},
		{dashboardMeter("GPU", m.GPUPercent, inner, "", s), false},
		{dashboardTrend(s.label("有效样本→", "samples->"), m.GPUHistory, inner, 100, s), false},
		{"", false},
		{dashboardMeter(s.label("内存", "RAM"), dashboardMemoryPercent(m), inner, "", s), false},
		{dashboardMemorySize(m, s) + s.label(" · ", " / ") + dashboardPressure(m, s), false},
		{dashboardTrend(s.label("有效样本→", "samples->"), m.MemoryHistory, inner, 100, s), false},
		{"", false},
		{s.label("压缩 ", "Compressed ") + dashboardBytes(m.CompressedBytes, s) + "   " + s.label("交换 ", "Swap ") + dashboardBytes(m.SwapBytes, s), false},
	}
	return dashboardBox(s.label("资源 / 0-100%", "Resources / 0-100%"), body, width, s)
}

func dashboardMediumIO(m *MetricsSnapshot, width int, s dashboardStyle) []dashboardRow {
	diskPeak, _ := dashboardPeak(m.DiskHistory, m.DiskReadBytesPerSecond, m.DiskWriteBytesPerSecond)
	netPeak, _ := dashboardPeak(m.NetworkHistory, m.ReceiveBytesPerSecond, m.SendBytesPerSecond)
	peakCaption := func(value *float64, history []float64) string {
		return fmt.Sprintf(s.label("近%d有效样本峰 ", "Peak of %d valid samples "), len(dashboardSamples(history))) + dashboardRate(value, s)
	}
	diskBody := []dashboardRow{
		{dashboardIORow(s.label("读取", "read"), m.DiskReadBytesPerSecond, s.label("写入", "write"), m.DiskWriteBytesPerSecond, s), false},
		{peakCaption(diskPeak, m.DiskHistory), false},
	}
	netBody := []dashboardRow{
		{dashboardIORow(s.label("接收", "recv"), m.ReceiveBytesPerSecond, s.label("发送", "send"), m.SendBytesPerSecond, s), false},
		{peakCaption(netPeak, m.NetworkHistory), false},
	}
	rows := dashboardBox(s.label("磁盘读写 / 自适应速率单位", "Disk I/O / auto rate units"), diskBody, width, s)
	rows = append(rows, dashboardRow{strings.Repeat(" ", width), false})
	rows = append(rows, dashboardBox(s.label("网络收发 / 自适应速率单位", "Network / auto rate units"), netBody, width, s)...)
	rows = append(rows, dashboardRow{strings.Repeat(" ", width), false})
	return append(rows, dashboardBox(s.label("设备", "Device"), []dashboardRow{{dashboardDeviceSummary(m, s), false}}, width, s)...)
}

func dashboardMediumStacked(m *MetricsSnapshot, width int, s dashboardStyle) []dashboardRow {
	inner := max(0, width-4)
	trendWidth := max(0, (inner-2*DashboardColumnGap)/3)
	trends := dashboardTrend("CPU", m.CPUHistory, trendWidth, 100, s) + strings.Repeat(" ", DashboardColumnGap) + dashboardTrend("GPU", m.GPUHistory, trendWidth, 100, s) + strings.Repeat(" ", DashboardColumnGap) + dashboardTrend("RAM", m.MemoryHistory, inner-2*trendWidth-2*DashboardColumnGap, 100, s)
	body := []dashboardRow{
		{dashboardMeter("CPU", m.CPUPercent, inner, "", s), false},
		{dashboardMeter("GPU", m.GPUPercent, inner, "", s), false},
		{dashboardMeter(s.label("内存", "RAM"), dashboardMemoryPercent(m), inner, dashboardMemorySize(m, s), s), false},
		{"", false}, {trends, false},
	}
	rows := dashboardBox(s.label("资源 / 0-100% · 趋势按有效样本，旧→新", "Resources / 0-100% / valid samples, old->new"), body, width, s)
	rows = append(rows, dashboardRow{strings.Repeat(" ", width), false})
	diskPeak, _ := dashboardPeak(m.DiskHistory, m.DiskReadBytesPerSecond, m.DiskWriteBytesPerSecond)
	netPeak, _ := dashboardPeak(m.NetworkHistory, m.ReceiveBytesPerSecond, m.SendBytesPerSecond)
	ioBody := []dashboardRow{
		{dashboardIORow(s.label("磁盘 读", "Disk R"), m.DiskReadBytesPerSecond, s.label("写", "W"), m.DiskWriteBytesPerSecond, s) + "   " + s.label("近期峰 ", "peak ") + dashboardRate(diskPeak, s), false},
		{dashboardIORow(s.label("网络 收", "Net RX"), m.ReceiveBytesPerSecond, s.label("发", "TX"), m.SendBytesPerSecond, s) + "   " + s.label("近期峰 ", "peak ") + dashboardRate(netPeak, s), false},
	}
	rows = append(rows, dashboardBox(s.label("吞吐 / 自动换算速率单位", "Throughput / auto rate units"), ioBody, width, s)...)
	return append(rows, dashboardRow{dashboardFit(s.label("设备  ", "Device  ")+dashboardDeviceSummary(m, s), width, s.ascii), true})
}
func dashboardIOCards(m *MetricsSnapshot, width int, s dashboardStyle) []dashboardRow {
	rows := dashboardIOCard(s.label("磁盘读写 / 总速率", "Disk I/O / combined rate"), s.label("读取", "read"), m.DiskReadBytesPerSecond, s.label("写入", "write"), m.DiskWriteBytesPerSecond, m.DiskHistory, width, s)
	rows = append(rows, dashboardRow{strings.Repeat(" ", width), false})
	rows = append(rows, dashboardIOCard(s.label("网络收发 / 总速率", "Network / combined rate"), s.label("接收", "recv"), m.ReceiveBytesPerSecond, s.label("发送", "send"), m.SendBytesPerSecond, m.NetworkHistory, width, s)...)
	rows = append(rows, dashboardRow{strings.Repeat(" ", width), false})
	return append(rows, dashboardBox(s.label("设备", "Device"), dashboardDeviceBody(m, s), width, s)...)
}

func dashboardCompact(m *MetricsSnapshot, width int, s dashboardStyle) []dashboardRow {
	inner := max(0, width-4)
	column := max(0, (inner-DashboardColumnGap)/2)
	processor := dashboardMeter("CPU", m.CPUPercent, column, "", s) + strings.Repeat(" ", DashboardColumnGap) + dashboardMeter("GPU", m.GPUPercent, inner-column-DashboardColumnGap, "", s)
	trendWidth := max(0, (inner-2*DashboardColumnGap)/3)
	trends := dashboardTrend("CPU", m.CPUHistory, trendWidth, 100, s) + strings.Repeat(" ", DashboardColumnGap) + dashboardTrend("GPU", m.GPUHistory, trendWidth, 100, s) + strings.Repeat(" ", DashboardColumnGap) + dashboardTrend("RAM", m.MemoryHistory, inner-2*trendWidth-2*DashboardColumnGap, 100, s)
	capacity := s.missing()
	if m.DiskUsedBytes != nil && m.DiskTotalBytes != nil && *m.DiskTotalBytes > 0 {
		value := 100 * float64(*m.DiskUsedBytes) / float64(*m.DiskTotalBytes)
		capacity = dashboardPercent(&value, s)
	}
	devices := "CPU " + dashboardTemperature(m.CPUTemperature, s) + "  GPU " + dashboardTemperature(m.GPUTemperature, s) + "  " + s.label("电池 ", "Bat ") + dashboardPercent(m.BatteryPercent, s) + "  " + s.label("盘 ", "Disk ") + capacity
	body := []dashboardRow{
		{processor, false}, {dashboardMeter(s.label("内存", "RAM"), dashboardMemoryPercent(m), inner, dashboardMemorySize(m, s), s), false}, {trends, false},
		{dashboardIORow(s.label("磁盘 读", "Disk R"), m.DiskReadBytesPerSecond, s.label("写", "W"), m.DiskWriteBytesPerSecond, s), false},
		{dashboardIORow(s.label("网络 收", "Net RX"), m.ReceiveBytesPerSecond, s.label("发", "TX"), m.SendBytesPerSecond, s), false}, {devices, false},
	}
	return dashboardBox(s.label("利用率0-100% · 趋势为有效样本，旧→新", "Usage 0-100% / valid samples, old->new"), body, width, s)
}

func dashboardStacked(m *MetricsSnapshot, width int, s dashboardStyle) []dashboardRow {
	inner := width - 4
	body := []dashboardRow{
		{dashboardMeter("CPU", m.CPUPercent, inner, "", s), false}, {dashboardTrend(s.label("有效样本→", "samples->"), m.CPUHistory, inner, 100, s), false},
		{dashboardMeter("GPU", m.GPUPercent, inner, "", s), false}, {dashboardTrend(s.label("有效样本→", "samples->"), m.GPUHistory, inner, 100, s), false},
		{dashboardMeter(s.label("内存", "RAM"), dashboardMemoryPercent(m), inner, dashboardMemorySize(m, s), s), false}, {dashboardTrend(s.label("有效样本→", "samples->"), m.MemoryHistory, inner, 100, s), false},
	}
	rows := dashboardBox(s.label("处理器与内存 / 0-100%", "CPU / GPU / Memory / 0-100%"), body, width, s)
	rows = append(rows, dashboardRow{strings.Repeat(" ", width), false})
	diskPeak, _ := dashboardPeak(m.DiskHistory, m.DiskReadBytesPerSecond, m.DiskWriteBytesPerSecond)
	netPeak, _ := dashboardPeak(m.NetworkHistory, m.ReceiveBytesPerSecond, m.SendBytesPerSecond)
	ioBody := []dashboardRow{
		{dashboardIORow(s.label("磁盘 读", "Disk R"), m.DiskReadBytesPerSecond, s.label("写", "W"), m.DiskWriteBytesPerSecond, s) + "  " + s.label("峰 ", "peak ") + dashboardRate(diskPeak, s), false},
		{dashboardIORow(s.label("网络 收", "Net RX"), m.ReceiveBytesPerSecond, s.label("发", "TX"), m.SendBytesPerSecond, s) + "  " + s.label("峰 ", "peak ") + dashboardRate(netPeak, s), false},
		{s.label("速率自动换算单位 · 峰值取最近有效样本", "Automatic rate units / peaks from recent valid samples"), false},
	}
	rows = append(rows, dashboardBox(s.label("磁盘与网络", "Disk and network"), ioBody, width, s)...)
	rows = append(rows, dashboardRow{strings.Repeat(" ", width), false})
	deviceBody := dashboardDeviceBody(m, s)
	compactDevices := []dashboardRow{{deviceBody[0].text + "   " + s.label("电池 ", "Bat ") + dashboardPercent(m.BatteryPercent, s), false}, {deviceBody[1].text + "  " + s.label("电池 ", "Bat ") + dashboardTemperature(m.BatteryTemperature, s) + "  " + dashboardPressure(m, s), false}}
	return append(rows, dashboardBox(s.label("设备", "Device"), compactDevices, width, s)...)
}
