//go:build darwin

package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsevents"
)

type Watcher struct {
	roots                                              []string
	devices                                            map[string]uint64
	dataDirectory                                      string
	settings                                           Settings
	onUpdate                                           func(WatchUpdate)
	store                                              *indexStore
	life                                               sync.Mutex
	started, closed                                    bool
	cancel                                             context.CancelFunc
	stream                                             *fsevents.EventStream
	collectorStop, collectorDone, workerDone, stopDone chan struct{}
	stopOnce                                           sync.Once
	stopErr                                            error
	stopping                                           atomic.Bool
	dirtyMu                                            sync.Mutex
	dirty                                              map[string]bool
	expanded, scheduled                                bool
	dirtyTimer                                         *time.Timer
	wake                                               chan struct{}
	scanGate                                           chan struct{}
}

func NewWatcher(roots []string, dataDirectory string, settings Settings, onUpdate func(WatchUpdate)) (*Watcher, error) {
	if settings.DirtyDirectoryLimit <= 0 || settings.ScanBatchDirectories <= 0 || settings.EventLimit <= 0 ||
		settings.EventByteLimit <= 0 || settings.TextSnapshotLimit <= 0 || settings.TextSnapshotByteLimit <= 0 ||
		settings.TextByteLimit <= 0 || settings.ProcessIntervalSeconds <= 0 || settings.ReconcileDelaySeconds <= 0 {
		return nil, fmt.Errorf("监控配置的容量或间隔必须大于零")
	}
	data, err := filepath.Abs(dataDirectory)
	if err != nil {
		return nil, err
	}
	// Resolve an existing parent without requiring a new data directory to exist.
	if resolved, e := filepath.EvalSymlinks(data); e == nil {
		data = resolved
	} else if parent, e := filepath.EvalSymlinks(filepath.Dir(data)); e == nil {
		data = filepath.Join(parent, filepath.Base(data))
	}
	paths := make([]string, 0, len(roots))
	for _, root := range roots {
		if strings.IndexByte(root, 0) >= 0 {
			return nil, fmt.Errorf("监控路径包含无效字符")
		}
		path, e := filepath.Abs(root)
		if e != nil {
			return nil, e
		}
		path, e = filepath.EvalSymlinks(path)
		if e != nil {
			return nil, fmt.Errorf("监控位置不可用：%s：%w", root, e)
		}
		if pathWithin(path, data) {
			return nil, fmt.Errorf("不能监控 CLI 自己的记录目录：%s", path)
		}
		for _, excluded := range settings.TraversalExcludedPaths {
			if pathWithin(path, filepath.Clean(excluded)) {
				return nil, fmt.Errorf("此系统挂载或别名路径不用于自动监控：%s", path)
			}
		}
		paths = append(paths, path)
	}
	sort.Slice(paths, func(i, j int) bool {
		if len(paths[i]) == len(paths[j]) {
			return paths[i] < paths[j]
		}
		return len(paths[i]) < len(paths[j])
	})
	w := &Watcher{devices: make(map[string]uint64), dataDirectory: data, settings: settings, onUpdate: onUpdate,
		dirty: make(map[string]bool), wake: make(chan struct{}, 1), stopDone: make(chan struct{})}
	for _, path := range paths {
		record, e := ReadRecord(path)
		if e != nil {
			return nil, e
		}
		if !record.IsDirectory || record.IsSymlink {
			return nil, fmt.Errorf("不是可识别的文件夹：%s", path)
		}
		covered := false
		for _, root := range w.roots {
			if pathWithin(path, root) && w.devices[root] == record.Device {
				covered = true
				break
			}
		}
		if !covered {
			w.roots = append(w.roots, path)
			w.devices[path] = record.Device
		}
	}
	if len(w.roots) == 0 || len(w.roots) > settings.DirtyDirectoryLimit {
		return nil, fmt.Errorf("请选择有效且不超过队列上限的监控文件夹")
	}
	w.store, err = openIndex(data, settings)
	if err != nil {
		return nil, err
	}
	return w, nil
}

