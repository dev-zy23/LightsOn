package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"syscall"
	"time"
)

func Run(ctx context.Context, cancel context.CancelFunc, options Options, settings Settings) error {
	if !options.Plain {
		return runInteractive(ctx, cancel, options, settings)
	}
	if options.Mode == "watch" && len(options.Roots) == 0 {
		return errors.New("滚动输出需要指定目录：lightson watch 路径 --plain；仅看性能使用 lightson monitor --plain")
	}
	updates := make(chan WatchUpdate, settings.ScanBatchDirectories)
	metrics := make(chan MetricsSnapshot, 1)
	requests := make(chan PerformanceRequest, 1)
	var watcher *Watcher
	if len(options.Roots) > 0 {
		folder, err := StateDirectory(options, settings)
		if err != nil {
			return err
		}
		watcher, err = NewWatcher(options.Roots, folder, settings, func(update WatchUpdate) {
			select {
			case updates <- update:
			case <-ctx.Done():
			}
		})
		if err != nil {
			return err
		}
		if err = watcher.Start(ctx); err != nil {
			watcher.Stop()
			return err
		}
	}
	var workers sync.WaitGroup
	startMetricWorker(ctx, settings, options.Mode == "monitor" || options.Plain, metrics, requests, &workers)
	err := runPlain(ctx, cancel, options, updates, metrics, settings)
	cancel()
	if watcher != nil {
		if stopErr := watcher.Stop(); err == nil {
			err = stopErr
		}
	}
	workers.Wait()
	return err
}

func startMetricWorker(ctx context.Context, settings Settings, includeProcesses bool, metrics chan<- MetricsSnapshot, requests <-chan PerformanceRequest, workers *sync.WaitGroup) {
	workers.Add(1)
	go func() {
		defer workers.Done()
		monitor := NewPerformanceMonitor(settings)
		request := PerformanceRequest{IncludeProcesses: includeProcesses, Sort: "cpu"}
		ticker := time.NewTicker(seconds(settings.SystemIntervalSeconds))
		defer ticker.Stop()
		for {
			select {
			case next := <-requests:
				request = next
			default:
			}
			snapshot := monitor.Sample(request)
			select {
			case metrics <- snapshot:
			case <-ctx.Done():
				return
			}
			select {
			case <-ticker.C:
			case <-ctx.Done():
				return
			}
		}
	}()
}

func runPlain(ctx context.Context, cancel context.CancelFunc, options Options, updates <-chan WatchUpdate, metrics <-chan MetricsSnapshot, settings Settings) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	write := func(kind string, value any) error {
		if options.JSON {
			var diff []DiffLine
			if event, ok := value.(ChangeEvent); ok {
				diff = DescribeChange(event, settings)
			}
			return encoder.Encode(struct {
				Type string     `json:"type"`
				Data any        `json:"data"`
				Diff []DiffLine `json:"diff,omitempty"`
			}{kind, value, diff})
		}
		switch v := value.(type) {
		case WatchStatus:
			_, err := fmt.Fprintf(os.Stdout, "[%s] %s · 已索引 %d 项 · 待核对 %d 个目录 · 读取提示 %d 次\n", time.Now().Format("15:04:05"), CleanText(v.Phase), v.EntryCount, v.PendingDirectories, v.IssueCount)
			return err
		case ChangeEvent:
			if _, err := fmt.Fprintf(os.Stdout, "%s  %s %-2s %s  (%+d B)\n", v.ObservedAt.Format("15:04:05.000"), v.Kind.Symbol(), v.Kind.Title(), CleanText(v.Path), v.Delta()); err != nil {
				return err
			}
			for _, line := range DescribeChange(v, settings) {
				if line.Kind == "added" || line.Kind == "removed" {
					if _, err := fmt.Fprintln(os.Stdout, "    "+CleanText(line.Text)); err != nil {
						return err
					}
				}
			}
		case MetricsSnapshot:
			cpu := "—"
			if v.CPUPercent != nil {
				cpu = fmt.Sprintf("%.1f%%", *v.CPUPercent)
			}
			memory := "—"
			if v.MemoryUsedBytes != nil && v.MemoryTotalBytes != nil {
				memory = FormatBytes(int64(*v.MemoryUsedBytes)) + " / " + FormatBytes(int64(*v.MemoryTotalBytes))
			}
			_, err := fmt.Fprintf(os.Stdout, "[%s] CPU %s · 内存 %s\n", v.Timestamp.Format("15:04:05"), cpu, memory)
			return err
		}
		return nil
	}
	ready := len(options.Roots) == 0
	sampleCount := 0
	lastStatus := time.Time{}
	lastReady := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case update := <-updates:
			for _, event := range update.Events {
				if err := write("change", event); err != nil {
					return ignorePipe(err)
				}
			}
			if update.Status.BaselineReady {
				ready = true
			}
			if time.Since(lastStatus) >= seconds(settings.SystemIntervalSeconds) || update.Status.BaselineReady != lastReady {
				if err := write("status", update.Status); err != nil {
					return ignorePipe(err)
				}
				lastStatus = time.Now()
				lastReady = update.Status.BaselineReady
			}
		case sample := <-metrics:
			sampleCount++
			if err := write("metrics", sample); err != nil {
				return ignorePipe(err)
			}
		}
		if options.Once && ready && sampleCount >= 2 {
			cancel()
			return nil
		}
	}
}
func ignorePipe(err error) error {
	if errors.Is(err, io.ErrClosedPipe) || errors.Is(err, os.ErrClosed) || errors.Is(err, syscall.EPIPE) {
		return nil
	}
	return err
}
