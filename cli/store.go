package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// scanTask is a disk-backed frontier, not an in-memory copy of the file tree.
type scanTask struct {
	Path                string
	Recursive, Announce bool
	Urgent              bool
	Priority            int
	ChangeRecursive     bool
	Attempt             int
	ReadyAt             int64
}

const blockedScanTime = int64(1<<63 - 1)

const (
	scanBaselinePriority = iota
	scanWarmPriority
	scanChangePriority
)

type pendingTextCapture struct {
	Count      int
	Retryable  bool
	Path, Note string
}

func (p *pendingTextCapture) add(record FileRecord) {
	p.Count++
	p.Retryable = p.Retryable || record.TextRetryable
	p.Path, p.Note = record.Path, record.TextNote
}

// indexStore has one writer, owned by the watch worker. History uses a separate
// read-only connection so opening the detail list cannot wait on a whole scan.
type indexStore struct {
	db, reader                                                     *sql.DB
	settings                                                       Settings
	entries, pending, textCount, textBytes, eventCount, eventBytes int64
	generation                                                     int64
	urgentStreak                                                   int
	captureTargets                                                 map[string]bool
	missingFillCount                                               int
	missingFillBytes                                               int64
}

type indexTx struct {
	tx         *sql.Tx
	statements map[string]*sql.Stmt
}

func openIndex(directory string, settings Settings) (*indexStore, error) {
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(directory, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(directory, "Watch.sqlite3")
	u := url.URL{Scheme: "file", Path: path}
	parameters := url.Values{"_journal_mode": {"WAL"}, "_synchronous": {"NORMAL"},
		"_busy_timeout": {fmt.Sprint(seconds(settings.SystemIntervalSeconds).Milliseconds())}}
	db, err := sql.Open("sqlite3", u.String()+"?"+parameters.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &indexStore{db: db, settings: settings}
	fail := func(err error) (*indexStore, error) { db.Close(); return nil, err }
	_, err = db.Exec(`
	 CREATE TABLE IF NOT EXISTS entries(path TEXT PRIMARY KEY,parent TEXT NOT NULL,is_dir INTEGER NOT NULL,
	   payload BLOB NOT NULL,generation INTEGER NOT NULL);
	 CREATE INDEX IF NOT EXISTS entries_parent ON entries(parent);
	 CREATE TABLE IF NOT EXISTS directories(path TEXT PRIMARY KEY,complete INTEGER NOT NULL);
	 CREATE TABLE IF NOT EXISTS pending(id INTEGER PRIMARY KEY AUTOINCREMENT,path TEXT UNIQUE NOT NULL,
	   recursive INTEGER NOT NULL,announce INTEGER NOT NULL,priority INTEGER NOT NULL DEFAULT 0,
	   attempt INTEGER NOT NULL DEFAULT 0,ready_at INTEGER NOT NULL DEFAULT 0,changes_recursive INTEGER NOT NULL DEFAULT 0);
	 CREATE TABLE IF NOT EXISTS texts(path TEXT PRIMARY KEY,body BLOB NOT NULL,bytes INTEGER NOT NULL,touched INTEGER NOT NULL);
	 CREATE INDEX IF NOT EXISTS texts_oldest ON texts(touched);
	 CREATE TABLE IF NOT EXISTS events(id INTEGER PRIMARY KEY AUTOINCREMENT,path TEXT NOT NULL,payload BLOB NOT NULL,bytes INTEGER NOT NULL);
	 CREATE TABLE IF NOT EXISTS session(key TEXT PRIMARY KEY,value TEXT NOT NULL);`)
	if err != nil {
		return fail(err)
	}
	if err = s.migratePending(); err != nil {
		return fail(err)
	}
	if err = os.Chmod(path, 0600); err != nil {
		return fail(err)
	}
	if err = db.QueryRow("SELECT COALESCE(MAX(generation),0) FROM entries").Scan(&s.generation); err != nil {
		return fail(err)
	}
	if err = s.refreshCounts(); err != nil {
		return fail(err)
	}
	if err = s.transaction(context.Background(), func(t *indexTx) error { return s.trim(t) }); err != nil {
		return fail(err)
	}
	parameters = url.Values{"mode": {"ro"}, "_busy_timeout": {fmt.Sprint(seconds(settings.SystemIntervalSeconds).Milliseconds())}}
	s.reader, err = sql.Open("sqlite3", u.String()+"?"+parameters.Encode())
	if err != nil {
		return fail(err)
	}
	s.reader.SetMaxOpenConns(1)
	return s, nil
}

func (s *indexStore) migratePending() error {
	for _, column := range []string{"priority", "attempt", "ready_at", "changes_recursive"} {
		var exists bool
		if err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('pending') WHERE name=?)", column).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			if _, err := s.db.Exec("ALTER TABLE pending ADD COLUMN " + column + " INTEGER NOT NULL DEFAULT 0"); err != nil {
				return err
			}
		}
	}
	_, err := s.db.Exec("CREATE INDEX IF NOT EXISTS pending_priority ON pending(priority DESC,id); CREATE INDEX IF NOT EXISTS pending_due ON pending(ready_at)")
	return err
}