// Start waits for the native event stream before launching a background baseline.
// No stored event cursor is reused: each launch rechecks the selected roots.
func (w *Watcher) Start(parent context.Context) error {
	w.life.Lock()
	defer w.life.Unlock()
	if w.started || w.closed {
		return fmt.Errorf("监控服务已启动或关闭，请创建新会话")
	}
	if err := parent.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	w.cancel = cancel
	w.collectorStop = make(chan struct{})
	w.collectorDone = make(chan struct{})
	w.workerDone = make(chan struct{})
	w.stream = &fsevents.EventStream{Paths: append([]string(nil), w.roots...), Flags: fsevents.FileEvents | fsevents.WatchRoot,
		Latency: seconds(w.settings.EventLatencySeconds), Events: make(chan []fsevents.Event, 1)}
	go w.collectEvents()
	if err := w.stream.Start(); err != nil {
		cancel()
		close(w.collectorStop)
		<-w.collectorDone
		w.stream = nil
		w.cancel = nil
		w.workerDone = nil
		return fmt.Errorf("无法启动文件系统监听，请检查文件访问权限：%w", err)
	}
	w.started = true
	go w.run(ctx)
	go func() { <-ctx.Done(); _ = w.Stop() }()
	return nil
}

// The FSEvents callback blocks on its channel. Its collector keeps draining while
// native Stop runs, even after the scan context has been cancelled.
func (w *Watcher) collectEvents() {
	defer close(w.collectorDone)
	for {
		select {
		case events := <-w.stream.Events:
			if w.stopping.Load() {
				continue
			}
			for _, event := range events {
				w.receive(event)
			}
		case <-w.collectorStop:
			return
		}
	}
}

func (w *Watcher) Stop() error {
	w.stopOnce.Do(func() { go w.shutdown() })
	timer := time.NewTimer(seconds(w.settings.ProcessIntervalSeconds))
	defer timer.Stop()
	select {
	case <-w.stopDone:
		return w.stopErr
	case <-timer.C:
		return fmt.Errorf("停止仍在等待文件系统调用；未提交的目录会在下次启动重新核对")
	}
}

func (w *Watcher) shutdown() {
	defer close(w.stopDone)
	w.life.Lock()
	w.closed = true
	w.stopping.Store(true)
	if w.cancel != nil {
		w.cancel()
	}
	stream, workerDone := w.stream, w.workerDone
	w.life.Unlock()
	w.dirtyMu.Lock()
	if w.dirtyTimer != nil {
		w.dirtyTimer.Stop()
	}
	w.dirty = make(map[string]bool)
	w.dirtyMu.Unlock()
	if stream != nil {
		stream.Stop()
		close(w.collectorStop)
		<-w.collectorDone
	}
	if workerDone != nil {
		<-workerDone
	}
	w.stopErr = w.store.close()
}

func (w *Watcher) RecentEvents(limit int) ([]ChangeEvent, error) {
	return w.store.recentEvents(context.Background(), limit, 0)
}

func (w *Watcher) receive(event fsevents.Event) {
	w.dirtyMu.Lock()
	defer w.dirtyMu.Unlock()
	if w.stopping.Load() {
		return
	}
	lost := fsevents.UserDropped | fsevents.KernelDropped | fsevents.RootChanged | fsevents.EventIDsWrapped | fsevents.Mount | fsevents.Unmount
	if event.Flags&lost != 0 {
		w.expandDirty()
	} else {
		path := filepath.Clean(event.Path)
		if !filepath.IsAbs(path) {
			path = string(filepath.Separator) + path
		}
		if !w.included(path) || w.excluded(path) {
			return
		}
		parent := filepath.Dir(path)
		if w.isRoot(path) {
			parent = path
		}
		recursive := event.Flags&fsevents.MustScanSubDirs != 0
		w.addDirty(parent, false)
		if recursive {
			// Recheck its parent for removal, but recurse only into the affected
			// subtree; coalescing must not rescan unrelated sibling directories.
			w.addDirty(path, true)
		} else if event.Flags&fsevents.ItemIsDir != 0 && event.Flags&(fsevents.ItemRemoved|fsevents.ItemCreated|fsevents.ItemRenamed) == 0 {
			w.addDirty(path, false)
		}
	}
	if !w.scheduled && len(w.dirty) > 0 {
		w.scheduled = true
		w.dirtyTimer = time.AfterFunc(seconds(w.settings.ReconcileDelaySeconds), func() {
			select {
			case w.wake <- struct{}{}:
			default:
			}
		})
	}
}

