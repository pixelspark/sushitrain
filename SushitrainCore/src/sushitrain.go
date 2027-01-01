// Copyright (C) 2024 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
package sushitrain

import (
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"math"
	"net/url"
	"os"
	"path"
	"runtime"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gofrs/flock"
	"github.com/syncthing/syncthing/lib/build"
	"github.com/syncthing/syncthing/lib/config"
	"github.com/syncthing/syncthing/lib/events"
	"github.com/syncthing/syncthing/lib/fs"
	"github.com/syncthing/syncthing/lib/locations"
	"github.com/syncthing/syncthing/lib/model"
	"github.com/syncthing/syncthing/lib/osutil"
	"github.com/syncthing/syncthing/lib/protocol"
	"github.com/syncthing/syncthing/lib/svcutil"
	"github.com/syncthing/syncthing/lib/syncthing"
)

type Client struct {
	app                        *syncthing.App
	cancel                     context.CancelFunc
	cert                       *tls.Certificate
	config                     config.Wrapper
	ctx                        context.Context
	Delegate                   ClientDelegate
	evLogger                   events.Logger
	filesPath                  string
	IgnoreEvents               bool
	IsUsingCustomConfiguration bool
	streaming                  streamingServer

	connectedDeviceAddresses map[string]string
	downloadProgress         map[string]map[string]*model.PullerProgress // folderID, path => progress
	uploadProgress           map[string]map[string]map[string]int        // deviceID, folderID, path => block count
	foldersDownloading       map[string]bool
	ResolvedListenAddresses  map[string][]string
	mutex                    sync.Mutex
	extraneousIgnored        []string
	Measurements             *Measurements
	logHandler               *logHandler
	appLock                  *flock.Flock
	selectionLocks           sync.Map // folderID => *sync.Mutex, see selectionLock
}

type Change struct {
	FolderID string
	Path     string
	Action   string
	ShortID  string
	Time     *Date
}

const measurementStaleAfterDurationSeconds = 60.0

type Measurement struct {
	latency float64
	when    time.Time
}

type Measurements struct {
	mutex        sync.Mutex
	measurements map[string]Measurement
	client       *Client
	isMeasuring  bool
}

type ClientDelegate interface {
	OnEvent(event string)
	OnFolderScanFinished(folderID string)
	OnDeviceDiscovered(deviceID string, addresses *ListOfStrings)
	OnListenAddressesChanged(addresses *ListOfStrings)
	OnChange(change *Change)
	OnMeasurementsUpdated()
	OnStreamChunk(bytesSent int64)
}

var (
	ErrStillLoading = errors.New("still loading")
)

const (
	ConfigFileName       = "config.xml"
	ExportConfigFileName = "exported-config.xml"
	CertFileName         = "cert.pem"
	KeyFileName          = "key.pem"
)

func NewClient(configPath string, filesPath string, saveLog bool) *Client {
	// Set version info
	build.Version = "v2.2.0"
	build.Host = "t-shaped.nl"
	build.User = "sushitrain"

	// Set up logging
	var logOutWriter io.Writer
	if saveLog {
		logFilePath := path.Join(filesPath, fmt.Sprintf("%s.log", time.Now().UTC().Format("synctrain-2006-2-1-15-04-05")))
		logFile, err := os.Create(logFilePath)
		if err != nil {
			fmt.Println(err)
		}
		logOutWriter = io.MultiWriter(os.Stdout, bufio.NewWriter(logFile))
	} else {
		logOutWriter = os.Stdout
	}
	minLevel := slog.LevelWarn
	if envMinLevel, present := os.LookupEnv("SUSHITRAIN_MIN_LOG_LEVEL"); present {
		switch envMinLevel {
		case "INFO":
			minLevel = slog.LevelInfo
		case "WARN":
			minLevel = slog.LevelWarn
		case "ERROR":
			minLevel = slog.LevelError
		case "DEBUG":
			minLevel = slog.LevelDebug
		default:
			minLevel = slog.LevelInfo
		}
	} else if saveLog {
		minLevel = slog.LevelInfo
	}
	logHandler := newLogHandler(logOutWriter, minLevel)
	slog.SetDefault(slog.New(logHandler))

	// Set up default locations
	locations.SetBaseDir(locations.DataBaseDir, configPath)
	locations.SetBaseDir(locations.ConfigBaseDir, configPath)
	locations.SetBaseDir(locations.UserHomeBaseDir, filesPath)
	slog.Info("paths", "databaseDir", configPath, "filesDir", filesPath)

	// Check for custom user-provided config file
	isUsingCustomConfiguration := false
	customConfigFilePath := path.Join(filesPath, ConfigFileName)
	if info, err := os.Stat(customConfigFilePath); err == nil {
		if !info.IsDir() {
			slog.Info("config XML exists in files dir, using it at", "path", customConfigFilePath)
			locations.Set(locations.ConfigFile, customConfigFilePath)
			isUsingCustomConfiguration = true
		}
	}

	// Check for custom user-provided identity
	customCertPath := path.Join(filesPath, CertFileName)
	customKeyPath := path.Join(filesPath, KeyFileName)
	if keyInfo, err := os.Stat(customKeyPath); err == nil {
		if !keyInfo.IsDir() {
			if certInfo, err := os.Stat(customCertPath); err == nil {
				if !certInfo.IsDir() {
					slog.Info("found user-provided identity files, using those")
					locations.Set(locations.CertFile, customCertPath)
					locations.Set(locations.KeyFile, customKeyPath)
					isUsingCustomConfiguration = true
				}
			}
		}
	}

	// Set up logging
	ctx, cancel := context.WithCancel(context.Background())
	evLogger := events.NewLogger()
	go evLogger.Serve(ctx)

	return &Client{
		Delegate:                   nil,
		cert:                       nil,
		config:                     nil,
		cancel:                     cancel,
		ctx:                        ctx,
		app:                        nil,
		evLogger:                   evLogger,
		foldersDownloading:         make(map[string]bool, 0),
		connectedDeviceAddresses:   make(map[string]string, 0),
		IsUsingCustomConfiguration: isUsingCustomConfiguration,
		filesPath:                  filesPath,
		IgnoreEvents:               false,
		uploadProgress:             make(map[string]map[string]map[string]int),
		ResolvedListenAddresses:    make(map[string][]string),
		extraneousIgnored:          make([]string, 0),
		Measurements:               nil,
		logHandler:                 logHandler,
	}
}

func (clt *Client) SetExtraneousIgnored(names []string) {
	clt.extraneousIgnored = names
}

func (clt *Client) SetExtraneousIgnoredJSON(js []byte) error {
	var names []string
	if err := json.Unmarshal(js, &names); err != nil {
		return err
	}
	clt.SetExtraneousIgnored(names)
	return nil
}

func (clt *Client) isExtraneousIgnored(name string) bool {
	// Always ignore files that are prefixed with .syncthing. or ~syncthing~, these are considered 'Syncthing private'
	// See https://docs.syncthing.net/users/syncing.html#temporary-files
	if strings.HasPrefix(name, ".syncthing.") || strings.HasPrefix(name, "~syncthing~") {
		return true
	}

	// Must be an equal match for now
	return slices.Contains(clt.extraneousIgnored, name)
}

func (clt *Client) CurrentConfigDirectory() string {
	return locations.GetBaseDir(locations.ConfigBaseDir)
}

func (c *Client) ClearIdentity() error {
	certPath := locations.Get(locations.CertFile)
	slog.Warn("Removing certificate", "path", certPath)
	if err := os.Remove(certPath); err != nil {
		return err
	}

	keyPath := locations.Get(locations.KeyFile)
	slog.Warn("Removing key", "path", keyPath)
	return os.Remove(keyPath)
}

