// Copyright (C) 2024 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
import SwiftUI
@preconcurrency import SushitrainCore
import QuickLook
import AVKit

struct EntryInfoView: View {
	private static let formatter = ByteCountFormatter()

	@State var entry: SushitrainEntry
	let showPath: Bool
	let siblings: [SushitrainEntry]?

	@State private var localItemURL: URL? = nil
	@State private var showFullScreenViewer = false
	@State private var showSheetViewer = false
	@State private var showCopyStreamingURL: Bool = false
	@State private var showRemoveConfirmation = false
	@State private var showDownloader: EntryDownloaderView.AfterDownloadAction? = nil
	@State private var selfIndex: Int? = nil
	@State private var fullyAvailableOnDevices: [SushitrainPeer]? = nil
	@State private var availabilityError: Error? = nil
	@State private var selectionError: ErrorMessage? = nil
	@State private var showEncryptionSheet: Bool = false
	@State private var conflictingEntries: [SushitrainEntry]? = nil
	@State private var openWithAppURL: URL? = nil
	@State private var localPath: String? = nil
	@State private var subdirectorySizeBytes: Int64? = nil
	@State private var showArchive: SushitrainArchiveProtocol? = nil
	@State private var showZIMBrowser = false

	@Environment(AppState.self) private var appState

	#if os(macOS)
		@Environment(\.openURL) private var openURL
		@Environment(\.openWindow) private var openWindow
	#endif

	var localIsOnlyCopy: Bool {
		return entry.isLocallyPresent()
			&& (self.fullyAvailableOnDevices == nil || (self.fullyAvailableOnDevices ?? []).isEmpty)
	}

	private var folder: SushitrainFolder {
		return self.entry.folder!
	}

	private var isZIM: Bool {
		entry.fileName().lowercased().hasSuffix(".zim")
	}

	private var prefersArchiveBrowser: Bool {
		["zim", "zip", "iso"].contains((entry.fileName() as NSString).pathExtension.lowercased())
	}