func (w *Watcher) addDirty(path string, recursive bool) {
	if !w.included(path) || w.excluded(path) {
		return
	}
	for ancestor, subtree := range w.dirty {
		if subtree && pathWithin(path, ancestor) {
			return
		}
	}
	if recursive {
		for child := range w.dirty {
			if pathWithin(child, path) {
				delete(w.dirty, child)
			}
		}
	}
	w.dirty[path] = w.dirty[path] || recursive
	if len(w.dirty) > w.settings.DirtyDirectoryLimit {
		w.expandDirty()
	}
}

func (w *Watcher) expandDirty() {
	w.dirty = make(map[string]bool, len(w.roots))
	for _, root := range w.roots {
		w.dirty[root] = true
	}
	w.expanded = true
}

func (w *Watcher) flushDirty(ctx context.Context, status *WatchStatus) error {
	w.dirtyMu.Lock()
	paths, expanded := w.dirty, w.expanded
	w.dirty = make(map[string]bool)
	w.expanded = false
	w.scheduled = false
	if w.dirtyTimer != nil {
		w.dirtyTimer.Stop()
		w.dirtyTimer = nil
	}
	w.dirtyMu.Unlock()
	if len(paths) == 0 {
		return nil
	}
	if expanded {
		status.IssueCount++
		status.LastIssue = "通知合并、丢失或根位置变化，已扩大范围重新核对。"
	}
	status.Phase = "核对变化"
	return w.store.enqueueDirty(ctx, paths)
}

func (w *Watcher) run(ctx context.Context) {
	defer close(w.workerDone)
	defer w.cancel()
	status := WatchStatus{Phase: "建立基线／核对上次记录"}
	defer func() { status.Phase = "已停止"; w.publish(status, nil) }()
	if err := w.store.beginSession(ctx, w.roots); err != nil {
		if ctx.Err() == nil {
			status.IssueCount++
			status.LastIssue = err.Error()
		}
		return
	}
	w.publish(status, nil)
	for ctx.Err() == nil {
		if err := w.flushDirty(ctx, &status); err != nil {
			if ctx.Err() != nil {
				return
			}
			status.IssueCount++
			status.LastIssue = err.Error()
		}
		firstID, err := w.store.lastEventID(ctx)
		if err != nil {
			if ctx.Err() == nil {
				status.LastIssue = err.Error()
				status.IssueCount++
			}
			return
		}
		for processed := 0; processed < w.settings.ScanBatchDirectories && ctx.Err() == nil; processed++ {
			task, found, err := w.store.nextTask(ctx)
			if err != nil {
				status.LastIssue = err.Error()
				status.IssueCount++
				break
			}
			if !found {
				break
			}
			own, ownErr := ReadRecord(task.Path)
			if ownErr == nil && !w.canDescend(own) {
				status.LastIssue = "未自动进入符号链接、其他挂载盘或排除路径：" + task.Path
				continue
			}
			if ownErr == nil && !w.isRoot(task.Path) {
				var known bool
				if err = w.store.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM entries WHERE path=?)", task.Path).Scan(&known); err != nil {
					status.LastIssue = err.Error()
					status.IssueCount++
					continue
				}
				if !known {
					// A child notification can precede its parent's creation event.
					// Seed the parent first so new subtree files retain real Added events.
					if err = w.store.enqueueDirty(ctx, map[string]bool{filepath.Dir(task.Path): false}); err != nil {
						status.LastIssue = err.Error()
						status.IssueCount++
					}
					continue
				}
			}
			reading, err := w.readAndReconcile(ctx, task)
			if ctx.Err() != nil {
				return
			}
			if err != nil && ctx.Err() == nil {
				status.IssueCount++
				status.LastIssue = err.Error()
			}
			if reading.Err != nil {
				status.IssueCount++
				status.LastIssue = task.Path + "：" + reading.Err.Error()
			}
		}
		if ctx.Err() != nil {
			return
		}
		events, err := w.store.recentEvents(ctx, w.settings.EventLimit, firstID)
		if err != nil {
			status.IssueCount++
			status.LastIssue = err.Error()
		}
		if w.store.pending == 0 {
			status.BaselineReady = true
			status.Phase = "监听中"
			if status.IssueCount > 0 {
				status.Phase = "监听中／部分位置需留意"
			}
		}
		delay, waitErr := w.store.nextDelay(ctx)
		if waitErr != nil && ctx.Err() == nil {
			status.IssueCount++
			status.LastIssue = waitErr.Error()
		}
		if w.store.pending > 0 && delay < 0 {
			status.Phase = "部分文本未完成／等待文件变化或重启"
		} else if w.store.pending > 0 && delay > 0 {
			status.Phase = "等待文本读取重试"
		}
		w.publish(status, events)
		if w.store.pending == 0 || delay < 0 {
			select {
			case <-ctx.Done():
				return
			case <-w.wake:
			}
		} else if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-w.wake:
				timer.Stop()
			case <-timer.C:
			}
		}
	}
}

