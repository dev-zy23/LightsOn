//go:build darwin && cgo

package cli

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include "metrics_darwin.h"
*/
import "C"

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/process"
)

const metricDataVolume = "/System/Volumes/Data"

type metricCounters struct{ read, written uint64 }
type metricProcessIdentity struct {
	pid     int32
	started uint64
}
type metricProcessReading struct {
	identity   metricProcessIdentity
	cpuSeconds float64
	memory     uint64
}
type metricProcessUsage struct {
	reading metricProcessReading
	cpu     *float64
}
type metricProcessBaseline struct {
	at      time.Time
	seconds map[metricProcessIdentity]float64
}

func metricValue(value float64) *float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return nil
	}
	return &value
}
func metricRate(current, previous uint64, elapsed float64) *float64 {
	if current < previous || elapsed <= 0 || math.IsNaN(elapsed) || math.IsInf(elapsed, 0) {
		return nil
	}
	return metricValue(float64(current-previous) / elapsed)
}
func metricCPUSeconds(current, previous, elapsed float64) *float64 {
	if current < previous || elapsed <= 0 || math.IsNaN(elapsed) || math.IsInf(elapsed, 0) {
		return nil
	}
	return metricValue(100 * (current - previous) / elapsed)
}
func metricRates(current, previous map[uint64]metricCounters, elapsed float64) (read, written *float64) {
	for id, value := range current {
		old, ok := previous[id]
		if !ok {
			continue
		}
		if rate := metricRate(value.read, old.read, elapsed); rate != nil {
			if read == nil {
				read = new(float64)
			}
			*read += *rate
		}
		if rate := metricRate(value.written, old.written, elapsed); rate != nil {
			if written == nil {
				written = new(float64)
			}
			*written += *rate
		}
	}
	return
}
func metricTotal(first, second *float64) *float64 {
	if first == nil || second == nil {
		return nil
	}
	return metricValue(*first + *second)
}
func metricAppend(history []float64, value *float64, limit int) []float64 {
	if limit <= 0 || value == nil || metricValue(*value) == nil {
		return history
	}
	if len(history) >= limit {
		copy(history, history[len(history)-limit+1:])
		history = history[:limit-1]
	}
	return append(history, *value)
}
func (b *metricProcessBaseline) due(at time.Time, interval time.Duration) bool {
	return b.at.IsZero() || at.Before(b.at) || at.Sub(b.at) >= interval
}
func (b *metricProcessBaseline) update(readings []metricProcessReading, at time.Time) []metricProcessUsage {
	elapsed := at.Sub(b.at).Seconds()
	result := make([]metricProcessUsage, 0, len(readings))
	next := make(map[metricProcessIdentity]float64, len(readings))
	for _, reading := range readings {
		var usage *float64
		if old, ok := b.seconds[reading.identity]; ok && !b.at.IsZero() {
			usage = metricCPUSeconds(reading.cpuSeconds, old, elapsed)
		}
		result = append(result, metricProcessUsage{reading: reading, cpu: usage})
		next[reading.identity] = reading.cpuSeconds
	}
	b.at, b.seconds = at, next
	return result
}

// PerformanceMonitor owns its baselines; it never uses gopsutil's package-global CPU percentage cache.
type PerformanceMonitor struct {
	mu                                                                 sync.Mutex
	settings                                                           Settings
	previousCPU                                                        *cpu.TimesStat
	previousAt                                                         time.Time
	previousDisk, previousNetwork                                      map[uint64]metricCounters
	diskDevices, networkDevices                                        map[string]uint64
	capacityAt, powerAt                                                time.Time
	diskUsed, diskTotal                                                *uint64
	power                                                              C.lo_metric_power
	processBaseline                                                    metricProcessBaseline
	processUsages                                                      []metricProcessUsage
	processNames                                                       map[metricProcessIdentity]string
	ranked                                                             []ProcessMetric
	rankedSort                                                         string
	cpuHistory, gpuHistory, memoryHistory, diskHistory, networkHistory []float64
	capacityNotes                                                      []string
}

