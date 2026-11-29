//go:build darwin && cgo

package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"sync"
)

type sessionWatcher interface {
	Start(context.Context) error
	Stop() error
	RecentEvents(int) ([]ChangeEvent, error)
}

type sessionRoot struct {
	path    string
	watcher sessionWatcher
	cancel  context.CancelFunc
	status  WatchStatus
	issue   error
	active  bool
}

// WatchSession keeps an independent index and watcher for each selected root.
// Adding one location never restarts the unchanged locations. UI history IDs
// belong to this session and are distinct from both SQLite and FSEvents IDs.
type WatchSession struct {
	opMu      sync.Mutex
	pubMu     sync.Mutex
	mu        sync.RWMutex
	ctx       context.Context
	cancel    context.CancelFunc
	options   Options
	settings  Settings
	roots     []string
	nodes     map[string]*sessionRoot
	seen      map[string]int64
	seenOrder []string
	nextID    int64
	closed    bool
	baseErr   error
	output    chan WatchUpdate
	done      chan struct{}
	factory   func(string, string, func(WatchUpdate)) (sessionWatcher, error)
}

func NewWatchSession(ctx context.Context, options Options, settings Settings, emit func(WatchUpdate)) *WatchSession {
	ctx, cancel := context.WithCancel(ctx)
	s := &WatchSession{ctx: ctx, cancel: cancel, options: options, settings: settings,
		nodes: make(map[string]*sessionRoot), seen: make(map[string]int64),
		output: make(chan WatchUpdate, 1), done: make(chan struct{})}
	base, err := workspaceBaseDirectory(options, settings)
	s.baseErr = err
	if err == nil {
		s.options.DataDirectory = base
	}
	watchSettings := settings
	watchSettings.TraversalExcludedPaths = append(slices.Clone(settings.TraversalExcludedPaths), base)
	scanGate := make(chan struct{}, max(1, settings.ScanWorkerLimit))
	s.factory = func(root, directory string, callback func(WatchUpdate)) (sessionWatcher, error) {
		watcher, err := NewWatcher([]string{root}, directory, watchSettings, callback)
		if err == nil {
			watcher.scanGate = scanGate
		}
		return watcher, err
	}
	go func() {
		defer close(s.done)
		for {
			select {
			case <-ctx.Done():
				return
			case update := <-s.output:
				if emit != nil && ctx.Err() == nil {
					emit(update)
				}
			}
		}
	}()
	return s
}

func (s *WatchSession) Roots() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.roots)
}

func (s *WatchSession) ApplyRoots(ctx context.Context, paths []string) ([]string, error) {
	return s.applyRoots(ctx, paths, false)
}

// RestoreRoots keeps unavailable saved locations visible, with an explicit issue,
// while starting the other locations. A later ApplyRoots retries failed roots.
func (s *WatchSession) RestoreRoots(ctx context.Context, paths []string) ([]string, error) {
	return s.applyRoots(ctx, paths, true)
}

type sessionCandidate struct {
	path   string
	device uint64
	issue  error
}

func (s *WatchSession) candidates(paths []string, restoring bool) ([]sessionCandidate, error) {
	known := make(map[string]bool)
	for _, root := range s.Roots() {
		known[root] = true
	}
	result := make([]sessionCandidate, 0, len(paths))
	seen := make(map[string]bool)
	for _, path := range paths {
		absolute, err := filepath.Abs(expandHome(path))
		if err != nil {
			return nil, err
		}
		absolute, err = visibilityPath(absolute)
		if err != nil {
			return nil, err
		}
		resolved, resolveErr := filepath.EvalSymlinks(absolute)
		if resolveErr == nil {
			absolute = resolved
		}
		if seen[absolute] {
			continue
		}
		seen[absolute] = true
		candidate := sessionCandidate{path: absolute, issue: resolveErr}
		if candidate.issue == nil {
			record, readErr := ReadRecord(absolute)
			candidate.issue = readErr
			if readErr == nil {
				if !record.IsDirectory || record.IsSymlink {
					candidate.issue = errors.New("请选择文件夹")
				} else {
					candidate.device = record.Device
				}
			}
		}
		if candidate.issue != nil && !restoring && !known[absolute] {
			return nil, fmt.Errorf("监听目录不可用：%s：%w", absolute, candidate.issue)
		}
		result = append(result, candidate)
	}
	if len(result) > s.settings.WatchRootLimit {
		return nil, fmt.Errorf("监听目录超过上限（%d 个）", s.settings.WatchRootLimit)
	}
	// An explicit mount on another device must remain: its parent watcher does
	// not cross devices. Ordinary descendants on the same device are covered.
	normalized := make([]sessionCandidate, 0, len(result))
	for _, candidate := range result {
		covered := false
		for _, parent := range result {
			if parent.path != candidate.path && candidate.issue == nil && parent.issue == nil &&
				candidate.device == parent.device && pathWithin(candidate.path, parent.path) {
				covered = true
				break
			}
		}
		if !covered {
			normalized = append(normalized, candidate)
		}
	}
	return normalized, nil
}

