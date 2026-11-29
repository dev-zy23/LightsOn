package cli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestRelativeStateDirectorySupportsAbsolutePreferencePaths(t *testing.T) {
	working, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	folder, err := StateDirectory(Options{DataDirectory: "relative-state", Roots: []string{"/资料"}}, Settings{})
	if err != nil || !filepath.IsAbs(folder) || filepath.Dir(folder) != filepath.Join(working, "relative-state") {
		t.Fatalf("relative --data-dir was not normalized for the watcher and preferences: %s, %v", folder, err)
	}
}

func TestControlCommandOptions(t *testing.T) {
	for _, test := range []struct {
		args  []string
		mode  string
		roots []string
		data  string
	}{
		{[]string{"add", "one", "two words"}, "add", []string{"one", "two words"}, ""},
		{[]string{"remove", "gone", "--data-dir", "/state"}, "remove", []string{"gone"}, "/state"},
		{[]string{"--data-dir", "/state", "roots"}, "roots", nil, "/state"},
		{[]string{"--no-color", "watch", "folder"}, "watch", []string{"folder"}, ""},
		{[]string{"--", "add"}, "watch", []string{"add"}, ""},
	} {
		options, err := ParseOptions(test.args)
		if err != nil || options.Mode != test.mode || !slices.Equal(options.Roots, test.roots) || options.DataDirectory != test.data {
			t.Fatalf("%v => %+v, %v", test.args, options, err)
		}
	}
	for _, args := range [][]string{{"add"}, {"remove"}, {"roots", "folder"}} {
		if _, err := ParseOptions(args); err == nil {
			t.Fatalf("accepted invalid control arguments: %v", args)
		}
	}
	if options, err := ParseOptions([]string{"add", "--help"}); err != nil || !options.Help {
		t.Fatalf("help unexpectedly requires paths: %+v %v", options, err)
	}
}
