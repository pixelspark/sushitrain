// Copyright (C) 2024 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
import Foundation
import SwiftUI
import SushitrainCore
import Photos

struct PhotoBackupProgressView: View {
	@ObservedObject var photoBackup: PhotoBackup

	var body: some View {
		let progress = photoBackup.progress
		ProgressView(value: progress.stepProgress, total: 1.0) {
			Label(progress.localizedDescription, systemImage: "photo.badge.arrow.down.fill")
				.foregroundStyle(.orange)
				.badge(Text(progress.badgeText))
		}.tint(.orange)
	}
}

struct PhotoBackupButton: View {
	@Environment(AppState.self) private var appState
	@ObservedObject var photoBackup: PhotoBackup

	var body: some View {
		if case .error(let e) = photoBackup.progress {
			Text(e).foregroundStyle(.red)
		}

		if photoBackup.isBackingUp {
			PhotoBackupProgressView(photoBackup: photoBackup)

			Button("Cancel", role: .cancel) {
				photoBackup.cancel()
			}
			#if os(macOS)
				.buttonStyle(.link)
			#endif
		}
		else {
			Button("Back-up new photos", systemImage: "photo.badge.arrow.down.fill") {
				photoBackup.backup(appState: self.appState, fullExport: false, isInBackground: false)
			}
			#if os(macOS)
				.buttonStyle(.link)
			#endif
			.disabled(photoBackup.isBackingUp || !photoBackup.isReady)
		}
	}
}

struct PhotoBackupStatusView: View {
	@ObservedObject var photoBackup: PhotoBackup

	private var dateFormatter: RelativeDateTimeFormatter {
		let df = RelativeDateTimeFormatter()
		df.unitsStyle = .full
		df.dateTimeStyle = .named
		return df
	}

	var body: some View {
		VStack(alignment: .leading) {
			if !photoBackup.isBackingUp {
				if photoBackup.lastCompletedDate > 0.0 {
					let lastDate = Date(timeIntervalSinceReferenceDate: photoBackup.lastCompletedDate)
					Text("Last completed \(dateFormatter.localizedString(for: lastDate, relativeTo: Date())).")
				}

				if case .finished(savedAssets: let sa, purgedAssets: let pa) = photoBackup.progress {
					if let sa = sa, let pa = pa {
						Text("Saved \(sa), purged \(pa) items.")
					}
					else if let sa = sa {
						Text("Saved \(sa) new items.")
					}
					else if let pa = pa {
						Text("Saved no new items, purged \(pa) items.")
					}
					else {
						Text("There were no new items to be saved.")
					}
				}
				else if case .error(let e) = photoBackup.progress {
					Text(e)
				}
			}
		}
	}
}

struct PhotoBackupSettingsView: View {
	@Environment(AppState.self) private var appState

	@ObservedObject var photoBackup: PhotoBackup

	@State private var authorizationStatus: PHAuthorizationStatus = .notDetermined
	@State private var albumPickerShown = false
	@State private var folders: [SushitrainFolder] = []
	@State private var albums: [PHAssetCollection] = []
	@State private var smartAlbums: [PHAssetCollection] = []

	private var selectedAlbumExists: Bool {
		let selectedAlbumID = photoBackup.selectedAlbumID
		return albums.contains { $0.localIdentifier == selectedAlbumID }
			|| smartAlbums.contains { $0.localIdentifier == selectedAlbumID }
	}

