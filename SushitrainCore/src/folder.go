// Copyright (C) 2024-2026 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
package sushitrain

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/syncthing/syncthing/lib/config"
	"github.com/syncthing/syncthing/lib/fs"
	"github.com/syncthing/syncthing/lib/ignore"
	"github.com/syncthing/syncthing/lib/ignore/ignoreresult"
	"github.com/syncthing/syncthing/lib/model"
	"github.com/syncthing/syncthing/lib/osutil"
	"github.com/syncthing/syncthing/lib/protocol"
)

const (
	ignoreFileName  string = ".stignore"
	versionsDirName string = ".stversions"
)

const (
	VersioningTypeNone      = ""
	VersioningTypeSimple    = "simple"
	VersioningTypeTrashcan  = "trashcan"
	VersioningTypeStaggered = "staggered"
	VersioningTypeExternal  = "external"
)

type CachedIgnore struct {
	matcher *ignore.Matcher
	modTime time.Time
}

type Folder struct {
	client       *Client
	FolderID     string
	cachedIgnore CachedIgnore
}

func (fld *Folder) folderConfiguration() *config.FolderConfiguration {
	folders := fld.client.config.Folders()
	folderInfo, ok := folders[fld.FolderID]
	if !ok {
		return nil
	}
	return &folderInfo
}

func (fld *Folder) RescanSubdirectory(path string) error {
	go func() {
		slog.Info("rescan folder", "folderID", fld.FolderID, "subdirectory", path)
		fld.client.app.Internals.ScanFolderSubdirs(fld.FolderID, []string{path})
	}()
	return nil
}

func (fld *Folder) Rescan() error {
	go func() {
		slog.Info("rescan", "folder", fld.FolderID)
		fld.client.app.Internals.ScanFolderSubdirs(fld.FolderID, nil)
	}()
	return nil
}

func (fld *Folder) RescanIntervalSeconds() int {
	fc := fld.folderConfiguration()
	if fc == nil {
		return 0
	}

	return fc.RescanIntervalS
}

func (fld *Folder) SetRescanInterval(seconds int) error {
	return fld.changeFolderConfiguration(func(config *config.FolderConfiguration) {
		config.RescanIntervalS = seconds
	})
}

func (fld *Folder) WatcherDelaySeconds() int {
	fc := fld.folderConfiguration()
	if fc == nil {
		return 0
	}

	return int(fc.FSWatcherDelayS)
}

func (fld *Folder) SetWatcherDelaySeconds(seconds int) error {
	return fld.changeFolderConfiguration(func(config *config.FolderConfiguration) {
		config.FSWatcherDelayS = float64(seconds)
	})
}

func (fld *Folder) Unlink() error {
	fc := fld.folderConfiguration()
	if fc == nil {
		return errors.New("folder does not exist")
	}
	err := fld.client.changeConfiguration(func(cfg *config.Configuration) {
		folders := make([]config.FolderConfiguration, 0)
		for _, fc := range cfg.Folders {
			if fc.ID != fld.FolderID {
				folders = append(folders, fc)
			}
		}
		cfg.Folders = folders
	})

	if err != nil {
		return err
	}

	return nil
}

func (fld *Folder) filesystem() (fs.Filesystem, error) {
	fc := fld.folderConfiguration()
	if fc == nil {
		return nil, errors.New("folder does not exist")
	}
	return fc.Filesystem(), nil
}

func (fld *Folder) Remove() error {
	ffs, err := fld.filesystem()
	if err != nil {
		return err
	}

	if fld.IsTrashEnabled() {
		// Stop the folder before moving its root. Keep its configuration until
		// trashing succeeds, so failures remain visible and the user can retry.
		if err := fld.SetPaused(true); err != nil {
			return err
		}
		if err := ffs.RemoveAll(""); err != nil {
			return fmt.Errorf("folder remains paused; could not move it to Trash: %w", err)
		}
		return fld.Unlink()
	}

	err = fld.Unlink()
	if err != nil {
		return err
	}

	// Remove local copy
	return ffs.RemoveAll("")
}

func (fld *Folder) Exists() bool {
	return fld.folderConfiguration() != nil
}

func (fld *Folder) IsPaused() bool {
	fc := fld.folderConfiguration()
	if fc == nil {
		return false
	}

	return fld.folderConfiguration().Paused
}

func (fld *Folder) SetPaused(paused bool) error {
	return fld.changeFolderConfiguration(func(config *config.FolderConfiguration) {
		config.Paused = paused
	})
}

func (fld *Folder) IsWatcherEnabled() bool {
	fc := fld.folderConfiguration()
	if fc == nil {
		return false
	}

	return fld.folderConfiguration().FSWatcherEnabled
}

func (fld *Folder) SetWatcherEnabled(enabled bool) error {
	return fld.changeFolderConfiguration(func(config *config.FolderConfiguration) {
		config.FSWatcherEnabled = enabled
	})
}

// See documentation; -1 means 'automatically determined number', 0 means disabled.
func (fld *Folder) MaxConflicts() int {
	fc := fld.folderConfiguration()
	if fc == nil {
		return -1
	}

	return fld.folderConfiguration().MaxConflicts
}

func (fld *Folder) SetMaxConflicts(mx int) error {
	return fld.changeFolderConfiguration(func(config *config.FolderConfiguration) {
		config.MaxConflicts = mx
	})
}

func (fld *Folder) VersioningType() string {
	fc := fld.folderConfiguration()
	if fc == nil {
		return ""
	}

	return fc.Versioning.Type
}

func (fld *Folder) VersioningParam(name string) string {
	fc := fld.folderConfiguration()
	if fc == nil || fc.Versioning.Params == nil {
		return ""
	}

	return fc.Versioning.Params[name]
}

func (fld *Folder) VersioningCleanupIntervalSeconds() int {
	fc := fld.folderConfiguration()
	if fc == nil {
		return 0
	}

	return fc.Versioning.CleanupIntervalS
}

func (fld *Folder) VersioningPath() string {
	fc := fld.folderConfiguration()
	if fc == nil || fc.Versioning.Type == "" {
		return ""
	}

	ffs := fc.Filesystem()
	if fc.Versioning.FSPath == "" {
		return filepath.Join(ffs.URI(), versionsDirName)
	}

	if fc.Versioning.FSType == config.FilesystemTypeBasic {
		path, err := fs.ExpandTilde(fc.Versioning.FSPath)
		if err != nil {
			path = fc.Versioning.FSPath
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(ffs.URI(), path)
		}
		return path
	}

	return ""
}

