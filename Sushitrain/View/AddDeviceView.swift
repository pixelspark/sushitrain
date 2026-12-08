// Copyright (C) 2024 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
import SwiftUI
import SushitrainCore
import VisionKit

struct AddDeviceView: View {
	@Environment(AppState.self) private var appState

	@Binding var suggestedDeviceID: String
	@Binding var shown: Bool
	var replacingDevice: SushitrainPeer? = nil
	@State private var showConfirmReplacement = false

	@State var deviceID = ""
	@State private var showHelpAfterAdding = false
	@State private var showError = false
	@State private var errorText = ""
	@State private var showQRScanner = false
	@FocusState private var idFieldFocus: Bool

	var body: some View {
		NavigationStack {
			Form {
				Section(replacingDevice != nil ? "New device identifier" : "Device identifier") {
					HStack {
						IdenticonView(deviceID: deviceID).frame(width: 50)

						TextField(
							"", text: $deviceID, prompt: Text("XXXX-XXXX"), axis: .vertical
						)
						.focused($idFieldFocus)
						#if os(iOS)
							.textInputAutocapitalization(.never)
						#endif
						.foregroundColor(SushitrainIsValidDeviceID(deviceID) ? .green : .red)

					}

					#if os(iOS)
						if DataScannerViewController.isSupported
							&& DataScannerViewController.isAvailable
						{
							Button("Scan using camera...", systemImage: "qrcode") {
								showQRScanner = true
							}
						}
					#endif
				}
			}
			#if os(macOS)
				.formStyle(.grouped)
			#endif
			.onAppear {
				idFieldFocus = true
				deviceID = suggestedDeviceID
			}
			#if os(iOS)
				.sheet(
					isPresented: $showQRScanner,
					content: {
						if DataScannerViewController.isSupported
							&& DataScannerViewController.isAvailable
						{
							NavigationStack {
								QRScannerViewRepresentable(
									scannedText: $deviceID,
									shouldStartScanning: $showQRScanner,
									dataToScanFor: [.barcode(symbologies: [.qr])]
								)
								.navigationTitle("Scan a device QR code")
								.navigationBarTitleDisplayMode(.inline)
								.toolbar {
									SheetButton(role: .cancel) {
										showQRScanner = false
									}
								}
							}
						}
					})
			#endif
			.toolbar {
				SheetButton(
					role: replacingDevice == nil ? .add : .save, isDisabled: deviceID.isEmpty || !SushitrainIsValidDeviceID(deviceID)
				) {
					if replacingDevice != nil {
						showConfirmReplacement = true
					}
					else {
						self.add()
					}
				}

				SheetButton(role: .cancel) {
					self.shown = false
				}
			}
			.navigationTitle(replacingDevice == nil ? "Add device" : "Change device ID")
			.confirmationDialog("Change device ID?", isPresented: $showConfirmReplacement, titleVisibility: .visible) {
				Button("Change device ID", role: .destructive) { self.replaceIdentity() }
			} message: {
				Text(
					"Are you sure you want to change the device ID for this device? The device will no longer be able to connect using the previous device ID."
				)
			}
			#if os(iOS)
				.navigationBarTitleDisplayMode(.inline)
			#endif
			.alert(
				isPresented: $showError,
				content: {
					Alert(
						title: Text(replacingDevice == nil ? "Could not add device" : "Could not replace device identity"),
						message: Text(errorText),
						dismissButton: .default(Text("OK")))
				}
			)
			.alert(isPresented: $showHelpAfterAdding) {
				Alert(
					title: Text("The device has been added"),
					message: Text(
						"The device has been added. To ensure a connection, ensure the other device accepts this device, or add this device there as well."
					),
					dismissButton: .default(Text("OK")) {
						self.shown = false
					})
			}
		}
	}

	private func replaceIdentity() {
		guard let replacingDevice else { return }
		do {
			let oldID = replacingDevice.deviceID()
			try replacingDevice.replaceIdentity(deviceID)
			let newID = appState.client.peer(withID: deviceID)!.deviceID()
			let settings = appState.userSettings
			if settings.userPausedDevices.remove(oldID) != nil { settings.userPausedDevices.insert(newID) }
			if settings.ignoreLongTimeNoSeeDevices.remove(oldID) != nil { settings.ignoreLongTimeNoSeeDevices.insert(newID) }
			var intervals = settings.longTimeNoSeeDeviceIntervals.value ?? [:]
			if let interval = intervals.removeValue(forKey: oldID) {
				intervals[newID] = interval
				settings.longTimeNoSeeDeviceIntervals = AsJSON(intervals)
			}
			shown = false
		}
		catch {
			errorText = error.localizedDescription
			showError = true
		}
	}

	private func add() {
		do {
			try appState.client.addPeer(self.deviceID)
			showHelpAfterAdding = true
		}
		catch let error {
			showError = true
			errorText = error.localizedDescription
		}
	}
}
