package sushitrain

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/syncthing/syncthing/lib/fs"
	"github.com/syncthing/syncthing/lib/ignore"
	"github.com/syncthing/syncthing/lib/protocol"
)

func TestIsSelectionSuperfluous(t *testing.T) {
	root := t.TempDir()
	ffs := fs.NewFilesystem(fs.FilesystemTypeBasic, root)
	if err := os.WriteFile(filepath.Join(root, "present"), []byte("contents"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing-target", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	lookupErr := errors.New("index unavailable")
	global := map[string]protocol.FileInfo{
		"present":      {Name: "present", Deleted: true},
		"link":         {Name: "link", Deleted: true},
		"pending":      {Name: "pending"},
		"deleted":      {Name: "deleted", Deleted: true},
		"deleted/file": {Name: "deleted/file", Deleted: true},
	}
	globalFileInfo := func(path string) (protocol.FileInfo, bool, error) {
		if path == "lookup-error" {
			return protocol.FileInfo{}, false, lookupErr
		}
		info, ok := global[path]
		return info, ok, nil
	}

	cases := []struct {
		path        string
		superfluous bool
		err         error
	}{
		{"present", false, nil},     // local copy exists, even though deleted elsewhere
		{"link", false, nil},        // a symlink is present even when its target is missing
		{"pending", false, nil},     // selected, not downloaded yet
		{"unknown", false, nil},     // not in the global index (yet)
		{"deleted", true, nil},      // deleted on other devices and gone locally
		{"deleted/file", true, nil}, // same, inside a directory
		{"lookup-error", false, lookupErr},
	}

	for _, tc := range cases {
		superfluous, err := isSelectionSuperfluous(ffs, tc.path, globalFileInfo)
		if superfluous != tc.superfluous || !errors.Is(err, tc.err) {
			t.Errorf("%s: got superfluous=%t err=%v, expected superfluous=%t err=%v", tc.path, superfluous, err, tc.superfluous, tc.err)
		}
	}
}

func TestWithoutNeededItems(t *testing.T) {
	composed, decomposed := "caf\u00e9", "cafe\u0301"
	needed := []string{"needed", "dir/sub/file", decomposed, "prefix-long"}
	paths := []string{
		"needed",      // another device still has to delete this
		"dir",         // selected directory containing such an item
		"dir/sub",     // same, nested
		composed,      // same item as in `needed`, in another Unicode form
		"prefix",      // merely shares a prefix with a needed item
		"needed/file", // only the parent is needed
		"other",
	}
	got := withoutNeededItems(paths, needed)
	if want := []string{"prefix", "needed/file", "other"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := withoutNeededItems(paths, nil); !slices.Equal(got, paths) {
		t.Errorf("nothing needed: got %q, want %q", got, paths)
	}
}

func TestCleanSelectionKeepsLastCopies(t *testing.T) {
	for _, keepLastCopy := range []bool{true, false} {
		name := "hard"
		if keepLastCopy {
			name = "keep last copy"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			paths := []string{
				"mixed/only-copy", "mixed/unknown", "mixed/deleted", "mixed/remote-copy", "mixed/keep",
				"redundant/nested/remote-copy", ".stversions/version", ".stfolder/marker", ".stignore", "custom-marker/data",
			}
			for _, path := range paths {
				absolute := filepath.Join(root, path)
				if err := os.MkdirAll(filepath.Dir(absolute), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(absolute, []byte("local contents"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(filepath.Join(root, "empty"), 0700); err != nil {
				t.Fatal(err)
			}
			ffs := fs.NewFilesystem(fs.FilesystemTypeBasic, root)
			matcher := ignore.New(ffs)
			if err := matcher.Parse(strings.NewReader("!/mixed/keep\n*\n"), ignoreFileName); err != nil {
				t.Fatal(err)
			}
			checked := make(map[string]bool)
			err := cleanSelection(ffs, matcher, "custom-marker", keepLastCopy, func(path string) (bool, error) {
				if !keepLastCopy {
					t.Fatal("hard cleanup must not require a peer copy")
				}
				checked[path] = true
				return strings.HasSuffix(path, "remote-copy"), nil
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range paths {
				wantPresent := strings.HasPrefix(path, ".st") || strings.HasPrefix(path, "custom-marker/") || path == "mixed/keep" || (keepLastCopy && !strings.HasSuffix(path, "remote-copy"))
				_, err := os.Lstat(filepath.Join(root, path))
				if wantPresent && err != nil {
					t.Errorf("lost protected file %s: %v", path, err)
				}
				if !wantPresent && !os.IsNotExist(err) {
					t.Errorf("file %s was not removed: %v", path, err)
				}
			}
			for _, path := range []string{"empty", "redundant"} {
				if _, err := ffs.Lstat(path); !fs.IsNotExist(err) {
					t.Errorf("empty directory %s remains: %v", path, err)
				}
			}
			if keepLastCopy {
				for _, path := range []string{"mixed/only-copy", "mixed/unknown", "mixed/deleted", "mixed/remote-copy", "redundant/nested/remote-copy"} {
					if !checked[path] {
						t.Errorf("did not check %s independently", path)
					}
				}
			}
		})
	}
}

func TestCleanSelectionAvailabilityErrorDoesNotDelete(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("last copy"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ffs := fs.NewFilesystem(fs.FilesystemTypeBasic, root)
	matcher := ignore.New(ffs)
	if err := matcher.Parse(strings.NewReader("*\n"), ignoreFileName); err != nil {
		t.Fatal(err)
	}
	unavailable := errors.New("peer availability unavailable")
	err := cleanSelection(ffs, matcher, ".stfolder", true, func(path string) (bool, error) {
		if path == "b" {
			return false, unavailable
		}
		return true, nil
	})
	if !errors.Is(err, unavailable) {
		t.Fatalf("got %v, want availability error", err)
	}
	for _, path := range []string{"a", "b"} {
		if _, err := ffs.Lstat(path); err != nil {
			t.Errorf("deleted %s before finishing availability checks: %v", path, err)
		}
	}
}
