//go:build darwin && cgo

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fsnotify/fsevents"
)

func watchSettings(t *testing.T) Settings {
	t.Helper()
	s, err := LoadSettings("")
	if err != nil {
		t.Fatal(err)
	}
	s.EventLatencySeconds = .02
	s.ReconcileDelaySeconds = .01
	s.ScanBatchDirectories = 2
	return s
}
func watchFixture(t *testing.T) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return path
}
func watchWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}
func watchIndex(t *testing.T, root string, s Settings) *indexStore {
	t.Helper()
	store, err := openIndex(watchFixture(t), s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.close(); err != nil {
			t.Error(err)
		}
	})
	if err = store.beginSession(context.Background(), []string{root}); err != nil {
		t.Fatal(err)
	}
	return store
}
func watchDrain(t *testing.T, s *indexStore) {
	t.Helper()
	ctx := context.Background()
	for count := 0; count < 1000; count++ {
		task, ok, err := s.nextTask(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return
		}
		reading := ReadDirectory(ctx, task.Path, s.settings.ReadBufferBytes)
		if reading.Err != nil {
			t.Fatal(reading.Err)
		}
		if err = s.reconcile(ctx, task, reading.Records, reading.Complete, func(r FileRecord) bool { return !r.IsSymlink }, func(r FileRecord) FileRecord { return CaptureText(r, s.settings) }); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("synthetic queue failed to finish")
}
func watchEnqueue(t *testing.T, s *indexStore, path string) {
	t.Helper()
	if err := s.enqueueDirty(context.Background(), map[string]bool{path: false}); err != nil {
		t.Fatal(err)
	}
}

func TestRecentHistoryKeepsLatestWindowInChronologicalOrder(t *testing.T) {
	s := watchSettings(t)
	root := watchFixture(t)
	store := watchIndex(t, root, s)
	ctx := context.Background()
	for index := 1; index <= 4; index++ {
		record := &FileRecord{Path: filepath.Join(root, fmt.Sprintf("%d.txt", index))}
		if err := store.transaction(ctx, func(tx *indexTx) error { return store.appendEvent(tx, Added, nil, record) }); err != nil {
			t.Fatal(err)
		}
	}
	events, err := store.recentEvents(ctx, 2, 0)
	if err != nil || len(events) != 2 || events[0].ID != 3 || events[1].ID != 4 {
		t.Fatalf("latest bounded history must be oldest-to-newest: %+v, %v", events, err)
	}
	batch, err := store.recentEvents(ctx, s.EventLimit, 1)
	if err != nil || len(batch) != 3 || batch[0].ID != 2 || batch[2].ID != 4 {
		t.Fatalf("live batch order must match startup history: %+v, %v", batch, err)
	}
	options := uiTestOptions()
	options.History = events
	u, _ := uiTestScreen(t, options, 120, 30, nil)
	if u.selectedID != 4 {
		t.Fatal("reopened history must select the latest event")
	}
}

func TestWatchStoreBaselineAndTextChanges(t *testing.T) {
	s := watchSettings(t)
	root := watchFixture(t)
	path := filepath.Join(root, "notes.txt")
	watchWrite(t, path, "before\n")
	store := watchIndex(t, root, s)
	watchDrain(t, store)
	events, err := store.recentEvents(context.Background(), s.EventLimit, 0)
	if err != nil || len(events) != 0 {
		t.Fatalf("initial baseline generated events: %v %v", events, err)
	}
	watchWrite(t, path, "after\nmore\n")
	watchEnqueue(t, store, root)
	watchDrain(t, store)
	events, err = store.recentEvents(context.Background(), s.EventLimit, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != Modified || events[0].Before.Text == nil || events[0].After.Text == nil || *events[0].Before.Text != "before\n" || *events[0].After.Text != "after\nmore\n" {
		t.Fatalf("lost text comparison: %+v", events)
	}
	if store.entries != 1 {
		t.Fatalf("entry count %d", store.entries)
	}
}

func TestWatchStorePartialReadAndRollback(t *testing.T) {
	s := watchSettings(t)
	root := watchFixture(t)
	watchWrite(t, filepath.Join(root, "a.txt"), "a")
	watchWrite(t, filepath.Join(root, "b.txt"), "b")
	store := watchIndex(t, root, s)
	watchDrain(t, store)
	a, err := ReadRecord(filepath.Join(root, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err = store.reconcile(context.Background(), scanTask{Path: root}, []FileRecord{a}, false, func(FileRecord) bool { return true }, func(r FileRecord) FileRecord { return CaptureText(r, s) }); err != nil {
		t.Fatal(err)
	}
	if store.entries != 2 {
		t.Fatal("partial listing deleted an unobserved child")
	}
	events, err := store.recentEvents(context.Background(), s.EventLimit, 0)
	if err != nil || len(events) != 0 {
		t.Fatalf("partial events %v %v", events, err)
	}
	watchWrite(t, a.Path, "changed content")
	a, err = ReadRecord(a.Path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	err = store.reconcile(ctx, scanTask{Path: root}, []FileRecord{a}, true, func(FileRecord) bool { return true }, func(r FileRecord) FileRecord { cancel(); return CaptureText(r, s) })
	if err == nil {
		t.Fatal("cancelled transaction committed")
	}
	events, err = store.recentEvents(context.Background(), s.EventLimit, 0)
	if err != nil || len(events) != 0 {
		t.Fatalf("rollback retained events %v %v", events, err)
	}
	if store.entries != 2 {
		t.Fatalf("rollback counts changed: %d", store.entries)
	}
	if err = store.reconcile(context.Background(), scanTask{Path: root}, nil, true, func(FileRecord) bool { return true }, func(r FileRecord) FileRecord { return r }); err != nil {
		t.Fatal(err)
	}
	if store.entries != 0 {
		t.Fatal("complete empty listing did not confirm deletion")
	}
}

func TestWatchStoreNewSubtreeReplacementAndSymlink(t *testing.T) {
	s := watchSettings(t)
	root := watchFixture(t)
	store := watchIndex(t, root, s)
	watchDrain(t, store)
	folder := filepath.Join(root, "new")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	watchWrite(t, filepath.Join(folder, "picture.txt"), "new descendant")
	if err := os.Symlink(folder, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	watchEnqueue(t, store, root)
	watchDrain(t, store)
	events, err := store.recentEvents(context.Background(), s.EventLimit, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Path == filepath.Join(folder, "picture.txt") && event.Kind == Added {
			found = true
		}
	}
	if !found || store.entries != 3 {
		t.Fatalf("new subtree missing: %v; entries=%d", events, store.entries)
	}
	if err = os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	watchWrite(t, folder, "now a file")
	watchEnqueue(t, store, root)
	watchDrain(t, store)
	if store.entries != 2 || store.pending != 0 {
		t.Fatalf("directory replacement retained descendants: %d/%d", store.entries, store.pending)
	}
}

func TestWatchStoreBudgetsAndReadOnlyRecovery(t *testing.T) {
	s := watchSettings(t)
	s.EventLimit = 3
	s.EventByteLimit = 2048
	s.TextSnapshotLimit = 2
	s.TextSnapshotByteLimit = 64
	s.TextByteLimit = 32
	root := watchFixture(t)
	for i := 0; i < 4; i++ {
		watchWrite(t, filepath.Join(root, string(rune('a'+i))+".txt"), strings.Repeat("b", 16))
	}
	directory := watchFixture(t)
	store, err := openIndex(directory, s)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.beginSession(context.Background(), []string{root}); err != nil {
		t.Fatal(err)
	}
	watchDrain(t, store)
	for i := 0; i < 10; i++ {
		watchWrite(t, filepath.Join(root, string(rune('k'+i))+".txt"), strings.Repeat("c", 32))
	}
	watchEnqueue(t, store, root)
	watchDrain(t, store)
	for _, check := range []struct {
		table        string
		count, bytes int64
	}{{"texts", 2, 64}, {"events", 3, 2048}} {
		var count, bytes int64
		if err = store.reader.QueryRow("SELECT COUNT(*),COALESCE(SUM(bytes),0) FROM "+check.table).Scan(&count, &bytes); err != nil {
			t.Fatal(err)
		}
		if count > check.count || bytes > check.bytes {
			t.Fatalf("%s budget %d/%d", check.table, count, bytes)
		}
	}
	before, err := store.recentEvents(context.Background(), s.EventLimit, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.close(); err != nil {
		t.Fatal(err)
	}
	restored, err := openIndex(directory, s)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.close()
	after, err := restored.recentEvents(context.Background(), s.EventLimit, 0)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(before)
	b, _ := json.Marshal(after)
	if string(a) != string(b) {
		t.Fatal("reopen history differs")
	}
	if err = restored.beginSession(context.Background(), []string{root}); err != nil {
		t.Fatal(err)
	}
	watchDrain(t, restored)
	again, err := restored.recentEvents(context.Background(), s.EventLimit, 0)
	if err != nil || len(again) != len(after) || again[0].ID != after[0].ID {
		t.Fatalf("restart produced baseline add flood: %v %v", again, err)
	}
}

type watchUpdates struct {
	mu     sync.Mutex
	latest WatchUpdate
	events map[int64]ChangeEvent
}

func (c *watchUpdates) receive(update WatchUpdate) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.latest = update
	for _, event := range update.Events {
		c.events[event.ID] = event
	}
}
func (c *watchUpdates) wait(t *testing.T, description string, match func(WatchUpdate, map[int64]ChangeEvent) bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		ok := match(c.latest, c.events)
		c.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t.Fatalf("%s timed out: status=%+v events=%v", description, c.latest.Status, c.events)
}

func TestWatcherRealFSEventsAndOwnDataExclusion(t *testing.T) {
	s := watchSettings(t)
	root := watchFixture(t)
	path := filepath.Join(root, "existing.txt")
	watchWrite(t, path, "old\n")
	updates := &watchUpdates{events: make(map[int64]ChangeEvent)}
	w, err := NewWatcher([]string{root}, filepath.Join(root, ".own-state"), s, updates.receive)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err = w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	updates.wait(t, "baseline", func(update WatchUpdate, events map[int64]ChangeEvent) bool {
		return update.Status.BaselineReady && len(events) == 0
	})
	watchWrite(t, path, "new\nline\n")
	updates.wait(t, "real modify", func(_ WatchUpdate, events map[int64]ChangeEvent) bool {
		for _, event := range events {
			if event.Path == path && event.Kind == Modified && event.Before.Text != nil && event.After.Text != nil {
				return *event.Before.Text == "old\n" && *event.After.Text == "new\nline\n"
			}
		}
		return false
	})
	folder := filepath.Join(root, "new", "nested")
	if err = os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(folder, "video.txt")
	watchWrite(t, child, "new descendant")
	updates.wait(t, "new subtree file", func(_ WatchUpdate, events map[int64]ChangeEvent) bool {
		for _, event := range events {
			if event.Path == child && event.Kind == Added {
				return true
			}
		}
		return false
	})
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	updates.wait(t, "real delete", func(_ WatchUpdate, events map[int64]ChangeEvent) bool {
		for _, event := range events {
			if event.Path == path && event.Kind == Deleted {
				return true
			}
		}
		return false
	})
	history, err := w.RecentEvents(s.EventLimit)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range history {
		if strings.Contains(event.Path, ".own-state") {
			t.Fatalf("self-generated event: %s", event.Path)
		}
	}
	if err = w.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestWatcherBoundedDirtyAndScope(t *testing.T) {
	s := watchSettings(t)
	s.DirtyDirectoryLimit = 2
	root := watchFixture(t)
	w, err := NewWatcher([]string{root}, watchFixture(t), s, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	affected := filepath.Join(root, "affected")
	w.receive(fsevents.Event{Path: affected, Flags: fsevents.MustScanSubDirs})
	w.dirtyMu.Lock()
	parentRecursive, parentQueued := w.dirty[root]
	childRecursive, childQueued := w.dirty[affected]
	if !parentQueued || parentRecursive || !childQueued || !childRecursive || len(w.dirty) != 2 {
		t.Errorf("coalesced event broadened outside its subtree: %v", w.dirty)
	}
	if w.dirtyTimer != nil {
		w.dirtyTimer.Stop()
		w.dirtyTimer = nil
	}
	w.dirty = make(map[string]bool)
	w.scheduled = false
	w.dirtyMu.Unlock()
	for _, name := range []string{"a", "b", "c", "d"} {
		w.receive(fsevents.Event{Path: filepath.Join(root, name, "file.txt"), Flags: fsevents.ItemModified | fsevents.ItemIsFile})
	}
	w.dirtyMu.Lock()
	count, expanded := len(w.dirty), w.expanded
	w.dirtyMu.Unlock()
	if count > s.DirtyDirectoryLimit || !expanded {
		t.Fatalf("dirty queue not bounded: %d %v", count, expanded)
	}
	base, err := ReadRecord(root)
	if err != nil {
		t.Fatal(err)
	}
	foreign := base
	foreign.Path = filepath.Join(root, "foreign")
	foreign.Device++
	if w.canDescend(foreign) {
		t.Fatal("cross-device directory traversed without explicit root")
	}
	link := base
	link.IsSymlink = true
	if w.canDescend(link) {
		t.Fatal("followed symbolic link")
	}
}
