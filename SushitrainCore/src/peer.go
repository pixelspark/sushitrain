// Copyright (C) 2024 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
package sushitrain

import (
	"fmt"
	"time"

	"github.com/syncthing/syncthing/lib/config"
	"github.com/syncthing/syncthing/lib/protocol"
)

type Peer struct {
	client   *Client
	deviceID protocol.DeviceID
}

func (peer *Peer) DeviceID() string {
	return peer.deviceID.String()
}

func (peer *Peer) ShortDeviceID() string {
	return peer.deviceID.Short().String()
}

type Date struct {
	time time.Time
}

func (date *Date) UnixMilliseconds() int64 {
	return date.time.UnixMilli()
}

func (peer *Peer) LastSeen() *Date {
	if peer.client.app == nil {
		return nil
	}

	if peer.client.app.Internals == nil {
		return nil
	}

	stats, err := peer.client.app.Internals.DeviceStatistics()
	if err != nil {
		return nil
	}
	return &Date{time: stats[peer.deviceID].LastSeen}
}

func (peer *Peer) deviceConfiguration() *config.DeviceConfiguration {
	devs := peer.client.config.Devices()
	dev, ok := devs[peer.deviceID]
	if !ok {
		return nil
	}
	return &dev
}

func (peer *Peer) Name() string {
	config := peer.deviceConfiguration()

	if config == nil {
		return ""
	}

	return config.Name
}

func (peer *Peer) SetName(name string) error {
	return peer.client.changeConfiguration(func(cfg *config.Configuration) {
		dc, ok := cfg.DeviceMap()[peer.deviceID]
		if !ok {
			return
		}
		dc.Name = name
		cfg.SetDevice(dc)
	})
}

func (peer *Peer) Addresses() *ListOfStrings {
	dc := peer.deviceConfiguration()
	if dc == nil {
		return NewListOfStrings()
	}
	return List(dc.Addresses)
}

func (peer *Peer) IsConnected() bool {
	if peer.client.app == nil {
		return false
	}
	if peer.client.app.Internals == nil {
		return false
	}

	return peer.client.app.Internals.IsConnectedTo(peer.deviceID)
}

// PeerConnectionStats is a snapshot of the active connection details exposed to Swift.
type PeerConnectionStats struct {
	ClientVersion            string
	SecondaryConnectionCount int
	Crypto                   string
}

func (peer *Peer) ConnectionStats() *PeerConnectionStats {
	if peer.client.app == nil || peer.client.app.Internals == nil {
		return nil
	}

	stats, ok := peer.client.app.Internals.ConnectionStatsPerDevice()[peer.DeviceID()]
	if !ok || !stats.Connected {
		return nil
	}

	return &PeerConnectionStats{
		ClientVersion:            stats.ClientVersion,
		SecondaryConnectionCount: len(stats.Secondary),
		Crypto:                   stats.Primary.Crypto,
	}
}

func (peer *Peer) SetPaused(paused bool) error {
	return peer.client.changeConfiguration(func(cfg *config.Configuration) {
		dc, ok := cfg.DeviceMap()[peer.deviceID]
		if !ok {
			return
		}
		dc.Paused = paused
		cfg.SetDevice(dc)
	})
}

func (peer *Peer) IsPaused() bool {
	dc := peer.deviceConfiguration()
	if dc == nil {
		return true
	}
	return dc.Paused
}

func (peer *Peer) SetUntrusted(untrusted bool) error {
	return peer.changeDeviceConfiguration(func(dc *config.DeviceConfiguration) {
		dc.Untrusted = untrusted
	})
}

func (peer *Peer) IsUntrusted() bool {
	dc := peer.deviceConfiguration()
	if dc == nil {
		return true
	}

	return dc.Untrusted
}

func (peer *Peer) SetIntroducer(introducer bool) error {
	return peer.changeDeviceConfiguration(func(dc *config.DeviceConfiguration) {
		dc.Introducer = introducer
	})
}

func (peer *Peer) IsIntroducer() bool {
	dc := peer.deviceConfiguration()
	if dc == nil {
		return false
	}

	return dc.Introducer
}

func (peer *Peer) Compression() string {
	dc := peer.deviceConfiguration()
	if dc == nil {
		return "metadata"
	}
	value, _ := dc.Compression.MarshalText()
	return string(value)
}