	var body: some View {
		Form {
			Section {
				Text(
					"Synctrain can automatically export photos and videos from your photo library as files to a regular folder, which can then be synchronized. This can be useful if you want to back up your photos to other devices. Exported photos will take up storage space on your device as long as these files remain selected for synchronization."
				)
			} header: {
				Label("About photo back-up", systemImage: "questionmark.circle")
			}

			Section {
				if authorizationStatus == .authorized {
					Picker("From album", selection: $photoBackup.selectedAlbumID) {
						Text("None").tag("")
						Text("Camera roll").tag(PhotoBackup.allPhotosAlbumIdentifier)

						Section("Albums") {
							ForEach(albums, id: \.localIdentifier) { album in
								Text(album.localizedTitle ?? "Unknown album").tag(album.localIdentifier)
							}
						}

						Section("Smart albums") {
							ForEach(smartAlbums, id: \.localIdentifier) { album in
								Text(album.localizedTitle ?? "Unknown album").tag(album.localIdentifier)
							}
						}

						if !selectedAlbumExists {
							Section {
								Text("Unknown album").tag(photoBackup.selectedAlbumID)
							}
						}
					}
					.pickerStyle(.menu)
					.disabled(photoBackup.isBackingUp)
					.onChange(of: photoBackup.selectedAlbumID) { _, _ in photoBackup.resetLastSuccessfulChangeToken() }
				}
				else if authorizationStatus == .denied || authorizationStatus == .restricted {
					Text("Synctrain cannot access your photo library right now")
					#if os(iOS)
						Button("Review permissions in the Settings app") {
							openAppSettings()
						}
					#endif
				}
				else {
					Text("Synctrain cannot access your photo library right now")
					Button("Allow Synctrain to access photos") {
						self.requestAuthorization()
					}
				}

				if authorizationStatus == .authorized {
					Picker("To folder", selection: $photoBackup.selectedFolderID) {
						Text("(No folder selected)").tag("")
						ForEach(folders, id: \.self.folderID) { option in
							Text(option.displayName).tag(option.folderID)
						}
					}
					.pickerStyle(.menu)
					.disabled(photoBackup.isBackingUp || photoBackup.selectedAlbumID.isEmpty)
					.onChange(of: photoBackup.selectedFolderID) { _, _ in photoBackup.resetLastSuccessfulChangeToken() }
				}
			} header: {
				Text("Copy photos")
			} footer: {
				if photoBackup.isReady {
					Text(
						"Photos from the selected album will be saved in the selected folder, in sub folders by creation date. If a photo with the same file name already exists in the folder, or has been deleted from the folder before, it will not be saved again."
					)
				}
			}

			#if os(iOS)
				Section {
					BackgroundSchedulingControls(backgroundManager: appState.backgroundManager) {
						Toggle(
							"Copy photos periodically in the background",
							isOn: photoBackup.$enableBackgroundCopy
						).disabled(photoBackup.isBackingUp || photoBackup.selectedAlbumID.isEmpty)
					}
				}
			#endif

			Section("Save the following media types") {
				Toggle(
					"Photos",
					isOn: Binding(
						get: { photoBackup.categories.contains(.photo) },
						set: { s in
							photoBackup.categories.toggle(.photo, s)
						})
				)
				.disabled(photoBackup.isBackingUp || photoBackup.selectedAlbumID.isEmpty)
				.onChange(of: photoBackup.categories) { _, _ in photoBackup.resetLastSuccessfulChangeToken() }

				Toggle(
					"Live photos",
					isOn: Binding(
						get: { photoBackup.categories.contains(.livePhoto) },
						set: { s in
							photoBackup.categories.toggle(.livePhoto, s)
						})
				).disabled(photoBackup.isBackingUp || photoBackup.selectedAlbumID.isEmpty)

				Toggle(
					"Videos",
					isOn: Binding(
						get: { photoBackup.categories.contains(.video) },
						set: { s in
							photoBackup.categories.toggle(.video, s)
						})
				).disabled(photoBackup.isBackingUp || photoBackup.selectedAlbumID.isEmpty)
			}

			// Path in folder
			Section {
				LabeledContent {
					TextField("", text: photoBackup.$subDirectoryPath, prompt: Text("(Top level)"))
						.multilineTextAlignment(.trailing)
						#if os(iOS)
							.keyboardType(.asciiCapable)
							.autocorrectionDisabled()
							.autocapitalization(.none)
						#endif
						.onChange(of: photoBackup.subDirectoryPath) { _, _ in photoBackup.resetLastSuccessfulChangeToken() }
				} label: {
					Text("Path in folder")
				}

				PhotoFolderStructureView(folderStructure: photoBackup.$folderStructure)
					.disabled(photoBackup.isBackingUp)
					.onChange(of: photoBackup.folderStructure) { _, _ in photoBackup.resetLastSuccessfulChangeToken() }

				Text("Example file location in folder: ")
					+ Text("\(photoBackup.subDirectoryPath)/\(photoBackup.folderStructure.examplePath)")
					.monospaced()

			} footer: {
				Text(
					"When the folder structure is changed, photos that were already saved will be saved again in their new location."
				)
			}

			// Time zone settings
			if photoBackup.folderStructure.usesTimeZone {
				Section {
					PhotoBackupTimeZoneView(timeZone: photoBackup.$timeZone)
						.disabled(photoBackup.isBackingUp)
						.onChange(of: photoBackup.timeZone) { _, _ in photoBackup.resetLastSuccessfulChangeToken() }
				} footer: {
					PhotoBackupTimeZoneExplainerView(timeZone: photoBackup.timeZone)
				}
			}

			// Add to album
			Section {
				Picker("Add to album", selection: $photoBackup.savedAlbumID) {
					Text("None").tag("")
					ForEach(albums, id: \.localIdentifier) { album in
						Text(album.localizedTitle ?? "Unknown album").tag(album.localIdentifier)
					}
				}
				.pickerStyle(.menu)
				.disabled(
					photoBackup.isBackingUp || self.authorizationStatus != .authorized
						|| photoBackup.selectedAlbumID.isEmpty
				)
				.onChange(of: photoBackup.savedAlbumID) { _, _ in photoBackup.resetLastSuccessfulChangeToken() }
			} header: {
				Text("After saving")
			} footer: {
				if photoBackup.purgeEnabled && photoBackup.purgeAfterDays <= 0 {
					Text(
						"Because of the setting below to immediately delete photos after saving, newly saved photos will not be added to this album."
					)
				}
			}

			// Remove from source
			Section {
				Toggle("Remove saved photos from source", isOn: photoBackup.$purgeEnabled)
					.onChange(of: photoBackup.purgeEnabled) { _, _ in photoBackup.resetLastSuccessfulChangeToken() }

				if photoBackup.purgeEnabled {
					Stepper(
						photoBackup.purgeAfterDays <= 0
							? "Immediately" : "After \(photoBackup.purgeAfterDays) days",
						value: photoBackup.$purgeAfterDays, in: 0...30)
				}
			} footer: {
				if photoBackup.purgeEnabled {
					if photoBackup.purgeAfterDays <= 0 {
						Text("Photos will be automatically removed from your photo library and iCloud after they have been backed up.")
					}
					else {
						Text(
							"Photos will be automatically removed from your photo library and iCloud \(photoBackup.purgeAfterDays) days after they have been backed up."
						)
					}
				}
				else {
					Text(
						"When this option is enabled, photos will be automatically removed from your photo library and iCloud after they have been backed up."
					)
				}

				#if os(iOS)
					if photoBackup.purgeEnabled && photoBackup.enableBackgroundCopy {
						Text(
							"Photos will only be removed when photo back-up is started manually from inside the app."
						)
					}
				#endif
			}.disabled(photoBackup.isBackingUp || photoBackup.selectedAlbumID.isEmpty)

			// Time limit
			Section {
				Toggle(
					"Do not save photos older than six months",
					isOn: Binding(
						get: {
							photoBackup.maxAgeDays > 0
						},
						set: {
							photoBackup.maxAgeDays = $0 ? 180 : 0
						}))
			} footer: {
				Text(
					"If you delete photos from the folder, this will be remembered for six months, so they will not be saved to the folder again during this time. Enable this setting to prevent these photos from being exported again after six months."
				)
			}.disabled(photoBackup.isBackingUp || photoBackup.selectedAlbumID.isEmpty)

			// Burst photo export
			Section {
				Toggle("Save all photos in a burst", isOn: photoBackup.$includeAllBurstAssets)
					.disabled(photoBackup.isBackingUp || photoBackup.selectedAlbumID.isEmpty)
					.onChange(of: photoBackup.includeAllBurstAssets) { _, _ in
						photoBackup.resetLastSuccessfulChangeToken()
					}
			} footer: {
				Text(
					"When this option is enabled, every photo in a burst will be exported instead of only the representative photo."
				)
			}

			Section {
				Toggle("Save photo adjustment data (AAE files)", isOn: photoBackup.$includeAAESidecars)
					.disabled(photoBackup.isBackingUp || photoBackup.selectedAlbumID.isEmpty)
					.onChange(of: photoBackup.includeAAESidecars) { _, _ in
						photoBackup.resetLastSuccessfulChangeToken()
					}
			} footer: {
				Text(
					"For edited photos, the unmodified original, edited image, and AAE adjustment file are saved together. This will not be done for photos that have already been saved unless a full back-up is performed."
				)
			}

			// Live photo extension selector
			Section {
				Picker("Live photo file extension", selection: $photoBackup.livePhotoReplaceExtension) {
					Text(".HEIC.MOV").tag(false)
					Text(".MOV").tag(true)
				}
				.pickerStyle(.menu)
				.disabled(
					photoBackup.isBackingUp || photoBackup.selectedAlbumID.isEmpty || !photoBackup.categories.contains(.livePhoto))
			}

			// Action buttons
			Section {
				PhotoBackupButton(photoBackup: photoBackup)
			} footer: {
				Text("Saves photos in the album that have not been copied before to the folder.")
			}

			Section {
				Button("Re-copy all photos", systemImage: "photo.badge.arrow.down.fill") {
					photoBackup.backup(appState: self.appState, fullExport: true, isInBackground: false)
				}
				.disabled(photoBackup.isBackingUp || !photoBackup.isReady)
				#if os(macOS)
					.buttonStyle(.link)
				#endif
			} footer: {
				Text(
					"Saves all photos in the album to the folder, even if the photo was saved to the folder before. This will overwrite any modifications made to the photo file in the folder."
				)
			}

			if photoBackup.lastCompletedDate > 0.0 {
				let lastDate = Date(timeIntervalSinceReferenceDate: photoBackup.lastCompletedDate)
				Section {
					Text("Last completed").badge(
						lastDate.formatted(date: .abbreviated, time: .shortened))
				}
			}
		}
		.navigationTitle("Photo back-up")
		#if os(macOS)
			.formStyle(.grouped)
		#endif
		#if os(iOS)
			.navigationBarTitleDisplayMode(.inline)
		#endif
		.task {
			await self.update()
		}
	}

