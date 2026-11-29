//go:build darwin && cgo

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

type fakeSessionWatcher struct {
	callback      func(WatchUpdate)
	history       []ChangeEvent
	starts, stops int
	startErr      error
}

func (w *fakeSessionWatcher) Start(context.Context) error {
	w.starts++
	return w.startErr
}
func (w *fakeSessionWatcher) Stop() error { w.stops++; return nil }
func (w *fakeSessionWatcher) RecentEvents(int) ([]ChangeEvent, error) {
	return slices.Clone(w.history), nil
}

func sessionFixture(t *testing.T) (*WatchSession, map[string][]*fakeSessionWatcher, <-chan WatchUpdate) {
	t.Helper()
	settings := watchSettings(t)
	updates := make(chan WatchUpdate, 32)
	var s *WatchSession
	s = NewWatchSession(context.Background(), Options{DataDirectory: t.TempDir()}, settings, func(update WatchUpdate) {
		// This reentrant read verifies callbacks never hold the state mutex.
		_ = s.Roots()
		updates <- update
	})
	created := make(map[string][]*fakeSessionWatcher)
	s.factory = func(root, _ string, callback func(WatchUpdate)) (sessionWatcher, error) {
		w := &fakeSessionWatcher{callback: callback}
		created[root] = append(created[root], w)
		return w, nil
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s, created, updates
}

func TestWatchSessionHistorySurvivesBackwardsWallClock(t *testing.T) {
	s, _, updates := sessionFixture(t)
	root := watchFixture(t)
	now := time.Now()
	s.factory = func(_ string, _ string, callback func(WatchUpdate)) (sessionWatcher, error) {
		return &fakeSessionWatcher{callback: callback, history: []ChangeEvent{
			{ID: 1, Path: "earlier-local-id", ObservedAt: now},
			{ID: 2, Path: "later-local-id", ObservedAt: now.Add(-time.Hour)},
		}}, nil
	}
	if _, err := s.ApplyRoots(context.Background(), []string{root}); err != nil {
		t.Fatal(err)
	}
	update := sessionUpdate(t, updates)
	if len(update.Events) != 2 || update.Events[0].Path != "later-local-id" || update.Events[1].Path != "earlier-local-id" {
		t.Fatalf("clock rollback lost retained history: %+v", update.Events)
	}
	if update.Events[0].ID >= update.Events[1].ID {
		t.Fatal("presentation IDs must remain increasing")
	}
}

func sessionUpdate(t *testing.T, updates <-chan WatchUpdate) WatchUpdate {
	t.Helper()
	select {
	case update := <-updates:
		return update
	case <-time.After(time.Second):
		t.Fatal("session update not delivered")
		return WatchUpdate{}
	}
}

func TestWatchSessionChangesOnlyAffectedRootsAndRemapsIDs(t *testing.T) {
	s, created, updates := sessionFixture(t)
	a, b := watchFixture(t), watchFixture(t)
	if _, err := s.ApplyRoots(context.Background(), []string{a}); err != nil {
		t.Fatal(err)
	}
	_ = sessionUpdate(t, updates)
	first := created[a][0]
	first.callback(WatchUpdate{Events: []ChangeEvent{{ID: 1, Path: filepath.Join(a, "a.txt")}}, Status: WatchStatus{BaselineReady: true, EntryCount: 2}})
	one := sessionUpdate(t, updates)
	if _, err := s.ApplyRoots(context.Background(), []string{a, b}); err != nil {
		t.Fatal(err)
	}
	_ = sessionUpdate(t, updates)
	if len(created[a]) != 1 || first.starts != 1 || first.stops != 0 {
		t.Fatal("adding another root restarted the unchanged watcher")
	}
	second := created[b][0]
	second.callback(WatchUpdate{Events: []ChangeEvent{{ID: 1, Path: filepath.Join(b, "b.txt")}}, Status: WatchStatus{BaselineReady: true, EntryCount: 3}})
	two := sessionUpdate(t, updates)
	if len(one.Events) != 1 || len(two.Events) != 1 || one.Events[0].ID == two.Events[0].ID || two.Status.EntryCount != 5 {
		t.Fatalf("IDs or aggregate status: %+v %+v", one, two)
	}
	if _, err := s.ApplyRoots(context.Background(), []string{b}); err != nil {
		t.Fatal(err)
	}
	_ = sessionUpdate(t, updates)
	if first.stops != 1 || second.stops != 0 {
		t.Fatal("removing one root stopped an unrelated watcher")
	}
	first.callback(WatchUpdate{Events: []ChangeEvent{{ID: 2, Path: "removed"}}})
	select {
	case update := <-updates:
		t.Fatalf("removed root published another event: %+v", update)
	default:
	}
	if _, err := s.ApplyRoots(context.Background(), []string{b, a}); err != nil {
		t.Fatal(err)
	}
	_ = sessionUpdate(t, updates)
	created[a][1].callback(WatchUpdate{Events: []ChangeEvent{{ID: 1}, {ID: 2, Path: filepath.Join(a, "later.txt")}}})
	resumed := sessionUpdate(t, updates)
	if len(resumed.Events) != 1 || resumed.Events[0].ID <= two.Events[0].ID {
		t.Fatalf("readd duplicated already seen history: %+v", resumed)
	}
}

func TestWatchSessionNormalizesRootsAndKeepsOldSelectionOnInvalidAddition(t *testing.T) {
	s, created, updates := sessionFixture(t)
	parent := watchFixture(t)
	child := filepath.Join(parent, "child")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	roots, err := s.ApplyRoots(context.Background(), []string{child, parent, child})
	if err != nil || !slices.Equal(roots, []string{parent}) || len(created[child]) != 0 {
		t.Fatalf("overlap should be covered by parent: %v %v", roots, err)
	}
	_ = sessionUpdate(t, updates)
	roots, err = s.ApplyRoots(context.Background(), []string{parent, filepath.Join(parent, "missing")})
	if err == nil || !slices.Equal(roots, []string{parent}) || created[parent][0].stops != 0 {
		t.Fatalf("bad addition changed working selection: %v %v", roots, err)
	}
	s.factory = func(root, _ string, callback func(WatchUpdate)) (sessionWatcher, error) {
		return &fakeSessionWatcher{callback: callback, startErr: errors.New("cannot subscribe")}, nil
	}
	roots, err = s.ApplyRoots(context.Background(), []string{parent, watchFixture(t)})
	if err == nil || !slices.Equal(roots, []string{parent}) || created[parent][0].stops != 0 {
		t.Fatalf("failed subscription changed working selection: %v %v", roots, err)
	}
}

func TestWatchSessionRestoresAvailableAndUnavailableRoots(t *testing.T) {
	s, _, updates := sessionFixture(t)
	available := watchFixture(t)
	missing := filepath.Join(watchFixture(t), "offline")
	roots, err := s.RestoreRoots(context.Background(), []string{available, missing})
	if err == nil || !slices.Equal(roots, []string{available, missing}) {
		t.Fatalf("restore should keep unavailable selection with an issue: %v %v", roots, err)
	}
	update := sessionUpdate(t, updates)
	if update.Status.IssueCount != 1 || update.Status.LastIssue == "" || update.Status.BaselineReady {
		t.Fatalf("unavailable root silently disappeared: %+v", update.Status)
	}
	if _, err = s.ApplyRoots(context.Background(), []string{available}); err != nil {
		t.Fatal(err)
	}
	_ = sessionUpdate(t, updates)
}

func TestWatchSessionRealRootsRemainLiveAcrossAddingLocation(t *testing.T) {
	settings := watchSettings(t)
	a, b := watchFixture(t), watchFixture(t)
	file := filepath.Join(a, "notes.txt")
	watchWrite(t, file, "before\n")
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var status WatchStatus
	var events []ChangeEvent
	s := NewWatchSession(ctx, Options{DataDirectory: watchFixture(t)}, settings, func(update WatchUpdate) {
		mu.Lock()
		status = update.Status
		events = append(events, update.Events...)
		mu.Unlock()
	})
	t.Cleanup(func() {
		cancel()
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	wait := func(ready func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			ok := ready()
			mu.Unlock()
			if ok {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out waiting for real FSEvents watcher")
	}
	if _, err := s.ApplyRoots(ctx, []string{a}); err != nil {
		t.Fatal(err)
	}
	wait(func() bool { return status.BaselineReady })
	first := s.nodes[a].watcher
	if _, err := s.ApplyRoots(ctx, []string{a, b}); err != nil {
		t.Fatal(err)
	}
	if s.nodes[a].watcher != first {
		t.Fatal("real watcher restarted")
	}
	wait(func() bool { return status.BaselineReady })
	watchWrite(t, file, "after\n")
	wait(func() bool {
		for _, event := range events {
			if event.Path == file && event.Before != nil && event.Before.Text != nil && *event.Before.Text == "before\n" {
				return true
			}
		}
		return false
	})
}

func TestWatchSessionExcludesAllOwnStateThroughAlias(t *testing.T) {
	settings := watchSettings(t)
	root := watchFixture(t)
	realState := filepath.Join(root, "state")
	if err := os.Mkdir(realState, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "state-alias")
	if err := os.Symlink(realState, alias); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := NewWatchSession(ctx, Options{DataDirectory: filepath.Join(alias, "new")}, settings, nil)
	defer func() {
		cancel()
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := s.ApplyRoots(ctx, []string{root}); err != nil {
		t.Fatal(err)
	}
	watcher := s.nodes[root].watcher.(*Watcher)
	for _, ownPath := range []string{
		filepath.Join(realState, "new", WorkspaceFilename),
		filepath.Join(realState, "new", "another-index", "Watch.sqlite3"),
	} {
		if !watcher.excluded(ownPath) {
			t.Fatalf("own state may feed back through another scope: %s", ownPath)
		}
	}
}