func (fld *Folder) SetVersioning(versioningType string, keep int, cleanoutDays int, maxAgeDays int, cleanupIntervalSeconds int) error {
	return fld.changeFolderConfiguration(func(fc *config.FolderConfiguration) {
		if versioningType == VersioningTypeNone {
			fc.Versioning.Reset()
			return
		}

		params := make(map[string]string)
		switch versioningType {
		case VersioningTypeSimple:
			params["keep"] = fmt.Sprintf("%d", keep)
			params["cleanoutDays"] = fmt.Sprintf("%d", cleanoutDays)
		case VersioningTypeTrashcan:
			params["cleanoutDays"] = fmt.Sprintf("%d", cleanoutDays)
		case VersioningTypeStaggered:
			params["maxAge"] = fmt.Sprintf("%d", maxAgeDays*24*60*60)
		default:
			return
		}

		fc.Versioning.Type = versioningType
		fc.Versioning.Params = params
		fc.Versioning.CleanupIntervalS = cleanupIntervalSeconds
		fc.Versioning.FSPath = ""
		fc.Versioning.FSType = config.FilesystemTypeBasic
	})
}

func (fld *Folder) State() (string, error) {
	if fld.client.app == nil {
		return "", nil
	}
	if fld.client.app.Internals == nil {
		return "", nil
	}

	state, _, err := fld.client.app.Internals.FolderState(fld.FolderID)
	return state, err
}

func (fld *Folder) GetFileInformation(path string) (*Entry, error) {
	if fld.client.app == nil {
		return nil, nil
	}
	if fld.client.app.Internals == nil {
		return nil, nil
	}

	if len(path) == 0 {
		return nil, errors.New("empty path")
	}

	// Strip initial slash
	if path[0] == '/' {
		path = path[1:]
	}

	info, ok, err := fld.client.app.Internals.GlobalFileInfo(fld.FolderID, path)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return &Entry{
		info:   info,
		Folder: fld,
	}, nil
}

func (fld *Folder) listEntries(prefix string, directories bool, recurse bool) ([]*model.TreeEntry, error) {
	if fld.client.app == nil {
		return nil, nil
	}

	if fld.client.app.Internals == nil {
		return nil, nil
	}

	levels := 0
	if recurse {
		levels = -1
	}

	return fld.client.app.Internals.GlobalTree(fld.FolderID, prefix, levels, directories)
}

func flatten(entries []*model.TreeEntry, recurse bool, prefix string) []string {
	newEntries := make([]string, 0)
	for e := range entries {
		entry := entries[e]
		newEntries = append(newEntries, prefix+entry.Name)
		if recurse {
			newEntries = append(newEntries, flatten(entry.Children, recurse, prefix+entry.Name+"/")...)
		}
	}
	return newEntries
}

/*
Returns a list of paths that appear in the folder withn the given prefix, optionally also returning paths for directories,
and optionally recursing. If recursing, the containing directory entries are guaranteed to occur in the list before their
children entries.
*/
func (fld *Folder) List(prefix string, directories bool, recurse bool) (*ListOfStrings, error) {
	entries, err := fld.listEntries(prefix, directories, recurse)
	if err != nil {
		return nil, err
	}

	// Flatten the tree
	names := flatten(entries, recurse, "")
	return List(names), nil
}

func (fld *Folder) ShareWithDevice(deviceID string, toggle bool, encryptionPassword string) error {
	devID, err := protocol.DeviceIDFromString(deviceID)
	if err != nil {
		return err
	}

	err = fld.client.changeConfiguration(func(cfg *config.Configuration) {
		fc := fld.folderConfiguration()
		if fc == nil {
			return
		}

		devices := make([]config.FolderDeviceConfiguration, 0)
		for _, fc := range fc.Devices {
			if fc.DeviceID != devID {
				devices = append(devices, fc)
			}
		}
		fc.Devices = devices

		if toggle {
			fc.Devices = append(fc.Devices, config.FolderDeviceConfiguration{
				DeviceID:           devID,
				EncryptionPassword: encryptionPassword,
			})
		}

		cfg.SetFolder(*fc)
	})
	return err
}

func (fld *Folder) sharedWith() ([]protocol.DeviceID, error) {
	fc := fld.folderConfiguration()
	if fc == nil {
		return nil, errors.New("folder configuration does not exist")
	}

	return fc.DeviceIDs(), nil
}

func (fld *Folder) IsSharedWithDeviceID(deviceID string) bool {
	devIDs, err := fld.sharedWith()
	if err != nil {
		return false
	}

	for _, devID := range devIDs {
		if devID.String() == deviceID {
			return true
		}
	}
	return false
}

func (fld *Folder) SharedWithDeviceIDs() *ListOfStrings {
	devIDs, err := fld.sharedWith()
	if err != nil {
		return nil
	}

	return List(Map(devIDs, func(di protocol.DeviceID) string {
		return di.String()
	}))
}

func (fld *Folder) SharedEncryptedWithDeviceIDs() *ListOfStrings {
	fc := fld.folderConfiguration()
	if fc == nil {
		return nil
	}
	var dis = make([]string, 0)

	for _, dfc := range fc.Devices {
		if len(dfc.EncryptionPassword) > 0 {
			dis = append(dis, dfc.DeviceID.String())
		}
	}

	return List(dis)
}

func (fld *Folder) EncryptionPasswordFor(peer string) string {
	did, err := protocol.DeviceIDFromString(peer)
	if err != nil {
		return ""
	}

	fc := fld.folderConfiguration()
	if fc == nil {
		return ""
	}

	for _, dfc := range fc.Devices {
		if dfc.DeviceID == did {
			return dfc.EncryptionPassword
		}
	}
	return ""
}

func (fld *Folder) ConnectedPeerCount() int {
	fc := fld.folderConfiguration()
	if fc == nil {
		return 0
	}

	devIDs := fld.folderConfiguration().DeviceIDs()
	connected := 0
	for _, devID := range devIDs {
		if devID == fld.client.deviceID() {
			continue
		}
		if fld.client.app.Internals.IsConnectedTo(devID) {
			connected++
		}
	}
	return connected
}

func (fld *Folder) Group() string {
	fc := fld.folderConfiguration()
	if fc == nil {
		return ""
	}
	return fc.Group
}

func (fld *Folder) SetGroup(group string) error {
	return fld.changeFolderConfiguration(func(config *config.FolderConfiguration) {
		config.Group = group
	})
}

func (fld *Folder) Label() string {
	fc := fld.folderConfiguration()
	if fc == nil {
		return ""
	}
	return fc.Label
}

func (fld *Folder) SetLabel(label string) error {
	return fld.changeFolderConfiguration(func(config *config.FolderConfiguration) {
		config.Label = label
	})
}

var (
	errNoClient             = errors.New("client not started up yet")
	errFolderConfigNotFound = errors.New("folder config not founnd")
)