func (clt *Client) ExportConfigurationFile() error {
	cfg := clt.config.RawCopy()
	homeDir := locations.GetBaseDir(locations.UserHomeBaseDir)
	customConfigFilePath := path.Join(homeDir, ExportConfigFileName)
	fd, err := osutil.CreateAtomic(customConfigFilePath)
	if err != nil {
		return err
	}

	if err := cfg.WriteXML(osutil.LineEndingsWriter(fd)); err != nil {
		fd.Close()
		return err
	}

	if err := fd.Close(); err != nil {
		return err
	}
	return nil
}

func (clt *Client) Stop() {
	clt.app.Stop(svcutil.ExitSuccess)
	clt.cancel()
	clt.app.Wait()
}

func (clt *Client) handleEvent(evt events.Event) {
	switch evt.Type {
	case events.DeviceDiscovered:
		clt.mutex.Lock()
		if !clt.IgnoreEvents && clt.Delegate != nil {
			data := evt.Data.(map[string]interface{})
			devID := data["device"].(string)
			addresses := data["addrs"].([]string)
			clt.mutex.Unlock()
			clt.Delegate.OnDeviceDiscovered(devID, &ListOfStrings{data: addresses})
		} else {
			clt.mutex.Unlock()
		}

	case events.FolderRejected:
		// FolderRejected is deprecated
		break

	case events.StateChanged:
		// Keep track of which folders are in syncing state. We need to know whether we are idling or not
		data := evt.Data.(map[string]interface{})
		folder := data["folder"].(string)
		state := data["to"].(string)
		previousState, _ := data["from"].(string)
		folderTransferring := (state == model.FolderSyncing.String() || state == model.FolderSyncWaiting.String() || state == model.FolderSyncPreparing.String())

		// Items deleted on other devices are now gone here too, so their selection can be removed. This also needs to happen
		// when the app ignores events (i.e. in the background), and should not hold up the event loop.
		if isPullFinished(previousState, state) {
			go clt.cleanSelectionAfterPull(folder)
		}

		clt.mutex.Lock()
		clt.foldersDownloading[folder] = folderTransferring
		if !clt.IgnoreEvents && clt.Delegate != nil {
			delegate := clt.Delegate
			clt.mutex.Unlock()
			// Forward completion before general UI events can be throttled. A short
			// scan may start and finish between two UI updates.
			if previousState == model.FolderScanning.String() && state != previousState {
				delegate.OnFolderScanFinished(folder)
			}
			delegate.OnEvent(evt.Type.String())
		} else {
			clt.mutex.Unlock()
		}

	case events.ListenAddressesChanged:
		clt.mutex.Lock()
		if !clt.IgnoreEvents && clt.Delegate != nil {
			addrs := make([]string, 0)
			data := evt.Data.(map[string]interface{})
			addressSpec := data["address"].(*url.URL)
			wanAddresses := data["wan"].([]*url.URL)
			lanAddresses := data["lan"].([]*url.URL)

			for _, wa := range wanAddresses {
				addrs = append(addrs, wa.String())
			}
			for _, la := range lanAddresses {
				addrs = append(addrs, la.String())
			}
			clt.ResolvedListenAddresses[addressSpec.String()] = addrs

			// Get all current addresses and send to client
			currentResolved := make([]string, 0)
			for _, addrs := range clt.ResolvedListenAddresses {
				currentResolved = append(currentResolved, addrs...)
			}
			clt.mutex.Unlock()
			clt.Delegate.OnListenAddressesChanged(List(currentResolved))
		} else {
			clt.mutex.Unlock()
		}

	case events.DeviceConnected:
		data := evt.Data.(map[string]string)
		devID := data["id"]
		address := data["addr"]

		clt.mutex.Lock()
		clt.connectedDeviceAddresses[devID] = address

		if !clt.IgnoreEvents && clt.Delegate != nil {
			clt.mutex.Unlock()
			clt.Delegate.OnEvent(evt.Type.String())
		} else {
			clt.mutex.Unlock()
		}

	case events.LocalChangeDetected, events.RemoteChangeDetected:
		data := evt.Data.(map[string]string)
		modifiedBy, ok := data["modifiedBy"]
		if !ok {
			modifiedBy = clt.DeviceID()
		}

		clt.mutex.Lock()
		if !clt.IgnoreEvents && clt.Delegate != nil {
			go clt.Delegate.OnChange(&Change{
				FolderID: data["folder"],
				ShortID:  modifiedBy,
				Action:   data["action"],
				Path:     data["path"],
				Time:     &Date{time: evt.Time},
			})
			clt.mutex.Unlock()
			clt.Delegate.OnEvent(evt.Type.String())
		} else {
			clt.mutex.Unlock()
		}

	case events.LocalIndexUpdated, events.DeviceDisconnected, events.ConfigSaved,
		events.ClusterConfigReceived, events.FolderResumed, events.FolderPaused:
		// Just deliver the event
		clt.mutex.Lock()
		if !clt.IgnoreEvents && clt.Delegate != nil {
			clt.mutex.Unlock()
			clt.Delegate.OnEvent(evt.Type.String())
		} else {
			clt.mutex.Unlock()
		}

	case events.DownloadProgress:
		clt.mutex.Lock()
		clt.downloadProgress = evt.Data.(map[string]map[string]*model.PullerProgress)
		if !clt.IgnoreEvents && clt.Delegate != nil {
			clt.mutex.Unlock()
			clt.Delegate.OnEvent(evt.Type.String())
		} else {
			clt.mutex.Unlock()
		}

	case events.RemoteDownloadProgress:
		peerData := evt.Data.(map[string]interface{})
		peerID := peerData["device"].(string)
		folderID := peerData["folder"].(string)
		state := peerData["state"].(map[string]int) // path: number of blocks downloaded

		clt.mutex.Lock()
		if _, ok := clt.uploadProgress[peerID]; !ok {
			clt.uploadProgress[peerID] = make(map[string]map[string]int)
		}

		if _, ok := clt.uploadProgress[peerID][folderID]; !ok {
			clt.uploadProgress[peerID][folderID] = make(map[string]int)
		}

		clt.uploadProgress[peerID][folderID] = state

		if !clt.IgnoreEvents && clt.Delegate != nil {
			clt.mutex.Unlock()
			clt.Delegate.OnEvent(evt.Type.String())
		} else {
			clt.mutex.Unlock()
		}

	case events.ItemFinished, events.ItemStarted:
		// Ignore these events
		break

	default:
		slog.Debug("event", "type", evt.Type.String(), "event", evt)
	}
}

// Returns whether a folder state change means that a pull ended. Note that sync-waiting is followed by idle before the actual
// pull starts, and that a pull that only deletes items goes from sync-preparing to idle without ever being in syncing.
func isPullFinished(from string, to string) bool {
	return to == model.FolderIdle.String() &&
		(from == model.FolderSyncPreparing.String() || from == model.FolderSyncing.String())
}

func (clt *Client) cleanSelectionAfterPull(folderID string) {
	if clt.ctx.Err() != nil {
		return // Folders also become idle when we are shutting down
	}

	fld := clt.FolderWithID(folderID)
	if fld == nil {
		return // Folders also become idle when they are removed
	}

	selective, err := fld.IsSelective()
	if err != nil {
		slog.Warn("cannot determine whether to clean up the selection", "folder", folderID, "cause", err)
		return
	}
	if !selective {
		return
	}

	if err := fld.removeSuperfluousSelectionEntries(); err != nil {
		slog.Warn("could not clean up the selection", "folder", folderID, "cause", err)
	}
}

