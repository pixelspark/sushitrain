package sushitrain

import (
	"reflect"
	"testing"

	"github.com/syncthing/syncthing/lib/config"
	"github.com/syncthing/syncthing/lib/events"
	"github.com/syncthing/syncthing/lib/protocol"
)

func TestPeerSettings(t *testing.T) {
	localID := protocol.DeviceID{1}
	peerID := protocol.DeviceID{2}
	introducerID := protocol.DeviceID{3}
	for _, present := range []bool{true, false} {
		name := "removed"
		if present {
			name = "configured"
		}
		t.Run(name, func(t *testing.T) {
			cfg := config.New(localID)
			addresses := []string{"tcp://192.0.2.1:22000", "dynamic"}
			if present {
				cfg.Devices = append(cfg.Devices, config.DeviceConfiguration{
					DeviceID: peerID, Name: "Remote", Addresses: addresses,
					Introducer: true, IntroducedBy: introducerID,
				})
			}
			client := &Client{config: config.Wrap("", cfg, localID, events.NoopLogger)}
			// A view can retain a Peer after removing or replacing its identity.
			peer := client.PeerWithID(peerID.String())
			if peer.Exists() != present {
				t.Fatalf("Exists() = %v, want %v", peer.Exists(), present)
			}
			if present {
				if got := peer.Addresses(); !reflect.DeepEqual(got.data, addresses) {
					t.Errorf("Addresses() = %v, want %v", got.data, addresses)
				}
				if peer.Name() != "Remote" || peer.IsPaused() || peer.IsUntrusted() || !peer.IsIntroducer() {
					t.Error("configured peer settings were not preserved")
				}
				if got := peer.IntroducedBy(); got == nil || got.deviceID != introducerID {
					t.Errorf("IntroducedBy() = %v, want %s", got, introducerID)
				}
			} else {
				if got := peer.Addresses(); got == nil || got.Count() != 0 {
					t.Errorf("removed peer addresses = %v, want an empty list", got)
				}
				if peer.Name() != "" || !peer.IsPaused() || !peer.IsUntrusted() || peer.IsIntroducer() || peer.IntroducedBy() != nil {
					t.Error("removed peer settings did not return safe defaults")
				}
			}
		})
	}
}
