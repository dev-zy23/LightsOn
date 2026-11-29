package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFolderInputAcceptsLiteralQuotedAndFinderPaths(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{"目录 q 12 ", "a'b", "a\\b"} {
		path := filepath.Join(base, name)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		want, _ := filepath.EvalSymlinks(path)
		inputs := []string{path, name, `"` + strings.ReplaceAll(path, `\`, `\\`) + `"`}
		if !strings.Contains(name, `\`) {
			inputs = append(inputs, strings.ReplaceAll(path, " ", "\\ "))
		}
		for _, input := range inputs {
			got, err := folderInputPath(input, base)
			if err != nil || got != want {
				t.Fatalf("path %q: got %q, %v; want %q", input, got, err, want)
			}
		}
	}
}

func TestFolderInputRejectsCommandsAndMultiplePaths(t *testing.T) {
	for _, input := range []string{"", `""`, "''", "ls -la", "/missing /also-missing", "'unclosed", "a\nother"} {
		if _, err := folderInputPath(input, t.TempDir()); err == nil {
			t.Fatalf("unexpectedly accepted %q", input)
		}
	}
}