// A session shares this gate across roots so selecting several locations does
// not start an unrestricted number of disk reads and text captures at once.
func (w *Watcher) readAndReconcile(ctx context.Context, task scanTask) (DirectoryRead, error) {
	if w.scanGate != nil {
		select {
		case w.scanGate <- struct{}{}:
			defer func() { <-w.scanGate }()
		case <-ctx.Done():
			return DirectoryRead{}, ctx.Err()
		}
	}
	reading := ReadDirectory(ctx, task.Path, w.settings.ReadBufferBytes)
	if err := ctx.Err(); err != nil {
		return reading, err
	}
	records := reading.Records[:0]
	for _, record := range reading.Records {
		if w.included(record.Path) {
			records = append(records, record)
		}
	}
	pending, err := w.store.reconcileWithPending(ctx, task, records, reading.Complete, w.canDescend, func(record FileRecord) FileRecord {
		return CaptureText(record, w.settings)
	})
	if err == nil && pending.Count > 0 {
		automatic, retryErr := w.store.scheduleTextRetry(ctx, task, pending.Retryable)
		if retryErr != nil {
			return reading, retryErr
		}
		message := "暂停自动重试，等待文件变化或重启后再检查"
		if automatic {
			message = fmt.Sprintf("将在 %g 秒后重试（%d/%d）", w.settings.TextRetryIntervalSeconds, task.Attempt+1, w.settings.TextRetryLimit)
		}
		err = fmt.Errorf("%d 个文本尚未核对：%s：%s；%s", pending.Count, pending.Path, pending.Note, message)
	}
	return reading, err
}

func (w *Watcher) publish(status WatchStatus, events []ChangeEvent) {
	status.EntryCount = w.store.entries
	status.PendingDirectories = w.store.pending
	w.dirtyMu.Lock()
	status.PendingDirectories += int64(len(w.dirty))
	w.dirtyMu.Unlock()
	if w.onUpdate != nil {
		w.onUpdate(WatchUpdate{Events: events, Status: status})
	}
}

func (w *Watcher) included(path string) bool {
	if pathWithin(path, w.dataDirectory) {
		return false
	}
	for _, root := range w.roots {
		if pathWithin(path, root) {
			return true
		}
	}
	return false
}
func (w *Watcher) excluded(path string) bool {
	for _, excluded := range w.settings.TraversalExcludedPaths {
		if pathWithin(path, filepath.Clean(excluded)) {
			return true
		}
	}
	return false
}
func (w *Watcher) isRoot(path string) bool { _, exists := w.devices[path]; return exists }
func (w *Watcher) canDescend(record FileRecord) bool {
	if !record.IsDirectory || record.IsSymlink || !w.included(record.Path) || w.excluded(record.Path) {
		return false
	}
	root := ""
	for _, candidate := range w.roots {
		if len(candidate) > len(root) && pathWithin(record.Path, candidate) {
			root = candidate
		}
	}
	return root != "" && record.Device == w.devices[root]
}
