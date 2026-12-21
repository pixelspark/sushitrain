// Copyright (C) 2024 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
import SwiftUI
import SushitrainCore

private struct FolderMetricView: View {
	@Environment(AppState.self) private var appState
	let metric: FolderMetric
	let folder: SushitrainFolder
	@ObservationIgnored let bytesFormatter = ByteCountFormatter()
	@State private var stats: SushitrainFolderStats? = nil

	var body: some View {
		if self.metric != .none {
			self.metricView()
				.foregroundStyle(.secondary)
				.task(id: appState.eventCounter) {
					await self.updateMetric()
				}
		}
	}

	private func metricView() -> some View {
		if let stats = self.stats {
			switch self.metric {
			case .localFileCount:
				if let cnt = stats.local?.files {
					if cnt <= 0 {
						return Text("-")
					}
					return Text(cnt.formatted())
				}
				return Text("")

			case .globalFileCount:
				if let cnt = stats.global?.files {
					if cnt <= 0 {
						return Text("-")
					}
					return Text(cnt.formatted())
				}
				return Text("")

			case .localSize:
				if let cnt = stats.local?.bytes {
					if cnt <= 0 {
						return Text("-")
					}
					return Text(bytesFormatter.string(fromByteCount: cnt))
				}
				return Text("")

			case .globalSize:
				if let cnt = stats.global?.bytes {
					if cnt <= 0 {
						return Text("-")
					}
					return Text(bytesFormatter.string(fromByteCount: cnt))
				}
				return Text("")

			case .localPercentage:
				if let local = stats.local, let global = stats.global {
					let p =
						global.bytes > 0
						? (Double(local.bytes) / Double(global.bytes)) : 1.0
					if p <= 0 {
						return Text("-")
					}
					return Text(localFormattedPercentage(p))
				}
				return Text("")

			case .none:
				fatalError()
			}
		}
		else {
			return Text("")
		}
	}

	private func updateMetric() async {
		let folder = self.folder
		if !folder.isPaused() {
			self.stats = await Task {
				do {
					return try folder.statistics()
				}
				catch {
					Log.warn("failed to obtain folder metrics: \(error.localizedDescription)")
				}
				return nil
			}.value
		}
		else {
			self.stats = nil
		}
	}
}

private struct FoldersSection: View {
	let groupName: String
	let folders: [SushitrainFolder]
	var editSettings: ((SushitrainFolder) -> Void)? = nil
	@ObservedObject var userSettings: AppUserSettings

	@State private var isExpanded: Bool = true

	var body: some View {
		let visibleFolders = userSettings.hideHiddenFolders ? folders.filter { $0.isHidden != true } : folders
		if !visibleFolders.isEmpty {
			Section(isExpanded: $isExpanded) {
				ForEach(visibleFolders, id: \.self.folderID) { (folder: SushitrainFolder) in
					NavigationLink(value: Route.folder(folderID: folder.folderID, prefix: nil)) {
						if folder.isPaused() {
							Label(folder.displayName, systemImage: folder.systemImage)
								.foregroundStyle(.gray)
						}
						else {
							HStack {
								Label(folder.displayName, systemImage: folder.systemImage)
								if !folder.isPhotoFolder {
									Spacer()
									FolderMetricView(
										metric: self.userSettings.viewMetric, folder: folder
									)
								}
							}
						}
					}
					.contextMenu {
						if folder.isRegularFolder {
							Button(
								openInFilesAppLabel, systemImage: "arrow.up.forward.app",
								action: {
									if let url = folder.localNativeURL {
										openURLInSystemFilesApp(url: url)
									}
								}
							)
							.labelStyle(.titleAndIcon)
						}

						#if os(iOS)
							if let editSettings = editSettings {
								Button("Folder settings...", systemImage: "folder.badge.gearshape") {
									editSettings(folder)
								}
							}
						#endif
					}
				}
			} header: {
				Text(groupName)
			}
		}
	}
}

struct FoldersList: View {
	var selection: Binding<Route?>? = nil
	var showStart: Bool = false
	@ObservedObject var userSettings: AppUserSettings
	var onAdd: ((AddFolder) -> Void)? = nil

	@Environment(AppState.self) private var appState

	@State private var discoveredFolders: [SushitrainPendingFolder] = []
	@State private var foldersByGroup: [String: [SushitrainFolder]] = [:]
	@State private var showSettingsFor: SushitrainFolder? = nil

	@SceneStorage("discoveredFoldersExpanded") private var discoveredFoldersExpanded = false

	private struct FolderGroup: Identifiable {
		var id: String
	}

	private var folderGroups: [FolderGroup] {
		return foldersByGroup.keys.sorted().map { FolderGroup(id: $0) }
	}