	private func requestAuthorization() {
		PHPhotoLibrary.requestAuthorization(for: .readWrite) { status in
			Task { @MainActor in
				authorizationStatus = status
			}
		}
	}

	private func update() async {
		authorizationStatus = PHPhotoLibrary.authorizationStatus()
		self.folders = await appState.folders().filter({ $0.isSuitablePhotoBackupDestination }).sorted()
		if self.authorizationStatus == .authorized {
			await self.loadAlbums()
		}
		else {
			self.albums = []
			self.smartAlbums = []
		}
	}

	@concurrent private func loadAlbums() async {
		dispatchPrecondition(condition: .notOnQueue(.main))

		var albums: [PHAssetCollection] = []
		let options = PHFetchOptions()
		options.sortDescriptors = [NSSortDescriptor(key: "localizedTitle", ascending: true)]
		let userAlbums = PHAssetCollection.fetchAssetCollections(
			with: .album, subtype: .albumRegular, options: options)
		userAlbums.enumerateObjects { (collection, _, _) in
			albums.append(collection)
		}

		DispatchQueue.main.async {
			self.albums = albums
		}

		// Fetch system albums, including 'Recents'
		var smartAlbums: [PHAssetCollection] = []
		let systemAlbumsOptions = PHFetchOptions()
		let systemAlbums = PHAssetCollection.fetchAssetCollections(
			with: .smartAlbum, subtype: .any, options: systemAlbumsOptions)
		systemAlbums.enumerateObjects { (collection, _, _) in
			smartAlbums.append(collection)
		}

		DispatchQueue.main.async {
			self.smartAlbums = smartAlbums
		}
	}