// Returns the lock that must be held while reading, editing and writing the ignore file of a folder. It is not part of
// Folder, because there can be multiple instances for the same folder. Locks are never removed, so that a folder that is
// removed and added again cannot end up with two.
func (clt *Client) selectionLock(folderID string) *sync.Mutex {
	lock, _ := clt.selectionLocks.LoadOrStore(folderID, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func (clt *Client) startEventListener() {
	sub := clt.evLogger.Subscribe(events.AllEvents)
	defer sub.Unsubscribe()

	for {
		select {
		case <-clt.ctx.Done():
			return
		case evt := <-sub.C():
			clt.handleEvent(evt)
		}
	}
}

func (clt *Client) IsUploading() bool {
	clt.mutex.Lock()
	defer clt.mutex.Unlock()

	for devID, uploadsPerFolder := range clt.uploadProgress {
		// Skip peers that are not connected
		peer := clt.PeerWithID(devID)
		if peer == nil || !peer.IsConnected() {
			continue
		}

		for _, uploads := range uploadsPerFolder {
			if len(uploads) > 0 {
				return true
			}
		}
	}
	return false
}

func (clt *Client) UploadingToPeers() *ListOfStrings {
	clt.mutex.Lock()
	defer clt.mutex.Unlock()

	peers := make([]string, 0)
	for peerID, uploadsPerFolder := range clt.uploadProgress {
		// Skip peers that are not connected
		peer := clt.PeerWithID(peerID)
		if peer == nil || !peer.IsConnected() {
			continue
		}

		peerHasUploads := false
		for _, uploads := range uploadsPerFolder {
			if len(uploads) > 0 {
				peerHasUploads = true
				break
			}
		}
		if peerHasUploads {
			peers = append(peers, peerID)
		}
	}
	return List(peers)
}

func (clt *Client) UploadingFilesForPeerAndFolder(deviceID string, folderID string) *ListOfStrings {
	clt.mutex.Lock()
	defer clt.mutex.Unlock()

	// Skip peers that are not connected
	peer := clt.PeerWithID(deviceID)
	if peer == nil || !peer.IsConnected() {
		return &ListOfStrings{}
	}

	if uploads, ok := clt.uploadProgress[deviceID]; ok {
		if files, ok := uploads[folderID]; ok {
			return List(KeysOf(files))
		}
	}
	return &ListOfStrings{}
}

func (clt *Client) UploadingFoldersForPeer(deviceID string) *ListOfStrings {
	clt.mutex.Lock()
	defer clt.mutex.Unlock()

	// Skip peers that are not connected
	peer := clt.PeerWithID(deviceID)
	if peer == nil || !peer.IsConnected() {
		return &ListOfStrings{}
	}

	if uploads, ok := clt.uploadProgress[deviceID]; ok {
		return List(KeysOf(uploads))
	}
	return &ListOfStrings{}
}

func (clt *Client) GetLastPeerAddress(deviceID string) string {
	clt.mutex.Lock()
	defer clt.mutex.Unlock()

	if addr, ok := clt.connectedDeviceAddresses[deviceID]; ok {
		return addr
	}
	return ""
}

func (clt *Client) DownloadingFolders() *ListOfStrings {
	clt.mutex.Lock()
	defer clt.mutex.Unlock()
	return List(KeysOf(clt.downloadProgress))
}

func (clt *Client) DownloadingPathsForFolder(folderID string) *ListOfStrings {
	clt.mutex.Lock()
	defer clt.mutex.Unlock()

	if paths, ok := clt.downloadProgress[folderID]; ok {
		return List(KeysOf(paths))
	}
	return &ListOfStrings{}
}

func (clt *Client) IsDownloading() bool {
	clt.mutex.Lock()
	defer clt.mutex.Unlock()

	for _, isTransferring := range clt.foldersDownloading {
		if isTransferring {
			return true
		}
	}
	return false
}

func (clt *Client) HasLegacyDatabase() bool {
	if _, err := os.Lstat(locations.Get(locations.LegacyDatabase)); err != nil {
		// No old database
		return false
	}
	return true
}

func (clt *Client) HasMigratedLegacyDatabase() bool {
	if _, err := os.Lstat(clt.migratedLegacyDatabasePath()); err != nil {
		// No old database
		return false
	}
	return true
}

// Load migrates the Syncthing database and should only be called once.
func (clt *Client) Load(resetDeltaIdxs bool) error {
	clt.mutex.Lock()
	defer clt.mutex.Unlock()

	if clt.app != nil {
		return errors.New("client already started")
	}

	// Some early chores
	osutil.MaximizeOpenFileLimit()

	// Print final locations
	slog.Info("config", "path", locations.Get(locations.ConfigFile))
	slog.Info("cert", "publicPath", locations.Get(locations.CertFile), "keyPath", locations.Get(locations.KeyFile))

	// Ensure that we have a certificate and key.
	cert, err := syncthing.LoadOrGenerateCertificate(
		locations.Get(locations.CertFile),
		locations.Get(locations.KeyFile),
	)
	if err != nil {
		clt.cancel()
		return err
	}
	clt.cert = &cert

	// Load or create the config
	devID := protocol.NewDeviceID(cert.Certificate[0])
	slog.Info("loading config file", "path", locations.Get(locations.ConfigFile))
	config, err := loadOrDefaultConfig(devID, clt.ctx, clt.evLogger, clt.filesPath)
	if err != nil {
		clt.cancel()
		return err
	}
	clt.config = config

	// Check if we are the only instance running
	clt.appLock = flock.New(locations.Get(locations.LockFile))
	slog.Info("Attempting to obtain application lock at", "path", locations.Get(locations.LockFile))
	locked, err := clt.appLock.TryLock()
	if err != nil {
		return fmt.Errorf("failed to obtain lock: %w", err)
	} else if !locked {
		return fmt.Errorf("The app cannot be started, as it appears it is already running. If this error persists, try restarting your device.")
	}

	// Default retention interval taken from Syncthing's CLI default
	// See here: https://github.com/syncthing/syncthing/blob/94c3c1cdef718d568686620cbff268eeaaf2c87d/cmd/syncthing/main.go#L158
	// and here: https://github.com/syncthing/syncthing/commit/7a76685d7ef277d2a4aaccf9685d55323ad1d6de
	dbDeleteRetentionInterval := time.Duration(10920) * time.Hour
	// It really wants to set up a temporary API while migrating...
	if err := syncthing.TryMigrateDatabase(clt.ctx, dbDeleteRetentionInterval); err != nil {
		slog.Warn("failed to migrate legacy database", "cause", err)
		return err
	}

	appOpts := syncthing.Options{
		NoUpgrade:      false,
		ProfilerAddr:   "",
		ResetDeltaIdxs: resetDeltaIdxs,

		// Disable periodic database maintenance, we will schedule it ourselves at a convenient time
		DBMaintenanceInterval: 0,
	}

	// Load database
	dbPath := locations.Get(locations.Database)

	sdb, err := syncthing.OpenDatabase(dbPath, dbDeleteRetentionInterval)
	if err != nil {
		return err
	}

	app, err := syncthing.New(clt.config, sdb, clt.evLogger, *clt.cert, appOpts)
	if err != nil {
		return err
	}
	clt.app = app

	return nil
}

func (clt *Client) Start() error {
	if clt.app == nil {
		return errors.New("call Client.Load first")
	}

	clt.Measurements = NewMeasurements(clt)

	if err := clt.RestartStreamingServer(); err != nil {
		return err
	}

	// Subscribe to events
	go clt.startEventListener()

	if err := clt.app.Start(); err != nil {
		return err
	}

	return nil
}

func (clt *Client) PerformMaintenanceBlocking() error {
	return <-clt.app.StartMaintenance()
}

func (clt *Client) LastMaintenanceTime() *Date {
	if clt.app == nil {
		return nil
	}

	t := clt.app.LastMaintenanceTime()
	if t.IsZero() {
		return nil
	}
	return &Date{time: t}
}

func (clt *Client) SetFSWatchingEnabledForAllFolders(enabled bool) {
	clt.changeConfiguration(func(cfg *config.Configuration) {
		for _, fc := range cfg.Folders {
			fc.FSWatcherEnabled = enabled
			cfg.SetFolder(fc)
		}
	})
}

func loadOrDefaultConfig(devID protocol.DeviceID, ctx context.Context, logger events.Logger, filesPath string) (config.Wrapper, error) {
	cfgFile := locations.Get(locations.ConfigFile)
	cfg, _, err := config.Load(cfgFile, devID, logger)
	if err != nil {
		newCfg := config.New(devID)
		newCfg.GUI.Enabled = false // Don't need the web UI, we have our own :-)
		cfg = config.Wrap(cfgFile, newCfg, devID, logger)
	}

	go cfg.Serve(ctx)

	// Always override the following options in config
	waiter, err := cfg.Modify(func(conf *config.Configuration) {
		conf.Options.CREnabled = false                       // No crash reporting for now
		conf.Options.URAccepted = -1                         // No usage reporting for now
		conf.Options.ProgressUpdateIntervalS = 1             // We want to update the user often, it improves the experience and is worth the compute cost
		conf.Options.CRURL = ""                              // No crash reporting for now
		conf.Options.URURL = ""                              // No usage reporting for now
		conf.Options.ReleasesURL = ""                        // Disable auto update, we can't do so on iOS anyway
		conf.Defaults.Folder.IgnorePerms = true              // iOS doesn't expose permissions to users
		conf.Defaults.Folder.RescanIntervalS = 3600          // Force default rescan interval
		conf.Options.RelayReconnectIntervalM = 1             // Set this to one minute (from the default 10) because on mobile networks this is more often necessary
		conf.Defaults.Folder.FSWatcherEnabled = !build.IsIOS // Enable watching by default but not on iOS
		conf.Defaults.Folder.BlockIndexing = false           // Save space by default

		// On iOS and probably macOS, the absolute path to the apps container that has the synchronized folders changes on each
		// run. Therefore we re-set the absolute folder path here to [app documents directory]/[folder ID] if we don't have
		// a folder marker in the old location but do have one in the new.
		for _, folderConfig := range conf.Folders {
			if isNativeFilesystem(folderConfig.FilesystemType) {
				standardPath := path.Join(filesPath, folderConfig.ID)
				if folderConfig.Path != standardPath {
					slog.Warn("configured folder path differs from expected path", "configured", folderConfig.Path, "expected", standardPath)

					oldMarkerPath := path.Join(folderConfig.Path, folderConfig.MarkerName)
					if _, err := os.Stat(oldMarkerPath); errors.Is(err, os.ErrNotExist) {
						newMarkerPath := path.Join(standardPath, folderConfig.MarkerName)
						if _, err := os.Stat(newMarkerPath); errors.Is(err, os.ErrNotExist) {
							slog.Warn("marker does not exist at either old or new location, not changing anything", "oldMarkerPath", oldMarkerPath, "newMarkerPath", newMarkerPath)
						} else {
							slog.Warn("marker does not exist at old location and exists at new location, resetting standard path", "oldMarkerPath", oldMarkerPath, "newMarkerPath", newMarkerPath, "standardPath", standardPath)
							folderConfig.Path = standardPath
							conf.SetFolder(folderConfig)
						}
					}
				}
			}

			// The app currently doesn't do anything with scan progress update events, and enabling progress reports apparently
			// leads to some extra memory usage (see https://github.com/syncthing/syncthing/pull/10221), so disable it.
			if folderConfig.ScanProgressIntervalS >= 0 {
				folderConfig.ScanProgressIntervalS = -1
				conf.SetFolder(folderConfig)
			}
		}
	})

	if err != nil {
		return nil, err
	}
	waiter.Wait()

	err = cfg.Save()
	if err != nil {
		return nil, err
	}

	return cfg, err
}

/** Returns our node's device ID */
func (clt *Client) DeviceID() string {
	return protocol.NewDeviceID(clt.cert.Certificate[0]).String()
}

/** Returns our node's short device ID */
func (clt *Client) ShortDeviceID() string {
	return protocol.NewDeviceID(clt.cert.Certificate[0]).Short().String()
}

func (clt *Client) deviceID() protocol.DeviceID {
	return protocol.NewDeviceID(clt.cert.Certificate[0])
}

func (clt *Client) Folders() *ListOfStrings {
	if clt.config == nil {
		return nil
	}

	return List(Map(clt.config.FolderList(), func(folder config.FolderConfiguration) string {
		return folder.ID
	}))
}

func (clt *Client) FolderWithID(id string) *Folder {
	if clt.config == nil {
		return nil
	}

	fi, ok := clt.config.Folders()[id]
	if !ok {
		return nil // Folder with this ID does not exist
	}

	return &Folder{
		client:   clt,
		FolderID: fi.ID,
	}
}

func (clt *Client) ConnectedPeerCount() int {
	if clt.app == nil || clt.app.Internals == nil {
		return 0
	}

	if clt.config == nil || clt.app == nil || clt.app.Internals == nil {
		return 0
	}

	devIDs := clt.config.Devices()
	connected := 0
	for devID := range devIDs {
		if devID == clt.deviceID() {
			continue
		}
		if clt.app.Internals.IsConnectedTo(devID) {
			connected++
		}
	}
	return connected
}

func (clt *Client) Peers() *ListOfStrings {
	if clt.config == nil {
		return nil
	}

	return List(Map(clt.config.DeviceList(), func(device config.DeviceConfiguration) string {
		return device.DeviceID.String()
	}))
}

func (clt *Client) PeerWithID(deviceID string) *Peer {
	devID, err := protocol.DeviceIDFromString(deviceID)

	if err != nil {
		return nil
	}

	return &Peer{
		client:   clt,
		deviceID: devID,
	}
}

func (clt *Client) PeerWithShortID(shortID string) *Peer {
	for _, dc := range clt.config.DeviceList() {
		if dc.DeviceID.Short().String() == shortID {
			return &Peer{
				client:   clt,
				deviceID: dc.DeviceID,
			}
		}
	}
	return nil
}

// This function pauses or resumes synchronization (block pulling) for all folders at once
func (clt *Client) SetAllFoldersSuspended(suspend bool) error {
	return clt.changeConfiguration(func(cfg *config.Configuration) {
		for _, folder := range cfg.Folders {
			if folder.BlockPulling == suspend {
				folder.BlockPulling = !suspend
				cfg.SetFolder(folder)
			}
		}
	})
}

// This function sets all the listed device to the desired pause state, and all other devices to the opposite state.
func (clt *Client) SetDevicesPaused(peers *ListOfStrings, pause bool) error {
	ids := peers.data

	clt.changeConfiguration(func(cfg *config.Configuration) {
		for _, dc := range clt.config.DeviceList() {
			listed := slices.ContainsFunc(ids, func(v string) bool {
				did, err := protocol.DeviceIDFromString(v)
				return err == nil && dc.DeviceID.Equals(did)
			})

			shouldPause := listed
			if !pause {
				shouldPause = !shouldPause
			}

			if dc.Paused != shouldPause {
				dc.Paused = shouldPause
				cfg.SetDevice(dc)
			}
		}
	})
	return nil
}

func (clt *Client) changeConfiguration(block config.ModifyFunction) error {
	waiter, err := clt.config.Modify(block)
	if err != nil {
		return err
	}
	waiter.Wait()

	err = clt.config.Save()
	return err
}

func (clt *Client) AddPeer(deviceID string) error {
	addedDevice, err := protocol.DeviceIDFromString(deviceID)
	if err != nil {
		return err
	}

	deviceConfig := clt.config.DefaultDevice()
	deviceConfig.DeviceID = addedDevice

	return clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.SetDevice(deviceConfig)
	})
}