func NewPerformanceMonitor(settings Settings) *PerformanceMonitor {
	return &PerformanceMonitor{settings: settings, processNames: make(map[metricProcessIdentity]string)}
}

func metricDevices(disks bool) (map[string]uint64, error) {
	var items *C.lo_metric_device
	var count C.size_t
	flag := C.int(0)
	if disks {
		flag = 1
	}
	if C.lo_metric_devices(flag, &items, &count) != 0 {
		return nil, fmt.Errorf("IOKit 设备列表读取失败")
	}
	defer C.lo_metric_free(unsafe.Pointer(items))
	result := make(map[string]uint64, int(count))
	for _, item := range unsafe.Slice(items, int(count)) {
		result[C.GoString(&item.name[0])] = uint64(item.identity)
	}
	return result, nil
}

func metricSystemCPU(current, previous cpu.TimesStat) *float64 {
	total := func(v cpu.TimesStat) float64 {
		return v.User + v.System + v.Nice + v.Idle + v.Iowait + v.Irq + v.Softirq + v.Steal
	}
	delta := total(current) - total(previous)
	idle := current.Idle + current.Iowait - previous.Idle - previous.Iowait
	if delta <= 0 || idle < 0 || idle > delta {
		return nil
	}
	return metricValue(100 * (delta - idle) / delta)
}