func (fld *Folder) whilePaused(block func() error) error {
	pausedBefore := fld.IsPaused()
	if !pausedBefore {
		err := fld.SetPaused(true)
		if err != nil {
			return err
		}
		defer fld.SetPaused(pausedBefore)
	}
	return block()
}

func (fld *Folder) SetSelective(selective bool) error {
	slog.Info("SetSelective", "folder", fld.FolderID, "selective", selective)
	if fld.client.app == nil || fld.client.app.Internals == nil {
		return errNoClient
	}
	fld.cachedIgnore.matcher = nil // Purge our cache

	return fld.whilePaused(func() error {
		_, err := fld.changeSelection(func(selection *selection) error {
			return selection.setSelective(selective)
		})
		return err
	})
}

// This deselects all files, but (importantly) keeps global ignore patterns
func (fld *Folder) ClearSelection(keepLastCopy bool) error {
	_, err := fld.changeSelection(func(selection *selection) error {
		if !selection.isSelectiveIgnore() {
			return errors.New("folder is not a selective sync folder")
		}

		selection.filterSelectedPaths(func(path string) bool {
			// Deselect all
			return false
		})
		return nil
	})

	if err != nil {
		return err
	}

	return fld.CleanSelection(keepLastCopy)
}

func (fld *Folder) SelectedPaths(onlyExisting bool) (*ListOfStrings, error) {
	fc := fld.folderConfiguration()
	if fc == nil {
		return nil, errors.New("folder does not exist")
	}

	if fld.client.app == nil || fld.client.app.Internals == nil {
		return nil, errNoClient
	}

	lines, _, err := fld.client.app.Internals.Ignores(fld.FolderID)
	if err != nil {
		return nil, err
	}

	selection := newSelection(lines)
	paths := selection.selectedPaths()

	if onlyExisting {
		ffs, err := fld.filesystem()
		if err != nil {
			return nil, err
		}
		paths = Filter(paths, func(path string) bool {
			_, statErr := ffs.Lstat(path)
			return statErr == nil
		})
	}
	return &ListOfStrings{data: paths}, nil
}

const (
	FolderTypeSendReceive      = "sendrecieve"
	FolderTypeReceiveOnly      = "receiveonly"
	FolderTypeSendOnly         = "sendonly"
	FolderTypeReceiveEncrypted = "receiveencrypted"
)

func (fld *Folder) FolderType() string {
	fc := fld.folderConfiguration()
	if fc == nil {
		return ""
	}

	switch fc.Type {
	case config.FolderTypeReceiveOnly:
		return FolderTypeReceiveOnly
	case config.FolderTypeSendReceive:
		return FolderTypeSendReceive
	case config.FolderTypeSendOnly:
		return FolderTypeSendOnly
	case config.FolderTypeReceiveEncrypted:
		return FolderTypeReceiveEncrypted
	default:
		return ""
	}
}

// Returns true when this folder is 'external', i.e. some other app's folder
func (fld *Folder) IsExternal() (bool, error) {
	fc := fld.folderConfiguration()
	if fc == nil {
		return false, errors.New("cannot obtain folder configuration")
	}

	defaultPath := path.Join(fld.client.filesPath, fld.FolderID)
	return defaultPath != fc.Path, nil
}

func (fld *Folder) Path() string {
	fc := fld.folderConfiguration()
	if fc == nil {
		return ""
	}
	return fc.Path
}

func (fld *Folder) SetPath(path string) error {
	return fld.changeFolderConfiguration(func(config *config.FolderConfiguration) {
		config.Path = path
	})
}

func (fld *Folder) FilesystemType() string {
	fc := fld.folderConfiguration()
	if fc == nil {
		return ""
	}
	return fc.FilesystemType.String()
}

func (fld *Folder) SetFolderType(folderType string) error {
	return fld.changeFolderConfiguration(func(fc *config.FolderConfiguration) {
		switch folderType {
		case FolderTypeReceiveOnly:
			fc.Type = config.FolderTypeReceiveOnly
		case FolderTypeSendReceive:
			fc.Type = config.FolderTypeSendReceive
		case FolderTypeSendOnly:
			fc.Type = config.FolderTypeSendOnly
		case FolderTypeReceiveEncrypted:
			fc.Type = config.FolderTypeReceiveEncrypted
		default:
			// Don't change
			return
		}
	})
}

// IsSelective reports whether the folder is selective, or an error if its mode is unknown.
func (fld *Folder) IsSelective() (bool, error) {
	if fld.client == nil || fld.client.app == nil || fld.client.app.Internals == nil {
		return false, errNoClient
	}
	fc := fld.folderConfiguration()
	if fc == nil {
		return false, errors.New("folder does not exist")
	}
	// These folder types never apply selective synchronization.
	if fc.Type == config.FolderTypeSendOnly || fc.Type == config.FolderTypeReceiveEncrypted {
		return false, nil
	}
	ignores, err := fld.loadIgnores()
	if err != nil {
		return false, err
	}
	return newSelection(ignores.Lines()).isSelectiveIgnore(), nil
}

func (fld *Folder) LocalNativePath() (string, error) {
	fc := fld.folderConfiguration()
	if fc == nil {
		return "", errors.New("folder does not exist")
	}

	// This is a bit of a hack, according to similar code in model.warnAboutOverwritingProtectedFiles :-)
	ffs := fld.folderConfiguration().Filesystem()
	if ffs.Type() != fs.FilesystemTypeBasic {
		return "", errors.New("unsupported FS type")
	}
	return ffs.URI(), nil
}

func (fld *Folder) loadIgnores() (*ignore.Matcher, error) {
	cfg := fld.folderConfiguration()
	if cfg == nil {
		return nil, errors.New("folder does not exist")
	}

	return loadIgnoreMatcher(cfg.Filesystem(), &fld.cachedIgnore)
}

// Reads the ignore file without using the cache, which is shared with callers that do not hold the selection lock. Use this
// for changing the ignore file.
func (fld *Folder) readIgnores() (*ignore.Matcher, error) {
	ffs, err := fld.filesystem()
	if err != nil {
		return nil, err
	}
	return loadIgnoreMatcher(ffs, &CachedIgnore{})
}