func (s *indexStore) close() error {
	a := s.reader.Close()
	b := s.db.Close()
	if a != nil {
		return a
	}
	return b
}

func (s *indexStore) beginSession(ctx context.Context, roots []string) error {
	s.missingFillCount, s.missingFillBytes = 0, 0
	err := s.transaction(ctx, func(t *indexTx) error {
		if _, err := t.exec("DELETE FROM pending"); err != nil {
			return err
		}
		s.pending = 0
		conditions, args := make([]string, 0, len(roots)), make([]any, 0, len(roots)*3)
		for _, root := range roots {
			prefix := subtreePrefix(root)
			conditions = append(conditions, "(path=? OR (path>=? AND path<?))")
			args = append(args, root, prefix, prefix+string('\U0010ffff'))
		}
		for _, table := range []string{"entries", "directories"} {
			if _, err := t.exec("DELETE FROM "+table+" WHERE NOT ("+strings.Join(conditions, " OR ")+")", args...); err != nil {
				return err
			}
		}
		if _, err := t.exec("DELETE FROM texts WHERE path NOT IN (SELECT path FROM entries)"); err != nil {
			return err
		}
		if _, err := t.exec("INSERT OR REPLACE INTO session VALUES('needs_reconcile','1')"); err != nil {
			return err
		}
		for _, root := range roots {
			if err := s.enqueue(t, scanTask{Path: root, Recursive: true}); err != nil {
				return err
			}
		}
		return s.seedRecentTextBaselines(t)
	})
	if err != nil {
		return err
	}
	return s.refreshCounts()
}