func (peer *Peer) SetCompression(value string) error {
	var compression config.Compression
	switch value {
	case "never":
		compression = config.CompressionNever
	case "metadata":
		compression = config.CompressionMetadata
	case "always":
		compression = config.CompressionAlways
	default:
		return fmt.Errorf("invalid compression mode: %q", value)
	}
	return peer.changeDeviceConfiguration(func(dc *config.DeviceConfiguration) {
		dc.Compression = compression
	})
}

func (peer *Peer) IntroducedBy() *Peer {
	dc := peer.deviceConfiguration()
	if dc == nil {
		return nil
	}

	did := dc.IntroducedBy
	if did.Equals(protocol.EmptyDeviceID) {
		return nil
	}
	return peer.client.PeerWithID(did.String())
}

func (peer *Peer) changeDeviceConfiguration(block func(*config.DeviceConfiguration)) error {
	return peer.client.changeConfiguration(func(cfg *config.Configuration) {
		dc, ok := cfg.DeviceMap()[peer.deviceID]
		if !ok {
			return
		}
		block(&dc)
		cfg.SetDevice(dc)
	})
}

func (peer *Peer) IsSelf() bool {
	return peer.client.deviceID().Equals(peer.deviceID)
}

func (peer *Peer) Remove() error {
	return peer.client.changeConfiguration(func(cfg *config.Configuration) {
		devices := make([]config.DeviceConfiguration, 0)
		for _, dc := range cfg.Devices {
			if dc.DeviceID != peer.deviceID {
				devices = append(devices, dc)
			}
		}
		cfg.Devices = devices
	})
}

func (peer *Peer) IsFolderShared(folderID string) bool {
	folder := peer.client.FolderWithID(folderID)
	if folder == nil {
		return false
	}
	return folder.IsSharedWithDeviceID(peer.DeviceID())
}

func (peer *Peer) SharedFolderIDs() *ListOfStrings {
	folders := peer.client.config.Folders()
	sharedWith := make([]string, 0)

	for fid, folder := range folders {
		for _, did := range folder.DeviceIDs() {
			if did == peer.deviceID {
				sharedWith = append(sharedWith, fid)
				break
			}
		}
	}

	return List(sharedWith)
}

func (peer *Peer) PendingFolderIDs() (*ListOfStrings, error) {
	pfs, err := peer.client.app.Internals.PendingFolders(peer.deviceID)
	if err != nil {
		return nil, err
	}

	fids := make([]string, 0)
	for fid := range pfs {
		fids = append(fids, fid)
	}

	return List(fids), nil
}

func (peer *Peer) Exists() bool {
	return peer.deviceConfiguration() != nil
}

func (peer *Peer) SetAddresses(addrs *ListOfStrings) error {
	return peer.changeDeviceConfiguration(func(cfg *config.DeviceConfiguration) {
		cfg.Addresses = addrs.data
	})
}

// ReplaceIdentity preserves device settings and sharing while changing the identity.
func (peer *Peer) ReplaceIdentity(deviceID string) error {
	newID, err := protocol.DeviceIDFromString(deviceID)
	if err != nil {
		return err
	}
	var validationErr error
	err = peer.client.changeConfiguration(func(cfg *config.Configuration) {
		validationErr = replaceDeviceIdentity(cfg, peer.deviceID, newID, peer.client.deviceID())
	})
	if validationErr != nil {
		return validationErr
	}
	return err
}

func replaceDeviceIdentity(cfg *config.Configuration, oldID, newID, localID protocol.DeviceID) error {
	if oldID == localID {
		return fmt.Errorf("cannot replace this device's own identity")
	}
	if newID == protocol.EmptyDeviceID || newID == localID {
		return fmt.Errorf("invalid replacement device ID")
	}
	if newID == oldID {
		return fmt.Errorf("the new device ID must be different from the current device ID")
	}
	oldIndex := -1
	for i, device := range cfg.Devices {
		if device.DeviceID == newID {
			return fmt.Errorf("the device ID is already in use by another device")
		}
		if device.DeviceID == oldID {
			oldIndex = i
		}
	}
	if oldIndex < 0 {
		return fmt.Errorf("the device no longer exists")
	}
	cfg.Devices[oldIndex].DeviceID = newID
	for i := range cfg.Devices {
		if cfg.Devices[i].IntroducedBy == oldID {
			cfg.Devices[i].IntroducedBy = newID
		}
	}
	for i := range cfg.Folders {
		for j := range cfg.Folders[i].Devices {
			device := &cfg.Folders[i].Devices[j]
			if device.DeviceID == oldID {
				device.DeviceID = newID
			}
			if device.IntroducedBy == oldID {
				device.IntroducedBy = newID
			}
		}
	}
	return nil
}