	#if os(iOS)
		func openAppSettings() {
			guard let settingsUrl = URL(string: UIApplication.openSettingsURLString) else {
				return
			}

			if UIApplication.shared.canOpenURL(settingsUrl) {
				UIApplication.shared.open(settingsUrl)
			}
		}
	#endif
}

struct PhotoFolderStructureView: View {
	@Binding var folderStructure: PhotoBackupFolderStructure

	var body: some View {
		Picker("Folder structure", selection: $folderStructure) {
			Text("Single folder").tag(PhotoBackupFolderStructure.singleFolder)
			Text("Single folder (date in file name)").tag(
				PhotoBackupFolderStructure.singleFolderDatePrefixed)
			Divider()

			Text("Type").tag(PhotoBackupFolderStructure.byType)
			Text("Date").tag(PhotoBackupFolderStructure.byDate)
			Text("Date/Type").tag(PhotoBackupFolderStructure.byDateAndType)
			Divider()

			Text("Year").tag(PhotoBackupFolderStructure.byYear)
			Text("Year/Type").tag(PhotoBackupFolderStructure.byYearAndType)
			Text("Year/Month").tag(PhotoBackupFolderStructure.byYearMonth)
			Text("Year/Month/Type").tag(PhotoBackupFolderStructure.byYearMonthAndType)
			Text("Year-month").tag(PhotoBackupFolderStructure.byYearDashMonth)
			Text("Year-month (date and time in file name)").tag(
				PhotoBackupFolderStructure.byYearDashMonthWithTimestamp)
			Text("Year-month/Type").tag(PhotoBackupFolderStructure.byYearDashMonthAndType)
			Text("Year/Month/Day").tag(PhotoBackupFolderStructure.byDateComponent)
			Text("Year/Month/Day/Type").tag(PhotoBackupFolderStructure.byDateComponentAndType)
		}
		.pickerStyle(.menu)

		if folderStructure == .byYearDashMonthWithTimestamp {
			Text(
				"Choose a fixed time zone to keep file names stable. With “Current”, changing time zones can rename every photo or cause duplicate exports."
			)
			.font(.footnote)
			.foregroundStyle(.secondary)
		}
		else if folderStructure == .singleFolderDatePrefixed {
			Text(
				"The date prefix uses your device’s current time zone. Changing time zones can give some photos a different file name and cause duplicate exports."
			)
			.font(.footnote)
			.foregroundStyle(.secondary)
		}
	}
}

