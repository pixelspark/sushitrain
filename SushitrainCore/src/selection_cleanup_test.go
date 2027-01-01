package sushitrain

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/syncthing/syncthing/lib/config"
	"github.com/syncthing/syncthing/lib/events"
	"github.com/syncthing/syncthing/lib/locations"
	"github.com/syncthing/syncthing/lib/protocol"
	"github.com/syncthing/syncthing/lib/syncthing"
)

func TestIsPullFinished(t *testing.T) {
	cases := []struct {
		from, to string
		finished bool
	}{
		{"syncing", "idle", true},
		{"sync-preparing", "idle", true}, // e.g. when only deleting items
		{"sync-waiting", "idle", false},  // the pull is about to start
		{"scanning", "idle", false},
		{"starting", "idle", false},
		{"error", "idle", false},
		{"", "idle", false},
		{"sync-preparing", "syncing", false},
		{"syncing", "error", false},
	}
	for _, tc := range cases {
		if got := isPullFinished(tc.from, tc.to); got != tc.finished {
			t.Errorf("%s -> %s: got %t, want %t", tc.from, tc.to, got, tc.finished)
		}
	}
}

func TestFilterSelectedPathsCount(t *testing.T) {
	sel := newSelection([]string{"(?d).DS_Store", "// comment", "!/a", "!/a/nested", "!/b", "*"})
	if removed := sel.filterSelectedPaths(func(string) bool { return true }); removed != 0 {
		t.Errorf("nothing filtered, but got %d", removed)
	}
	if removed := sel.filterSelectedPaths(func(path string) bool { return path != "a" }); removed != 1 {
		t.Errorf("got %d, want 1", removed)
	}
	if want := []string{"(?d).DS_Store", "!/b", "*"}; !slices.Equal(sel.patterns(), want) {
		t.Errorf("got %q, want %q", sel.patterns(), want)
	}
}

func TestCleanSelectionAfterPullOfRemovedFolder(t *testing.T) {
	client := &Client{
		ctx:    context.Background(),
		config: config.Wrap("", config.New(protocol.EmptyDeviceID), protocol.EmptyDeviceID, events.NoopLogger),
	}
	client.cleanSelectionAfterPull("removed") // Should not panic
}