	var body: some View {
		if entry.isDeleted() {
			ContentUnavailableView("File was deleted", systemImage: "trash", description: Text("This file was deleted."))
		}
		else {
			Form {
				self.thumbnailView()

				// Symbolic link: show link target
				if entry.isSymlink() { Section("Link destination") { Text(entry.symlinkTarget()) } }

				self.fileDetailsSection()
				self.conflictsSection()

				if showPath {
					Section("Location") {
						NavigationLink(
							destination: BrowserView(folder: folder, prefix: entry.parentPath(), userSettings: appState.userSettings)
						) {
							Label("\(folder.label()): \(entry.parentPath())", systemImage: "folder")
						}
					}
				}

				if !entry.isDirectory() && !entry.isSymlink() && entry.size() != 0 {
					self.viewButtons()

					if isZIM {
						Section {
							Button("Browse ZIM", systemImage: "globe") {
								showZIMBrowser = true
							}
							#if os(macOS)
								.buttonStyle(.link)
							#endif
						}
					}

					// Zip
					if entry.isArchive() {
						Section {
							self.archiveButton()
						}
					}

					// Sharing
					Section {
						FileSharingLinksView(entry: entry, sync: false)
					}

					// Devices that have this file
					self.availabilitySection()

					// Remove file
					if entry.isSelected() && entry.isLocallyPresent() && folder.folderType() == SushitrainFolderTypeSendReceive {
						Section {
							self.removeButton()
						}
					}
				}

				if entry.isDirectory() {
					// Devices that have this folder and all its contents
					if let availability = self.fullyAvailableOnDevices {
						if !availability.isEmpty {
							Section("This subdirectory and all its contents are fully available on") {
								List(availability, id: \.self) { device in Label(device.displayName, systemImage: "externaldrive") }
							}
						}
					}
				}
			}
			#if os(macOS)
				.formStyle(.grouped)
			#endif
			.navigationTitle(entry.fileName())
			.errorAlert($selectionError)
			.quickLookPreview(self.$localItemURL)
			.navigationDestination(isPresented: $showZIMBrowser) {
				BrowserWebView(folderID: folder.folderID, path: entry.path(), isZIM: true)
					.navigationTitle(entry.fileName())
			}

			.userActivity(SushitrainApp.viewRouteActivityID) { ua in
				let route = Route.file(folderID: self.folder.folderID, path: self.entry.path())
				let routeURL = route.url
				ua.title = entry.fileName()
				ua.isEligibleForHandoff = true
				ua.targetContentIdentifier = routeURL.absoluteString
				ua.userInfo = [
					"version": 1,
					"url": routeURL.absoluteString,
				]
				ua.needsSave = true
			}

			// Sheet viewer
			.sheet(isPresented: $showSheetViewer) {
				FileViewerView(file: entry, siblings: siblings, inSheet: true, isShown: $showSheetViewer)
					#if os(macOS)
						.presentationSizing(.fitted).frame(minWidth: 640, minHeight: 480)
					#endif
			}

			// Full screen viewer
			#if os(iOS)
				.fullScreenCover(
					isPresented: $showFullScreenViewer,
					content: {
						FileViewerView(file: entry, siblings: siblings, inSheet: true, isShown: $showFullScreenViewer)
					})
			#elseif os(macOS)
				.sheet(isPresented: $showFullScreenViewer) {
					FileViewerView(file: entry, siblings: siblings, inSheet: true, isShown: $showFullScreenViewer)
					.presentationSizing(.fitted)
					.frame(minWidth: 640, idealWidth: 960, minHeight: 480, idealHeight: 580)
				}
			#endif

			.sheet(isPresented: Binding.isNotNil($showArchive)) {
				if let archive = self.showArchive {
					self.archiveSheet(archive: archive)
				}
			}

			.sheet(item: $showDownloader) { action in
				self.downloaderSheet(action: action)
			}

			.sheet(isPresented: $showCopyStreamingURL) {
				self.copyStreamingURLSheet()
			}

			.sheet(isPresented: $showEncryptionSheet) {
				EncryptionView(entry: self.entry)
			}

			.toolbar {
				// Next/previous buttons
				if let selfIndex = selfIndex, let siblings = siblings {
					ToolbarItemGroup(placement: .navigation) {
						Button("Previous", systemImage: "chevron.up") { next(-1) }.keyboardShortcut(KeyEquivalent.upArrow)  // Cmd-up
							.disabled(selfIndex < 1)

						Button("Next", systemImage: "chevron.down") { next(1) }.keyboardShortcut(KeyEquivalent.downArrow)  // Cmd-down
							.disabled(selfIndex >= siblings.count - 1)
					}
				}

				#if os(macOS)
					ToolbarItemGroup(placement: .primaryAction) {
						self.shareButton()

						// Menu for advanced actions
						Menu {
							Button("Encryption details...", systemImage: "lock.document.fill") { showEncryptionSheet = true }
								.disabled(!(self.entry.folder?.hasEncryptedPeers ?? false))

							Button("Explore archive contents...", systemImage: "doc.zipper") {
								showArchive = self.entry.archive()
							}
							.disabled(!self.entry.isArchive())
						} label: {
							Label("Advanced", systemImage: "ellipsis")
						}

						// Open in Finder button
						Button(
							openInFilesAppLabel, systemImage: "arrow.up.forward.app",
							action: {
								if let localPathActual = localPath { openURLInSystemFilesApp(url: URL(fileURLWithPath: localPathActual)) }
							}
						).labelStyle(.iconOnly).disabled(localPath == nil)
					}
				#else
					ToolbarItem {
						self.shareButton()
					}
				#endif
			}

			.onAppear {
				selfIndex = self.siblings?.firstIndex(of: entry)
			}

			.task(id: appState.eventCounter) {
				await self.update()
			}

			.onChange(of: entry, initial: true) { _, _ in
				self.subdirectorySizeBytes = nil
				self.fullyAvailableOnDevices = nil
				self.showArchive = nil
				self.showZIMBrowser = false
				self.update()
			}
		}
	}

	@ViewBuilder private func shareButton() -> some View {
		if entry.isLocallyPresent() {
			FileShareLink(file: entry)
		}
		else {
			Button("Share", systemImage: "square.and.arrow.up") {
				self.showDownloader = .share
			}
		}
	}