func (clt *Client) AddSpecialFolder(folderID string, label string, fsType string, folderPath string, folderType string) error {
	if clt.app == nil || clt.app.Internals == nil {
		return ErrStillLoading
	}

	ft := config.FolderTypeSendReceive
	ft.UnmarshalText([]byte(folderType))

	folderConfig := clt.config.DefaultFolder()
	folderConfig.ID = folderID
	folderConfig.FilesystemType = config.FilesystemType(fsType)
	folderConfig.Type = ft
	folderConfig.Path = folderPath
	folderConfig.Label = cmp.Or(label, folderID)
	folderConfig.Paused = false

	// Add to configuration
	err := clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.SetFolder(folderConfig)
	})
	if err != nil {
		return err
	}

	return nil
}

// Leave path empty to add folder at default location
func (clt *Client) AddFolder(folderID string, label string, folderPath string, createAsOnDemand bool, createAsReceiveEncrypted bool) error {
	if clt.app == nil || clt.app.Internals == nil {
		return ErrStillLoading
	}

	if createAsReceiveEncrypted && createAsOnDemand {
		// This is not allowed
		panic("invalid combination of createAsReceiveEncrypted and createAsOnDemand specified")
	}

	folderConfig := clt.config.DefaultFolder()
	folderConfig.ID = folderID
	folderConfig.Label = cmp.Or(label, folderID)
	if len(folderPath) == 0 {
		folderConfig.Path = path.Join(clt.filesPath, folderID)
	} else {
		folderConfig.Path = folderPath
	}
	// Keep the folder stopped until its initial ignores have been written.
	// Otherwise Syncthing can start syncing before SetIgnores takes effect.
	folderConfig.Paused = !createAsReceiveEncrypted

	if createAsReceiveEncrypted {
		folderConfig.Type = config.FolderTypeReceiveEncrypted
	}

	// Add to configuration
	err := clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.SetFolder(folderConfig)
	})
	if err != nil {
		return err
	}

	if !createAsReceiveEncrypted {
		// Set default ignores for on-demand sync
		var ignores []string
		if createAsOnDemand {
			ignores = []string{"*"}
		}
		// Create empty .stignore for full sync too, replacing any old one.
		if err := clt.app.Internals.SetIgnores(folderID, ignores); err != nil {
			// Leave the folder paused if its ignores could not be initialized.
			return err
		}
		return clt.changeConfiguration(func(cfg *config.Configuration) {
			folder, _, ok := cfg.Folder(folderID)
			if !ok {
				return
			}
			folder.Paused = false
			cfg.SetFolder(folder)
		})
	}
	return nil
}