// Starts a client that does not use the network and is configured with (paused) peers.
func startOfflineClient(t *testing.T, configDir string, filesDir string, peers []protocol.DeviceID) (client *Client, stop func()) {
	t.Helper()
	client = NewClient(configDir, filesDir, false)
	if err := client.Load(false); err != nil {
		t.Fatal(err)
	}
	stop = sync.OnceFunc(func() {
		client.Stop()
		client.appLock.Unlock() // Not released by Stop
	})
	t.Cleanup(stop)

	err := client.changeConfiguration(func(cfg *config.Configuration) {
		cfg.Options.RawListenAddresses = []string{"tcp://127.0.0.1:0"}
		cfg.Options.GlobalAnnEnabled = false
		cfg.Options.LocalAnnEnabled = false
		cfg.Options.RelaysEnabled = false
		cfg.Options.NATEnabled = false
		cfg.Options.StunKeepaliveStartS = 0
		for _, peer := range peers {
			cfg.SetDevice(config.DeviceConfiguration{DeviceID: peer, Paused: true, Addresses: []string{"tcp://127.0.0.1:1"}})
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	return client, stop
}

func waitUntil(t *testing.T, what string, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !condition(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
	}
}

// Runs an actual Syncthing instance. Peers never connect, their index is written to the database directly.
func TestSelectionCleanupAfterSync(t *testing.T) {
	logger := slog.Default()
	defer slog.SetDefault(logger) // Replaced by NewClient

	const folderID = "test"
	configDir, filesDir := t.TempDir(), t.TempDir()
	root := filepath.Join(filesDir, folderID)
	ignoreFile := filepath.Join(root, ignoreFileName)
	peerA, peerB := protocol.NewDeviceID([]byte("a")), protocol.NewDeviceID([]byte("b"))
	peers := []protocol.DeviceID{peerA, peerB}

	// First run: create a selective folder with some selected files
	client, stop := startOfflineClient(t, configDir, filesDir, peers)
	if err := client.AddFolder(folderID, "", "", true, false); err != nil {
		t.Fatal(err)
	}
	fld := client.FolderWithID(folderID)
	for _, peer := range peers {
		if err := fld.ShareWithDevice(peer.String(), true, ""); err != nil {
			t.Fatal(err)
		}
	}
	names := []string{"deleted-everywhere", "deleted-here", "deleted-by-a", "kept"}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, "files are selected", func() bool {
		return client.FolderWithID(folderID).SetLocalPathsExplicitlySelected(List(names)) == nil
	})
	infos := make(map[string]protocol.FileInfo)
	waitUntil(t, "files are scanned", func() bool {
		for _, name := range names {
			info, ok, err := client.app.Internals.GlobalFileInfo(folderID, name)
			if err != nil || !ok {
				return false
			}
			infos[name] = info
		}
		return true
	})
	stop()

	// While the app is not running, delete one file here and let the peers send their index. Peer A deleted two files, but
	// peer B still has one of those. Both still have the file that was deleted here.
	if err := os.Remove(filepath.Join(root, "deleted-here")); err != nil {
		t.Fatal(err)
	}
	deletedBy := func(peer protocol.DeviceID, info protocol.FileInfo) protocol.FileInfo {
		info.SetDeleted(peer.Short())
		return info
	}
	indexes := map[protocol.DeviceID][]protocol.FileInfo{
		peerA: {deletedBy(peerA, infos["deleted-everywhere"]), infos["deleted-here"], deletedBy(peerA, infos["deleted-by-a"]), infos["kept"]},
		peerB: {deletedBy(peerA, infos["deleted-everywhere"]), infos["deleted-here"], infos["deleted-by-a"], infos["kept"]},
	}
	db, err := syncthing.OpenDatabase(locations.Get(locations.Database), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for peer, files := range indexes {
		for idx := range files {
			files[idx].Sequence = int64(idx + 1)
		}
		if err := db.Update(folderID, peer, files); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Second run: the deletions by peer A are applied, after which the selection is cleaned up without further action
	client, _ = startOfflineClient(t, configDir, filesDir, peers)
	fld = client.FolderWithID(folderID)
	selected := func() []string {
		selection, err := fld.readSelectiveSelection()
		if err != nil {
			t.Fatal(err)
		}
		return slices.Sorted(slices.Values(selection.selectedPaths()))
	}
	waitUntil(t, "the selection is cleaned up", func() bool {
		return !slices.Contains(selected(), "deleted-everywhere")
	})
	want := []string{"deleted-by-a", "deleted-here", "kept"}
	if got := selected(); !slices.Equal(got, want) {
		t.Fatalf("selected %q after cleanup, want %q", got, want)
	}

	// The deletions that peers did not receive yet must survive a scan with the new ignores
	if err := client.app.Internals.ScanFolderSubdirs(folderID, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"deleted-here", "deleted-by-a"} {
		if _, err := os.Lstat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Errorf("%s should not exist locally: %v", name, err)
		}
		if info, ok, err := client.app.Internals.GlobalFileInfo(folderID, name); err != nil || !ok || !info.IsDeleted() {
			t.Errorf("deletion of %s was lost: ok=%t err=%v info=%v", name, ok, err, info)
		}
		needed, err := fld.FilesNeededBy(peerB.String())
		if err != nil || !slices.Contains(needed.data, name) {
			t.Errorf("peer does not need the deletion of %s anymore: %v %v", name, needed, err)
		}
	}

	// Nothing to remove now, so the file must not be written, not even to remove the comment
	contents := []byte("// comment\n!/deleted-by-a\n!/deleted-here\n!/kept\n*\n")
	if err := os.WriteFile(ignoreFile, contents, 0600); err != nil {
		t.Fatal(err)
	}
	if err := fld.removeSuperfluousSelectionEntries(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(ignoreFile); err != nil || !slices.Equal(got, contents) {
		t.Errorf("ignore file was written without a reason: %q %v", got, err)
	}

	// Selection changes at the same time as a cleanup must all be retained
	contents = []byte("!/deleted-everywhere\n!/deleted-here\n!/kept\n*\n")
	if err := os.WriteFile(ignoreFile, contents, 0600); err != nil {
		t.Fatal(err)
	}
	want = []string{"deleted-here", "kept"}
	var wg sync.WaitGroup
	for idx := range 25 {
		name := fmt.Sprintf("new-%02d", idx)
		want = append(want, name)
		wg.Go(func() {
			_, err := client.FolderWithID(folderID).changeSelection(func(sel *selection) error {
				return sel.setExplicitlySelected(map[string]bool{name: true})
			})
			if err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if err := client.FolderWithID(folderID).removeSuperfluousSelectionEntries(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := selected(); !slices.Equal(got, want) {
		t.Errorf("selected %q after concurrent changes, want %q", got, want)
	}
}