	@ViewBuilder private func fileDetailsSection() -> some View {
		Section {
			if !entry.isDirectory() && !entry.isSymlink() {
				Text("File size").badge(Self.formatter.string(fromByteCount: entry.size()))
			}

			if let subDirSize = self.subdirectorySizeBytes, entry.isDirectory() {
				Text("Subdirectory size").badge(Self.formatter.string(fromByteCount: subDirSize))
			}

			if let md = entry.modifiedAt()?.date(), !entry.isSymlink() {
				Text("Last modified").badge(md.formatted(date: .abbreviated, time: .shortened))

				let mby = entry.modifiedByShortDeviceID()
				if !mby.isEmpty {
					if let modifyingDevice = appState.client.peer(withShortID: mby) {
						if modifyingDevice.deviceID() == appState.localDeviceID {
							Text("Last modified from").badge(Text("This device"))
						}
						else {
							Text("Last modified from").badge(modifyingDevice.displayName)
						}
					}
				}
			}

			if self.folder.isSelective() == true && !entry.isSymlink() {
				let isExplicitlySelected = entry.isExplicitlySelected()

				Toggle(
					"Synchronize with this device", systemImage: "pin",
					isOn: Binding(
						get: { entry.isExplicitlySelected() == true || entry.isSelected() },
						set: { selected in
							do {
								try entry.setExplicitlySelected(selected)
							}
							catch {
								selectionError = ErrorMessage(error)
							}
						}
					)
				).disabled(
					// We're doing something weird
					!folder.isIdleOrSyncing || isExplicitlySelected == nil
						// Selected implicitly by parent
						|| (entry.isSelected() && isExplicitlySelected == false)
						// We have the only copy
						|| (isExplicitlySelected == true && localIsOnlyCopy)
						// File is selected but is not local, we are probably still downloading it
						|| (entry.isSelected() && !entry.isLocallyPresent())
				)
			}
		} footer: {
			self.selectiveSyncFooter()
		}
	}

	@ViewBuilder private func conflictsSection() -> some View {
		// Conflicts
		if let ce = conflictingEntries, !ce.isEmpty {
			Section("Conflicting versions of this file") {
				ForEach(ce) { (conflictingEntry: SushitrainEntry) in
					if conflictingEntry.path() != self.entry.path() {
						EntryLinkView(
							appState: appState, entry: conflictingEntry, inFolder: self.folder, siblings: ce, honorTapToPreview: false
						) {
							// TODO: attempt to interpret conflict file name, show date/time/device info neatly
							Text(conflictingEntry.fileName()).foregroundStyle(.red)
						}
					}
				}
			}
		}
	}

	@ViewBuilder private func thumbnailView() -> some View {
		if !entry.isDirectory() && !entry.isSymlink() && entry.size() > 0
			&& (entry.canThumbnail || prefersArchiveBrowser)
		{
			ThumbnailView(
				file: entry,
				showFileName: false,
				showErrorMessages: true,
				onTap: {
					self.onTapThumbnail()
				}
			)
			.padding(.all, 0)
			.frame(height: 200)
			// Fixes issue where image is still tappable outside its rectangle
			.contentShape(Rectangle().inset(by: 0))
			.cornerRadius(8.0)
			.listRowInsets(EdgeInsets())
		}
		else {
			EmptyView()
		}
	}

	@ViewBuilder private func availabilitySection() -> some View {
		// Devices that have this file
		if !self.entry.isSymlink() {
			if let availability = self.fullyAvailableOnDevices {
				if availability.isEmpty && self.folder.connectedPeerCount() > 0 {
					Section {
						Label(
							"This file is not fully available on any connected device",
							systemImage: "externaldrive.trianglebadge.exclamationmark"
						).foregroundStyle(.orange)
					}
				}
				else {
					Section("This file is fully available on") {
						if availability.isEmpty {
							Text("There are currently no devices connected that have a full copy of this file.")
						}
						else {
							ForEach(availability, id: \.self) { device in
								Label(device.displayName, systemImage: "externaldrive")
							}
						}
					}
				}
			}
			else {
				if let err = self.availabilityError {
					Section {
						Label(
							"Could not determine file availability: \(err.localizedDescription)",
							systemImage: "externaldrive.trianglebadge.exclamationmark"
						).foregroundStyle(.orange)
					}
				}
				else {
					Section {
						Label("Checking availability on other devices...", systemImage: "externaldrive.badge.questionmark")
							.foregroundStyle(.gray)
					}
				}
			}
		}
	}

	private func update() async {
		let file = self.entry
		self.subdirectorySizeBytes = await Task.detached {
			if file.isDirectory() {
				var size: Int64 = 0
				do {
					try file.recursiveSize(&size)
					return size
				}
				catch {
					Log.warn("could not calculate subdirectory size: \(error.localizedDescription)")
				}
			}
			return nil
		}.value
	}

