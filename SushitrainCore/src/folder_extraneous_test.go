package sushitrain

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/syncthing/syncthing/lib/config"
	"github.com/syncthing/syncthing/lib/events"
	"github.com/syncthing/syncthing/lib/protocol"
)

func TestExtraneousFiles(t *testing.T) {
	const selective = "(?d).venv\n(?d)node_modules\n(?d)*.tmp\n!/dev/p\n*\n"
	for _, tc := range []struct {
		name             string
		ignores          string
		files            []string
		want             []string
		blocksModeChange bool
	}{
		{
			name:             "only ignored directories",
			ignores:          selective,
			blocksModeChange: true,
			files:            []string{".venv/a", "dev/p/.venv/lib/x.py", "other/node_modules/pkg/.venv/b", "sub/cache.tmp/data"},
		},
		{
			name:             "new files beside ignored directories",
			ignores:          selective,
			blocksModeChange: true,
			files:            []string{"dev/p/selected", "dev/q/.venv/a", "dev/q/new", "other/new", ".venv2/a", "my.venv/b", "notes.tmp"},
			want:             []string{".venv2/a", "dev/q/new", "my.venv/b", "other/new"},
		},
		{
			name:             "dot pattern does not skip the walk root",
			ignores:          "(?d).*\n*\n",
			files:            []string{".cache/item", "visible"},
			want:             []string{"visible"},
			blocksModeChange: true,
		},
		{
			name:    "only ignored files and selected files",
			ignores: selective,
			files:   []string{"file.tmp", "dev/p/selected", "dev/q/node_modules", "dev/q/.venv/notes.tmp", ".stfolder/marker"},
		},
		{
			name:             "only local copy inside an ignored directory",
			ignores:          selective,
			files:            []string{"dev/q/.venv/a"},
			blocksModeChange: true,
		},
		{
			name:             "new file in unselected directory",
			ignores:          selective,
			files:            []string{"dev/q/new"},
			want:             []string{"dev/q/new"},
			blocksModeChange: true,
		},
		{
			name:    "not selective",
			ignores: "(?d).venv\n",
			files:   []string{".venv/a", "other/new"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, name := range tc.files {
				path := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(name), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(root, ignoreFileName), []byte(tc.ignores), 0600); err != nil {
				t.Fatal(err)
			}
			cfg := config.New(protocol.EmptyDeviceID)
			cfg.Folders = []config.FolderConfiguration{{ID: "test", Path: root, FilesystemType: config.FilesystemTypeBasic}}
			wrapper := config.Wrap(filepath.Join(t.TempDir(), "config.xml"), cfg, protocol.EmptyDeviceID, events.NoopLogger)
			folder := &Folder{client: &Client{config: wrapper}, FolderID: "test"}

			files, err := folder.ExtraneousFiles()
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(files.data)
			if !slices.Equal(files.data, tc.want) {
				t.Errorf("ExtraneousFiles = %v, want %v", files.data, tc.want)
			}
			hasExtra, err := folder.HasExtraneousFiles()
			if err != nil {
				t.Fatal(err)
			}
			if hasExtra != (len(tc.want) > 0) {
				t.Errorf("HasExtraneousFiles = %t, want %t", hasExtra, len(tc.want) > 0)
			}
			blocked, err := folder.HasFilesBlockingModeChange()
			if err != nil {
				t.Fatal(err)
			}
			if blocked != tc.blocksModeChange {
				t.Errorf("HasFilesBlockingModeChange = %t, want %t", blocked, tc.blocksModeChange)
			}
		})
	}
}