func (clt *Client) SetNATEnabled(enabled bool) error {
	return clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.Options.NATEnabled = enabled
	})
}

func (clt *Client) IsNATEnabled() bool {
	return clt.config.Options().NATEnabled
}

func (clt *Client) SetSTUNEnabled(enabled bool) error {
	return clt.changeConfiguration(func(cfg *config.Configuration) {
		if enabled {
			cfg.Options.StunKeepaliveMinS = 20
		} else {
			cfg.Options.StunKeepaliveMinS = 0
		}
	})
}

func (clt *Client) IsSTUNEnabled() bool {
	return clt.config.Options().StunKeepaliveMinS > 0
}

func (clt *Client) SetRelaysEnabled(enabled bool) error {
	return clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.Options.RelaysEnabled = enabled
	})
}

func (clt *Client) IsRelaysEnabled() bool {
	return clt.config.Options().RelaysEnabled
}

func (clt *Client) SetLocalAnnounceEnabled(enabled bool) error {
	return clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.Options.LocalAnnEnabled = enabled
	})
}

func (clt *Client) IsLocalAnnounceEnabled() bool {
	return clt.config.Options().LocalAnnEnabled
}

func (clt *Client) SetGlobalAnnounceEnabled(enabled bool) error {
	return clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.Options.GlobalAnnEnabled = enabled
	})
}

func (clt *Client) IsGlobalAnnounceEnabled() bool {
	return clt.config.Options().GlobalAnnEnabled
}

func (clt *Client) SetAnnounceLANAddresses(enabled bool) error {
	return clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.Options.AnnounceLANAddresses = enabled
	})
}

func (clt *Client) IsAnnounceLANAddressesEnabled() bool {
	return clt.config.Options().AnnounceLANAddresses
}

func (clt *Client) IsBandwidthLimitedInLAN() bool {
	return clt.config.Options().LimitBandwidthInLan
}

func (clt *Client) SetBandwidthLimitedInLAN(enabled bool) error {
	return clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.Options.LimitBandwidthInLan = enabled
	})
}

func (clt *Client) GetBandwidthLimitUpMbitsPerSec() int {
	return clt.config.Options().MaxSendKbps / 1000
}

func (clt *Client) GetBandwidthLimitDownMbitsPerSec() int {
	return clt.config.Options().MaxRecvKbps / 1000
}

func (clt *Client) SetBandwidthLimitsMbitsPerSec(down int, up int) error {
	if down < 0 {
		down = 0
	}
	if up < 0 {
		up = 0
	}

	return clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.Options.MaxRecvKbps = down * 1000
		cfg.Options.MaxSendKbps = up * 1000
	})
}

type Progress struct {
	BytesTotal int64
	BytesDone  int64
	FilesTotal int64
	Percentage float32
}

func (clt *Client) UploadProgressForPeerFolderPath(deviceID string, folderID string, path string) *Progress {
	clt.mutex.Lock()
	defer clt.mutex.Unlock()

	if uploads, ok := clt.uploadProgress[deviceID]; ok {
		if files, ok := uploads[folderID]; ok {
			if blocksTransferred, ok := files[path]; ok {
				info, ok, err := clt.app.Internals.GlobalFileInfo(folderID, path)
				if !ok || err != nil {
					return nil
				}

				bytesTotal := info.Size
				if bytesTotal == 0 {
					return nil
				}
				bytesDone := min(bytesTotal, int64(blocksTransferred)*int64(info.BlockSize()))

				return &Progress{
					BytesTotal: bytesTotal,
					BytesDone:  bytesDone,
					FilesTotal: 1,
					Percentage: float32(float64(bytesDone) / float64(bytesTotal)),
				}
			}
		}
	}
	return nil
}