	var body: some View {
		List(selection: selection) {
			if self.showStart {
				Section {
					NavigationLink(value: Route.start) {
						Label("Start", systemImage: self.appState.syncState.systemImage)
					}

					NavigationLink(value: Route.devices) {
						Label("Devices", systemImage: "externaldrive.fill")
					}
				}
			}

			ForEach(self.folderGroups) { folderGroup in
				FoldersSection(
					groupName: folderGroup.id,
					folders: self.foldersByGroup[folderGroup.id]!,
					editSettings: { self.showSettingsFor = $0 },
					userSettings: self.userSettings
				)
			}

			#if os(macOS)
				if let onAdd = self.onAdd {
					Section {
						Button("Add folder...", systemImage: "plus") {
							onAdd(AddFolder())
						}
						.buttonStyle(.link)
					}
				}
			#endif

			self.pendingFoldersView()
		}
		.task(id: appState.eventCounter) {
			await self.update()
		}
		#if os(iOS)
			.sheet(item: $showSettingsFor) { folder in
				NavigationStack {
					FolderView(folder: folder)
					.toolbar {
						SheetButton(role: .save) {
							showSettingsFor = nil
						}
					}
				}
			}
		#endif
	}

	@ViewBuilder private func pendingFoldersView() -> some View {
		if let onAdd = self.onAdd, !discoveredFolders.isEmpty {
			let rows = ForEach(discoveredFolders, id: \.folderID) { folder in
				Button {
					onAdd(AddFolder(pendingFolder: folder))
				} label: {
					Label {
						if folder.label.isEmpty || folder.label == folder.folderID {
							Text(folder.folderID)
						}
						else {
							VStack(alignment: .leading) {
								Text(folder.label)
								Text(folder.folderID).font(.caption).foregroundStyle(.secondary)
							}
						}
					} icon: {
						Image(systemName: "plus")
					}
				}
			}

			// For some reason, isExpanded is accepted on iOS but doesn't do anything in regular lists, other than
			// randomly hide contents...
			#if os(macOS)
				Section("Discovered folders", isExpanded: $discoveredFoldersExpanded) {
					rows.buttonStyle(.link)
				}
			#else
				Section("Discovered folders") {
					rows
				}
			#endif
		}
	}

	private func update() async {
		let folders = await appState.folders().sorted(by: {
			$0.displayName.compare($1.displayName, options: .numeric) == .orderedAscending
		})
		// A newer event may have started another refresh while folders were being fetched.
		guard !Task.isCancelled else { return }
		self.foldersByGroup = Dictionary(grouping: folders, by: { $0.group() })

		if self.foldersByGroup[""] != nil {
			self.foldersByGroup[String(localized: "Folders")] = self.foldersByGroup.removeValue(forKey: "")
		}

		guard let pending = try? self.appState.client.pendingFolders() else {
			self.discoveredFolders = []
			return
		}
		let addedFolders = Set(folders.map(\.folderID))
		self.discoveredFolders = (pending.folderIDs()?.asArray() ?? [])
			.filter { !addedFolders.contains($0) }
			.sorted()
			.compactMap { pending.folder(withID: $0) }
	}
}

struct FoldersView: View {
	@Environment(AppState.self) private var appState

	@State private var addFolder: AddFolder? = nil

	var body: some View {
		FoldersList(
			userSettings: appState.userSettings,
			onAdd: { addFolder in
				self.addFolder = addFolder
			}
		)
		.navigationTitle("Folders")
		.navigationDestination(for: Route.self) { r in
			RouteView(route: r)
		}
		.sheet(item: $addFolder) { addFolder in
			NavigationStack {
				AddFolderView(
					adding: addFolder,
					shown: Binding(
						get: { self.addFolder != nil },
						set: { if !$0 { self.addFolder = nil } }
					))
			}
		}
		.toolbar {
			ToolbarItem(placement: .primaryAction) {
				Button("Add folder", systemImage: "plus") {
					addFolder = AddFolder()
				}
				.labelStyle(.iconOnly)
			}

			ToolbarItem(placement: .primaryAction) {
				Menu(
					content: {
						FolderMetricPickerView(userSettings: appState.userSettings)
					},
					label: { Image(systemName: "ellipsis").accessibilityLabel(Text("Menu")) }
				)
			}
		}
	}
}

struct FolderMetricPickerView: View {
	@ObservedObject var userSettings: AppUserSettings

	var body: some View {
		Picker("Show metric", selection: self.userSettings.$viewMetric) {
			HStack {
				Text("None")
			}.tag(FolderMetric.none)

			HStack {
				Image(systemName: "number.circle.fill")
				Text("Files on this device")
			}.tag(FolderMetric.localFileCount)

			HStack {
				Image(systemName: "number.circle")
				Text("Total number of files")
			}.tag(FolderMetric.globalFileCount)

			HStack {
				Image(systemName: "scalemass.fill")
				Text("Size on this device")
			}.tag(FolderMetric.localSize)

			HStack {
				Image(systemName: "scalemass")
				Text("Total folder size")
			}.tag(FolderMetric.globalSize)

			HStack {
				Image(systemName: "percent")
				Text("Percentage on device")
			}.tag(FolderMetric.localPercentage)
		}
		.pickerStyle(.inline)

		Toggle(isOn: userSettings.$hideHiddenFolders) {
			Label("Hide hidden folders", systemImage: "eye.slash")
		}
	}
}
