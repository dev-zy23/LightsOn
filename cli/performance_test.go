//go:build darwin && cgo

package cli

import (
	"math"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
)

func TestMetricRatesRejectResetAndInvalidTime(t *testing.T) {
	if value := metricRate(1024, 24, 2); value == nil || *value != 500 {
		t.Fatalf("rate = %v", value)
	}
	for _, elapsed := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		if metricRate(10, 1, elapsed) != nil {
			t.Fatalf("invalid interval %v accepted", elapsed)
		}
	}
	if metricRate(1, 2, 1) != nil {
		t.Fatal("counter reset produced a rate")
	}
	if value := metricRate(1, 1, 1); value == nil || *value != 0 {
		t.Fatal("real zero was lost")
	}
}

func TestMetricDeviceRatesUseIdentityAndSkipResetDirection(t *testing.T) {
	old := map[uint64]metricCounters{1: {100, 100}, 2: {50, 50}}
	now := map[uint64]metricCounters{1: {200, 20}, 3: {9999, 9999}}
	read, write := metricRates(now, old, 2)
	if read == nil || *read != 50 || write != nil {
		t.Fatalf("unexpected rates read=%v write=%v", read, write)
	}
	read, write = metricRates(now, nil, 1)
	if read != nil || write != nil {
		t.Fatal("first sample invented rates")
	}
}

func TestMetricRatesPreserveSmallDeltasInLargeDiskCounters(t *testing.T) {
	// Subtract uint64 totals before float conversion; converting each >2^53 total first loses bytes.
	const previous uint64 = 1 << 60
	if value := metricRate(previous+3000, previous, 3); value == nil || *value != 1000 {
		t.Fatalf("small increment in large disk counter lost precision: %v", value)
	}
}

func TestMetricProcessBaselineOwnIntervalHiddenGapAndPIDReuse(t *testing.T) {
	start := time.Unix(100, 0)
	id := metricProcessIdentity{7, 10}
	baseline := metricProcessBaseline{}
	first := baseline.update([]metricProcessReading{{id, 0, 100}}, start)
	if first[0].cpu != nil {
		t.Fatal("first CPU sample should be missing")
	}
	if baseline.due(start.Add(time.Second), 3*time.Second) {
		t.Fatal("processes sampled too frequently")
	}
	// Hidden calls do not update the baseline; the next sample uses its actual three-second interval.
	if !baseline.at.Equal(start) {
		t.Fatal("baseline changed without a process sample")
	}
	second := baseline.update([]metricProcessReading{{id, 6, 120}}, start.Add(3*time.Second))
	if second[0].cpu == nil || *second[0].cpu != 200 {
		t.Fatalf("one-core CPU units incorrect: %v", second[0].cpu)
	}
	reused := metricProcessIdentity{7, 20}
	third := baseline.update([]metricProcessReading{{reused, 8, 20}}, start.Add(6*time.Second))
	if third[0].cpu != nil {
		t.Fatal("reused PID inherited another process CPU baseline")
	}
	reset := baseline.update([]metricProcessReading{{reused, 2, 20}}, start.Add(9*time.Second))
	if reset[0].cpu != nil {
		t.Fatal("CPU counter reset was accepted")
	}
}

func TestMetricHistoriesBoundedWithoutInventingMissingSamples(t *testing.T) {
	var history []float64
	for _, value := range []float64{1, 2, 3, 4} {
		history = metricAppend(history, &value, 3)
	}
	for _, value := range []*float64{nil, metricValue(math.NaN()), metricValue(-1)} {
		history = metricAppend(history, value, 3)
	}
	if len(history) != 3 || history[0] != 2 || history[2] != 4 {
		t.Fatalf("invalid history %v", history)
	}
	zero := 0.0
	history = metricAppend(history, &zero, 3)
	if history[2] != 0 {
		t.Fatal("real zero was omitted")
	}
}

func TestMetricSystemCPUIncludesNiceAndRejectsCounterReset(t *testing.T) {
	old := cpu.TimesStat{User: 10, Nice: 10, System: 10, Idle: 10}
	now := cpu.TimesStat{User: 12, Nice: 12, System: 12, Idle: 14}
	value := metricSystemCPU(now, old)
	if value == nil || math.Abs(*value-60) > 0.0001 {
		t.Fatalf("CPU = %v", value)
	}
	if metricSystemCPU(old, now) != nil || metricSystemCPU(now, now) != nil {
		t.Fatal("invalid CPU delta accepted")
	}
}
