package sushitrain

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/syncthing/syncthing/lib/config"
	"github.com/syncthing/syncthing/lib/osutil"
	"github.com/syncthing/syncthing/lib/protocol"
)

func TestLocalNativePathIfPresent(t *testing.T) {
	folder := newTrashTestFolder(t)
	entry := &Entry{Folder: folder, info: protocol.FileInfo{Name: "café.jpg"}}
	root, err := folder.LocalNativePath()
	if err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		if got, err := entry.LocalNativePathIfPresent(); err != nil || got != want {
			t.Fatalf("local path = %q, %v, want %q", got, err, want)
		}
		if entry.IsLocallyPresent() != (want != "") {
			t.Fatalf("unexpected presence for %q", entry.Path())
		}
	}
	check("")
	path := filepath.Join(root, osutil.NativeFilename(entry.Path()))
	if err := os.WriteFile(path, []byte("photo"), 0600); err != nil {
		t.Fatal(err)
	}
	check(path)

	// A non-directory parent forces a lookup error even with full permissions.
	entry.info.Name = "café.jpg/child.jpg"
	if got, err := entry.LocalNativePathIfPresent(); err == nil || got != "" {
		t.Fatalf("lookup failure was treated as absence: %q, %v", got, err)
	}

	entry.info.Name = "café.jpg"
	if err := folder.SetTrashEnabled(true); err != nil {
		t.Fatal(err)
	}
	check(path)
	entry.info.Name = "link"
	if err := os.Symlink("missing", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	check(filepath.Join(root, "link"))
	if err := folder.changeFolderConfiguration(func(cfg *config.FolderConfiguration) {
		cfg.FilesystemType = "photos"
	}); err != nil {
		t.Fatal(err)
	}
	check("")
}
