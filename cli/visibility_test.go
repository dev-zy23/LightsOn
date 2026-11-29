package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func visibilityTestStore(t *testing.T) (*VisibilityStore, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cli-state", VisibilityPreferencesFilename)
	store, err := OpenVisibilityStore(path, VisibilityLimits{RuleLimit: 512, ByteLimit: 262144})
	if err != nil {
		t.Fatal(err)
	}
	return store, path
}

func TestVisibilityImportsLegacyRulesOnceWithoutRehidingClearedPaths(t *testing.T) {
	legacy, path := visibilityTestStore(t)
	if err := legacy.HideDirectory("/work/cache"); err != nil {
		t.Fatal(err)
	}
	if err := legacy.SetShowHidden(true); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	current, _ := visibilityTestStore(t)
	if err := current.importLegacy([]string{path, path}); err != nil {
		t.Fatal(err)
	}
	if !current.IsHidden("/work/cache/file") || !current.ShowHidden() || len(current.Rules()) != 1 {
		t.Fatal("legacy rules and display state must be imported without duplicates")
	}
	if err := current.Clear(); err != nil {
		t.Fatal(err)
	}
	if err := current.importLegacy([]string{path}); err != nil {
		t.Fatal(err)
	}
	if current.IsHidden("/work/cache/file") {
		t.Fatal("a user-cleared global rule must not return from old preferences")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatal("legacy preference must remain unchanged")
	}
}

func TestVisibilityDirectoryBoundaryAndExactFiles(t *testing.T) {
	store, _ := visibilityTestStore(t)
	if err := store.HideDirectory("/work/cache/../cache/"); err != nil {
		t.Fatal(err)
	}
	if err := store.HideFile("/work/report.txt"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/work/cache", "/work/cache/item", "/work/cache/nested/image.png", "/work/report.txt"} {
		if !store.IsHidden(path) {
			t.Errorf("expected hidden: %s", path)
		}
	}
	for _, path := range []string{"/work/cache-old", "/work/cache-old/item", "/work/report.txt/child", "/work/reports.txt", "relative/cache"} {
		if store.IsHidden(path) {
			t.Errorf("incorrect prefix or nonabsolute match: %s", path)
		}
	}
	if got := store.Rules()[0].Path; got != "/work/cache" {
		t.Fatalf("rule was not lexically normalized: %q", got)
	}
	if err := store.HideDirectory("/"); err != nil || !store.IsHidden("/another/location") {
		t.Fatal("explicit root directory rule must include its descendants")
	}
}