// GetRemainingUploadProgress counts files still needed by active receivers,
// including those that haven't started transferring yet.
func (clt *Client) GetRemainingUploadProgress() *Progress {
	var progress Progress
	folders := clt.config.FolderList()
	for _, id := range clt.UploadingToPeers().data {
		peer := clt.PeerWithID(id)
		for _, folder := range folders {
			if folder.Paused || !folder.SharedWith(peer.deviceID) {
				continue
			}
			need, err := clt.app.Internals.NeedSize(folder.ID, peer.deviceID)
			if err != nil {
				return nil
			}
			global, err := clt.app.Internals.GlobalSize(folder.ID)
			if err != nil {
				return nil
			}

			// NeedSize includes the full size of partially downloaded files.
			remaining := need.Bytes
			for _, path := range clt.UploadingFilesForPeerAndFolder(id, folder.ID).data {
				if active := clt.UploadProgressForPeerFolderPath(id, folder.ID, path); active != nil {
					remaining -= active.BytesDone
				}
			}
			progress.FilesTotal += int64(need.Files)
			progress.BytesTotal += global.Bytes
			progress.BytesDone += global.Bytes - max(0, remaining)
		}
	}
	if progress.BytesTotal == 0 || progress.FilesTotal == 0 {
		return nil
	}
	progress.Percentage = float32(float64(progress.BytesDone) / float64(progress.BytesTotal))
	return &progress
}

func (clt *Client) GetTotalUploadProgress() *Progress {
	clt.mutex.Lock()
	defer clt.mutex.Unlock()

	if clt.uploadProgress == nil {
		return nil
	}

	var totalBytes int64 = 0
	var transferredBytes int64 = 0
	var totalFiles int64 = 0

	for _, info := range clt.uploadProgress {
		for folderID, finfo := range info {
			for path, blocksTransferred := range finfo {
				info, ok, err := clt.app.Internals.GlobalFileInfo(folderID, path)
				if !ok || err != nil {
					continue
				}
				totalBytes += info.Size
				bytesDone := min(info.Size, int64(blocksTransferred)*int64(info.BlockSize()))
				transferredBytes += bytesDone
				totalFiles += 1
			}
		}
	}

	if totalBytes == 0 {
		return nil
	}

	return &Progress{
		BytesTotal: totalBytes,
		BytesDone:  transferredBytes,
		FilesTotal: totalFiles,
		Percentage: float32(float64(transferredBytes) / float64(totalBytes)),
	}
}

func (clt *Client) GetTotalDownloadProgress() *Progress {
	clt.mutex.Lock()
	defer clt.mutex.Unlock()

	if clt.downloadProgress == nil {
		return nil
	}

	var doneBytes, totalBytes int64
	doneBytes = 0
	totalBytes = 0
	fileCount := 0
	for _, info := range clt.downloadProgress {
		for _, fileInfo := range info {
			doneBytes += fileInfo.BytesDone
			totalBytes += fileInfo.BytesTotal
			fileCount++
		}
	}

	if totalBytes == 0 {
		return nil
	}

	return &Progress{
		BytesTotal: totalBytes,
		BytesDone:  doneBytes,
		FilesTotal: int64(fileCount),
		Percentage: float32(doneBytes) / float32(totalBytes),
	}
}

func (clt *Client) GetDownloadProgressForFile(path string, folder string) *Progress {
	clt.mutex.Lock()
	defer clt.mutex.Unlock()

	if clt.downloadProgress == nil {
		return nil
	}

	if folderInfo, ok := clt.downloadProgress[folder]; ok {
		if fileInfo, ok := folderInfo[path]; ok {
			return &Progress{
				BytesTotal: fileInfo.BytesTotal,
				BytesDone:  fileInfo.BytesDone,
				FilesTotal: 1,
				Percentage: float32(fileInfo.BytesDone) / float32(fileInfo.BytesTotal),
			}
		}
	}

	return nil
}

func (clt *Client) GetName() (string, error) {
	devID := clt.deviceID()

	selfConfig, ok := clt.config.Devices()[devID]
	if !ok {
		return "", errors.New("cannot find myself")
	}
	return selfConfig.Name, nil
}

func (clt *Client) SetName(name string) error {
	devID := clt.deviceID()

	selfConfig, ok := clt.config.Devices()[devID]
	if !ok {
		return errors.New("cannot find myself")
	}
	selfConfig.Name = name

	return clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.SetDevice(selfConfig)
	})
}

func (clt *Client) Statistics() (*FolderStats, error) {
	if clt.app == nil || clt.app.Internals == nil {
		return nil, ErrStillLoading
	}

	globalTotal := FolderCounts{}
	localTotal := FolderCounts{}

	for _, folder := range clt.config.FolderList() {
		globalFolderSize, err := clt.app.Internals.GlobalSize(folder.ID)
		if err != nil {
			return nil, err
		}
		localFolderSize, err := clt.app.Internals.LocalSize(folder.ID)
		if err != nil {
			return nil, err
		}

		globalTotal.add(newFolderCounts(globalFolderSize))
		localTotal.add(newFolderCounts(localFolderSize))
	}

	return &FolderStats{
		Global: &globalTotal,
		Local:  &localTotal,
	}, nil
}

type SearchResultDelegate interface {
	Result(entry *Entry)
	IsCancelled() bool
}

// Zip interleaves the iterator value with the error. The iteration ends
// after a non-nil error.
func zipError[T any](it iter.Seq[T], errFn func() error) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		for v := range it {
			if !yield(v, nil) {
				break
			}
		}
		if err := errFn(); err != nil {
			var zero T
			yield(zero, err)
		}
	}
}

/*
* Search for files by name in the global index. Calls back the delegate up to `maxResults` times with a result in no
particular order, unless/until the delegate returns true from IsCancelled. Set maxResults to <=0 to collect all results.
*/
func (clt *Client) Search(text string, delegate SearchResultDelegate, maxResults int, folderID string, prefix string) error {
	if clt.app == nil || clt.app.Internals == nil {
		return ErrStillLoading
	}

	text = strings.ToLower(text)
	resultCount := 0

	for _, folder := range clt.config.FolderList() {
		if delegate.IsCancelled() {
			return nil
		}
		if folderID != "" && folder.ID != folderID {
			continue
		}

		folderObject := Folder{
			client:   clt,
			FolderID: folder.ID,
		}

		for f, err := range zipError(clt.app.Internals.AllGlobalFiles(folder.ID)) {
			if err != nil {
				return err
			}

			if delegate.IsCancelled() {
				return nil
			}

			// Check prefix
			if !strings.HasPrefix(f.Name, prefix) {
				continue
			}

			pathParts := strings.Split(f.Name, "/")
			lowerFileName := strings.ToLower(pathParts[len(pathParts)-1])

			if !f.Deleted && strings.Contains(lowerFileName, text) {
				entry, err := folderObject.GetFileInformation(f.Name)
				if err == nil {
					resultCount += 1
					delegate.Result(entry)
					if maxResults > 0 && resultCount >= maxResults {
						return nil
					}
				}
			}
		}
	}
	return nil
}

func (clt *Client) GetEnoughConnections() int {
	return clt.config.Options().ConnectionLimitEnough
}

func (clt *Client) SetEnoughConnections(enough int) error {
	return clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.Options.ConnectionLimitEnough = enough
	})
}

// To make Syncthing 'not listening' we set the listen address to localhost. Setting it to empty will not do much, as
// the default will be reloaded (which is 'default', and which means 'listen')
const (
	NoListenAddress = "tcp://127.0.0.1:22000"
)

func (clt *Client) IsListening() bool {
	addrs := clt.config.Options().ListenAddresses()
	return len(addrs) > 0 && addrs[0] != NoListenAddress
}

func (clt *Client) SetListening(listening bool) error {
	return clt.changeConfiguration(func(cfg *config.Configuration) {
		if listening {
			cfg.Options.RawListenAddresses = []string{"default"}
		} else {
			cfg.Options.RawListenAddresses = []string{NoListenAddress}
		}
	})
}

