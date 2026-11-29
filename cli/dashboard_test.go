package cli

import (
	"math"
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"
)

func dashboardFixture() *MetricsSnapshot {
	f := func(value float64) *float64 { return &value }
	u := func(value uint64) *uint64 { return &value }
	return &MetricsSnapshot{CPUPercent: f(25), GPUPercent: f(0), MemoryUsedBytes: u(12 << 30), MemoryTotalBytes: u(24 << 30), Pressure: "normal",
		DiskReadBytesPerSecond: f(2 << 20), DiskWriteBytesPerSecond: f(0), ReceiveBytesPerSecond: f(10 << 10), SendBytesPerSecond: f(2 << 10),
		DiskUsedBytes: u(300 << 30), DiskTotalBytes: u(1 << 40), BatteryPercent: f(80), CPUTemperature: f(46), GPUTemperature: f(43),
		CPUHistory: []float64{0, 10, 25}, GPUHistory: []float64{0, 0, 0}, MemoryHistory: []float64{45, 48, 50}, DiskHistory: []float64{0, 1 << 20, 2 << 20}, NetworkHistory: []float64{2 << 10, 10 << 10, 12 << 10}}
}

func TestDashboardRealZeroIsNotMissing(t *testing.T) {
	text := RenderDashboard(dashboardFixture(), 120, 17, false, true, "cpu")
	if !strings.Contains(text, "GPU 0.0%") || !strings.Contains(text, "0 B/s") {
		t.Fatalf("real zero lost: %s", text)
	}
	fixture := dashboardFixture()
	fixture.GPUPercent = nil
	fixture.GPUHistory = nil
	text = RenderDashboard(fixture, 120, 17, false, true, "cpu")
	if !strings.Contains(text, "GPU —") || strings.Contains(text, "GPU 0.0%") {
		t.Fatalf("missing GPU displayed as zero: %s", text)
	}
}

func TestDashboardTerminalSizesAndCJKWidths(t *testing.T) {
	for _, size := range [][2]int{{60, 18}, {80, 24}, {120, 24}, {80, 30}, {120, 30}, {160, 45}} {
		height := DashboardHeight(size[0], size[1]-5)
		text := RenderDashboard(dashboardFixture(), size[0], height, false, true, "cpu")
		lines := strings.Split(text, "\n")
		if len(lines) > height {
			t.Fatalf("%v: %d rows > %d", size, len(lines), height)
		}
		for _, line := range lines {
			if runewidth.StringWidth(line) > size[0] {
				t.Fatalf("%v: wide line %q", size, line)
			}
		}
		if size[1] >= 30 && size[1]-5-height < DashboardDetailedProcessRows {
			t.Fatalf("no process rows at %v", size)
		}
	}
	text := RenderDashboard(dashboardFixture(), 60, 8, false, true, "cpu")
	for _, label := range []string{"CPU", "GPU", "内存", "磁盘", "网络", "0-100%"} {
		if !strings.Contains(text, label) {
			t.Fatalf("compact dashboard lost %s", label)
		}
	}
}

func TestDashboardDefault24RowsUseSpacedMediumGroups(t *testing.T) {
	for _, width := range []int{80, 120} {
		height := DashboardHeight(width, 24-5)
		if height != DashboardMediumRows || 24-5-height < DashboardDetailedProcessRows {
			t.Fatalf("%dx24 does not reserve a medium panel and six process rows", width)
		}
		text := RenderDashboard(dashboardFixture(), width, height, false, true, "cpu")
		if len(strings.Split(text, "\n")) != DashboardMediumRows {
			t.Fatalf("%dx24 medium panel not filled", width)
		}
		for _, label := range []string{"资源", "设备", "CPU 25.0%", "GPU 0.0%", "内存 50.0%"} {
			if !strings.Contains(text, label) {
				t.Fatalf("%dx24 lost %s", width, label)
			}
		}
		if width >= DashboardWideColumns {
			if !strings.Contains(text, "磁盘读写") || !strings.Contains(text, "网络收发") || strings.Count(strings.Split(text, "\n")[0], "┌") != 2 {
				t.Fatal("wide default terminal lacks two-column card groups")
			}
		} else if !strings.Contains(text, "吞吐") || !strings.Contains(text, "\n"+strings.Repeat(" ", width)+"\n") {
			t.Fatal("ordinary terminal lacks separated throughput and whitespace")
		}
	}
	if DashboardHeight(60, 18-5) != DashboardCompactRows {
		t.Fatal("small terminal lost its compact layout")
	}
}