	@ViewBuilder private func removeButton() -> some View {
		Button("Remove file from all devices", systemImage: "trash", role: .destructive) {
			showRemoveConfirmation = true
		}
		#if os(macOS)
			.buttonStyle(.link)
		#endif
		.foregroundColor(.red)
		.confirmationDialog(
			self.localIsOnlyCopy
				? "Are you sure you want to remove this file from all devices? The local copy of this file is the only one currently available on any device. This will remove the last copy. It will not be possible to recover the file after removing it."
				: "Are you sure you want to remove this file from all devices?", isPresented: $showRemoveConfirmation,
			titleVisibility: .visible
		) {
			Button("Remove the file from all devices", role: .destructive) {
				try? entry.remove()
			}
		}
	}

	@ViewBuilder private func archiveButton() -> some View {
		Button("Explore archive contents", systemImage: "doc.zipper") {
			showArchive = self.entry.archive()
		}
		#if os(macOS)
			.buttonStyle(.link)
		#endif
	}

	@ViewBuilder private func selectiveSyncFooter() -> some View {
		if !entry.isSymlink() && self.folder.isSelective() == true
			&& (entry.isSelected() && entry.isExplicitlySelected() == false)
		{
			Text("This item is synchronized with this device because a parent folder is synchronized with this device.")
		}

		if !entry.isSymlink() {
			if entry.isExplicitlySelected() == true {
				if localIsOnlyCopy {
					if self.folder.connectedPeerCount() > 0 {
						Text("There are currently no other devices connected that have a full copy of this file.")
					}
					else {
						Text(
							"There are currently no other devices connected, so it can't be established that this file is fully available on at least one other device."
						)
					}
				}
			}
			else if entry.isExplicitlySelected() == false && !self.entry.isLocallyPresent() {
				if self.folder.connectedPeerCount() == 0 {
					Text(
						"When you select this file, it will not become immediately available on this device, because there are no other devices connected to download the file from."
					)
				}
				else if let fa = self.fullyAvailableOnDevices, fa.isEmpty {
					Text(
						"When you select this file, it will not become immediately available on this device, because none of the currently connected devices have a full copy of the file that can be downloaded."
					)
				}
			}
		}
	}

	@ViewBuilder private func archiveSheet(archive: SushitrainArchiveProtocol) -> some View {
		NavigationStack {
			ArchiveView(archive: archive, prefix: "")
				.navigationTitle(entry.fileName())
		}
		.toolbar {
			SheetButton(role: .done) {
				showArchive = nil
			}
		}
	}

	@ViewBuilder private func downloaderSheet(action: EntryDownloaderView.AfterDownloadAction) -> some View {
		NavigationStack {
			EntryDownloaderView(file: entry, action: action)
				#if os(iOS)
					.navigationBarTitleDisplayMode(.inline)
				#endif
				.toolbar {
					SheetButton(role: .cancel) {
						showDownloader = nil
					}
				}
		}
	}

	private func streamingURLView() -> some View {
		#if os(iOS)
			return StreamingURLView(entry: self.entry, backgroundManager: appState.backgroundManager)
		#else
			return StreamingURLView(entry: self.entry)
		#endif
	}

	@ViewBuilder private func copyStreamingURLSheet() -> some View {
		NavigationStack {
			self.streamingURLView()
				.navigationTitle("Stream in another app")
				.toolbar {
					SheetButton(role: .done) {
						showCopyStreamingURL = false
					}
				}
		}
	}