/** Returns true if any device is currently offering the folder with the specified ID as encrypted folder. */
func (clt *Client) IsPendingFolderOfferedReceiveEncrypted(folderID string) (isOffered bool, err error) {
	if clt.app == nil || clt.app.Internals == nil {
		return false, ErrStillLoading
	}

	var anyOffers = false
	var anyOfferReceiveEncrypted = false
	peers := clt.config.DeviceList()
	for _, peer := range peers {
		peerPendingFolderIDs, err := clt.app.Internals.PendingFolders(peer.DeviceID)
		if err != nil {
			continue
		}

		if peerPendingFolder, ok := peerPendingFolderIDs[folderID]; ok {
			for _, offeringPeer := range peerPendingFolder.OfferedBy {
				anyOffers = true
				if offeringPeer.ReceiveEncrypted {
					anyOfferReceiveEncrypted = true
					break
				}
			}
		}

		if anyOfferReceiveEncrypted {
			break
		}
	}

	return anyOfferReceiveEncrypted && anyOffers, nil
}

type PendingFolder struct {
	FolderID string
	Label    string
	Devices  *ListOfStrings
}

type PendingFolders struct {
	byID map[string]*PendingFolder
}

func (p *PendingFolders) FolderIDs() *ListOfStrings {
	return List(KeysOf(p.byID))
}

func (p *PendingFolders) FolderWithID(id string) *PendingFolder {
	return p.byID[id]
}

func (p *PendingFolders) addOffer(folderID, deviceID, label string) {
	folder := p.byID[folderID]
	if folder == nil {
		folder = &PendingFolder{FolderID: folderID, Devices: NewListOfStrings()}
		p.byID[folderID] = folder
	}
	folder.Devices.Append(deviceID)
	if folder.Label == "" && strings.TrimSpace(label) != "" {
		folder.Label = label
	}
}

func (clt *Client) PendingFolders() (*PendingFolders, error) {
	if clt.app == nil || clt.app.Internals == nil {
		return nil, ErrStillLoading
	}

	offers, err := clt.app.Internals.PendingFolders(protocol.EmptyDeviceID)
	if err != nil {
		return nil, err
	}

	// Use configured device order so the first non-empty label is stable across refreshes.
	peers := clt.config.DeviceList()
	pending := &PendingFolders{byID: make(map[string]*PendingFolder)}
	for folderID, folder := range offers {
		for _, peer := range peers {
			if offer, ok := folder.OfferedBy[peer.DeviceID]; ok {
				pending.addOffer(folderID, peer.DeviceID.String(), offer.Label)
			}
		}
	}

	return pending, nil
}

func (clt *Client) PendingFolderIDs() (*ListOfStrings, error) {
	pfs, err := clt.PendingFolders()
	if err != nil {
		return nil, err
	}
	return pfs.FolderIDs(), nil
}

func (clt *Client) DevicesPendingFolder(folderID string) (*ListOfStrings, error) {
	pfs, err := clt.PendingFolders()
	if err != nil {
		return nil, err
	}

	if folder := pfs.FolderWithID(folderID); folder != nil {
		return folder.Devices, nil
	}
	return NewListOfStrings(), nil
}

func (clt *Client) SetReconnectIntervalS(secs int) error {
	slog.Info("set reconnect interval", "interval", secs)
	return clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.Options.ReconnectIntervalS = secs
	})
}

func (clt *Client) ListenAddresses() *ListOfStrings {
	return List(clt.config.Options().RawListenAddresses)
}

func (clt *Client) SetListenAddresses(addrs *ListOfStrings) error {
	return clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.Options.RawListenAddresses = addrs.data
	})
}

func (clt *Client) DiscoveryAddresses() *ListOfStrings {
	return List(clt.config.Options().RawGlobalAnnServers)
}

func (clt *Client) SetDiscoveryAddresses(addrs *ListOfStrings) error {
	return clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.Options.RawGlobalAnnServers = addrs.data

		// When setting an empty list of servers the expectation is that discovery stops. However on restart and reading
		// the config file, the default value of this field will be filled in (as there are no `globalAnnounceServer`
		// elements in the XML). Thus we also disable it here. As there is a separate toggle to enable it, we don't do
		// that here when a nonempty list is set.
		if len(addrs.data) == 0 {
			cfg.Options.GlobalAnnEnabled = false
		}
	})
}

func (clt *Client) StunAddresses() *ListOfStrings {
	if clt.config.Options().StunKeepaliveMinS < 1 {
		return List(make([]string, 0))
	}
	return List(clt.config.Options().RawStunServers)
}

func (clt *Client) SetStunAddresses(addrs *ListOfStrings) error {
	return clt.changeConfiguration(func(cfg *config.Configuration) {
		cfg.Options.RawStunServers = addrs.data

		// When setting an empty list of servers the expectation is that STUN stops. However on restart and reading
		// the config file, the default value of this field will be filled in (as there are no `stunServer` elements in
		// the XML). Thus we also disable it here. As there is a separate toggle to enable it, we don't do that here when
		// a nonempty list is set.
		if len(addrs.data) == 0 {
			cfg.Options.StunKeepaliveMinS = 0 // Disable
		}
	})
}

func (clt *Client) IsDiskSpaceSufficient() bool {
	if minFree := clt.config.Options().MinHomeDiskFree; minFree.Value > 0 {
		dbPath := locations.Get(locations.Database)
		if usage, err := fs.NewFilesystem(fs.FilesystemTypeBasic, dbPath).Usage(); err == nil {
			if err = config.CheckFreeSpace(minFree, usage); err != nil {
				return false
			}
		}
	}
	return true
}

func IsValidDeviceID(devID string) bool {
	_, err := protocol.DeviceIDFromString(devID)
	return err == nil
}

func Version() string {
	return build.Version
}

func LogInfo(message string) {
	slog.Info("[App] " + message)
}

func LogWarn(message string) {
	slog.Warn("[App] " + message)
}

func ShortDeviceID(devID string) string {
	did, err := protocol.DeviceIDFromString(devID)
	if err != nil {
		return "(invalid device ID)"
	}
	return did.Short().String()
}

func (c *Client) migratedLegacyDatabasePath() string {
	return locations.Get(locations.LegacyDatabase) + "-migrated"
}

func (c *Client) ClearMigratedLegacyDatabase() error {
	dbPath := c.migratedLegacyDatabasePath()
	slog.Warn("Removing v1 index", "path", dbPath)
	return os.RemoveAll(dbPath)
}

func (c *Client) ClearLegacyDatabase() error {
	dbPath := locations.Get(locations.LegacyDatabase)
	slog.Warn("Removing v1 index", "path", dbPath)
	return os.RemoveAll(dbPath)
}

func (c *Client) ClearDatabase() error {
	dbPath := locations.Get(locations.Database)
	slog.Warn("Removing v2 index", "path", dbPath)
	return os.RemoveAll(dbPath)
}

func (c *Client) GetLastLogLines() (string, error) {
	var buf bytes.Buffer
	err := c.logHandler.tail.write(&buf, true)
	if err != nil {
		return "", err
	}
	return buf.String(), nil
}

func (c *Client) WriteSupportBundle(path string, appInfo []byte) error {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	err = c.generateSupportBundle(out, appInfo)
	if err != nil {
		return err
	}
	return nil
}