func (m *PerformanceMonitor) Sample(request PerformanceRequest) MetricsSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	result := MetricsSnapshot{Timestamp: now}
	var native C.lo_metric_system
	C.lo_metric_read_system(&native)
	if native.gpu_valid != 0 {
		result.GPUPercent = metricValue(float64(native.gpu_percent))
	}
	if native.cpu_valid != 0 {
		value := cpu.TimesStat{User: float64(native.cpu_user), System: float64(native.cpu_system), Idle: float64(native.cpu_idle), Nice: float64(native.cpu_nice)}
		if m.previousCPU != nil {
			result.CPUPercent = metricSystemCPU(value, *m.previousCPU)
		}
		m.previousCPU = &value
	} else {
		m.previousCPU = nil
		result.Notes = append(result.Notes, "CPU 采样不可用")
	}
	if native.memory_total > 0 {
		total := uint64(native.memory_total)
		result.MemoryTotalBytes = &total
	}
	if native.memory_valid != 0 && result.MemoryTotalBytes != nil {
		used := min(uint64(native.memory_used), *result.MemoryTotalBytes)
		result.MemoryUsedBytes = &used
	} else {
		result.Notes = append(result.Notes, "内存采样不可用")
	}
	if native.memory_valid != 0 {
		value := uint64(native.compressed)
		result.CompressedBytes = &value
	}
	if value, err := mem.SwapMemory(); err == nil {
		result.SwapBytes = &value.Used
	}
	switch native.pressure {
	case 1:
		result.Pressure = "normal"
	case 2:
		result.Pressure = "warning"
	case 4:
		result.Pressure = "critical"
	}
	if uptime, err := host.Uptime(); err == nil {
		result.UptimeSeconds = float64(uptime)
	}

	if m.capacityAt.IsZero() || now.Sub(m.capacityAt) >= seconds(m.settings.CapacityIntervalSeconds) {
		m.capacityNotes = nil
		m.diskUsed, m.diskTotal = nil, nil
		if value, err := disk.Usage(metricDataVolume); err == nil {
			m.diskUsed, m.diskTotal = &value.Used, &value.Total
		} else {
			m.capacityNotes = append(m.capacityNotes, "磁盘容量采样不可用")
		}
		var err error
		m.diskDevices, err = metricDevices(true)
		if err != nil {
			m.capacityNotes = append(m.capacityNotes, "物理磁盘列表不可用")
		}
		m.networkDevices, err = metricDevices(false)
		if err != nil {
			m.capacityNotes = append(m.capacityNotes, "物理网卡列表不可用")
		}
		m.capacityAt = now
	}
	result.DiskUsedBytes, result.DiskTotalBytes = m.diskUsed, m.diskTotal
	result.Notes = append(result.Notes, m.capacityNotes...)
	elapsed := now.Sub(m.previousAt).Seconds()
	var currentDisk map[uint64]metricCounters
	var diskItems *C.lo_metric_device
	var diskCount C.size_t
	diskStatus := C.lo_metric_disks(&diskItems, &diskCount)
	if diskStatus >= 0 {
		currentDisk = make(map[uint64]metricCounters)
		for _, value := range unsafe.Slice(diskItems, int(diskCount)) {
			if id, ok := m.diskDevices[C.GoString(&value.name[0])]; ok && id == uint64(value.identity) {
				currentDisk[id] = metricCounters{uint64(value.read), uint64(value.written)}
			}
		}
		result.DiskReadBytesPerSecond, result.DiskWriteBytesPerSecond = metricRates(currentDisk, m.previousDisk, elapsed)
		if diskStatus > 0 {
			result.Notes = append(result.Notes, "部分物理磁盘读写采样不可用")
		}
	} else {
		result.Notes = append(result.Notes, "磁盘读写采样不可用")
	}
	C.lo_metric_free(unsafe.Pointer(diskItems))
	var currentNetwork map[uint64]metricCounters
	var networkItems *C.lo_metric_device
	var networkCount C.size_t
	if C.lo_metric_network(&networkItems, &networkCount) == 0 {
		currentNetwork = make(map[uint64]metricCounters)
		for _, value := range unsafe.Slice(networkItems, int(networkCount)) {
			if id, ok := m.networkDevices[C.GoString(&value.name[0])]; ok {
				currentNetwork[id] = metricCounters{uint64(value.read), uint64(value.written)}
			}
		}
		result.ReceiveBytesPerSecond, result.SendBytesPerSecond = metricRates(currentNetwork, m.previousNetwork, elapsed)
	} else {
		result.Notes = append(result.Notes, "网络采样不可用")
	}
	C.lo_metric_free(unsafe.Pointer(networkItems))
	m.previousAt, m.previousDisk, m.previousNetwork = now, currentDisk, currentNetwork

	if m.powerAt.IsZero() || now.Sub(m.powerAt) >= seconds(m.settings.PowerIntervalSeconds) {
		C.lo_metric_read_power(&m.power)
		m.powerAt = now
	}
	if m.power.battery_valid != 0 {
		result.BatteryPercent = metricValue(float64(m.power.battery_percent))
	}
	if m.power.charging_valid != 0 {
		value := m.power.charging != 0
		result.Charging = &value
	}
	if m.power.cpu_temperature_valid != 0 {
		result.CPUTemperature = metricValue(float64(m.power.cpu_temperature))
	}
	if m.power.gpu_temperature_valid != 0 {
		result.GPUTemperature = metricValue(float64(m.power.gpu_temperature))
	}
	if m.power.battery_temperature_valid != 0 {
		value := float64(m.power.battery_temperature)
		result.BatteryTemperature = &value
	}
	if result.CPUTemperature == nil && result.GPUTemperature == nil {
		result.Notes = append(result.Notes, "芯片温度传感器不支持或不可读")
	}
	if result.GPUPercent == nil {
		result.Notes = append(result.Notes, "GPU 利用率不可用")
	}

	if request.IncludeProcesses && m.settings.ProcessLimit > 0 {
		if err := m.sampleProcesses(now); err != nil {
			result.Notes = append(result.Notes, "进程采样不可用，保留上次读数")
		}
		result.Processes = m.rankProcesses(request.Sort)
	}
	m.cpuHistory = metricAppend(m.cpuHistory, result.CPUPercent, m.settings.ChartHistoryLimit)
	m.gpuHistory = metricAppend(m.gpuHistory, result.GPUPercent, m.settings.ChartHistoryLimit)
	var memoryPercent *float64
	if result.MemoryUsedBytes != nil && result.MemoryTotalBytes != nil && *result.MemoryTotalBytes > 0 {
		memoryPercent = metricValue(100 * float64(*result.MemoryUsedBytes) / float64(*result.MemoryTotalBytes))
	}
	m.memoryHistory = metricAppend(m.memoryHistory, memoryPercent, m.settings.ChartHistoryLimit)
	m.diskHistory = metricAppend(m.diskHistory, metricTotal(result.DiskReadBytesPerSecond, result.DiskWriteBytesPerSecond), m.settings.ChartHistoryLimit)
	m.networkHistory = metricAppend(m.networkHistory, metricTotal(result.ReceiveBytesPerSecond, result.SendBytesPerSecond), m.settings.ChartHistoryLimit)
	result.CPUHistory, result.GPUHistory = append([]float64(nil), m.cpuHistory...), append([]float64(nil), m.gpuHistory...)
	result.MemoryHistory = append([]float64(nil), m.memoryHistory...)
	result.DiskHistory, result.NetworkHistory = append([]float64(nil), m.diskHistory...), append([]float64(nil), m.networkHistory...)
	return result
}