func (s *WatchSession) applyRoots(ctx context.Context, paths []string, restoring bool) ([]string, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	fail := func(err error) ([]string, error) { return s.Roots(), err }
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	if err := s.ctx.Err(); err != nil {
		return fail(err)
	}
	if s.baseErr != nil {
		return fail(s.baseErr)
	}
	candidates, err := s.candidates(paths, restoring)
	if err != nil {
		return fail(err)
	}
	s.mu.RLock()
	previous := make(map[string]*sessionRoot, len(s.nodes))
	for path, node := range s.nodes {
		previous[path] = node
	}
	s.mu.RUnlock()
	next := make(map[string]*sessionRoot, len(candidates))
	roots := make([]string, 0, len(candidates))
	var staged []*sessionRoot
	var issues []error
	abort := func(cause error) ([]string, error) {
		for _, node := range staged {
			_ = stopSessionRoot(node)
		}
		return fail(cause)
	}
	for _, candidate := range candidates {
		if err = ctx.Err(); err != nil {
			return abort(err)
		}
		root := candidate.path
		roots = append(roots, root)
		if node := previous[root]; node != nil && node.watcher != nil && node.active {
			next[root] = node
			continue
		}
		node := &sessionRoot{path: root, issue: candidate.issue}
		next[root] = node
		if node.issue == nil {
			options := s.options
			options.Roots = []string{root}
			directory, directoryErr := StateDirectory(options, s.settings)
			if directoryErr != nil {
				node.issue = directoryErr
			} else {
				node.watcher, node.issue = s.factory(root, directory, func(update WatchUpdate) { s.receive(node, update) })
			}
			if node.watcher != nil {
				staged = append(staged, node)
				watchCtx, cancel := context.WithCancel(s.ctx)
				node.cancel = cancel
				if node.issue == nil {
					node.issue = node.watcher.Start(watchCtx)
				}
			}
		}
		if node.issue != nil {
			problem := fmt.Errorf("%s：%w", root, node.issue)
			if !restoring && !slices.Contains(s.Roots(), root) {
				return abort(problem)
			}
			issues = append(issues, problem)
			if node.watcher != nil {
				_ = stopSessionRoot(node)
				node.watcher = nil
			}
		}
	}
	if err = ctx.Err(); err != nil {
		return abort(err)
	}
	if err = s.ctx.Err(); err != nil {
		return abort(err)
	}
	// Serialize activation with update delivery. Recent history is read outside
	// the state lock; callbacks from staged watchers only retain their status.
	s.pubMu.Lock()
	type sourceEvent struct {
		root  string
		event ChangeEvent
	}
	var history []sourceEvent
	historyBytes := 0
	for _, node := range staged {
		if node.watcher == nil {
			continue
		}
		events, historyErr := node.watcher.RecentEvents(s.settings.EventLimit)
		if historyErr != nil {
			s.pubMu.Unlock()
			return abort(fmt.Errorf("读取历史 %s：%w", node.path, historyErr))
		}
		for _, event := range events {
			history = append(history, sourceEvent{root: node.path, event: event})
			historyBytes += uiEventBytes(event)
		}
		sort.SliceStable(history, func(i, j int) bool { return history[i].event.ObservedAt.Before(history[j].event.ObservedAt) })
		remove := 0
		for len(history)-remove > s.settings.EventLimit || historyBytes > s.settings.EventByteLimit {
			historyBytes -= uiEventBytes(history[remove].event)
			remove++
		}
		if remove > 0 {
			copy(history, history[remove:])
			clear(history[len(history)-remove:])
			history = history[:len(history)-remove]
		}
	}
	s.mu.Lock()
	s.roots, s.nodes = roots, next
	for _, node := range previous {
		if next[node.path] != node {
			node.active = false
		}
	}
	for _, node := range next {
		node.active = node.watcher != nil && node.issue == nil
	}
	previousSeen := make(map[string]int64, len(s.seen))
	for root, id := range s.seen {
		previousSeen[root] = id
	}
	var remapped []ChangeEvent
	for _, item := range history {
		if item.event.ID <= previousSeen[item.root] {
			continue
		}
		if _, ok := s.seen[item.root]; !ok {
			s.seenOrder = append(s.seenOrder, item.root)
		}
		s.seen[item.root] = max(s.seen[item.root], item.event.ID)
		s.nextID++
		item.event.ID = s.nextID
		remapped = append(remapped, item.event)
	}
	s.trimSeenLocked()
	update := WatchUpdate{Events: remapped, Status: s.statusLocked(), Roots: slices.Clone(roots), RootsChanged: true}
	s.mu.Unlock()
	s.send(update)
	s.pubMu.Unlock()
	for path, node := range previous {
		if next[path] != node {
			if stopErr := stopSessionRoot(node); stopErr != nil {
				issues = append(issues, fmt.Errorf("停止监听 %s：%w", path, stopErr))
			}
		}
	}
	return slices.Clone(roots), errors.Join(issues...)
}