func (c *Client) generateSupportBundle(writer io.Writer, appInfo []byte) error {
	zipWriter := zip.NewWriter(writer)
	defer zipWriter.Close() // We might close twice but that's alright

	// Write app support info
	if len(appInfo) > 0 {
		appInfo = []byte(redactLog(string(appInfo)))
		appInfoWriter, err := zipWriter.CreateHeader(&zip.FileHeader{
			Name:     "info-app.json",
			Modified: time.Now(),
			Method:   zip.Deflate,
		})
		if err != nil {
			return err
		}
		_, err = appInfoWriter.Write(appInfo)
		if err != nil {
			return err
		}
	}

	// Write log tail
	logTailFileWriter, err := zipWriter.CreateHeader(&zip.FileHeader{
		Name:     "log-tail.txt",
		Modified: time.Now(),
		Method:   zip.Deflate,
	})
	if err != nil {
		return err
	}

	if err := c.logHandler.tail.write(logTailFileWriter, true); err != nil {
		return err
	}

	// Write a general info JSON
	infoJson := make(map[string]any)
	infoJson["version"] = build.Version
	infoJson["shortDeviceID"] = c.ShortDeviceID()
	infoJson["isUsingCustomConfiguration"] = c.IsUsingCustomConfiguration
	infoJson["isIgnoringEvents"] = c.IgnoreEvents
	infoJson["extraneousIgnored"] = c.extraneousIgnored
	infoJson["hasLegacyDatabase"] = c.HasLegacyDatabase()
	infoJson["hasMigratedLegacyDatabase"] = c.HasMigratedLegacyDatabase()
	infoJson["connectedPeerCount"] = c.ConnectedPeerCount()
	infoJson["bundleGeneratedAt"] = time.Now().Format(time.RFC3339)
	infoJson["redactedConfig"] = c.getRedactedConfigFile()
	infoJson["numGoroutines"] = runtime.NumGoroutine()
	infoJson["numCPUs"] = runtime.NumCPU()

	var rlimit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rlimit); err == nil {
		infoJson["currentFileDescriptorLimit"] = rlimit.Cur
		infoJson["maxFileDescriptorLimit"] = rlimit.Max
	}

	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	infoJson["allocatedHeapBytes"] = m.Alloc
	infoJson["sysMemoryBytes"] = m.Sys - m.HeapReleased

	jsonData, err := json.MarshalIndent(infoJson, "", "\t")
	if err != nil {
		return err
	}
	jsonData = []byte(redactLog(string(jsonData)))
	jsonWriter, err := zipWriter.CreateHeader(&zip.FileHeader{
		Name:     "info.json",
		Modified: time.Now(),
		Method:   zip.Deflate,
	})
	if err != nil {
		return err
	}
	_, err = jsonWriter.Write(jsonData)
	if err != nil {
		return err
	}

	// Go profiles
	profileNames := []string{"goroutine", "block", "mutex", "heap", "goroutineleak"}
	for _, profileName := range profileNames {
		if p := pprof.Lookup(profileName); p != nil {
			goroutineWriter, err := zipWriter.CreateHeader(&zip.FileHeader{
				Name:     profileName + ".pprof",
				Modified: time.Now(),
				Method:   zip.Deflate,
			})
			if err != nil {
				return err
			}
			_ = p.WriteTo(goroutineWriter, 0)
		}
	}

	if err = zipWriter.Close(); err != nil {
		return err
	}
	return nil
}

func (c *Client) getRedactedConfigFile() config.Configuration {
	rawConf := c.config.RawCopy()
	rawConf.GUI.APIKey = "•••"
	if rawConf.GUI.Password != "" {
		rawConf.GUI.Password = "•••"
	}
	if rawConf.GUI.User != "" {
		rawConf.GUI.User = "•••"
	}

	for fi, f := range rawConf.Folders {
		for di, d := range f.Devices {
			if len(d.EncryptionPassword) > 0 {
				d.EncryptionPassword = "•••"
				rawConf.Folders[fi].Devices[di] = d
			}
		}
	}

	return rawConf
}

func (clt *Client) IsNetworkTrafficLowPriority() bool {
	return clt.config.Options().TrafficClass == 4
}

func (clt *Client) SetNetworkTrafficLowPriority(lowPrio bool) error {
	return clt.changeConfiguration(func(cfg *config.Configuration) {
		if lowPrio {
			// This sets Syncthing traffic as DSCP 'lower effort'. The DSCP value for lower effort traffic is 1, but
			// the trafficClass setting is the full ToS / Traffic Class byte in IP, so we need to shift the desired
			// DSCP value to the left by 2 bits to account for the two least significant ECN (Explicit Congestion
			// Notification) bits: 1<<2 = 4.
			cfg.Options.TrafficClass = 4
		} else {
			cfg.Options.TrafficClass = 0
		}
	})
}

/** Returns the free disk space on the volume where the database is stored */
func GetFreeDiskSpaceMegaBytes() int {
	dbPath := locations.Get(locations.Database)
	if usage, err := fs.NewFilesystem(fs.FilesystemTypeBasic, dbPath).Usage(); err == nil {
		return int(usage.Free / 1024 / 1024)
	}
	return 0
}

/** Returns the total size of the volume where the database is stored */
func GetTotalDiskSpaceMegaBytes() int {
	dbPath := locations.Get(locations.Database)
	if usage, err := fs.NewFilesystem(fs.FilesystemTypeBasic, dbPath).Usage(); err == nil {
		return int(usage.Total / 1024 / 1024)
	}
	return 0
}

func NewMeasurements(clt *Client) *Measurements {
	return &Measurements{
		client:       clt,
		measurements: make(map[string]Measurement, 0),
		mutex:        sync.Mutex{},
		isMeasuring:  false,
	}
}

func (m *Measurements) LatencyFor(deviceID string) float64 {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if measurement, ok := m.measurements[deviceID]; ok {
		if time.Since(measurement.when) > (measurementStaleAfterDurationSeconds * time.Second) {
			return math.NaN()
		}
		return measurement.latency
	}
	return math.NaN()
}

func (m *Measurements) actuallyMeasure() {
	ctx := context.Background()
	devices := m.client.config.DeviceList()
	latencies := make(map[string]Measurement, 0)
	for _, device := range devices {
		if m.client.app.Internals.IsConnectedTo(device.DeviceID) {
			start := time.Now()
			pingContext, cancelPing := context.WithTimeout(ctx, time.Second*1)

			// Make a faux request. This is expected to return a 'generic error' but we are not actually interested in the
			// requested block anyway, just in the time it takes to respond.
			fakeHash := [32]byte{}
			_, _ = m.client.app.Internals.DownloadBlock(pingContext, device.DeviceID, "__fake_folder", "__fake_file_name_for_ping", 0, protocol.BlockInfo{Size: 1, Offset: 0, Hash: fakeHash[:]}, false)
			if pingContext.Err() == nil {
				duration := time.Since(start)
				latencies[device.DeviceID.String()] = Measurement{
					latency: duration.Seconds(),
					when:    time.Now(),
				}
			} else {
				slog.Info("ping error", "cause", pingContext.Err())
			}
			cancelPing()
		}
	}

	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.measurements = latencies
	if m.client.Delegate != nil {
		m.client.Delegate.OnMeasurementsUpdated()
	}
}

func (m *Measurements) Measure() {
	m.mutex.Lock()
	wasMeasuring := m.isMeasuring
	if !wasMeasuring {
		m.isMeasuring = true
	}
	m.mutex.Unlock()

	if wasMeasuring {
		return
	}

	m.actuallyMeasure()

	m.mutex.Lock()
	m.isMeasuring = false
	m.mutex.Unlock()
}