// The bounded recent-history window identifies hot files whose old policy did
// not retain content. Warm only eligible missing snapshots, with a total body
// budget, before the full metadata baseline; never reread every indexed text.
func (s *indexStore) seedRecentTextBaselines(t *indexTx) error {
	rows, err := t.tx.Query(`SELECT e.path,e.payload FROM entries e JOIN
	 (SELECT path,MAX(id) AS newest FROM events GROUP BY path ORDER BY newest DESC LIMIT ?) hot ON hot.path=e.path
	 LEFT JOIN texts saved ON saved.path=e.path WHERE saved.path IS NULL AND e.is_dir=0 ORDER BY hot.newest DESC`, s.settings.EventLimit)
	if err != nil {
		return err
	}
	var records []FileRecord
	var bytes int64
	for rows.Next() {
		var path string
		var payload []byte
		if err = rows.Scan(&path, &payload); err != nil {
			rows.Close()
			return err
		}
		var record FileRecord
		if err = json.Unmarshal(payload, &record); err != nil {
			rows.Close()
			return err
		}
		record.Path = path
		if textCaptureReason(record, s.settings) != "" || bytes+record.Bytes > int64(s.settings.TextSnapshotByteLimit) {
			continue
		}
		records = append(records, record)
		bytes += record.Bytes
		if len(records) >= s.settings.TextSnapshotLimit {
			break
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	s.captureTargets = make(map[string]bool, len(records))
	for index := len(records) - 1; index >= 0; index-- {
		record := records[index]
		s.captureTargets[record.Path] = true
		if err = s.enqueue(t, scanTask{Path: filepath.Dir(record.Path), Priority: scanWarmPriority}); err != nil {
			return err
		}
	}
	return nil
}

func (s *indexStore) enqueue(t *indexTx, task scanTask) error {
	priority := task.Priority
	if priority == scanBaselinePriority && task.Urgent {
		priority = scanChangePriority
	}
	var exists bool
	if err := t.row("SELECT EXISTS(SELECT 1 FROM pending WHERE path=?)", task.Path).Scan(&exists); err != nil {
		return err
	}
	_, err := t.exec(`INSERT INTO pending(path,recursive,announce,priority,attempt,ready_at,changes_recursive) VALUES(?,?,?,?,?,?,?)
	 ON CONFLICT(path) DO UPDATE SET recursive=MAX(recursive,excluded.recursive),announce=MAX(announce,excluded.announce),
	 priority=MAX(priority,excluded.priority),attempt=CASE WHEN excluded.priority>0 THEN 0 ELSE attempt END,
	 ready_at=CASE WHEN excluded.priority>0 THEN 0 ELSE ready_at END,changes_recursive=MAX(changes_recursive,excluded.changes_recursive)`, task.Path, task.Recursive, task.Announce, priority, task.Attempt, task.ReadyAt, task.ChangeRecursive)
	if err == nil && !exists {
		s.pending++
	}
	return err
}

func (s *indexStore) enqueueDirty(ctx context.Context, paths map[string]bool) error {
	return s.transaction(ctx, func(t *indexTx) error {
		for path, recursive := range paths {
			if err := s.enqueue(t, scanTask{Path: path, Recursive: recursive, Urgent: true, ChangeRecursive: recursive}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *indexStore) nextTask(ctx context.Context) (scanTask, bool, error) {
	var task scanTask
	query := "SELECT path,recursive,announce,priority,attempt,ready_at,changes_recursive FROM pending WHERE ready_at<=? ORDER BY priority DESC,id LIMIT 1"
	read := func(query string) error {
		return s.db.QueryRowContext(ctx, query, time.Now().UnixNano()).Scan(&task.Path, &task.Recursive, &task.Announce, &task.Priority, &task.Attempt, &task.ReadyAt, &task.ChangeRecursive)
	}
	var err error
	// Changes take priority, while a bounded streak leaves room for the initial
	// baseline even if notifications keep arriving throughout a large scan.
	if s.urgentStreak >= s.settings.ScanBatchDirectories {
		err = read("SELECT path,recursive,announce,priority,attempt,ready_at,changes_recursive FROM pending WHERE priority=0 AND ready_at<=? ORDER BY id LIMIT 1")
		s.urgentStreak = 0
		if err == sql.ErrNoRows {
			err = read(query)
		}
	} else {
		err = read(query)
	}
	if err == sql.ErrNoRows {
		return task, false, nil
	}
	if err != nil {
		return task, false, err
	}
	task.Urgent = task.Priority != scanBaselinePriority
	_, err = s.db.ExecContext(ctx, "DELETE FROM pending WHERE path=?", task.Path)
	if err == nil {
		s.pending--
		if task.Urgent {
			s.urgentStreak++
		} else {
			s.urgentStreak = 0
		}
	}
	return task, err == nil, err
}

func (s *indexStore) scheduleTextRetry(ctx context.Context, task scanTask, retryable bool) (bool, error) {
	automatic := retryable && task.Attempt < s.settings.TextRetryLimit
	ready := blockedScanTime
	if automatic {
		ready = time.Now().Add(seconds(s.settings.TextRetryIntervalSeconds)).UnixNano()
	}
	err := s.transaction(ctx, func(t *indexTx) error {
		result, err := t.exec(`INSERT INTO pending(path,recursive,announce,priority,attempt,ready_at) VALUES(?,0,0,?,?,?) ON CONFLICT(path) DO NOTHING`, task.Path, scanChangePriority, task.Attempt+1, ready)
		if err == nil {
			if rows, _ := result.RowsAffected(); rows > 0 {
				s.pending++
			}
		}
		return err
	})
	return automatic, err
}

// A negative delay means only explicitly blocked reads remain. A new FSEvents
// notification promotes the affected task and resets its retry deadline.
func (s *indexStore) nextDelay(ctx context.Context) (time.Duration, error) {
	var due int64
	if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MIN(ready_at),0) FROM pending").Scan(&due); err != nil {
		return 0, err
	}
	if due == blockedScanTime {
		return -1, nil
	}
	return max(time.Duration(0), time.Until(time.Unix(0, due))), nil
}

// Complete listings alone prove absence. A partial read preserves all previously
// known, unobserved children. The first baseline seeds state without an add flood.
func (s *indexStore) reconcile(ctx context.Context, task scanTask, records []FileRecord, complete bool,
	descend func(FileRecord) bool, capture func(FileRecord) FileRecord) error {
	_, err := s.reconcileWithPending(ctx, task, records, complete, descend, capture)
	return err
}

func (s *indexStore) reconcileWithPending(ctx context.Context, task scanTask, records []FileRecord, complete bool,
	descend func(FileRecord) bool, capture func(FileRecord) FileRecord) (pendingTextCapture, error) {
	var pending pendingTextCapture
	var completedTargets []string
	err := s.transaction(ctx, func(t *indexTx) error {
		s.generation++
		var initialized bool
		if err := t.row("SELECT COALESCE(MAX(complete),0) FROM directories WHERE path=?", task.Path).Scan(&initialized); err != nil {
			return err
		}
		for _, observed := range records {
			if err := ctx.Err(); err != nil {
				return err
			}
			before, err := s.record(t, observed.Path)
			if err != nil {
				return err
			}
			changed := before != nil && !before.MetadataEqual(observed)
			added := before == nil && (initialized || task.Announce)
			if before != nil && before.IsDirectory && !observed.IsDirectory {
				if err := s.removeSubtree(ctx, t, observed.Path, false); err != nil {
					return err
				}
			}
			after := observed
			pendingBefore := before != nil && before.TextPending
			hotTarget := s.captureTargets[observed.Path]
			fillAllowed := s.missingFillCount < s.settings.TextSnapshotLimit && s.missingFillBytes+observed.Bytes <= int64(s.settings.TextSnapshotByteLimit)
			fillMissing := before != nil && before.Text == nil && (hotTarget || (fillAllowed && s.canCapture(observed, false)))
			if pendingBefore && !before.TextRetryable && task.Attempt > 0 {
				after.TextPending, after.TextRetryable, after.TextNote = true, before.TextRetryable, before.TextNote
				pending.add(*before)
				_, err = t.exec("UPDATE entries SET generation=? WHERE path=?", s.generation, observed.Path)
			} else if before != nil && !changed && !pendingBefore && !fillMissing {
				// Keep only a seen marker current; unchanged metadata/text isn't rewritten.
				_, err = t.exec("UPDATE entries SET generation=? WHERE path=?", s.generation, observed.Path)
			} else {
				if s.canCapture(observed, changed || added || pendingBefore || hotTarget) {
					if !changed && !added && !pendingBefore && !hotTarget && fillMissing {
						// Failed/invalid reads consume the same upgrade-fill budget.
						// Otherwise missing snapshots could reread the entire index.
						s.missingFillCount++
						s.missingFillBytes += observed.Bytes
					}
					after = capture(observed)
				} else {
					after.TextNote = textCaptureReason(observed, s.settings)
					if after.TextNote == "" {
						after.TextNote = fmt.Sprintf("未保存上次文本：内容副本预算已满（最多 %d 份／%s）；首次捕获后才能比较后续内容", s.settings.TextSnapshotLimit, FormatBytes(int64(s.settings.TextSnapshotByteLimit)))
					}
				}
				if after.TextPending {
					pending.add(after)
					if before != nil {
						preserved := *before
						preserved.Text = nil
						preserved.TextPending, preserved.TextRetryable, preserved.TextNote = after.TextPending, after.TextRetryable, after.TextNote
						payload, encodeErr := json.Marshal(preserved)
						if encodeErr != nil {
							return encodeErr
						}
						_, err = t.exec("UPDATE entries SET payload=?,generation=? WHERE path=?", payload, s.generation, observed.Path)
					} else {
						err = s.put(t, after)
					}
				} else {
					err = s.put(t, after)
				}
			}
			if err != nil {
				return err
			}
			if hotTarget && !after.TextPending {
				completedTargets = append(completedTargets, observed.Path)
			}
			if before == nil {
				s.entries++
			}
			if added || (changed && !after.TextPending && !(pendingBefore && !before.TextRetryable && task.Attempt > 0)) {
				kind := Modified
				if added {
					kind = Added
				}
				if err := s.appendEvent(t, kind, before, &after); err != nil {
					return err
				}
			}
			replacedDirectory := before != nil && observed.IsDirectory && (before.Device != observed.Device || before.Inode != observed.Inode)
			if observed.IsDirectory && !observed.IsSymlink && descend(observed) && (task.Recursive || before == nil || !before.IsDirectory || replacedDirectory) {
				announce := task.Announce || added || (changed && !before.IsDirectory)
				urgent := task.ChangeRecursive || added || replacedDirectory || (changed && !before.IsDirectory)
				if err := s.enqueue(t, scanTask{Path: observed.Path, Recursive: true, Announce: announce, Urgent: urgent, ChangeRecursive: urgent}); err != nil {
					return err
				}
			}
		}
		if complete {
			for {
				if err := ctx.Err(); err != nil {
					return err
				}
				var path string
				err := t.row("SELECT path FROM entries WHERE parent=? AND generation<>? LIMIT 1", task.Path, s.generation).Scan(&path)
				if err == sql.ErrNoRows {
					break
				}
				if err != nil {
					return err
				}
				if err := s.removeSubtree(ctx, t, path, true); err != nil {
					return err
				}
			}
		}
		_, err := t.exec("INSERT INTO directories VALUES(?,?) ON CONFLICT(path) DO UPDATE SET complete=MAX(complete,excluded.complete)", task.Path, complete)
		return err
	})
	if err != nil {
		return pendingTextCapture{}, err
	}
	for _, path := range completedTargets {
		delete(s.captureTargets, path)
	}
	return pending, nil
}

func (s *indexStore) record(t *indexTx, path string) (*FileRecord, error) {
	var payload []byte
	err := t.row("SELECT payload FROM entries WHERE path=?", path).Scan(&payload)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var record FileRecord
	if err = json.Unmarshal(payload, &record); err != nil {
		return nil, err
	}
	record.Path = path // SQLite retains filename bytes even if JSON cannot represent invalid UTF-8.
	var text []byte
	err = t.row("SELECT body FROM texts WHERE path=?", path).Scan(&text)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if err == nil {
		value := string(text)
		record.Text = &value
	} else if record.TextNote == "" {
		record.TextNote = "未保存文本基线，或已按快照预算清理"
	}
	return &record, nil
}

func (s *indexStore) canCapture(record FileRecord, active bool) bool {
	return textCaptureReason(record, s.settings) == "" && (active || (s.textCount < int64(s.settings.TextSnapshotLimit) && s.textBytes+record.Bytes <= int64(s.settings.TextSnapshotByteLimit)))
}

func (s *indexStore) put(t *indexTx, record FileRecord) error {
	metadata := record
	metadata.Text = nil
	payload, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	if _, err = t.exec("INSERT OR REPLACE INTO entries VALUES(?,?,?,?,?)", record.Path, filepath.Dir(record.Path), record.IsDirectory, payload, s.generation); err != nil {
		return err
	}
	var old int64
	if err = t.row("SELECT COALESCE(MAX(bytes),-1) FROM texts WHERE path=?", record.Path).Scan(&old); err != nil {
		return err
	}
	if record.Text != nil && len(*record.Text) <= s.settings.TextByteLimit {
		body := []byte(*record.Text)
		if _, err = t.exec("INSERT OR REPLACE INTO texts VALUES(?,?,?,?)", record.Path, body, len(body), time.Now().UnixNano()); err != nil {
			return err
		}
		if old < 0 {
			s.textCount++
			old = 0
		}
		s.textBytes += int64(len(body)) - old
		return s.trim(t)
	}
	if old >= 0 {
		return s.removeText(t, record.Path, old)
	}
	return nil
}

func (s *indexStore) appendEvent(t *indexTx, kind ChangeKind, before, after *FileRecord) error {
	path := ""
	if after != nil {
		path = after.Path
	} else {
		path = before.Path
	}
	event := ChangeEvent{ObservedAt: time.Now(), Kind: kind, Path: path, Before: before, After: after}
	if before != nil && before.Text != nil && before.TextPending {
		view := *before
		view.TextPending, view.TextRetryable, view.TextNote = false, false, ""
		event.Before = &view
	}
	if kind == Modified && before != nil && before.Text == nil && after != nil && after.Text != nil {
		event.Note = "此前未保留可用文本，本次已首次保存；无法还原修改前内容，后续变化才可比较。"
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if len(payload) > s.settings.EventByteLimit {
		if before != nil {
			copy := *before
			copy.Text = nil
			event.Before = &copy
		}
		if after != nil {
			copy := *after
			copy.Text = nil
			event.After = &copy
		}
		event.Note = "事件文本超过历史预算，仅保存文件信息。"
		payload, err = json.Marshal(event)
		if err != nil {
			return err
		}
	}
	if len(payload) > s.settings.EventByteLimit {
		return fmt.Errorf("单个事件的元数据超过历史字节上限")
	}
	if _, err = t.exec("INSERT INTO events(path,payload,bytes) VALUES(?,?,?)", path, payload, len(payload)); err != nil {
		return err
	}
	s.eventCount++
	s.eventBytes += int64(len(payload))
	return s.trim(t)
}

func (s *indexStore) removeSubtree(ctx context.Context, t *indexTx, path string, includeSelf bool) error {
	prefix := subtreePrefix(path)
	condition := "(path=? OR (path>=? AND path<?))"
	if !includeSelf {
		condition = "(path<>? AND path>=? AND path<?)"
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var removed string
		err := t.row("SELECT path FROM entries WHERE "+condition+" ORDER BY path DESC LIMIT 1", path, prefix, prefix+string('\U0010ffff')).Scan(&removed)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		before, err := s.record(t, removed)
		if err != nil {
			return err
		}
		if err = s.appendEvent(t, Deleted, before, nil); err != nil {
			return err
		}
		var bytes int64
		if err = t.row("SELECT COALESCE(MAX(bytes),-1) FROM texts WHERE path=?", removed).Scan(&bytes); err != nil {
			return err
		}
		if bytes >= 0 {
			if err = s.removeText(t, removed, bytes); err != nil {
				return err
			}
		}
		for _, table := range []string{"entries", "directories", "pending"} {
			result, err := t.exec("DELETE FROM "+table+" WHERE path=?", removed)
			if err != nil {
				return err
			}
			if table == "pending" {
				count, err := result.RowsAffected()
				if err != nil {
					return err
				}
				s.pending -= count
			}
		}
		s.entries--
	}
}

func (s *indexStore) trim(t *indexTx) error {
	for s.eventCount > int64(s.settings.EventLimit) || s.eventBytes > int64(s.settings.EventByteLimit) {
		var id, bytes int64
		if err := t.row("SELECT id,bytes FROM events ORDER BY id LIMIT 1").Scan(&id, &bytes); err != nil {
			return err
		}
		if _, err := t.exec("DELETE FROM events WHERE id=?", id); err != nil {
			return err
		}
		s.eventCount--
		s.eventBytes -= bytes
	}
	for s.textCount > int64(s.settings.TextSnapshotLimit) || s.textBytes > int64(s.settings.TextSnapshotByteLimit) {
		var path string
		var bytes int64
		if err := t.row("SELECT path,bytes FROM texts ORDER BY touched,path LIMIT 1").Scan(&path, &bytes); err != nil {
			return err
		}
		if err := s.removeText(t, path, bytes); err != nil {
			return err
		}
	}
	return nil
}

func (s *indexStore) removeText(t *indexTx, path string, bytes int64) error {
	if _, err := t.exec("DELETE FROM texts WHERE path=?", path); err != nil {
		return err
	}
	s.textCount--
	s.textBytes -= bytes
	return nil
}

func (s *indexStore) recentEvents(ctx context.Context, limit int, since int64) ([]ChangeEvent, error) {
	limit = max(0, min(limit, s.settings.EventLimit))
	rows, err := s.reader.QueryContext(ctx, "SELECT id,path,payload FROM events WHERE id>? ORDER BY id DESC LIMIT ?", since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]ChangeEvent, 0)
	for rows.Next() {
		var event ChangeEvent
		var payload []byte
		var id int64
		var path string
		if err = rows.Scan(&id, &path, &payload); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(payload, &event); err != nil {
			return nil, err
		}
		event.ID = id
		event.Path = path
		if event.Before != nil {
			event.Before.Path = path
		}
		if event.After != nil {
			event.After.Path = path
		}
		events = append(events, event)
	}
	// Query newest first so LIMIT retains the recent window, then return it in
	// chronological order: live batches and startup history share newest-last.
	slices.Reverse(events)
	return events, rows.Err()
}

func (s *indexStore) lastEventID(ctx context.Context) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(id),0) FROM events").Scan(&id)
	return id, err
}

func (s *indexStore) refreshCounts() error {
	for _, entry := range []struct {
		query string
		value *int64
	}{
		{"SELECT COUNT(*) FROM entries", &s.entries}, {"SELECT COUNT(*) FROM pending", &s.pending},
		{"SELECT COUNT(*) FROM events", &s.eventCount}, {"SELECT COALESCE(SUM(bytes),0) FROM events", &s.eventBytes},
		{"SELECT COUNT(*) FROM texts", &s.textCount}, {"SELECT COALESCE(SUM(bytes),0) FROM texts", &s.textBytes},
	} {
		if err := s.db.QueryRow(entry.query).Scan(entry.value); err != nil {
			return err
		}
	}
	return nil
}

func (s *indexStore) transaction(ctx context.Context, operation func(*indexTx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	t := &indexTx{tx: tx, statements: make(map[string]*sql.Stmt)}
	defer func() {
		for _, statement := range t.statements {
			statement.Close()
		}
	}()
	if err = operation(t); err == nil {
		err = tx.Commit()
	} else {
		tx.Rollback()
	}
	if err != nil {
		tx.Rollback()
		_ = s.refreshCounts()
	}
	return err
}

func (t *indexTx) statement(query string) (*sql.Stmt, error) {
	if statement := t.statements[query]; statement != nil {
		return statement, nil
	}
	statement, err := t.tx.Prepare(query)
	if err == nil {
		t.statements[query] = statement
	}
	return statement, err
}
func (t *indexTx) exec(query string, args ...any) (sql.Result, error) {
	statement, err := t.statement(query)
	if err != nil {
		return nil, err
	}
	return statement.Exec(args...)
}

// A preparation error is returned by QueryRow.Scan, keeping transaction call sites concise.
func (t *indexTx) row(query string, args ...any) *sql.Row {
	statement, err := t.statement(query)
	if err != nil {
		return t.tx.QueryRow(query, args...)
	}
	return statement.QueryRow(args...)
}
func subtreePrefix(path string) string {
	if path == string(filepath.Separator) {
		return path
	}
	return path + string(filepath.Separator)
}
func pathWithin(path, root string) bool {
	return path == root || strings.HasPrefix(path, subtreePrefix(root))
}