	@ViewBuilder private func viewButtons() -> some View {
		#if os(macOS)
			let openInSafariButton = Button("Open in Safari", systemImage: "safari") {
				if let u = URL(string: self.entry.onDemandURL()) {
					openURL(u)
				}
			}
			.buttonStyle(.link).disabled(folder.connectedPeerCount() == 0)
			.contextMenu {
				Button("Copy to clipboard", systemImage: "doc.on.doc") {
					if let u = URL(string: self.entry.onDemandURL()) {
						writeTextToPasteboard(u.absoluteString)
					}
				}
			}
		#endif

		if entry.isSelected() {
			// Selective sync uses copy in working dir
			if entry.isLocallyPresent() {
				if let localPathActual = localPath {
					Section {
						if !prefersArchiveBrowser {
							Button("View file", systemImage: "eye", action: { localItemURL = URL(fileURLWithPath: localPathActual) })
								#if os(macOS)
									.buttonStyle(.link)
								#endif
						}

						#if os(macOS)
							if let appURL = openWithAppURL {
								Button("Open with '\(appURL.lastPathComponent)'", systemImage: "app.badge") {
									NSWorkspace.shared.open(URL(fileURLWithPath: localPathActual))
								}.buttonStyle(.link)
							}
						#endif

						#if os(iOS)
							// On macOS, this button is in the toolbar; on iOS there is not enough horizontal space
							Button(
								openInFilesAppLabel, systemImage: "arrow.up.forward.app",
								action: { openURLInSystemFilesApp(url: URL(fileURLWithPath: localPathActual)) }
							).disabled(localPath == nil)
						#endif
					}
				}
			}
			else {
				// Waiting for sync
				Section { DownloadProgressView(file: entry, folder: folder) }
			}
		}
		else {
			let streamInOtherAppButton = Button("Stream in another app", systemImage: "arrow.down.app.fill") {
				self.showCopyStreamingURL = true
			}.disabled(folder.connectedPeerCount() == 0)
				#if os(macOS)
					.buttonStyle(.link)
				#endif

			let streamButton = Button(
				"Stream", systemImage: entry.isVideo ? "tv" : "music.note",
				action: {
					if entry.isVideo {
						showFullScreenViewer = true
					}
					else if entry.isAudio {
						showSheetViewer = true
					}
				}
			).disabled(folder.connectedPeerCount() == 0)
				#if os(macOS)
					.buttonStyle(.link)
				#endif

			let quickViewButton = Button(
				"View file", systemImage: "arrow.down.circle",
				action: {
					if entry.isWebPreviewable {
						showSheetViewer = true
					}
					else {
						showDownloader = .quickLook(dismissAfterClose: true)
					}
				}
			).disabled(folder.connectedPeerCount() == 0)
				#if os(macOS)
					.buttonStyle(.link)
				#endif

			if !entry.isArchive() && !prefersArchiveBrowser {
				Section {
					if entry.isMedia {
						// Stream button
						#if os(macOS)
							HStack {
								quickViewButton
								streamButton
								streamInOtherAppButton
								openInSafariButton
							}
						#else
							quickViewButton
							streamButton
							if #available(iOS 26, *) {
								streamInOtherAppButton
							}
						#endif
					}
					else {
						#if os(macOS)
							HStack {
								quickViewButton
								openInSafariButton
							}
						#else
							quickViewButton
						#endif
					}
				}
			}
			else {
				EmptyView()
			}
		}
	}

	private func update() {
		Task {
			await updateConflicts()
		}

		Task {
			let fileEntry = self.entry

			// Obtain local paths
			var error: NSError? = nil
			self.localPath = entry.isLocallyPresent() ? entry.localNativePath(&error) : nil
			#if os(macOS)
				if let localPathActual = self.localPath {
					self.openWithAppURL =
						error == nil ? NSWorkspace.shared.urlForApplication(toOpen: URL(fileURLWithPath: localPathActual)) : nil
				}
			#endif

			do {
				self.availabilityError = nil
				let availability = try await Task.detached { [fileEntry] in return (try fileEntry.peersWithFullCopy()).asArray() }
					.value

				withAnimation {
					self.fullyAvailableOnDevices = availability.flatMap { devID in
						if let p = self.appState.client.peer(withID: devID) { return [p] }
						return []
					}.sorted(by: { $0.displayName < $1.displayName })
				}
			}
			catch {
				self.availabilityError = error
				self.fullyAvailableOnDevices = nil
			}
		}
	}

	private func onTapThumbnail() {
		if isZIM {
			showZIMBrowser = true
			return
		}
		if prefersArchiveBrowser {
			showArchive = entry.archive()
			return
		}
		#if os(macOS)
			// On macOS prefer local QuickLook
			if let localPath = localPath, self.entry.isLocallyPresent() {
				localItemURL = URL(fileURLWithPath: localPath)
			}
			else if self.entry.isVideo || self.entry.isImage || self.entry.isWebPreviewable {
				#if os(macOS)
					// Cmd-click to open preview window directory
					if NSEvent.modifierFlags.contains(.command) {
						openWindow(id: "preview", value: Preview(folderID: self.entry.folder!.folderID, path: self.entry.path()))
					}
					else {
						showFullScreenViewer = true
					}
				#else
					showFullScreenViewer = true
				#endif
			}
		#elseif os(iOS)
			// On iOS prefer streaming view over QuickLook
			if entry.isVideo || entry.isImage {
				showFullScreenViewer = true
			}
			else if let localPath = localPath, entry.isLocallyPresent() {
				localItemURL = URL(fileURLWithPath: localPath)
			}
			else if entry.isWebPreviewable {
				showFullScreenViewer = true
			}
		#endif
	}

	private func updateConflicts() async {
		self.conflictingEntries = []
		let file = self.entry
		let folder = self.folder
		do {
			self.conflictingEntries = try await Task.detached {
				let conflicts = try folder.conflicts(inSubdirectory: file.parentPath())
				if let conflictSiblings = conflicts.conflictSiblings(file.path()) {
					var ce: [SushitrainEntry] = []
					for a in 0..<conflictSiblings.count() {
						let conflictItem = conflictSiblings.item(at: a)
						let conflictEntry = try folder.getFileInformation(conflictItem)
						if conflictEntry.path() != file.path() {
							ce.append(conflictEntry)
						}
					}
					return ce
				}
				else {
					return []
				}
			}.value
		}
		catch {
			Log.warn("Could not fetch conflicts for file \(file.path()): \(error.localizedDescription)")
		}
	}

	private func next(_ offset: Int) {
		if let siblings = siblings {
			if let idx = siblings.firstIndex(of: self.entry) {
				let newIndex = idx + offset
				if newIndex >= 0 && newIndex < siblings.count {
					entry = siblings[newIndex]
					selfIndex = self.siblings?.firstIndex(of: entry)
				}
			}
		}
	}
}