func loadIgnoreMatcher(ffs fs.Filesystem, cache *CachedIgnore) (*ignore.Matcher, error) {
	stat, statErr := ffs.Lstat(ignoreFileName)
	if statErr != nil && !fs.IsNotExist(statErr) {
		return nil, statErr
	}
	// Metadata can remain readable after permission to open the file is revoked.
	if cache.matcher != nil && statErr == nil && !cache.modTime.IsZero() && stat.ModTime().Equal(cache.modTime) {
		file, err := ffs.OpenFile(ignoreFileName, fs.OptReadOnly|fs.OptFollow, 0o666)
		if err != nil {
			return nil, err
		}
		if err := file.Close(); err != nil {
			return nil, err
		}
		return cache.matcher, nil
	}

	ignores := ignore.New(ffs)
	if err := ignores.Load(ignoreFileName); err != nil {
		if !fs.IsNotExist(err) {
			return nil, err
		}
		// ENOENT can mean the root is missing, not just the ignore file.
		if _, rootErr := ffs.DirNames("."); rootErr != nil {
			return nil, fmt.Errorf("cannot read folder root: %w", rootErr)
		}
		// Only forgive absence of the top-level ignore file, never a load error
		// for a file that exists (for example a missing include or dangling link).
		if _, checkErr := ffs.Lstat(ignoreFileName); !fs.IsNotExist(checkErr) {
			return nil, err
		}
		*cache = CachedIgnore{}
		return ignores, nil
	}
	if statErr == nil {
		cache.modTime = stat.ModTime()
		cache.matcher = ignores
	}
	return ignores, nil
}

func (fld *Folder) ExtraneousFiles() (*ListOfStrings, error) {
	return fld.extraneousFiles(false)
}

func (fld *Folder) HasExtraneousFiles() (bool, error) {
	files, err := fld.extraneousFiles(true)
	if err != nil {
		return false, err
	}
	return files.Count() > 0, nil
}

// List of files that are not selected but exist locally. When stopAtOne = true, return after finding just one file
func (fld *Folder) extraneousFiles(stopAtOne bool) (*ListOfStrings, error) {
	cfg := fld.folderConfiguration()

	if cfg == nil {
		return nil, errors.New("folder does not exist")
	}

	ignores, err := fld.loadIgnores()
	if err != nil {
		return nil, err
	}

	return fld.client.extraneousFiles(cfg.Filesystem(), ignores, cfg.MarkerName, stopAtOne)
}

func (clt *Client) extraneousFiles(ffs fs.Filesystem, ignores *ignore.Matcher, markerName string, stopAtOne bool) (*ListOfStrings, error) {
	selection := newSelection(ignores.Lines())

	// Can't have extraneous files when you are not a selective ignore folder
	if !selection.isSelectiveIgnore() {
		return &ListOfStrings{}, nil
	}

	// Selective folders can have global ignores. If a file is ignored due to one of those rules, do not report it as
	// extraneous, but keep ignoring it.
	alwaysIgnoreGlobs, err := selection.globalIgnoreGlobs()
	if err != nil {
		return nil, fmt.Errorf("in globalIgnoreGlobs: %w", err)
	}

	extraFiles := make([]string, 0)
	foundOneError := errors.New("found one")
	err = ffs.Walk("", func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			slog.Error("walking", "path", path, "error", err)
			return nil
		}

		// Never report Syncthing's private files, or descend into private directories.
		isMarker := markerName != "" && (path == markerName || strings.HasPrefix(path, markerName+string(filepath.Separator)))
		if fs.IsInternal(path) || fs.IsTemporary(path) || isMarker {
			if info.IsDir() {
				return fs.SkipDir
			}
			return nil
		}

		// Ignore directories, only files count
		if info.IsDir() {
			return nil
		}

		// Ignore whatever is on the 'extraneous ignore' list (used to ignore .DS_Store and similar)
		if clt.isExtraneousIgnored(filepath.Base(path)) {
			return nil
		}

		// Ignore anything that is ignored by global ignore patterns in a selective folder
		for _, globPattern := range alwaysIgnoreGlobs {
			if globPattern.Match(path) {
				return nil
			}
		}

		// Check ignore status
		result := ignores.Match(path)
		if result.IsIgnored() {
			extraFiles = append(extraFiles, path)
			if stopAtOne {
				return foundOneError
			}
		}
		return nil
	})

	if err != nil && err != foundOneError {
		return nil, err
	}

	list := ListOfStrings{data: extraFiles}
	return &list, nil
}

// Remove ignored files from the local working copy. When keepLastCopy is true,
// only remove files that a connected peer can supply in full.
func (fld *Folder) CleanSelection(keepLastCopy bool) error {
	return fld.whilePaused(func() error {
		// Make sure the initial scan has finished (ScanFolders is blocking)
		fld.client.app.Internals.ScanFolderSubdirs(fld.FolderID, []string{""})

		cfg := fld.folderConfiguration()
		if cfg == nil {
			return errors.New("folder does not exist")
		}
		ignores, err := fld.loadIgnores()
		if err != nil {
			return err
		}
		return cleanSelection(cfg.Filesystem(), ignores, cfg.MarkerName, keepLastCopy, func(path string) (bool, error) {
			entry, err := fld.GetFileInformation(path)
			if err != nil {
				return false, err
			}
			if entry == nil || entry.IsDeleted() {
				return false, nil
			}
			peers, err := entry.PeersWithFullCopy()
			if err != nil {
				return false, err
			}
			return peers.Count() > 0, nil
		})
	})
}