func (m *PerformanceMonitor) sampleProcesses(now time.Time) error {
	if !m.processBaseline.due(now, seconds(m.settings.ProcessIntervalSeconds)) {
		return nil
	}
	pids, err := process.Pids()
	if err != nil {
		return err
	} // Keep the last baseline rather than inventing zero readings.
	readings := make([]metricProcessReading, 0, len(pids))
	for _, pid := range pids {
		var value C.lo_metric_process
		if pid <= 0 || C.lo_metric_read_process(C.int32_t(pid), &value) != 0 {
			continue
		}
		readings = append(readings, metricProcessReading{metricProcessIdentity{pid, uint64(value.started_at)}, float64(value.cpu_seconds), uint64(value.resident_bytes)})
	}
	m.processUsages = m.processBaseline.update(readings, time.Now())
	for identity := range m.processNames {
		if _, live := m.processBaseline.seconds[identity]; !live {
			delete(m.processNames, identity)
		}
	}
	m.ranked = nil
	return nil
}

func (m *PerformanceMonitor) processName(identity metricProcessIdentity) string {
	if value, ok := m.processNames[identity]; ok {
		return value
	}
	value := fmt.Sprintf("PID %d", identity.pid)
	var current C.lo_metric_process
	if C.lo_metric_read_process(C.int32_t(identity.pid), &current) == 0 && uint64(current.started_at) == identity.started {
		if proc, err := process.NewProcess(identity.pid); err == nil {
			if name, err := proc.Name(); err == nil && name != "" {
				value = name
			}
		}
	}
	m.processNames[identity] = value
	return value
}

func (m *PerformanceMonitor) rankProcesses(order string) []ProcessMetric {
	order = strings.ToLower(order)
	if m.ranked != nil && m.rankedSort == order {
		return append([]ProcessMetric(nil), m.ranked...)
	}
	rows := append([]metricProcessUsage(nil), m.processUsages...)
	if order == "name" || order == "n" {
		for _, row := range rows {
			m.processName(row.reading.identity)
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		switch order {
		case "memory", "m":
			if a.reading.memory != b.reading.memory {
				return a.reading.memory > b.reading.memory
			}
		case "pid", "i":
			return a.reading.identity.pid < b.reading.identity.pid
		case "name", "n":
			left, right := m.processNames[a.reading.identity], m.processNames[b.reading.identity]
			if left != right {
				return left < right
			}
		default:
			if a.cpu == nil && b.cpu != nil {
				return false
			}
			if a.cpu != nil && b.cpu == nil {
				return true
			}
			if a.cpu != nil && b.cpu != nil && *a.cpu != *b.cpu {
				return *a.cpu > *b.cpu
			}
		}
		return a.reading.identity.pid < b.reading.identity.pid
	})
	rows = rows[:min(len(rows), max(0, m.settings.ProcessLimit))]
	m.ranked = make([]ProcessMetric, 0, len(rows))
	for _, row := range rows {
		m.ranked = append(m.ranked, ProcessMetric{PID: row.reading.identity.pid, Name: m.processName(row.reading.identity), CPUPercent: row.cpu, MemoryBytes: row.reading.memory})
	}
	m.rankedSort = order
	return append([]ProcessMetric(nil), m.ranked...)
}
