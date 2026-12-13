// Copyright (C) 2025 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
import SwiftUI
import QuickLook
@preconcurrency import SushitrainCore

#if os(macOS)
	struct BrowserTableView: View {
		let folder: SushitrainFolder
		let files: [SushitrainEntry]
		let subdirectories: [SushitrainEntry]
		let viewStyle: BrowserViewStyle

		@State private var selection = Set<SushitrainEntry.ID>()
		@State private var openedEntry: (SushitrainEntry, Bool)? = nil
		@State private var sortOrder = [EntryComparator(order: .forward, sortBy: .name)]
		@State private var entries: [SushitrainEntry] = []
		@State private var showDownloaderFor: SushitrainEntry? = nil

		@SceneStorage("BrowserTableViewConfig") private var columnCustomization: TableColumnCustomization<SushitrainEntry>
		@Environment(\.openURL) private var openURL
		@Environment(AppState.self) private var appState

		#if os(macOS)
			@Environment(\.openWindow) private var openWindow
		#endif

		private static let formatter = ByteCountFormatter()

		private func entryById(_ id: SushitrainEntry.ID) -> SushitrainEntry? {
			if let found = subdirectories.first(where: { $0.id == id }) {
				return found
			}
			if let found = files.first(where: { $0.id == id }) {
				return found
			}
			return nil
		}

		private func entriesForIds(_ ids: Set<SushitrainEntry.ID>) -> [SushitrainEntry] {
			return self.entries.filter { ids.contains($0.id) }
		}

		private func copy(_ entry: SushitrainEntry) {
			if let url = entry.localNativeFileURL as? NSURL, let refURL = url.fileReferenceURL() {
				writeURLToPasteboard(url: refURL)
			}
			else if let url = URL(string: entry.onDemandURL()) {
				writeURLToPasteboard(url: url)
			}
		}

		var body: some View {
			Table(
				of: SushitrainEntry.self,
				selection: self.$selection,
				sortOrder: $sortOrder,
				columnCustomization: $columnCustomization,
				columns: {
					// Name and icon
					TableColumn("Name", sortUsing: EntryComparator(order: .forward, sortBy: .name)) {
						(entry: SushitrainEntry) in
						EntryNameView(entry: entry, viewStyle: self.viewStyle)
							.environment(self.appState)  // Needed because for some reason it does not propagate
					}
					.defaultVisibility(.visible)
					.customizationID("name")

					// File extension
					TableColumn(
						"File type", sortUsing: EntryComparator(order: .forward, sortBy: .fileExtension)
					) {
						(entry: SushitrainEntry) in
						Text(entry.extension())
							.foregroundStyle(Color.primary)
							.opacity(entry.isLocallyPresent() ? 1.0 : EntryView.remoteFileOpacity)
					}
					.width(min: 32, max: 64)
					.defaultVisibility(.hidden)
					.customizationID("extension")

					// File size
					TableColumn(
						"Size",
						sortUsing: EntryComparator(order: .forward, sortBy: .size)
					) { entry in
						if !entry.isDirectory() {
							Text(Self.formatter.string(fromByteCount: entry.size()))
								.foregroundStyle(Color.primary)
								.opacity(entry.isLocallyPresent() ? 1.0 : EntryView.remoteFileOpacity)
						}
					}
					.width(min: 100, max: 120)
					.defaultVisibility(.hidden)
					.alignment(.trailing)
					.customizationID("size")

					// Last modified date
					TableColumn(
						"Last modified",
						sortUsing: EntryComparator(order: .forward, sortBy: .lastModifiedDate)
					) { (entry: SushitrainEntry) in
						if let md = entry.modifiedAt()?.date(), !entry.isSymlink() {
							Text(md.formatted(date: .numeric, time: .shortened))
								.foregroundStyle(Color.primary)
								.opacity(entry.isLocallyPresent() ? 1.0 : EntryView.remoteFileOpacity)
						}
					}
					.width(min: 150, max: 180)
					.defaultVisibility(.hidden)
					.alignment(.leading)
					.customizationID("lastModifiedDate")

				},
				rows: {
					ForEach(entries) { entry in
						TableRow(entry).draggable(entry)
					}
				}
			)
			.task {
				await self.update()
			}
			.onChange(of: self.sortOrder, initial: false) { _, _ in
				Task {
					await self.update()
				}
			}
			.onChange(of: self.files, initial: false) { _, _ in
				Task {
					await self.update()
				}
			}
			.onChange(of: self.subdirectories, initial: false) { _, _ in
				Task {
					await self.update()
				}
			}
			.contextMenu(
				forSelectionType: SushitrainEntry.ID.self,
				menu: self.itemsMenu,
				primaryAction: self.doubleClick
			)
			.navigationDestination(isPresented: Binding.isNotNil($openedEntry)) {
				self.nextView()
			}
			.sheet(item: $showDownloaderFor) { downloadEntry in
				self.downloaderSheet(entry: downloadEntry)
			}
		}

		@ViewBuilder private func itemsMenu(items: Set<SushitrainEntry.ID>) -> some View {
			if items.isEmpty {
				EmptyView()
			}
			else if let item = items.first, items.count == 1 {
				// Single item selected
				if let oe = self.entryById(item) {
					if oe.isDirectory() {
						Button("Subdirectory properties", systemImage: "folder.badge.gearshape") {
							self.openedEntry = (oe, false)
						}.labelStyle(.titleAndIcon)
					}
					else {
						Button("Show info", systemImage: "info.circle") {
							self.openedEntry = (oe, false)
						}.labelStyle(.titleAndIcon)
					}

					// Preview and copy (only for files, not folders)
					if !oe.isDirectory() && !oe.isSymlink() {
						#if os(macOS)
							Button("Show preview", systemImage: "doc.text.magnifyingglass") {
								openWindow(
									id: "preview",
									value: Preview(folderID: self.folder.folderID, path: oe.path())
								)
							}.disabled(!oe.canPreview)

							// Copy
							Button("Copy", systemImage: "document.on.document") {
								self.copy(oe)
							}
							.disabled(!oe.isLocallyPresent())
							.labelStyle(.titleAndIcon)
						#endif
					}

					// Regular sharing
					EntryShareButton(
						entry: oe,
						showDownloader: Binding(
							get: {
								self.showDownloaderFor != nil
							},
							set: { nv in
								if nv {
									self.showDownloaderFor = oe
								}
								else {
									self.showDownloaderFor = nil
								}
							})
					).labelStyle(.titleAndIcon)

					// Show item in Finder
					if oe.canShowInFinder {
						Button(openInFilesAppLabel, systemImage: "arrow.up.forward.app") {
							try? oe.showInFinder()
						}
						.labelStyle(.titleAndIcon)
					}

					// External sharing
					if oe.hasExternalSharingURL {
						Divider()
						FileSharingLinksView(entry: oe, sync: true)
							.labelStyle(.titleAndIcon)
					}

					Divider()
					ItemSelectToggleView(file: oe)
				}
			}
			else {
				// Multiple items selected
				Text("\(items.count) items selected")

				MultiItemSelectToggleView(files: self.entriesForIds(items))
			}
		}

		@ViewBuilder private func downloaderSheet(entry: SushitrainEntry) -> some View {
			NavigationStack {
				EntryDownloaderView(file: entry, action: .share)
					#if os(iOS)
						.navigationBarTitleDisplayMode(.inline)
					#endif
					.toolbar {
						SheetButton(role: .cancel) {
							showDownloaderFor = nil
						}
					}
			}
		}

		@ViewBuilder private func nextView() -> some View {
			if let (oe, honorTapToPreview) = openedEntry {
				if oe.isSymlink() {
					if !honorTapToPreview {
						// Just show symlink properties
						EntryInfoView(entry: oe, showPath: false, siblings: self.entries)
					}
					else if let targetEntry = try? oe.symlinkTargetEntry() {
						// Symlink to a directory
						if targetEntry.isDirectory() {
							if let targetFolder = targetEntry.folder {
								BrowserView(folder: targetFolder, prefix: targetEntry.path() + "/", userSettings: appState.userSettings)
							}
						}
						else {
							// Symlink to file
							if honorTapToPreview && appState.userSettings.tapFileToPreview {
								FileViewerView(
									file: targetEntry,
									siblings: entries,
									inSheet: false,
									isShown: .constant(true)
								)
								.navigationTitle(targetEntry.fileName())
							}
							else {
								EntryInfoView(entry: targetEntry, showPath: false, siblings: self.entries)
							}
						}
					}
					else {
						// Symlink to URL, case is handled elsewhere
						EmptyView()
					}
				}
				else if oe.isDirectory() {
					if honorTapToPreview {
						BrowserView(folder: folder, prefix: oe.path() + "/", userSettings: appState.userSettings)
					}
					else {
						EntryInfoView(entry: oe, showPath: false, siblings: self.entries)
					}
				}
				else {
					// Only on iOS
					if honorTapToPreview && appState.userSettings.tapFileToPreview {
						FileViewerView(
							file: oe, siblings: entries,
							inSheet: false,
							isShown: .constant(true)
						)
						.navigationTitle(oe.fileName())
					}
					else {
						EntryInfoView(entry: oe, showPath: false, siblings: self.entries)
					}
				}
			}
			else {
				EmptyView()
			}
		}

		private func doubleClick(_ items: Set<SushitrainEntry.ID>) {
			if let item = items.first, items.count == 1 {
				if let oe = self.entryById(item) {
					// Symlink to URLs should be opened externally
					if oe.isSymlink() {
						if let targetURL = oe.symlinkTargetURL {
							openURL(targetURL)
							return
						}
					}

					#if os(macOS)
						// Tap to preview on macOS opens a new window
						if appState.userSettings.tapFileToPreview {
							if oe.canPreview {
								openWindow(
									id: "preview",
									value: Preview(
										folderID: self.folder.folderID,
										path: oe.path()
									))
								return
							}
						}
					#endif

					// Regular case: just open the entry in a next view
					self.openedEntry = (oe, true)
				}
			}
		}

		private func update() async {
			self.entries = await Task.detached {
				var a = self.subdirectories + self.files
				await a.sort(using: self.sortOrder)
				return a
			}.value
		}
	}

	struct MultiItemSelectToggleView: View {
		@Environment(AppState.self) private var appState
		let files: [SushitrainEntry]

		private var isAvailable: Bool {
			return files.allSatisfy {
				$0.isSelectionToggleAvailable && !$0.isSelectionToggleShallowDisabled
			}
		}

		private var allSelected: Bool? {
			var anySelected: Bool = false
			var anyDeselected: Bool = false

			for file in files {
				if !file.isSelectionToggleAvailable || file.isSelectionToggleShallowDisabled {
					return nil
				}

				guard let explicitlySelected = file.isExplicitlySelected() else { return nil }
				let s = explicitlySelected || file.isSelected()
				anySelected = anySelected || s
				anyDeselected = anyDeselected || !s
			}

			switch (anySelected, anyDeselected) {
			case (true, true): return nil
			case (true, false): return true
			case (false, true): return false
			case (false, false): return false
			}

		}

		private func selectAll(_ s: Bool) async {
			// [folderID: [path: selected]]
			var filesPerFolder: [String: [String: Bool]] = [:]

			do {
				// Sort files by folder
				for file in files {
					let explicitlySelected = try file.checkedIsExplicitlySelected()
					if file.isSelected() && !explicitlySelected {
						continue  // File is implicitly selected
					}

					if let fid = file.folder?.folderID {
						if var ff = filesPerFolder[fid] {
							ff[file.path()] = s
							filesPerFolder[fid] = ff
						}
						else {
							filesPerFolder[fid] = [file.path(): s]
						}
					}
				}

				if !s {
					let itemCount = filesPerFolder.values.reduce(0) { $0 + $1.count }
					guard itemCount > 0 else { return }
					// The context menu has closed, so a SwiftUI alert on this toggle would disappear with it.
					let confirmation = NSAlert()
					confirmation.messageText = String(localized: "Remove from this device?")
					confirmation.informativeText = String(
						localized:
							"This will stop synchronizing \(itemCount) selected items and remove their local copies, including files inside selected subdirectories. Files with local changes or without another available copy will be kept. Copies on other devices will not be removed."
					)
					confirmation.addButton(withTitle: String(localized: "Remove from this device")).hasDestructiveAction = true
					confirmation.addButton(withTitle: String(localized: "Cancel"))
					guard confirmation.runModal() == .alertFirstButtonReturn else { return }
				}

				// Batch select by folder
				for (folderID, selection) in filesPerFolder {
					if let folder = appState.client.folder(withID: folderID) {
						let json = try JSONEncoder().encode(selection)
						try folder.setExplicitlySelectedJSON(json)
					}
				}
			}
			catch {
				// We can't use our own alert since by the time we get here, the context menu is gone
				appState.alert(message: error.localizedDescription)
			}
		}

		var body: some View {
			Toggle(
				"Synchronize with this device", systemImage: "pin",
				isOn: Binding(
					get: { allSelected == true },
					set: { s in
						Task {
							await selectAll(s)
						}
					})
			)
			.disabled(!self.isAvailable)
		}
	}

	private struct EntryNameView: View {
		let entry: SushitrainEntry
		let viewStyle: BrowserViewStyle

		@Environment(AppState.self) private var appState

		private var showThumbnail: Bool {
			return self.viewStyle == .thumbnailList
		}

		var body: some View {
			if self.showThumbnail && !self.entry.isDirectory() {
				// Thubmnail view shows thumbnail image next to the file name
				HStack(alignment: .center, spacing: 9.0) {
					ThumbnailView(file: entry, showFileName: false, showErrorMessages: false)
						.frame(width: 60, height: 40)
						.cornerRadius(6.0)
						.help(entry.fileName())

					// The entry name (grey when not locally present)
					Text(entry.fileName())
						.multilineTextAlignment(.leading)
						.foregroundStyle(entry.isConflictCopy() ? Color.red : Color.primary)
						.opacity(entry.isLocallyPresent() ? 1.0 : EntryView.remoteFileOpacity)
					Spacer()
				}
				.frame(maxWidth: .infinity)
				.padding(0)
			}
			else {
				HStack {
					Image(systemName: entry.systemImage)
						.foregroundStyle(entry.color ?? Color.accentColor)
					Text(entry.fileName())
						.multilineTextAlignment(.leading)
						.foregroundStyle(entry.isConflictCopy() ? Color.red : Color.primary)
						.opacity(entry.isLocallyPresent() ? 1.0 : EntryView.remoteFileOpacity)
					Spacer()
				}
				.frame(maxWidth: .infinity)
			}
		}
	}
#endif