func cleanSelection(ffs fs.Filesystem, ignores *ignore.Matcher, markerName string, keepLastCopy bool, hasPeerCopy func(string) (bool, error)) error {
	var files, directories []string
	err := ffs.Walk("", func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if path == "." || path == "" {
			return nil
		}
		if fs.IsInternal(path) || path == ignoreFileName || (markerName != "" && strings.HasPrefix(path, markerName)) {
			if info.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !ignores.Match(path).IsIgnored() {
			return nil
		}
		// Never remove directories recursively: every child needs its own check,
		// including local files absent from the global index.
		if info.IsDir() {
			directories = append(directories, path)
			return nil
		}
		if keepLastCopy {
			available, err := hasPeerCopy(path)
			if err != nil {
				return err
			}
			if !available {
				return nil
			}
		}
		files = append(files, path)
		return nil
	})
	if err != nil {
		return err
	}
	for _, path := range files {
		if err := ffs.Remove(path); err != nil && !fs.IsNotExist(err) {
			return err
		}
	}
	sort.Strings(directories)
	slices.Reverse(directories)
	for _, path := range directories {
		children, err := ffs.DirNames(path)
		if fs.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if len(children) == 0 {
			if err := ffs.Remove(path); err != nil && !fs.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}

func deleteEmptyParentDirectories(ffs fs.Filesystem, path string) {
	// Try to delete parent directories that are empty
	pathParts := fs.PathComponents(path)
	if len(pathParts) > 1 {
		for pathIndex := len(pathParts) - 2; pathIndex >= 0; pathIndex-- {
			dirPath := strings.Join(pathParts[0:pathIndex+1], string(fs.PathSeparator))
			ffs.Remove(dirPath) // Will only remove directories when empty
		}
	}
}

func (fld *Folder) RemoveSuperfluousSelectionEntries() error {
	state, err := fld.State()
	if err != nil {
		return err
	}
	if state != "idle" && state != "syncing" {
		return errors.New("cannot remove superfluous selection entries when not idle or syncing")
	}
	return fld.removeSuperfluousSelectionEntries()
}

// Removes the selection of deleted items (see isSelectionSuperfluous and withoutPendingDeletions). The ignore file is only
// written when there is something to remove, because writing it always triggers a scan. Unlike changes made by the user,
// this can also be done while the folder is scanning: the write is atomic and Syncthing schedules another scan.
func (fld *Folder) removeSuperfluousSelectionEntries() error {
	ffs, err := fld.filesystem()
	if err != nil {
		return err
	}
	selection, err := fld.readSelectiveSelection()
	if err != nil {
		return err
	}

	// Find out which selection entries we do not need. This can take a while, so do not block selection changes yet.
	superfluous := fld.superfluousSelections(ffs, selection.selectedPaths())
	superfluous, err = fld.withoutPendingDeletions(superfluous)
	if err != nil {
		return err
	}
	if len(superfluous) == 0 {
		return nil
	}

	lock := fld.client.selectionLock(fld.FolderID)
	lock.Lock()
	defer lock.Unlock()

	// The folder may have been paused or removed in the meantime
	state, err := fld.State()
	if err != nil {
		return err
	}
	if state == "" {
		return errors.New("cannot remove superfluous selection entries when the folder is not running")
	}

	// The selection and the items themselves may have changed as well
	selection, err = fld.readSelectiveSelection()
	if err != nil {
		return err
	}
	superfluous = fld.superfluousSelections(ffs, superfluous)
	removed := selection.filterSelectedPaths(func(path string) bool {
		return !slices.Contains(superfluous, path)
	})
	if removed == 0 {
		return nil
	}

	slog.Info("removing selection of deleted items", "folder", fld.FolderID, "paths", superfluous)

	// Save new ignores (this triggers a reload of ignores and eventually a scan)
	err = fld.client.app.Internals.SetIgnores(fld.FolderID, selection.patterns())
	if err != nil {
		return err
	}
	fld.cachedIgnore.matcher = nil // Purge our cache
	return nil
}

// Reads the current selection from the ignore file. Returns an error when the folder is not selective.
func (fld *Folder) readSelectiveSelection() (*selection, error) {
	ignores, err := fld.readIgnores()
	if err != nil {
		return nil, err
	}
	selection := newSelection(ignores.Lines())
	if !selection.isSelectiveIgnore() {
		return nil, errors.New("folder is not a selective folder")
	}
	return selection, nil
}

// Returns those of the selected `paths` for which isSelectionSuperfluous holds. When in doubt, a path is left out.
func (fld *Folder) superfluousSelections(ffs fs.Filesystem, paths []string) []string {
	return Filter(paths, func(path string) bool {
		superfluous, err := isSelectionSuperfluous(ffs, path, func(path string) (protocol.FileInfo, bool, error) {
			return fld.client.app.Internals.GlobalFileInfo(fld.FolderID, path)
		})
		if err != nil {
			slog.Warn("cannot determine whether selection is superfluous, keeping it", "path", path, "cause", err)
			return false
		}
		return superfluous
	})
}

// Returns `paths` without the items whose deletion still has to reach another device. Deselecting an item makes
// Syncthing ignore it, and it then no longer announces the deletion as valid: a device that did not receive the deletion
// yet would keep its copy, which could then even become the global version again.
func (fld *Folder) withoutPendingDeletions(paths []string) ([]string, error) {
	devIDs, err := fld.sharedWith()
	if err != nil {
		return nil, err
	}

	for _, devID := range devIDs {
		if devID == fld.client.deviceID() {
			continue
		}

		// Listing the needed files is expensive when a device needs many, so first check if it needs any deletions
		if len(paths) == 0 {
			break
		}
		need, err := fld.client.app.Internals.NeedSize(fld.FolderID, devID)
		if err != nil {
			return nil, err
		}
		if need.Deleted == 0 {
			continue
		}

		// Do not use pages here: when the device is syncing in the meantime, items move between pages and could be missed
		needed, err := fld.client.app.Internals.RemoteNeedFolderFiles(fld.FolderID, devID, 1, 0)
		if err != nil {
			return nil, err
		}
		paths = withoutNeededItems(paths, Map(needed, func(fi protocol.FileInfo) string {
			return fi.FileName()
		}))
	}
	return paths, nil
}

// Returns the `paths` that are not in `needed` and are not a parent directory of an item in `needed`.
func withoutNeededItems(paths []string, needed []string) []string {
	// The database returns names in the native Unicode form, which can differ from the one in the ignore file
	neededOrParent := make(map[string]struct{})
	for _, name := range needed {
		name = filepath.ToSlash(osutil.NormalizedFilename(name))
		for ; name != "." && name != "/"; name = path.Dir(name) {
			if _, ok := neededOrParent[name]; ok {
				break // Parents were added before
			}
			neededOrParent[name] = struct{}{}
		}
	}

	return Filter(paths, func(path string) bool {
		_, ok := neededOrParent[filepath.ToSlash(osutil.NormalizedFilename(path))]
		return !ok
	})
}

// Returns whether the selection of `path` can be removed: only when the item was deleted on other devices and has no
// local copy. A selected item that has not been downloaded yet is kept, and so is a path that is missing from the
// global index, because the index from peers may not have arrived yet (for example right after adding the folder).
func isSelectionSuperfluous(ffs fs.Filesystem, path string, globalFileInfo func(string) (protocol.FileInfo, bool, error)) (bool, error) {
	_, err := ffs.Lstat(osutil.NativeFilename(path))
	if err == nil {
		return false, nil
	}
	if !fs.IsNotExist(err) {
		return false, err
	}

	info, ok, err := globalFileInfo(path)
	if err != nil {
		return false, err
	}
	return ok && info.IsDeleted(), nil
}

// Remove empty, ignored directories that exist locally in selective folders
func (fld *Folder) RemoveSuperfluousSubdirectories() error {
	selective, err := fld.IsSelective()
	if err != nil {
		return err
	}
	if !selective {
		return errors.New("Folder is not selective")
	}

	ffs := fld.folderConfiguration().Filesystem()
	return fld.removeRedundantChildren(ffs, "", true)
}

func (fld *Folder) removeRedundantChildren(ffs fs.Filesystem, path string, directoriesAndAlwaysIgnoredOnly bool) error {
	ignores, err := fld.loadIgnores()
	if err != nil {
		return err
	}

	slog.Info("remove redundant children", "path", path)
	toDelete := make([]string, 0)

	err = ffs.Walk(path, func(childPath string, info fs.FileInfo, err error) error {
		if err != nil {
			return err
		}

		slog.Debug("remove redundant children", "childPath", childPath)

		// Leave internal files alone
		if fs.IsInternal(childPath) || childPath == ignoreFileName {
			slog.Debug("remove redundant children skip, is internal", "childPath", childPath)
			return nil
		}

		// Delete items that match the 'extraneous ignore' list (used to ignore .DS_Store and similar)
		// *also* when directoriesAndAlwaysIgnoredOnly is set!
		if fld.client.isExtraneousIgnored(filepath.Base(childPath)) {
			slog.Info("deleting always ignored extraneous file", "childPath", childPath, "base", filepath.Base(childPath))
			toDelete = append(toDelete, childPath)
			return nil
		}

		if !directoriesAndAlwaysIgnoredOnly || info.IsDir() {
			// Check file ignore status
			ignoreStatus := ignores.Match(childPath)
			if ignoreStatus.IsIgnored() {
				// Check remote availability
				entry, err := fld.GetFileInformation(childPath)
				if err != nil {
					return err
				}

				if entry == nil || entry.IsDeleted() {
					// File is not known in the global index at all. Leave it in place except when it is an empty directory
					if info.IsDir() {
						toDelete = append(toDelete, childPath)
					}
					return nil
				}

				if info.IsRegular() {
					// The global entry may lag behind the file on disk (e.g. an edit that was not scanned yet)
					redundant, err := fld.isLocalCopyRedundant(ffs, childPath)
					if err != nil {
						return err
					}
					if redundant {
						toDelete = append(toDelete, childPath)
					}
					return nil
				}

				lst, err := entry.PeersWithFullCopy()
				if err != nil {
					return err
				}

				if lst.Count() > 0 {
					toDelete = append(toDelete, childPath)
				} else {
					// File is not available elsewhere, skip it
					slog.Info("refusing to delete file because there are no peers with a full copy", "path", childPath)
				}
			}
		}
		return nil
	})

	if err != nil {
		return err
	}

	// Scan complete, sort the list of paths to be deleted from long to short so we can delete them in child-first orer
	sort.Strings(toDelete)
	slices.Reverse(toDelete)

	slog.Info("delete", "toDeleteLen", len(toDelete))

	var deletionErrors []error
	for _, delPath := range toDelete {
		err = ffs.Remove(delPath)
		if err != nil && !fs.IsNotExist(err) {
			// Nonempty directories contain children deliberately retained above.
			// Do not suppress the same error from trashing a file (e.g. a collision).
			if errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST) {
				if info, statErr := ffs.Lstat(delPath); statErr == nil && info.IsDir() {
					continue
				}
			}
			deletionErrors = append(deletionErrors, fmt.Errorf("remove %q: %w", delPath, err))
		}
		deleteEmptyParentDirectories(ffs, delPath)
	}
	return errors.Join(deletionErrors...)
}

// If `path` points to a file, remove it. If `path` points to a subdirectory, delete children that we are reasonably sure
// are also on other devices, then try to remove the subdirectory if empty. Finally, remove any empty parent directories.
func (fld *Folder) deleteLocalFileAndRedundantChildren(path string) error {
	ffs := fld.folderConfiguration().Filesystem()

	stat, err := ffs.Lstat(path)
	if err != nil {
		return err
	}

	// Try to recursively remove children that are ignored and available on other peers
	if stat.IsDir() {
		err = fld.removeRedundantChildren(ffs, path, false)
		if err != nil {
			return err
		}
	} else if stat.IsRegular() {
		// The selection was checked before the ignore file changed, but the file may have been modified since
		redundant, err := fld.isLocalCopyRedundant(ffs, path)
		if err != nil {
			return err
		}
		if !redundant {
			return errLocalCopyNotRedundant
		}
	}

	err = ffs.Remove(path)
	if err != nil {
		return err
	}

	deleteEmptyParentDirectories(ffs, path)
	return nil
}

var errLocalCopyNotRedundant = errors.New("the local copy differs from the version known to other devices, or no connected device has that version in full")

// Reports whether the file on disk is the current global version, using the same size and modification time
// comparison the Syncthing scanner uses to decide that a file has not changed.
func localCopyMatchesGlobal(local fs.FileInfo, global protocol.FileInfo, modTimeWindow time.Duration) bool {
	if !local.IsRegular() || global.IsDeleted() || global.IsInvalid() || global.IsDirectory() || global.IsSymlink() {
		return false
	}
	return local.Size() == global.Size && protocol.ModTimeEqual(local.ModTime(), global.ModTime(), modTimeWindow)
}

// Reports whether the local copy of a file or symlink can be removed without losing data: the file on disk must be
// the current global version, and a connected peer must have that version in full. A local edit that has not been
// scanned yet does not match the global version, and a scanned local edit is not available on any peer.
func (fld *Folder) isLocalCopyRedundant(ffs fs.Filesystem, path string) (bool, error) {
	local, err := ffs.Lstat(path)
	if err != nil {
		return false, err
	}
	cfg := fld.folderConfiguration()
	if cfg == nil {
		return false, errors.New("folder does not exist")
	}
	entry, err := fld.GetFileInformation(path)
	if err != nil {
		return false, err
	}
	matchesGlobal := entry != nil && localCopyMatchesGlobal(local, entry.info, cfg.ModTimeWindow())
	if local.IsSymlink() && entry != nil && entry.info.IsSymlink() && !entry.info.IsDeleted() && !entry.info.IsInvalid() {
		target, err := ffs.ReadSymlink(path)
		if err != nil {
			return false, err
		}
		matchesGlobal = target == string(entry.info.SymlinkTarget)
	}
	if !matchesGlobal {
		slog.Info("refusing to delete file because the local copy is not the global version", "path", path)
		return false, nil
	}
	peers, err := entry.PeersWithFullCopy()
	if err != nil {
		return false, err
	}
	if peers.Count() == 0 {
		slog.Info("refusing to delete file because there are no peers with a full copy", "path", path)
		return false, nil
	}
	return true, nil
}

// Returns the requested selection changes without the deselections of local files that cannot be removed safely.
// Those files stay selected, so local changes keep synchronizing. A directory is refused as a whole if any
// descendant cannot be removed safely; checking only during deletion would leave retained children ignored.
func withoutUnsafeDeselections(ffs fs.Filesystem, paths map[string]bool, isRedundant func(fs.Filesystem, string) (bool, error)) (map[string]bool, []error) {
	allowed := make(map[string]bool, len(paths))
	var refused []error
	for path, selected := range paths {
		if !selected {
			info, err := ffs.Lstat(path)
			if err != nil && !fs.IsNotExist(err) {
				refused = append(refused, fmt.Errorf("not deselecting %q: %w", path, err))
				continue
			}
			if err == nil {
				checkFile := func(filePath string) error {
					redundant, err := isRedundant(ffs, filePath)
					if err != nil {
						return err
					}
					if !redundant {
						return errLocalCopyNotRedundant
					}
					return nil
				}
				if info.IsDir() {
					err = ffs.Walk(path, func(childPath string, childInfo fs.FileInfo, walkErr error) error {
						if walkErr != nil {
							return walkErr
						}
						if childInfo.IsDir() {
							return nil
						}
						if err := checkFile(childPath); err != nil {
							return fmt.Errorf("the subdirectory contains a file that cannot be safely removed (%q): %w", childPath, err)
						}
						return nil
					})
				} else if info.IsRegular() {
					err = checkFile(path)
				}
				if err != nil {
					refused = append(refused, fmt.Errorf("not deselecting %q: %w", path, err))
					continue
				}
			}
		}
		allowed[path] = selected
	}
	return allowed, refused
}

func (fld *Folder) reloadIgnores() error {
	if !fld.IsPaused() {
		err := fld.SetPaused(true)
		if err != nil {
			return err
		}
		fld.SetPaused(false)

		// Force a (minimal) scan. The current implementation also reloads the ignore file here (regardless of the path that is scanned)
		// Note, this could potentially take a while
		err = fld.client.app.Internals.ScanFolderSubdirs(fld.FolderID, []string{ignoreFileName})
		if err != nil {
			return err
		}
	}
	return nil
}

func (fld *Folder) SetExplicitlySelectedJSON(js []byte) error {
	var paths map[string]bool
	if err := json.Unmarshal(js, &paths); err != nil {
		return err
	}
	return fld.setExplicitlySelected(paths)
}

func (fld *Folder) IgnoreLines() (*ListOfStrings, error) {
	// Load ignores from file
	ignores, err := fld.loadIgnores()
	if err != nil {
		return nil, err
	}
	return List(ignores.Lines()), nil
}

// This overwrites the ignore file with the selected lines. Note that this should not be used on selective folders
func (fld *Folder) SetIgnoreLines(lines *ListOfStrings) error {
	lock := fld.client.selectionLock(fld.FolderID)
	lock.Lock()
	defer lock.Unlock()

	selective, modeErr := fld.IsSelective()
	if modeErr != nil {
		return modeErr
	}
	if selective {
		return errors.New("use selective ignore settings for a selective folder")
	}
	if _, err := fld.loadIgnores(); err != nil {
		return err
	}

	slog.Info("set ignore", "lines", len(lines.data))
	fld.cachedIgnore.matcher = nil // Purge our cache

	state, err := fld.State()
	if err != nil {
		return err
	}
	if state != "idle" && state != "syncing" {
		return errors.New("cannot change ignore lines when not idle or syncing")
	}

	// Save new ignores (this triggers a reload of ignores and eventually a scan)
	err = fld.client.app.Internals.SetIgnores(fld.FolderID, lines.data)
	if err != nil {
		return err
	}

	return nil
}

// Returns the list of global ignore patterns in a selective folder
func (fld *Folder) GetSelectiveGlobalIgnorePatterns() (*ListOfStrings, error) {
	// Load ignores from file
	ignores, err := fld.loadIgnores()
	if err != nil {
		return nil, err
	}

	selection := newSelection(ignores.Lines())
	if !selection.isSelectiveIgnore() {
		return nil, errors.New("folder is not a selective folder")
	}

	return List(selection.globalIgnorePatterns()), nil
}

func (fld *Folder) SetSelectiveGlobalIgnorePatterns(patterns *ListOfStrings) error {
	slog.Info("changing selective folder global ignores", "patterns", patterns)
	_, err := fld.changeSelection(func(sel *selection) error {
		if !sel.isSelectiveIgnore() {
			return errors.New("folder is not a selective folder")
		}
		return sel.setGlobalIgnorePatterns(patterns.data)
	})
	return err
}

// Edits the ignore file. The selection lock is held while doing so, therefore `block` must not change the selection itself.
func (fld *Folder) changeSelection(block func(sel *selection) error) (*ignore.Matcher, error) {
	lock := fld.client.selectionLock(fld.FolderID)
	lock.Lock()
	defer lock.Unlock()

	// Load ignores from file
	ignores, err := fld.readIgnores()
	if err != nil {
		return nil, err
	}

	selection := newSelection(ignores.Lines())

	hashBefore := ignores.Hash()
	err = block(selection)
	if err != nil {
		return nil, err
	}

	// Save new ignores (this triggers a reload of ignores and eventually a scan)
	err = fld.client.app.Internals.SetIgnores(fld.FolderID, selection.patterns())
	if err != nil {
		return nil, err
	}

	fld.cachedIgnore.matcher = nil // Purge our cache

	// Delete files if necessary
	ignores, err = fld.readIgnores()
	if err != nil {
		return nil, err
	}

	hashAfter := ignores.Hash()
	if hashAfter == hashBefore {
		slog.Warn("ignore file did not change after edits")
	}
	slog.Debug("ignore hash", "before", hashBefore, "after", hashAfter)
	return ignores, nil
}

func (fld *Folder) setExplicitlySelected(paths map[string]bool) error {
	slog.Info("set explicitly selected", "paths", paths)

	fld.cachedIgnore.matcher = nil // Purge our cache
	state, err := fld.State()
	var lowDiskSpace = false

	if err != nil {
		// We allow deselections when disk space is insufficient (to clear up space)
		if !fld.IsDiskSpaceSufficient() {
			lowDiskSpace = true
		} else {
			return err
		}
	}
	if state != "idle" && state != "syncing" && state != "" { // The empty state is what we get when the folder is paused
		if lowDiskSpace || !fld.IsDiskSpaceSufficient() {
			lowDiskSpace = true
		} else {
			return errors.New("cannot change explicit selection state when not idle or syncing (state is '" + state + "')")
		}
	}

	// Check if we have any work to do
	if len(paths) == 0 {
		return nil
	}

	// If we are in the special 'low disk space' mode, allow only deselections
	if lowDiskSpace {
		for _, selected := range paths {
			if selected {
				return errors.New("there is insufficient disk space, new files cannot be selected")
			}
		}
	}

	// Check deselected files before the ignore file changes: once a file is ignored, its local changes no longer
	// synchronize, so a file that cannot be removed safely must stay selected.
	cfg := fld.folderConfiguration()
	if cfg == nil {
		return errors.New("folder does not exist")
	}
	paths, refused := withoutUnsafeDeselections(cfg.Filesystem(), paths, func(ffs fs.Filesystem, path string) (bool, error) {
		// These files (e.g. .DS_Store) are also removed unconditionally by removeRedundantChildren.
		if fld.client.isExtraneousIgnored(filepath.Base(path)) {
			return true, nil
		}
		return fld.isLocalCopyRedundant(ffs, path)
	})
	if len(paths) == 0 {
		return errors.Join(refused...)
	}

	ignores, err := fld.changeSelection(func(selection *selection) error {
		if !selection.isSelectiveIgnore() {
			return errors.New("folder is not a selective folder")
		}

		// Edit lines
		return selection.setExplicitlySelected(paths)
	})

	if err != nil {
		return err
	}

	// Delete local files that are not selected anymore
	deletionErrors := refused
	for path, selected := range paths {
		if !selected {
			// Check if not still implicitly selected
			res := ignores.Match(path)
			if res == ignoreresult.Ignored || res == ignoreresult.IgnoreAndSkip {
				slog.Info("deleting local deselected", "path", path)
				if err := fld.deleteLocalFileAndRedundantChildren(path); err != nil && !fs.IsNotExist(err) {
					deletionErrors = append(deletionErrors, fmt.Errorf("deselected %q but could not remove its local copy: %w", path, err))
				}
			} else {
				slog.Info("not deleting local deselected file, it apparently was reselected", "path", path, "ignoreResult", res)
			}
		}
	}

	return errors.Join(deletionErrors...)
}

func (fld *Folder) SetLocalPathsExplicitlySelected(paths *ListOfStrings) error {
	pathsMap := map[string]bool{}
	for _, path := range paths.data {
		pathsMap[path] = true
	}
	return fld.setExplicitlySelected(pathsMap)
}

func (fld *Folder) SetLocalFileExplicitlySelected(path string, toggle bool) error {
	pathsMap := map[string]bool{}
	pathsMap[path] = toggle
	return fld.setExplicitlySelected(pathsMap)
}

func (fld *Folder) Statistics() (*FolderStats, error) {
	if fld.client.app == nil || fld.client.app.Internals == nil {
		return nil, ErrStillLoading
	}

	internals := fld.client.app.Internals
	globalSize, err := internals.GlobalSize(fld.FolderID)
	if err != nil {
		return nil, err
	}

	localSize, err := internals.LocalSize(fld.FolderID)
	if err != nil {
		return nil, err
	}

	needSize, err := internals.NeedSize(fld.FolderID, protocol.LocalDeviceID)
	if err != nil {
		return nil, err
	}

	return &FolderStats{
		Global:    newFolderCounts(globalSize),
		Local:     newFolderCounts(localSize),
		LocalNeed: newFolderCounts(needSize),
	}, nil
}

type Completion struct {
	CompletionPct float64
	GlobalBytes   int64
	NeedBytes     int64
	GlobalItems   int
	NeedItems     int
	NeedDeletes   int
	Sequence      int64
}

func (fld *Folder) CompletionForDevice(deviceID string) (*Completion, error) {
	if fld.client.app == nil || fld.client.app.Internals == nil {
		return nil, ErrStillLoading
	}

	devID, err := protocol.DeviceIDFromString(deviceID)
	if err != nil {
		return nil, err
	}

	completion, err := fld.client.app.Internals.Completion(devID, fld.FolderID)
	if err != nil {
		return nil, err
	}

	ourCompletion := Completion{
		CompletionPct: completion.CompletionPct,
		GlobalBytes:   completion.GlobalBytes,
		NeedBytes:     completion.NeedBytes,
		GlobalItems:   completion.GlobalItems,
		NeedItems:     completion.NeedItems,
		NeedDeletes:   completion.NeedDeletes,
		Sequence:      completion.Sequence,
	}

	return &ourCompletion, nil
}

func (fld *Folder) FilesNeeded() (*ListOfStrings, error) {
	files := make([]string, 0)

	page := 1
	perPage := 512
	for {
		// Three different statuses are reported, throw all on a big list for now
		progress, queued, rest, err := fld.client.app.Internals.NeedFolderFiles(fld.FolderID, page, perPage)
		if err != nil {
			return nil, err
		}

		batch := append(append(progress, queued...), rest...)

		if len(batch) == 0 {
			break
		}

		for _, fi := range batch {
			files = append(files, fi.FileName())
		}

		page += 1
	}

	return List(files), nil
}

func (fld *Folder) FilesNeededBy(peer string) (*ListOfStrings, error) {
	var devID protocol.DeviceID
	var err error
	if devID, err = protocol.DeviceIDFromString(peer); err != nil {
		return nil, err
	}

	files := make([]string, 0)

	page := 1
	perPage := 512
	for {
		batch, err := fld.client.app.Internals.RemoteNeedFolderFiles(fld.FolderID, devID, page, perPage)
		if err != nil {
			return nil, err
		}

		if len(batch) == 0 {
			break
		}

		for _, fi := range batch {
			files = append(files, fi.FileName())
		}

		page += 1
	}

	return List(files), nil
}

func (fld *Folder) IsDiskSpaceSufficient() bool {
	if minFree := fld.folderConfiguration().MinDiskFree; minFree.Value > 0 {
		fs := fld.folderConfiguration().Filesystem()

		if usage, err := fs.Usage("."); err == nil {
			if err = config.CheckFreeSpace(minFree, usage); err != nil {
				return false
			}
		}
	}

	return fld.client.IsDiskSpaceSufficient()
}

func (fld *Folder) IsBlockIndexingEnabled() bool {
	fc := fld.folderConfiguration()
	if fc == nil {
		return false
	}
	return fc.BlockIndexing
}

func (fld *Folder) changeFolderConfiguration(modifier func(*config.FolderConfiguration)) error {
	var innerErr error = nil
	err := fld.client.changeConfiguration(func(cfg *config.Configuration) {
		config := fld.folderConfiguration()
		if config != nil {
			modifier(config)
			cfg.SetFolder(*config)
		} else {
			innerErr = errFolderConfigNotFound
		}
	})
	if err != nil {
		return err
	}
	if innerErr != nil {
		return innerErr
	}
	return nil
}

func (fld *Folder) SetBlockIndexingEnabled(enabled bool) error {
	return fld.changeFolderConfiguration(func(config *config.FolderConfiguration) {
		slog.Info("setting folder block indexing", "enabled", enabled, "folderID", fld.FolderID)
		config.BlockIndexing = enabled
	})
}