func (s *WatchSession) receive(node *sessionRoot, update WatchUpdate) {
	s.pubMu.Lock()
	defer s.pubMu.Unlock()
	s.mu.Lock()
	node.status = update.Status
	if s.closed || !node.active {
		s.mu.Unlock()
		return
	}
	events := make([]ChangeEvent, 0, len(update.Events))
	for _, event := range update.Events {
		if remapped, ok := s.remapLocked(node.path, event); ok {
			events = append(events, remapped)
		}
	}
	status := s.statusLocked()
	s.mu.Unlock()
	s.send(WatchUpdate{Events: events, Status: status})
}

func (s *WatchSession) send(update WatchUpdate) {
	select {
	case s.output <- update:
	case <-s.ctx.Done():
	}
}

func (s *WatchSession) remapLocked(root string, event ChangeEvent) (ChangeEvent, bool) {
	if event.ID <= s.seen[root] {
		return ChangeEvent{}, false
	}
	if _, ok := s.seen[root]; !ok {
		s.seenOrder = append(s.seenOrder, root)
	}
	s.seen[root] = event.ID
	s.nextID++
	event.ID = s.nextID
	return event, true
}

func (s *WatchSession) trimSeenLocked() {
	limit := s.settings.EventLimit + s.settings.WatchRootLimit
	for len(s.seenOrder) > limit {
		root := s.seenOrder[0]
		s.seenOrder = s.seenOrder[1:]
		if _, active := s.nodes[root]; active {
			s.seenOrder = append(s.seenOrder, root)
		} else {
			delete(s.seen, root)
		}
	}
}

func (s *WatchSession) statusLocked() WatchStatus {
	status := WatchStatus{Phase: "监听中", BaselineReady: true}
	if len(s.roots) == 0 {
		status.Phase = "未选择监听目录"
		return status
	}
	for _, root := range s.roots {
		node := s.nodes[root]
		status.EntryCount += node.status.EntryCount
		status.PendingDirectories += node.status.PendingDirectories
		status.IssueCount += node.status.IssueCount
		if node.status.LastIssue != "" {
			status.LastIssue = root + "：" + node.status.LastIssue
		}
		if node.issue != nil {
			status.IssueCount++
			status.LastIssue = root + "：" + node.issue.Error()
		}
		if !node.active || !node.status.BaselineReady {
			status.BaselineReady = false
		}
	}
	if !status.BaselineReady {
		status.Phase = "建立基线／部分目录待检查"
	} else if status.IssueCount > 0 {
		status.Phase = "监听中／部分位置需留意"
	}
	return status
}

func stopSessionRoot(node *sessionRoot) error {
	if node.cancel != nil {
		node.cancel()
	}
	if node.watcher != nil {
		return node.watcher.Stop()
	}
	return nil
}

func (s *WatchSession) Close() error {
	// Release a producer waiting on the bounded output before waiting for its
	// publication lock. The caller's emit function must also honor cancellation.
	s.cancel()
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.pubMu.Lock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.pubMu.Unlock()
		return nil
	}
	s.closed = true
	var nodes []*sessionRoot
	for _, node := range s.nodes {
		node.active = false
		nodes = append(nodes, node)
	}
	s.mu.Unlock()
	s.cancel()
	s.pubMu.Unlock()
	var issues []error
	for _, node := range nodes {
		if err := stopSessionRoot(node); err != nil {
			issues = append(issues, err)
		}
	}
	<-s.done
	return errors.Join(issues...)
}