private struct DownloadProgressView: View {
	@Environment(AppState.self) private var appState
	let file: SushitrainEntry
	let folder: SushitrainFolder

	@State private var lastProgress: (Date, SushitrainProgress)? = nil
	@State private var progress: (Date, SushitrainProgress)? = nil

	private var durationFormatter: DateComponentsFormatter {
		let d = DateComponentsFormatter()
		d.allowedUnits = [.day, .hour, .minute]
		d.unitsStyle = .abbreviated
		return d
	}

	var body: some View {
		Group {
			if let (date, progress) = self.progress {
				ProgressView(value: progress.percentage, total: 1.0) {
					VStack {
						HStack {
							Label("Downloading file...", systemImage: "arrow.clockwise").foregroundStyle(.green).symbolEffect(
								.pulse, value: date)
							Spacer()
						}

						if let (lastDate, lastProgress) = self.lastProgress {
							HStack {
								let diffBytes = progress.bytesDone - lastProgress.bytesDone
								let diffTime = date.timeIntervalSince(lastDate)
								let speed = Int64(Double(diffBytes) / Double(diffTime))
								let formatter = ByteCountFormatter()

								Spacer()
								Text("\(formatter.string(fromByteCount: speed))/s").foregroundStyle(.green)

								if speed > 0 {
									let secondsToGo = TimeInterval((progress.bytesTotal - progress.bytesDone) / speed)
									Text(durationFormatter.string(from: secondsToGo) ?? "").foregroundStyle(.green)
								}
							}
						}
					}
				}.tint(.green)
			}
			else {
				Label("Waiting to synchronize...", systemImage: "hourglass")
			}
		}.task(id: self.appState.eventCounter) {
			self.updateProgress()
		}
	}

	private func updateProgress() {
		self.lastProgress = self.progress
		if let p = self.appState.client.getDownloadProgress(forFile: self.file.path(), folder: self.folder.folderID) {
			self.progress = (Date.now, p)
		}
		else {
			self.progress = nil
		}
	}
}

struct FileSharingLinksView: View {
	let entry: SushitrainEntry
	let sync: Bool  // In some contexts, such as inside a context menu, async tasks don't run
	@State private var sharingLink: URL? = nil

	private func update() async {
		self.sharingLink = nil
		let entry = self.entry
		self.sharingLink = await Task.detached {
			return await entry.externalSharingURLExpensive()
		}.value
	}

	private var linkToUse: URL? {
		if self.sync { return self.entry.externalSharingURLExpensive() }
		return self.sharingLink
	}