struct PhotoBackupTimeZoneView: View {
	@Binding var timeZone: PhotoBackupTimeZone
	@State var localTimeZone = TimeZone.current

	var body: some View {
		Picker("Use time zone", selection: $timeZone) {
			Text("Current").tag(PhotoBackupTimeZone.current)
			Text("GMT").tag(PhotoBackupTimeZone.specific(timeZone: TimeZone.gmt.identifier))
			if localTimeZone.identifier != TimeZone.gmt.identifier {
				Text(localTimeZone.description).tag(PhotoBackupTimeZone.specific(timeZone: localTimeZone.identifier))
			}

			// Keep a saved time zone selectable after the device moves to another time zone.
			if case .specific(timeZone: let identifier) = timeZone,
				identifier != TimeZone.gmt.identifier, identifier != localTimeZone.identifier
			{
				Text(identifier).tag(PhotoBackupTimeZone.specific(timeZone: identifier))
			}
		}
		.pickerStyle(.menu)
	}
}

struct PhotoBackupTimeZoneExplainerView: View {
	let timeZone: PhotoBackupTimeZone

	var body: some View {
		switch timeZone {
		case .specific(timeZone: let tz):
			Text(
				"The dates in the file names/paths will always be in the '\(tz)' timezone. If a photo was taken in a different time zone and close to midnight, the day may differ. Changing this setting may cause photos to be saved once again."
			)
		case .current:
			Text(
				"The dates in the file names/paths will be in the configured time zone of your device at the time the back-up is made. This may cause items to be exported more than once when you move between time zones. Changing this setting may cause photos to be saved once again."
			)
		}
	}
}