func TestDashboardASCIIAndNoColor(t *testing.T) {
	text := RenderDashboard(dashboardFixture(), 120, 17, true, true, "cpu")
	for _, r := range text {
		if r > 127 {
			t.Fatalf("non-ASCII rune %q", r)
		}
	}
	if strings.Contains(text, "[aqua]") || strings.Contains(text, "\x1b") {
		t.Fatal("NO_COLOR added terminal styling")
	}
	text = RenderDashboard(dashboardFixture(), 60, 8, false, false, "cpu")
	if !strings.Contains(text, "[aqua]") {
		t.Fatal("color mode missing restrained accents")
	}
}

func TestDashboardBarsClampToTheirRange(t *testing.T) {
	for _, value := range []float64{-50, 0, 50, 100, 150, math.NaN()} {
		bar := dashboardBar(value, 10, true)
		if len(bar) != 12 || strings.Count(bar, "#") > 10 {
			t.Fatalf("unbounded bar %q", bar)
		}
	}
	if strings.Count(dashboardBar(0, 10, true), "#") != 0 || strings.Count(dashboardBar(100, 10, true), "#") != 10 {
		t.Fatal("bar endpoints incorrect")
	}
}

func TestDashboardTrendsUseOnlyRecentSamples(t *testing.T) {
	history := make([]float64, 1000)
	for index := range history {
		history[index] = 999999
	}
	for index := len(history) - DashboardMaxTrendSamples; index < len(history); index++ {
		history[index] = 0
	}
	peak, scale := dashboardPeak(history, nil, nil)
	if peak == nil || *peak != 0 || scale != 1 {
		t.Fatal("old samples changed the recent I/O range")
	}
	if len(dashboardSamples(history)) != DashboardMaxTrendSamples {
		t.Fatal("renderer processed too many samples")
	}
	text := RenderDashboard(dashboardFixture(), 120, 17, false, true, "cpu")
	if !strings.Contains(text, "有效样本") || !strings.Contains(text, "自动轴0-") {
		t.Fatal("trend meaning or adaptive range omitted")
	}
}

func TestDashboardWaitingInvalidReadingsAndTinyBounds(t *testing.T) {
	if text := RenderDashboard(nil, 60, 8, false, true, "cpu"); !strings.Contains(text, "正在读取") {
		t.Fatal("waiting state missing")
	}
	fixture := dashboardFixture()
	invalid := math.NaN()
	fixture.CPUPercent = &invalid
	fixture.Pressure = "[red]\x1b[2J危险"
	fixture.Notes = []string{"[red]\x1b[2J危险"}
	text := RenderDashboard(fixture, 60, 8, false, true, "[red]\x1b[2J")
	if strings.Contains(text, "NaN") || strings.Contains(text, "[red]") || strings.Contains(text, "\x1b") {
		t.Fatal("unsafe/invalid input reached dashboard")
	}
	if RenderDashboard(fixture, 0, 10, false, true, "cpu") != "" || RenderDashboard(fixture, 60, 0, false, true, "cpu") != "" {
		t.Fatal("empty bounds rendered content")
	}
	for _, line := range strings.Split(RenderDashboard(fixture, 1, 1, false, true, "cpu"), "\n") {
		if runewidth.StringWidth(line) > 1 {
			t.Fatal("tiny dashboard overflow")
		}
	}
}