	var body: some View {
		if entry.hasExternalSharingURL {
			Group {
				if let link = linkToUse {
					ShareLink(item: link) { Label("Share external link", systemImage: "link.circle") }
						#if os(macOS)
							.buttonStyle(.link)
						#endif
				}
				else {
					EmptyView()
				}

				#if os(macOS)
					// On macOS, the share sheet doesn't have an obvious 'copy URL' option
					Button("Copy external link", systemImage: "link.circle") {
						if let se = self.sharingLink {
							writeURLToPasteboard(url: se)
						}
						else if let se = entry.externalSharingURLExpensive() {
							writeURLToPasteboard(url: se)
						}
					}.buttonStyle(.link)
				#endif
			}.task { await self.update() }
				.onChange(of: entry) { Task { await self.update() } }
		}
	}
}

private struct StreamingURLView: View {
	let entry: SushitrainEntry

	#if os(iOS)
		@ObservedObject var backgroundManager: BackgroundManager
	#endif

	@State private var url: String = ""
	@State private var copied = false
	@Environment(AppState.self) private var appState

	var body: some View {
		Form {
			Section {
				Text("To allow other apps to stream this file from Synctrain, it must remain running in the background.")
					.listRowBackground(Color.clear)
			}

			#if os(iOS)
				if #available(iOS 26, *) {
					Section {
						Button(
							"Run in the background for an hour",
							systemImage: backgroundManager.runningContinuedTask != nil ? "stop.circle" : "play.circle"
						) {
							withAnimation {
								if backgroundManager.runningContinuedTask != nil {
									backgroundManager.stopContinuedSync()
								}
								else {
									try? backgroundManager.startContinuedSync(.time(seconds: 3600))
								}
							}
						}.disabled(backgroundManager.stopRunningContinuedTask)
					}
				}
			#endif

			if canStream {
				if hasVLC {
					Section {
						Button("Stream file in VLC", systemImage: "cone") {
							self.streamWithVLC()
						}
						#if os(macOS)
							.buttonStyle(.link)
						#endif
					}
				}

				Section {
					#if os(macOS)
						Text(
							"The URL shown below can be used in other applications that support streaming (such as VLC) until Synctrain is closed."
						).listRowBackground(Color.clear)
					#endif

					#if os(iOS)
						Text(
							"The URL shown below can be used in other applications that support streaming (such as VLC) while Synctrain is running in the background."
						)
					#endif

					Text(self.url).monospaced().textSelection(.enabled)

					Button("Copy to clipboard", systemImage: copied ? "checkmark.circle.dotted" : "doc.on.doc") {
						writeTextToPasteboard(self.url)
						withAnimation {
							self.copied = true
						}
					}.disabled(copied)
						#if os(macOS)
							.buttonStyle(.link)
						#endif
				}
			}
		}
		#if os(macOS)
			.formStyle(.grouped)
		#endif
		.task {
			self.url = entry.playbackURL()
		}
	}

	private func streamWithVLC() {
		// The streaming server can change ports while the sheet is open.
		let streamURL = entry.playbackURL()
		guard !streamURL.isEmpty else { return }
		#if os(iOS)
			UIApplication.shared.open(vlcStreamingURL(for: streamURL), options: [:], completionHandler: nil)
		#else
			if let url = URL(string: streamURL),
				let vlcAppURL = NSWorkspace.shared.urlForApplication(withBundleIdentifier: "org.videolan.vlc")
			{
				NSWorkspace.shared.open([url], withApplicationAt: vlcAppURL, configuration: NSWorkspace.OpenConfiguration())
			}
		#endif
	}

	private var hasVLC: Bool {
		#if os(iOS)
			UIApplication.shared.canOpenURL(vlcStreamingURL(for: self.url))
		#else
			return NSWorkspace.shared.urlForApplication(withBundleIdentifier: "org.videolan.vlc") != nil
		#endif
	}

	private var canStream: Bool {
		#if os(iOS)
			return backgroundManager.runningContinuedTask != nil
		#else
			return true
		#endif
	}
}

func vlcStreamingURL(for url: String) -> URL {
	// VLC wants to see 'http%3A%2F%2F' at the start of the URL parameter for it to interpret
	// the whole think as percent-encoded URL. Therefore, we need to percent-encode '://' but *not*
	// the 'http'-part.
	// See https://github.com/videolan/vlc-ios/blob/33a8cc42e73e9126432c4b614f62da02a1c70a64/Sources/Helpers/Network/URLHandler.swift#L95
	return URL(
		string:
			"vlc-x-callback://x-callback-url/stream?url=\(url.addingPercentEncoding(withAllowedCharacters: CharacterSet.alphanumerics)!)"
	)!
}
