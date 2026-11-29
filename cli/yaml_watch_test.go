//go:build darwin && cgo

package cli

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChangedDirectoryPrecedesBaselineWithBoundedFairness(t *testing.T) {
	settings := watchSettings(t)
	store, err := openIndex(watchFixture(t), settings)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	ctx := context.Background()
	if err = store.transaction(ctx, func(tx *indexTx) error {
		for index := 0; index < 100; index++ {
			if err := store.enqueue(tx, scanTask{Path: fmt.Sprintf("/baseline/%d", index)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for index := 0; index < settings.ScanBatchDirectories+1; index++ {
		if err = store.enqueueDirty(ctx, map[string]bool{fmt.Sprintf("/changes/%d", index): false}); err != nil {
			t.Fatal(err)
		}
	}
	for index := 0; index < settings.ScanBatchDirectories; index++ {
		task, ok, err := store.nextTask(ctx)
		if err != nil || !ok || !task.Urgent || !strings.HasPrefix(task.Path, "/changes/") {
			t.Fatalf("notification waited behind baseline: %+v %v", task, err)
		}
	}
	task, ok, err := store.nextTask(ctx)
	if err != nil || !ok || task.Urgent || !strings.HasPrefix(task.Path, "/baseline/") {
		t.Fatalf("continuous changes starved baseline: %+v %v", task, err)
	}
}

func TestWarmupDoesNotPromoteWholeBaselineSubtree(t *testing.T) {
	settings := watchSettings(t)
	root := watchFixture(t)
	child := filepath.Join(root, "child")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	store := watchIndex(t, root, settings)
	watchDrain(t, store)
	ctx := context.Background()
	if err := store.transaction(ctx, func(tx *indexTx) error {
		if err := store.enqueue(tx, scanTask{Path: root, Recursive: true}); err != nil {
			return err
		}
		return store.enqueue(tx, scanTask{Path: root, Priority: scanWarmPriority})
	}); err != nil {
		t.Fatal(err)
	}
	task, found, err := store.nextTask(ctx)
	if err != nil || !found || task.Priority != scanWarmPriority || !task.Recursive || task.ChangeRecursive {
		t.Fatalf("warm fixture: %+v %v", task, err)
	}
	reading := ReadDirectory(ctx, root, settings.ReadBufferBytes)
	if err = store.reconcile(ctx, task, reading.Records, true, func(FileRecord) bool { return true }, func(record FileRecord) FileRecord { return CaptureText(record, settings) }); err != nil {
		t.Fatal(err)
	}
	childTask, found, err := store.nextTask(ctx)
	if err != nil || !found || childTask.Path != child || childTask.Urgent {
		t.Fatalf("warmup promoted all baseline descendants: %+v %v", childTask, err)
	}
	if err = store.transaction(ctx, func(tx *indexTx) error {
		if err := store.enqueue(tx, scanTask{Path: root, Priority: scanWarmPriority}); err != nil {
			return err
		}
		return store.enqueue(tx, scanTask{Path: child})
	}); err != nil {
		t.Fatal(err)
	}
	if err = store.enqueueDirty(ctx, map[string]bool{child: false}); err != nil {
		t.Fatal(err)
	}
	change, found, err := store.nextTask(ctx)
	if err != nil || !found || change.Path != child || change.Priority != scanChangePriority {
		t.Fatalf("change did not overtake warmup: %+v %v", change, err)
	}
}

func TestPendingQueueMigratesOldDatabaseAndKeepsBlockedReads(t *testing.T) {
	settings := watchSettings(t)
	directory := watchFixture(t)
	db, err := sql.Open("sqlite3", filepath.Join(directory, "Watch.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE pending(id INTEGER PRIMARY KEY AUTOINCREMENT,path TEXT UNIQUE NOT NULL,recursive INTEGER NOT NULL,announce INTEGER NOT NULL); INSERT INTO pending(path,recursive,announce) VALUES('/old',0,0)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	store, err := openIndex(directory, settings)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	ctx := context.Background()
	if err = store.enqueueDirty(ctx, map[string]bool{"/old": true}); err != nil {
		t.Fatal(err)
	}
	task, ok, err := store.nextTask(ctx)
	if err != nil || !ok || !task.Urgent || !task.Recursive {
		t.Fatalf("old queue not migrated: %+v %v", task, err)
	}
	automatic, err := store.scheduleTextRetry(ctx, task, false)
	if err != nil || automatic || store.pending != 1 {
		t.Fatalf("blocked read lost: %v %v", automatic, err)
	}
	if _, found, err := store.nextTask(ctx); err != nil || found {
		t.Fatalf("blocked read ran in tight loop: %v %v", found, err)
	}
	if delay, err := store.nextDelay(ctx); err != nil || delay >= 0 {
		t.Fatalf("blocked task should wait for new input: %v %v", delay, err)
	}
	if err = store.enqueueDirty(ctx, map[string]bool{task.Path: false}); err != nil {
		t.Fatal(err)
	}
	resumed, found, err := store.nextTask(ctx)
	if err != nil || !found || resumed.Attempt != 0 || resumed.ReadyAt != 0 {
		t.Fatalf("new notification did not resume blocked read: %+v %v", resumed, err)
	}
	resumed.Attempt = settings.TextRetryLimit
	if automatic, err = store.scheduleTextRetry(ctx, resumed, true); err != nil || automatic {
		t.Fatalf("retry limit did not block further automatic reads: %v %v", automatic, err)
	}
}

func TestTransientTextReadPreservesLastGoodContentAndRetries(t *testing.T) {
	settings := watchSettings(t)
	settings.TextRetryIntervalSeconds = .01
	root := watchFixture(t)
	path := filepath.Join(root, "config.yml")
	watchWrite(t, path, "count: 100\n")
	store := watchIndex(t, root, settings)
	watchDrain(t, store)
	before, err := ReadRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	watchWrite(t, path, "count: 200\n")
	reading := ReadDirectory(context.Background(), root, settings.ReadBufferBytes)
	task := scanTask{Path: root, Urgent: true}
	pending, err := store.reconcileWithPending(context.Background(), task, reading.Records, true, func(FileRecord) bool { return false }, func(record FileRecord) FileRecord {
		record.Text = nil
		record.TextPending, record.TextRetryable = true, true
		record.TextNote = "读取期间文件变化，未保留不稳定文本"
		return record
	})
	if err != nil || pending.Count != 1 {
		t.Fatalf("transient failure missing: %+v %v", pending, err)
	}
	if err = store.transaction(context.Background(), func(tx *indexTx) error {
		record, err := store.record(tx, path)
		if err == nil && (record.Text == nil || *record.Text != "count: 100\n" || !record.MetadataEqual(before) || !record.TextPending) {
			t.Fatalf("unstable read destroyed last good source: %+v", record)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	events, err := store.recentEvents(context.Background(), settings.EventLimit, 0)
	if err != nil || len(events) != 0 {
		t.Fatalf("failed read claimed completed modification: %+v %v", events, err)
	}
	if automatic, err := store.scheduleTextRetry(context.Background(), task, true); err != nil || !automatic {
		t.Fatalf("retry not scheduled: %v %v", automatic, err)
	}
	if _, found, err := store.nextTask(context.Background()); err != nil || found {
		t.Fatalf("retry ignored deadline: %v %v", found, err)
	}
	time.Sleep(20 * time.Millisecond)
	retry, found, err := store.nextTask(context.Background())
	if err != nil || !found || retry.Attempt != 1 {
		t.Fatalf("retry not runnable: %+v %v", retry, err)
	}
	pending, err = store.reconcileWithPending(context.Background(), retry, reading.Records, true, func(FileRecord) bool { return false }, func(record FileRecord) FileRecord { return CaptureText(record, settings) })
	if err != nil || pending.Count != 0 {
		t.Fatalf("settled capture not completed: %+v %v", pending, err)
	}
	events, err = store.recentEvents(context.Background(), settings.EventLimit, 0)
	if err != nil || len(events) != 1 || events[0].Before.Text == nil || events[0].After.Text == nil || *events[0].Before.Text != "count: 100\n" || *events[0].After.Text != "count: 200\n" || events[0].Before.TextPending {
		t.Fatalf("retry lost real comparison: %+v %v", events, err)
	}
}

func TestInitialTransientTextReadCanSettleWithoutMetadataChange(t *testing.T) {
	settings := watchSettings(t)
	root := watchFixture(t)
	path := filepath.Join(root, "config.yaml")
	watchWrite(t, path, "enabled: true\n")
	store := watchIndex(t, root, settings)
	_, _, err := store.nextTask(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	reading := ReadDirectory(context.Background(), root, settings.ReadBufferBytes)
	pending, err := store.reconcileWithPending(context.Background(), scanTask{Path: root}, reading.Records, true, func(FileRecord) bool { return false }, func(record FileRecord) FileRecord {
		record.TextPending, record.TextRetryable = true, true
		record.TextNote = "文件未能完整读取"
		return record
	})
	if err != nil || pending.Count != 1 {
		t.Fatalf("initial transient failure missing: %+v %v", pending, err)
	}
	pending, err = store.reconcileWithPending(context.Background(), scanTask{Path: root, Urgent: true, Attempt: 1}, reading.Records, true, func(FileRecord) bool { return false }, func(record FileRecord) FileRecord { return CaptureText(record, settings) })
	if err != nil || pending.Count != 0 {
		t.Fatalf("unchanged metadata prevented retry: %+v %v", pending, err)
	}
	if err = store.transaction(context.Background(), func(tx *indexTx) error {
		record, err := store.record(tx, path)
		if err == nil && (record.Text == nil || record.TextPending) {
			t.Fatal("no baseline after successful retry")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	events, err := store.recentEvents(context.Background(), settings.EventLimit, 0)
	if err != nil || len(events) != 0 {
		t.Fatalf("initial capture invented a change: %+v %v", events, err)
	}
}

func TestYAMLRealFSEventsNestedSameSizeAndAtomicSave(t *testing.T) {
	for _, large := range []bool{false, true} {
		t.Run(fmt.Sprint("large=", large), func(t *testing.T) {
			settings := watchSettings(t)
			settings.TextByteLimit = 4 << 20
			root := watchFixture(t)
			folder := filepath.Join(root, ".github", "workflows")
			if err := os.MkdirAll(folder, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(folder, "build.yml")
			tail := "enabled: true\n"
			if large {
				tail = strings.Repeat("symbol: "+strings.Repeat("x", 270)+"\n", 9000)
			}
			watchWrite(t, path, "count: 100\n"+tail)
			updates := &watchUpdates{events: make(map[int64]ChangeEvent)}
			watcher, err := NewWatcher([]string{root}, watchFixture(t), settings, updates.receive)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			defer watcher.Stop()
			if err = watcher.Start(ctx); err != nil {
				t.Fatal(err)
			}
			updates.wait(t, "YAML baseline", func(update WatchUpdate, _ map[int64]ChangeEvent) bool { return update.Status.BaselineReady })
			watchWrite(t, path, "count: 200\n"+tail)
			updates.wait(t, "same-size YAML change", func(_ WatchUpdate, events map[int64]ChangeEvent) bool {
				for _, event := range events {
					if event.Path == path && event.Before != nil && event.After != nil && event.Before.Text != nil && event.After.Text != nil && strings.HasPrefix(*event.Before.Text, "count: 100\n") && strings.HasPrefix(*event.After.Text, "count: 200\n") && event.Delta() == 0 {
						return true
					}
				}
				return false
			})
			temporary := path + ".saving"
			watchWrite(t, temporary, "count: 300\n"+tail)
			if err = os.Rename(temporary, path); err != nil {
				t.Fatal(err)
			}
			updates.wait(t, "atomic editor YAML save", func(_ WatchUpdate, events map[int64]ChangeEvent) bool {
				for _, event := range events {
					if event.Path == path && event.Before != nil && event.After != nil && event.Before.Text != nil && event.After.Text != nil && strings.HasPrefix(*event.Before.Text, "count: 200\n") && strings.HasPrefix(*event.After.Text, "count: 300\n") {
						return true
					}
				}
				return false
			})
		})
	}
}

func TestYAMLSizeLimitAndMissingPreviousContentAreExplicit(t *testing.T) {
	settings := watchSettings(t)
	settings.TextByteLimit = 64 << 10
	root := watchFixture(t)
	path := filepath.Join(root, "large.yml")
	watchWrite(t, path, strings.Repeat("x", settings.TextByteLimit+1))
	record, err := ReadRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	captured := CaptureText(record, settings)
	if captured.Text != nil || captured.TextPending || !strings.Contains(captured.TextNote, "64.0 KiB") || !strings.Contains(captured.TextNote, "超过") {
		t.Fatalf("limit is hidden: %+v", captured)
	}
	store := watchIndex(t, root, settings)
	watchDrain(t, store)
	watchWrite(t, path, "count: 100\n")
	watchEnqueue(t, store, root)
	watchDrain(t, store)
	events, err := store.recentEvents(context.Background(), settings.EventLimit, 0)
	if err != nil || len(events) != 1 || events[0].After.Text == nil || !strings.Contains(events[0].Note, "无法还原修改前内容") {
		t.Fatalf("missing old content not explained: %+v %v", events, err)
	}
}

func TestYAMLReaddedScopeAndRapidWritesKeepFinalContent(t *testing.T) {
	settings := watchSettings(t)
	root := watchFixture(t)
	path := filepath.Join(root, "workflow.yaml")
	watchWrite(t, path, "count: 100\n")
	updates := &watchUpdates{events: make(map[int64]ChangeEvent)}
	ctx, cancel := context.WithCancel(context.Background())
	session := NewWatchSession(ctx, Options{DataDirectory: watchFixture(t)}, settings, updates.receive)
	defer func() {
		cancel()
		if err := session.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := session.ApplyRoots(ctx, []string{root}); err != nil {
		t.Fatal(err)
	}
	updates.wait(t, "YAML session baseline", func(update WatchUpdate, _ map[int64]ChangeEvent) bool { return update.Status.BaselineReady })
	watchWrite(t, path, "count: 200\n")
	hasContent := func(old, current string) func(WatchUpdate, map[int64]ChangeEvent) bool {
		return func(_ WatchUpdate, events map[int64]ChangeEvent) bool {
			for _, event := range events {
				if event.Path == path && event.Before != nil && event.After != nil && event.Before.Text != nil && event.After.Text != nil && *event.Before.Text == old && *event.After.Text == current {
					return true
				}
			}
			return false
		}
	}
	updates.wait(t, "YAML initial modification", hasContent("count: 100\n", "count: 200\n"))
	if _, err := session.ApplyRoots(ctx, nil); err != nil {
		t.Fatal(err)
	}
	watchWrite(t, path, "count: 300\n")
	if _, err := session.ApplyRoots(ctx, []string{root}); err != nil {
		t.Fatal(err)
	}
	updates.wait(t, "YAML readded scope comparison", hasContent("count: 200\n", "count: 300\n"))
	for index := 0; index < 20; index++ {
		watchWrite(t, path, fmt.Sprintf("count: %03d\n", 400+index))
		time.Sleep(time.Millisecond)
	}
	watchWrite(t, path, "count: 999\n")
	updates.wait(t, "YAML final rapid-write content", func(_ WatchUpdate, events map[int64]ChangeEvent) bool {
		for _, event := range events {
			if event.Path == path && event.After != nil && event.After.Text != nil && *event.After.Text == "count: 999\n" {
				return true
			}
		}
		return false
	})
}

func TestTextCaptureSelectionCoversCommonTypesAndUppercaseYAML(t *testing.T) {
	settings := watchSettings(t)
	root := watchFixture(t)
	for _, extension := range []string{"txt", "json", "py", "go", "yml", "yaml", "YML"} {
		path := filepath.Join(root, "sample."+extension)
		watchWrite(t, path, "count: 100\n")
		record, err := ReadRecord(path)
		if err != nil {
			t.Fatal(err)
		}
		if result := CaptureText(record, settings); result.Text == nil || result.TextPending {
			t.Fatalf("configured text type not captured: %s: %s", extension, result.TextNote)
		}
	}
}

func TestTextPolicyUpgradeWarmsRecentLargeYAMLBeforeItsNextEdit(t *testing.T) {
	settings := watchSettings(t)
	settings.TextByteLimit = 64 << 10
	root := watchFixture(t)
	path := filepath.Join(root, "recent.yml")
	tail := strings.Repeat("symbol: "+strings.Repeat("x", 270)+"\n", 9000)
	watchWrite(t, path, "count: 100\n"+tail)
	directory := watchFixture(t)
	store, err := openIndex(directory, settings)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.beginSession(context.Background(), []string{root}); err != nil {
		t.Fatal(err)
	}
	watchDrain(t, store)
	watchWrite(t, path, "count: 200\n"+tail)
	watchEnqueue(t, store, root)
	watchDrain(t, store)
	oldEvents, err := store.recentEvents(context.Background(), settings.EventLimit, 0)
	if err != nil || len(oldEvents) != 1 || oldEvents[0].After.Text != nil {
		t.Fatalf("legacy fixture did not omit content: %+v %v", oldEvents, err)
	}
	if err = store.close(); err != nil {
		t.Fatal(err)
	}
	settings.TextByteLimit = 4 << 20
	reopened, err := openIndex(directory, settings)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.close()
	if err = reopened.beginSession(context.Background(), []string{root}); err != nil {
		t.Fatal(err)
	}
	if !reopened.captureTargets[path] {
		t.Fatal("recent eligible large text not scheduled for upgrade capture")
	}
	watchDrain(t, reopened)
	if err = reopened.transaction(context.Background(), func(tx *indexTx) error {
		record, err := reopened.record(tx, path)
		if err == nil && (record.Text == nil || !strings.HasPrefix(*record.Text, "count: 200\n")) {
			t.Fatal("upgrade did not establish current content before next edit")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	afterWarmup, err := reopened.recentEvents(context.Background(), settings.EventLimit, 0)
	if err != nil || len(afterWarmup) != len(oldEvents) {
		t.Fatalf("warming a snapshot fabricated a modification: %+v %v", afterWarmup, err)
	}
	watchWrite(t, path, "count: 300\n"+tail)
	watchEnqueue(t, reopened, root)
	watchDrain(t, reopened)
	events, err := reopened.recentEvents(context.Background(), settings.EventLimit, oldEvents[0].ID)
	if err != nil || len(events) != 1 || events[0].Before.Text == nil || events[0].After.Text == nil || !strings.HasPrefix(*events[0].Before.Text, "count: 200\n") || !strings.HasPrefix(*events[0].After.Text, "count: 300\n") {
		t.Fatalf("first edit after upgrade has no real old content: %+v %v", events, err)
	}
}

func TestReplacedDirectoryRechecksItsExistingYAMLChildren(t *testing.T) {
	settings := watchSettings(t)
	root := watchFixture(t)
	folder := filepath.Join(root, "bundle")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, "config.yml")
	watchWrite(t, path, "count: 100\n")
	store := watchIndex(t, root, settings)
	watchDrain(t, store)
	replacement := watchFixture(t)
	watchWrite(t, filepath.Join(replacement, "config.yml"), "count: 200\n")
	if err := os.Rename(folder, filepath.Join(watchFixture(t), "old-bundle")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, folder); err != nil {
		t.Fatal(err)
	}
	watchEnqueue(t, store, root)
	watchDrain(t, store)
	events, err := store.recentEvents(context.Background(), settings.EventLimit, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Path == path && event.Before != nil && event.After != nil && event.Before.Text != nil && event.After.Text != nil && *event.Before.Text == "count: 100\n" && *event.After.Text == "count: 200\n" {
			return
		}
	}
	t.Fatal("replaced directory was treated as unchanged and skipped its text children")
}

func TestTextPolicyUpgradeFillsLegacyBaselineWithoutAnyEvents(t *testing.T) {
	settings := watchSettings(t)
	settings.TextByteLimit = 64 << 10
	root := watchFixture(t)
	path := filepath.Join(root, "legacy.yml")
	tail := strings.Repeat("symbol: "+strings.Repeat("x", 270)+"\n", 9000)
	watchWrite(t, path, "count: 100\n"+tail)
	directory := watchFixture(t)
	store, err := openIndex(directory, settings)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.beginSession(context.Background(), []string{root}); err != nil {
		t.Fatal(err)
	}
	watchDrain(t, store)
	if store.textCount != 0 || store.eventCount != 0 {
		t.Fatalf("legacy fixture unexpectedly retained content/history: %d %d", store.textCount, store.eventCount)
	}
	if err = store.transaction(context.Background(), func(tx *indexTx) error {
		record, err := store.record(tx, path)
		if err != nil {
			return err
		}
		record.TextNote = "未保存文本：类型、大小或快照预算限制"
		return store.put(tx, *record)
	}); err != nil {
		t.Fatal(err)
	}
	if err = store.close(); err != nil {
		t.Fatal(err)
	}
	settings.TextByteLimit = 4 << 20
	reopened, err := openIndex(directory, settings)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.close()
	if err = reopened.beginSession(context.Background(), []string{root}); err != nil {
		t.Fatal(err)
	}
	if len(reopened.captureTargets) != 0 {
		t.Fatal("fixture must not use recent-event warmup")
	}
	watchDrain(t, reopened)
	if reopened.textCount != 1 || reopened.eventCount != 0 {
		t.Fatalf("upgrade fill missing or invented a change: texts=%d events=%d", reopened.textCount, reopened.eventCount)
	}
	watchWrite(t, path, "count: 200\n"+tail)
	watchEnqueue(t, reopened, root)
	watchDrain(t, reopened)
	events, err := reopened.recentEvents(context.Background(), settings.EventLimit, 0)
	if err != nil || len(events) != 1 || events[0].Before.Text == nil || events[0].After.Text == nil || !strings.HasPrefix(*events[0].Before.Text, "count: 100\n") || !strings.HasPrefix(*events[0].After.Text, "count: 200\n") {
		t.Fatalf("first edit after zero-history upgrade has no comparison: %+v %v", events, err)
	}
}

func TestMissingBaselineFillBoundsInvalidReadAttemptsAndKeepsExistingSnapshots(t *testing.T) {
	settings := watchSettings(t)
	settings.TextByteLimit = 64 << 10
	settings.TextSnapshotLimit = 10
	settings.TextSnapshotByteLimit = 256 << 10
	root := watchFixture(t)
	for index := 0; index < 3; index++ {
		watchWrite(t, filepath.Join(root, fmt.Sprintf("%d.yml", index)), strings.Repeat("\xff", 100<<10))
	}
	store := watchIndex(t, root, settings)
	watchDrain(t, store)
	store.settings.TextByteLimit = 128 << 10
	if err := store.beginSession(context.Background(), []string{root}); err != nil {
		t.Fatal(err)
	}
	watchDrain(t, store)
	if store.textCount != 0 || store.missingFillCount != 2 || store.missingFillBytes != 200<<10 {
		t.Fatalf("invalid content bypassed fill budget: saved=%d attempts=%d bytes=%d", store.textCount, store.missingFillCount, store.missingFillBytes)
	}

	settings = watchSettings(t)
	settings.TextByteLimit = 64 << 10
	settings.TextSnapshotLimit = 1
	root = watchFixture(t)
	watchWrite(t, filepath.Join(root, "kept.txt"), "existing baseline\n")
	watchWrite(t, filepath.Join(root, "large.yml"), strings.Repeat("x", 100<<10))
	full := watchIndex(t, root, settings)
	watchDrain(t, full)
	full.settings.TextByteLimit = 4 << 20
	if err := full.beginSession(context.Background(), []string{root}); err != nil {
		t.Fatal(err)
	}
	watchDrain(t, full)
	if full.textCount != 1 || full.missingFillCount != 0 {
		t.Fatal("passive fill evicted an existing active baseline")
	}
	if err := full.transaction(context.Background(), func(tx *indexTx) error {
		record, err := full.record(tx, filepath.Join(root, "kept.txt"))
		if err == nil && record.Text == nil {
			t.Fatal("existing baseline was removed to passively fill a different file")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
