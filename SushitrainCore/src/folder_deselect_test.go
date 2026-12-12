package sushitrain

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/syncthing/syncthing/lib/fs"
	"github.com/syncthing/syncthing/lib/protocol"
)

func TestLocalCopyMatchesGlobal(t *testing.T) {
	root := t.TempDir()
	ffs := fs.NewFilesystem(fs.FilesystemTypeBasic, root)
	modified := time.Date(2026, 12, 8, 12, 0, 0, 123456789, time.UTC)
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("local contents"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(root, "file"), modified, modified); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "dir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("file", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	global := func(modify func(*protocol.FileInfo)) protocol.FileInfo {
		f := protocol.FileInfo{
			Name:       "file",
			Type:       protocol.FileInfoTypeFile,
			Size:       int64(len("local contents")),
			ModifiedS:  modified.Unix(),
			ModifiedNs: int32(modified.Nanosecond()),
		}
		if modify != nil {
			modify(&f)
		}
		return f
	}

	cases := []struct {
		name   string
		local  string
		global protocol.FileInfo
		window time.Duration
		want   bool
	}{
		{"unchanged", "file", global(nil), 0, true},
		{"size changed", "file", global(func(f *protocol.FileInfo) { f.Size++ }), 0, false},
		{"modified later", "file", global(func(f *protocol.FileInfo) { f.ModifiedS-- }), 0, false},
		{"within mtime window", "file", global(func(f *protocol.FileInfo) { f.ModifiedNs = 0 }), 2 * time.Second, true},
		{"deleted globally", "file", global(func(f *protocol.FileInfo) { f.Deleted = true }), 0, false},
		{"invalid globally", "file", global(func(f *protocol.FileInfo) { f.LocalFlags = protocol.FlagLocalIgnored }), 0, false},
		{"directory globally", "file", global(func(f *protocol.FileInfo) { f.Type = protocol.FileInfoTypeDirectory }), 0, false},
		{"directory locally", "dir", global(nil), 0, false},
		{"symlink locally", "link", global(nil), 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			local, err := ffs.Lstat(c.local)
			if err != nil {
				t.Fatal(err)
			}
			if got := localCopyMatchesGlobal(local, c.global, c.window); got != c.want {
				t.Errorf("localCopyMatchesGlobal = %v, want %v", got, c.want)
			}
		})
	}
}

func TestWithoutUnsafeDeselections(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"on-peer", "only-copy", "edited", "failing", "dir/child"} {
		absolute := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(absolute), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(absolute, []byte("local contents"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ffs := fs.NewFilesystem(fs.FilesystemTypeBasic, root)

	checked := make(map[string]bool)
	allowed, refused := withoutUnsafeDeselections(ffs, map[string]bool{
		"on-peer":      false,
		"only-copy":    false,
		"edited":       false,
		"failing":      false,
		"dir":          false,
		"not-local":    false,
		"newly-chosen": true,
	}, func(_ fs.Filesystem, path string) (bool, error) {
		checked[path] = true
		switch path {
		case "on-peer":
			return true, nil
		case "failing":
			return false, errors.New("availability unknown")
		default:
			// "only-copy": no connected peer has it; "edited": the file on disk is newer than the global version
			return false, nil
		}
	})

	want := map[string]bool{"on-peer": false, "dir": false, "not-local": false, "newly-chosen": true}
	if len(allowed) != len(want) {
		t.Errorf("allowed = %v, want %v", allowed, want)
	}
	for path, selected := range want {
		if got, ok := allowed[path]; !ok || got != selected {
			t.Errorf("allowed[%q] = %v (present %v), want %v", path, got, ok, selected)
		}
	}
	if len(refused) != 3 {
		t.Errorf("refused %d deselections, want 3: %v", len(refused), refused)
	}
	for _, err := range refused {
		if !errors.Is(err, errLocalCopyNotRedundant) && err.Error() != `not deselecting "failing": availability unknown` {
			t.Errorf("unexpected refusal: %v", err)
		}
	}
	for _, path := range []string{"dir", "not-local", "newly-chosen"} {
		if checked[path] {
			t.Errorf("%s should not need a per-file check", path)
		}
	}
	for _, path := range []string{"on-peer", "only-copy", "edited", "failing", "dir/child"} {
		if _, err := os.Lstat(filepath.Join(root, path)); err != nil {
			t.Errorf("checking must not remove %s: %v", path, err)
		}
	}
}