func TestVisibilityPersistencePermissionsAndRestore(t *testing.T) {
	store, path := visibilityTestStore(t)
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("opening absent preferences should not create directories")
	}
	if store.ShowHidden() || len(store.Rules()) != 0 {
		t.Fatal("default preferences must show ordinary items and retain no hidden rules")
	}
	if err := store.HideDirectory("/work/cache"); err != nil {
		t.Fatal(err)
	}
	if err := store.HideFile("/work/cache/keep-hidden.txt"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetShowHidden(true); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{filepath.Dir(path): 0700, path: 0600} {
		info, err := os.Stat(name)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("private permissions for %s: info=%v err=%v", name, info, err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil || !json.Valid(data) || !strings.Contains(string(data), "\n  \"version\"") {
		t.Fatal("preferences must be readable JSON")
	}
	reopened, err := OpenVisibilityStore(path, store.limits)
	if err != nil || !reopened.ShowHidden() || !reopened.IsHidden("/work/cache/file") {
		t.Fatalf("persistence failed: %v", err)
	}
	if err := reopened.Remove(VisibilityRule{Path: "/work/cache/", Kind: VisibilityDirectory}); err != nil {
		t.Fatal(err)
	}
	if reopened.IsHidden("/work/cache/file") || !reopened.IsHidden("/work/cache/keep-hidden.txt") {
		t.Fatal("restoring a parent must preserve an independently hidden file")
	}
	if err := reopened.Clear(); err != nil || len(reopened.Rules()) != 0 || !reopened.ShowHidden() {
		t.Fatal("clearing rules must not reset the separate show-hidden preference")
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 || entries[0].Name() != VisibilityPreferencesFilename {
		t.Fatal("atomic saves left temporary files behind")
	}
}

func TestVisibilityNeverFollowsOrChangesHiddenTargets(t *testing.T) {
	store, _ := visibilityTestStore(t)
	root := t.TempDir()
	target := filepath.Join(root, "actual")
	if err := os.Mkdir(target, 0755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(target, "file.txt")
	if err := os.WriteFile(file, []byte("keep"), 0644); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	if err := store.HideDirectory(alias); err != nil {
		t.Fatal(err)
	}
	if !store.IsHidden(filepath.Join(alias, "file.txt")) || store.IsHidden(file) {
		t.Fatal("a lexical symlink path rule must not resolve to its target")
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0755 {
		t.Fatal("hiding changed target directory permissions")
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "keep" {
		t.Fatal("hiding changed or removed existing file contents")
	}
	missing := filepath.Join(root, "not-created")
	if err := store.HideFile(missing); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(missing); !os.IsNotExist(err) {
		t.Fatal("hiding must not create the hidden path")
	}
}

func TestVisibilityValidationAndBudgetsLeaveStateUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), VisibilityPreferencesFilename)
	store, err := OpenVisibilityStore(path, VisibilityLimits{RuleLimit: 2, ByteLimit: 1024})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/a", "/b"} {
		if err := store.HideFile(path); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := os.ReadFile(path)
	for _, invalid := range []string{"relative", "", "/bad\x00path", string([]byte{'/', 0xff})} {
		if err := store.HideFile(invalid); err == nil {
			t.Errorf("accepted invalid path %q", invalid)
		}
	}
	if err := store.HideFile("/c"); err == nil {
		t.Fatal("rule count cap was not enforced")
	}
	if err := store.HideFile("/a"); err != nil {
		t.Fatal("idempotent hide at the count limit should succeed")
	}
	if err := store.HideDirectory("/a"); err != nil || len(store.Rules()) != 2 {
		t.Fatal("same-path directory rule should replace its redundant file rule")
	}
	if err := store.HideFile("/a"); err != nil || len(store.Rules()) != 2 {
		t.Fatal("directory rule already includes its exact path")
	}
	if err := store.Remove(VisibilityRule{Path: "/a", Kind: "glob"}); err == nil {
		t.Fatal("accepted an unknown rule kind")
	}
	// Test a byte limit independently of the count limit.
	store, err = OpenVisibilityStore(path, VisibilityLimits{RuleLimit: 512, ByteLimit: 1024})
	if err != nil {
		t.Fatal(err)
	}
	before, _ = os.ReadFile(path)
	if err := store.HideFile("/" + strings.Repeat("x", 1024)); err == nil {
		t.Fatal("preference byte cap was not enforced")
	}
	after, _ := os.ReadFile(path)
	if !slices.Equal(before, after) || len(store.Rules()) != 2 {
		t.Fatal("failed persistence changed in-memory rules or replaced valid JSON")
	}
	rules := store.Rules()
	rules[0].Path = "/tampered"
	if !store.IsHidden("/a/child") || store.IsHidden("/tampered") {
		t.Fatal("Rules returned mutable internal storage")
	}
}

func TestVisibilityRejectsInvalidDocumentsAndSymlinkPreferences(t *testing.T) {
	for name, document := range map[string]string{
		"relative":       `{"version":1,"rules":[{"path":"relative","kind":"file"}]}`,
		"nul":            `{"version":1,"rules":[{"path":"/bad\u0000path","kind":"file"}]}`,
		"unknown-kind":   `{"version":1,"rules":[{"path":"/a","kind":"glob"}]}`,
		"future-version": `{"version":2,"rules":[]}`,
		"unknown-key":    `{"version":1,"unexpected":true,"rules":[]}`,
		"trailing":       `{"version":1,"rules":[]} {}`,
		"null":           `null`, "malformed": `{`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), VisibilityPreferencesFilename)
			if err := os.WriteFile(path, []byte(document), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenVisibilityStore(path, VisibilityLimits{RuleLimit: 2, ByteLimit: 1024}); err == nil {
				t.Fatal("invalid preferences were silently accepted")
			}
		})
	}
	store, path := visibilityTestStore(t)
	if err := store.HideFile("/original"); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "unrelated.txt")
	if err := os.WriteFile(victim, []byte("do not modify"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, path); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenVisibilityStore(path, store.limits); err == nil {
		t.Fatal("loading followed a preference-file symlink")
	}
	if err := store.HideFile("/not-committed"); err == nil || store.IsHidden("/not-committed") {
		t.Fatal("failed save must not commit in memory")
	}
	if data, err := os.ReadFile(victim); err != nil || string(data) != "do not modify" {
		t.Fatal("preference symlink target was changed")
	}
	large := filepath.Join(t.TempDir(), VisibilityPreferencesFilename)
	if err := os.WriteFile(large, []byte(strings.Repeat(" ", 1025)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenVisibilityStore(large, VisibilityLimits{RuleLimit: 2, ByteLimit: 1024}); err == nil {
		t.Fatal("oversized preference file was read")
	}
}

func TestVisibilityConcurrentUpdatesAndAtomicReaders(t *testing.T) {
	store, path := visibilityTestStore(t)
	if err := store.SetShowHidden(true); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	readErrors := make(chan error, 1)
	var reader sync.WaitGroup
	reader.Add(1)
	go func() {
		defer reader.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			store.IsHidden("/concurrent/file")
			store.Rules()
			store.ShowHidden()
			data, err := os.ReadFile(path)
			if err != nil || !json.Valid(data) {
				select {
				case readErrors <- fmt.Errorf("concurrent reader saw invalid JSON: %v", err):
				default:
				}
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	var writers sync.WaitGroup
	for index := range 16 {
		writers.Add(1)
		go func(index int) {
			defer writers.Done()
			if err := store.HideFile(fmt.Sprintf("/concurrent/file-%d", index)); err != nil {
				t.Errorf("concurrent hide: %v", err)
			}
		}(index)
	}
	writers.Wait()
	close(stop)
	reader.Wait()
	select {
	case err := <-readErrors:
		t.Fatal(err)
	default:
	}
	reopened, err := OpenVisibilityStore(path, store.limits)
	if err != nil || len(reopened.Rules()) != 16 || len(store.Rules()) != 16 {
		t.Fatalf("serialized updates were lost: err=%v", err)
	}
}
