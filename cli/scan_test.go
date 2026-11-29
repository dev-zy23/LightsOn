package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestBulkMetadataAndTextCapture(t *testing.T) {
	root := t.TempDir()
	text := filepath.Join(root, "中文 文件.txt")
	if err := os.WriteFile(text, []byte("你好\nsecond line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "子目录"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(text, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	s, _ := LoadSettings("")
	read := ReadDirectory(context.Background(), root, s.ReadBufferBytes)
	if !read.Complete || len(read.Records) != 3 {
		t.Fatalf("bulk=%+v", read)
	}
	for _, item := range read.Records {
		actual, err := ReadRecord(item.Path)
		if err != nil {
			t.Fatal(err)
		}
		if !item.MetadataEqual(actual) {
			t.Fatalf("bulk mismatch\n%+v\n%+v", item, actual)
		}
		if item.Path == text {
			captured := CaptureText(item, s)
			if captured.Text == nil || *captured.Text != "你好\nsecond line\n" {
				t.Fatalf("capture=%+v", captured)
			}
		}
		if item.IsSymlink && CaptureText(item, s).Text != nil {
			t.Fatal("followed symlink")
		}
	}
}
func TestCancelledAndSymlinkListingsAreNotComplete(t *testing.T) {
	root := t.TempDir()
	s, _ := LoadSettings("")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if ReadDirectory(ctx, root, s.ReadBufferBytes).Complete {
		t.Fatal("canceled listing complete")
	}
	if err := os.Symlink(root, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if ReadDirectory(context.Background(), filepath.Join(root, "link"), s.ReadBufferBytes).Complete {
		t.Fatal("followed directory link")
	}
}
func TestDiffHasActualChangesAndDoesNotInventBaseline(t *testing.T) {
	s, _ := LoadSettings("")
	old, new := "同一行\n旧行\n", "同一行\n新行\n增加\n"
	e := ChangeEvent{Kind: Modified, Path: "notes.txt", Before: &FileRecord{Text: &old}, After: &FileRecord{Text: &new}}
	lines := DescribeChange(e, s)
	added, removed := 0, 0
	for _, line := range lines {
		if line.Kind == "added" {
			added++
		}
		if line.Kind == "removed" {
			removed++
		}
	}
	if added != 2 || removed != 1 {
		t.Fatalf("diff=%+v", lines)
	}
	e.Before.Text = nil
	for _, line := range DescribeChange(e, s) {
		if line.Kind == "added" || line.Kind == "removed" {
			t.Fatal("invented baseline")
		}
	}
}

func TestDiffDoesNotTreatBodyPrefixesAsFileHeaders(t *testing.T) {
	s, _ := LoadSettings("")
	old, new := "---\n", "++added\n"
	event := ChangeEvent{Kind: Modified, Path: "notes.md", Before: &FileRecord{Text: &old}, After: &FileRecord{Text: &new}}
	foundRemoved, foundAdded := false, false
	for _, line := range DescribeChange(event, s) {
		if line.Text == "----" {
			foundRemoved = line.Kind == "removed"
		}
		if line.Text == "+++added" {
			foundAdded = line.Kind == "added"
		}
	}
	if !foundRemoved || !foundAdded {
		t.Fatalf("body lines lost change kinds: %+v", DescribeChange(event, s))
	}
}

func TestDiffEmptySidesHaveAccurateLineRanges(t *testing.T) {
	s, _ := LoadSettings("")
	text := "第一行\n第二行\n"
	for _, test := range []struct {
		kind ChangeKind
		hunk string
	}{
		{Added, "@@ -0,0 +1,2 @@"},
		{Deleted, "@@ -1,2 +0,0 @@"},
	} {
		event := ChangeEvent{Kind: test.kind, Path: "notes.txt"}
		if test.kind == Added {
			event.After = &FileRecord{Text: &text}
		} else {
			event.Before = &FileRecord{Text: &text}
		}
		found := false
		for _, line := range DescribeChange(event, s) {
			found = found || line.Text == test.hunk
			if line.Kind == "context" {
				t.Fatalf("invented context in %s: %+v", test.kind, line)
			}
		}
		if !found {
			t.Fatalf("incorrect range for %s: %+v", test.kind, DescribeChange(event, s))
		}
	}
}
