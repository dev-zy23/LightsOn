package cli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestWorkspaceSelectionPersistsWithoutRequiringOnlineDirectories(t *testing.T) {
	settings := watchSettings(t)
	options := Options{DataDirectory: t.TempDir()}
	store, err := OpenWorkspace(options, settings)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "offline-disk")
	if err = store.SaveRoots([]string{root, root}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.Roots(), []string{root}) {
		t.Fatal("selection should deduplicate without opening watched folders")
	}
	copy := store.Roots()
	copy[0] = "changed"
	if store.Roots()[0] != root {
		t.Fatal("caller mutated persisted selection")
	}
	reopened, err := OpenWorkspace(options, settings)
	if err != nil || !slices.Equal(reopened.Roots(), []string{root}) {
		t.Fatalf("reopen: %v %v", reopened, err)
	}
	info, err := os.Stat(filepath.Join(store.BaseDirectory(), WorkspaceFilename))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("private settings file: %v %v", info, err)
	}
	if err = reopened.SaveRoots(nil); err != nil {
		t.Fatal(err)
	}
	empty, err := OpenWorkspace(options, settings)
	if err != nil || len(empty.Roots()) != 0 {
		t.Fatalf("empty selection did not persist: %v", err)
	}
}

func TestWorkspaceRejectsUnsafeMalformedAndOversizedSettings(t *testing.T) {
	settings := watchSettings(t)
	for _, body := range []string{
		"null", `{"version":1,"roots":[],"unknown":true}`, `{"version":1,"roots":[]} {}`,
		`{"version":2,"roots":[]}`, `{"version":1,"roots":["relative/path"]}`,
	} {
		t.Run(body, func(t *testing.T) {
			base := t.TempDir()
			if err := os.WriteFile(filepath.Join(base, WorkspaceFilename), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenWorkspace(Options{DataDirectory: base}, settings); err == nil {
				t.Fatal("accepted malformed workspace")
			}
		})
	}
	base := t.TempDir()
	target := filepath.Join(t.TempDir(), "unrelated.json")
	if err := os.WriteFile(target, []byte(`{"version":1,"roots":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(base, WorkspaceFilename)); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenWorkspace(Options{DataDirectory: base}, settings); err == nil {
		t.Fatal("followed settings symlink")
	}
	limited := settings
	limited.WatchRootLimit = 1
	store, err := OpenWorkspace(Options{DataDirectory: t.TempDir()}, limited)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.SaveRoots([]string{"/one", "/two"}); err == nil {
		t.Fatal("root limit ignored")
	}
	store.limits.PreferenceByteLimit = 1
	if err = store.SaveRoots([]string{"/one"}); err == nil {
		t.Fatal("byte limit ignored")
	}
}

func TestWorkspaceResolvesExistingAliasBeforeCreatingState(t *testing.T) {
	settings := watchSettings(t)
	real := watchFixture(t)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	options := Options{DataDirectory: filepath.Join(alias, "new", "state")}
	store, err := OpenWorkspace(options, settings)
	if err != nil {
		t.Fatal(err)
	}
	if store.BaseDirectory() != filepath.Join(real, "new", "state") {
		t.Fatalf("workspace did not canonicalize missing descendants: %s", store.BaseDirectory())
	}
	if err = store.SaveRoots([]string{real}); err != nil {
		t.Fatal(err)
	}
}
