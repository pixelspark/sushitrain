// Copyright (C) 2024 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
import SwiftUI
@preconcurrency import SushitrainCore

#if os(iOS)
	private struct WaitView: View {
		@Environment(AppState.self) private var appState
		@Binding var isPresented: Bool

		@State private var position: CGPoint = .zero
		@State private var velocity: CGSize = CGSize(width: 1, height: 1)
		@State private var timer: Timer? = nil

		let spinnerSize = CGSize(width: 240, height: 70)

		var body: some View {
			GeometryReader { geometry in
				ZStack {
					Color.black
						.edgesIgnoringSafeArea(.all)

					if !appState.isFinished {
						VStack(alignment: .leading, spacing: 10) {
							OverallStatusView().frame(maxWidth: .infinity)

							if appState.photoBackup.isBackingUp {
								PhotoBackupProgressView(photoBackup: appState.photoBackup)
							}

							Text(
								velocity.height > 0
									? "Tap to close"
									: "The screen will stay on until finished"
							)
							.dynamicTypeSize(.xSmall)
							.foregroundStyle(.gray)
							.multilineTextAlignment(.center)
							.frame(maxWidth: .infinity)
						}
						.frame(width: spinnerSize.width, height: spinnerSize.height)
						.position(position)
					}
				}
				.statusBar(hidden: true)
				.persistentSystemOverlays(.hidden)
				.onTapGesture {
					isPresented = false
				}
				.onAppear {
					UIApplication.shared.isIdleTimerDisabled = true
					position = CGPoint(x: geometry.size.width / 2, y: geometry.size.height / 2)
					startTimer(in: geometry.size)
				}
				.onDisappear {
					UIApplication.shared.isIdleTimerDisabled = false
					timer?.invalidate()
				}
			}
		}

		private func startTimer(in size: CGSize) {
			timer = Timer.scheduledTimer(withTimeInterval: 0.016, repeats: true) { _ in
				DispatchQueue.main.async {
					if appState.isFinished {
						self.isPresented = false
						return
					}

					// Update position
					position.x += velocity.width
					position.y += velocity.height

					// Bounce off walls
					if position.x - spinnerSize.width / 2 <= 0
						|| position.x + spinnerSize.width / 2 >= size.width
					{
						velocity.width *= -1
					}
					if position.y - spinnerSize.height / 2 <= 0
						|| position.y + spinnerSize.height / 2 >= size.height
					{
						velocity.height *= -1
					}
				}
			}
		}
	}
#endif

private struct OverallDownloadProgressView: View {
	@Environment(AppState.self) private var appState
	@State private var lastProgress: (Date, SushitrainProgress)? = nil
	@State private var progress: (Date, SushitrainProgress)? = nil
	@State private var peerStatusText: String = ""

	var body: some View {
		Group {
			if let (date, progress) = progress {
				NavigationLink(destination: DownloadsView()) {
					ProgressView(value: progress.percentage, total: 1.0) {
						VStack {
							HStack {
								Label(
									"Receiving \(progress.filesTotal) files...",
									systemImage: "arrow.down"
								)
								.foregroundStyle(.green)
								.symbolEffect(.pulse, value: date)
								.badge(localFormattedPercentage(Double(progress.percentage)))
								.frame(maxWidth: .infinity)
								Spacer()
							}

							self.speeds
						}
					}
					.tint(.green)
				}
			}
			else {
				Label("Receiving files...", systemImage: "arrow.down")
					.foregroundStyle(.green)
					.badge(self.peerStatusText)
					.frame(maxWidth: .infinity)
			}
		}
		.task(id: self.appState.eventCounter) {
			await self.updateProgress()
		}
	}

	@ViewBuilder private var speeds: some View {
		// Download speed
		HStack {
			Spacer()
			if let (date, progress) = progress, let (lastDate, lastProgress) = self.lastProgress {
				let diffBytes = progress.bytesDone - lastProgress.bytesDone
				let diffTime = date.timeIntervalSince(lastDate)
				let speed = Int64(Double(diffBytes) / Double(diffTime))
				let formatter = ByteCountFormatter()

				if speed > 0 && diffTime > 0 {
					Text("\(formatter.string(fromByteCount: speed))/s")
						.foregroundStyle(.green)
					let secondsToGo = Duration(
						secondsComponent: (progress.bytesTotal - progress.bytesDone) / speed, attosecondsComponent: 0)
					let secondsToGoFormatted: String = secondsToGo.formatted(.time(pattern: .hourMinuteSecond(padHourToLength: 0)))
					Text(secondsToGoFormatted).foregroundStyle(.green)
				}
				else {
					Text("(Transfer speed unknown)").foregroundStyle(.gray)
				}
			}
		}
	}

	private func updateProgress() async {
		self.peerStatusText = "\(self.appState.client.connectedPeerCount())/\(await self.appState.peers().count - 1)"

		self.lastProgress = self.progress
		if let p = self.appState.client.getTotalDownloadProgress() {
			self.progress = (Date.now, p)
		}
		else {
			self.progress = nil
		}
	}
}

private struct NetworkStatusView: View {
	@Environment(AppState.self) private var appState
	// shouldDisableConnectivity reads this ObservableObject through AppState.
	// Observe it directly so settings changes also refresh this view.
	@ObservedObject var userSettings: AppUserSettings
	@State private var showInfo: Bool = false

	private var isSlowConnection: Bool {
		if #available(iOS 26, macOS 26, *) {
			return appState.currentNetworkPath?.linkQuality == .minimal
		}
		return false
	}

	private var isLimitedConnection: Bool {
		guard let path = appState.currentNetworkPath else { return false }
		if path.isConstrained || path.isExpensive { return true }
		if #available(iOS 26, macOS 26, *) {
			return path.isUltraConstrained
		}
		return false
	}

	var body: some View {
		Group {
			if appState.shouldDisableConnectivity {
				Label("Network connectivity temporarily disabled", systemImage: "antenna.radiowaves.left.and.right")
					.foregroundStyle(.orange)
			}
			else if let path = appState.currentNetworkPath {
				if path.status == .satisfied {
					if isSlowConnection {
						Label("Slow internet connection", systemImage: "antenna.radiowaves.left.and.right").foregroundStyle(.orange)
					}
					else if isLimitedConnection {
						Label("Limited internet connection", systemImage: "antenna.radiowaves.left.and.right").foregroundStyle(.orange)
					}
				}
				else if path.status == .unsatisfied {
					Label("No internet connection available", systemImage: "antenna.radiowaves.left.and.right.slash").foregroundStyle(
						.red)
				}
			}
		}.onTapGesture {
			self.showInfo = true
		}
		.alert(isPresented: $showInfo) {
			if appState.shouldDisableConnectivity {
				Alert(
					title: Text("Network connectivity temporarily disabled"),
					message: Text(
						"Connections to other devices have been temporarily disabled, because you have configured Synctrain to not use the type of network connection that is currently available, and/or to disable connectivity when in low power mode."
					)
				)
			}
			else {
				Alert(
					title: Text("Internet connection quality"),
					message: Text(
						"The internet connection status is determined by the system. When the internet connection is limited or degraded, file synchronization and streaming over the internet may be slower than usual, or not work at all. File streaming and synchronization with devices that are on the same local network is expected to work as usual."
					))
			}
		}
	}
}

struct OverallStatusView: View {
	@Environment(AppState.self) private var appState
	@State private var connectedPeerCount = 0
	@State private var peerCount = 0
	@State private var isDownloading = false
	@State private var isUploading = false

	var body: some View {
		Group {
			if self.connectedPeerCount > 0 {
				if isDownloading || isUploading {
					if isDownloading {
						OverallDownloadProgressView()
					}

					// Uploads
					if isUploading {
						NavigationLink(destination: UploadsView()) {
							OverallUploadStatusView()
						}
					}
				}
				else {
					Label("Connected", systemImage: "checkmark.circle.fill").foregroundStyle(.green)
						.badge(Text(peerStatusText))
						.contentTransition(.numericText())
				}
			}
			else {
				Label("Not connected", systemImage: "network.slash")
					.badge(Text(self.peerStatusText))
					.foregroundColor(.gray)
					.contentTransition(.numericText())
			}
		}
		.task(id: appState.eventCounter) {
			await self.update()
		}
	}

	private var peerStatusText: String {
		if peerCount > 0 {
			return "\(connectedPeerCount)/\(peerCount - 1)"
		}
		return ""
	}

	private func update() async {
		let isDownloading = self.appState.client.isDownloading()
		let isUploading = self.appState.client.isUploading()
		let connectedPeerCount = self.appState.client.connectedPeerCount()
		let peerCount = await self.appState.peers().count

		withAnimation {
			self.isDownloading = isDownloading
			self.isUploading = isUploading
			self.connectedPeerCount = connectedPeerCount
			self.peerCount = peerCount
		}
	}
}

private struct OverallUploadStatusView: View {
	@Environment(AppState.self) private var appState

	@State private var progress: SushitrainProgress? = nil
	@State private var lastRefresh: ContinuousClock.Instant?
	@State private var refreshing = false

	var body: some View {
		ZStack {
			ProgressView(value: progress?.percentage ?? 0, total: 1.0) {
				Label(
					progress == nil ? "Sending files..." : "Sending \(progress!.filesTotal) files...",
					systemImage: "arrow.up"
				)
				.contentTransition(.numericText())
				.foregroundStyle(.green)
				.symbolEffect(.pulse, value: progress?.percentage ?? 0)
				.badge(localFormattedPercentage(Double(progress?.percentage ?? 0)))
				.frame(maxWidth: .infinity)
			}.tint(.green)
		}
		.task(id: appState.lastUploadProgress) {
			// Only query the index on recent upload events, at most once every five seconds.
			guard let event = appState.lastUploadProgress, event.duration(to: .now) < .seconds(5), !refreshing else { return }
			if let lastRefresh, lastRefresh.duration(to: event) < .seconds(5) { return }

			refreshing = true
			lastRefresh = .now
			let client = appState.client
			let newProgress = await Task.detached {
				client.getRemainingUploadProgress()
			}.value

			withAnimation {
				progress = newProgress
			}
			refreshing = false
		}
	}
}

struct StartView: View {
	@Environment(AppState.self) private var appState
	@Environment(\.navigateTo) private var navigateTo
	@Binding var topLevelRoute: Route?

	@ObservedObject var userSettings: AppUserSettings

	#if os(iOS)
		@ObservedObject var backgroundManager: BackgroundManager
	#endif

	#if os(macOS)
		@Environment(\.openWindow) private var openWindow
	#endif

	@State private var qrCodeShown = false
	@State private var showWaitScreen: Bool = false

	@State private var showAddresses = false
	@State private var showAddFolderSheet = false

	@State private var addingFolder = AddFolder()
	@State private var addingDeviceID = ""
	@State private var addingDevice = false

	@State private var showNoPeersEnabledWarning = false
	@State private var peers: [SushitrainPeer]? = nil
	@State private var folders: [SushitrainFolder]? = nil

	@State private var inaccessibleExternalFolders: [SushitrainFolder] = []
	@State private var foldersWithIssues: [SushitrainFolder] = []
	@State private var fixingInaccessibleExternalFolder: SushitrainFolder? = nil
	@State private var isDiskSpaceSufficient = true
	@State private var longTimeNotSeenDevices: [SushitrainPeer] = []
	@State private var changesCount = 0
	@State private var showMaintenance = false
	@State private var lastDatabaseMaintenance: Date? = nil

	@State private var showError: Error? = nil

	var body: some View {
		Form {
			Section {
				OverallStatusView()
					.contextMenu {
						#if os(iOS)
							if !self.appState.isFinished {
								if #available(iOS 26, *) {
									self.continueInBackgroundMenu(untilFinished: true)
								}
								else {
									Button("Wait for completion", systemImage: "hourglass.circle") {
										self.showWaitScreen = true
									}
								}
							}

							if #available(iOS 26, *) {
								self.continueInBackgroundMenu(untilFinished: false)
							}
						#endif

						#if os(macOS)
							Button("Statistics...") {
								openWindow(id: "stats")
							}
						#endif
					}

				#if os(iOS)
					if #available(iOS 26, *) {
						if backgroundManager.runningContinuedTask != nil {
							Button(
								"Will continue in the background",
								systemImage: backgroundManager.stopRunningContinuedTask ? "stop.circle.fill" : "stop.circle"
							) {
								backgroundManager.stopContinuedSync()
							}.disabled(backgroundManager.stopRunningContinuedTask)
						}
					}
				#endif

				NetworkStatusView(userSettings: userSettings)
			}

			Section {
				DeviceIDView(
					device: appState.client.peer(withID: appState.localDeviceID)!,
					displayMode: userSettings.$startViewDeviceDisplay
				)
			} header: {
				userSettings.startViewDeviceDisplay == .name ? Text("This device") : Text("This device's identifier")
			}

			// Disk space warning
			if !isDiskSpaceSufficient {
				Section {
					DiskSpaceWarningView()
				}
			}

			// Getting started, device issues
			if let p = peers, p.isEmpty {
				self.gettingStartedDevices()
			}
			self.deviceIssuesSection()

			// Getting started, folder issues
			if let f = folders, f.isEmpty {
				self.gettingStartedFolders()
			}
			self.folderIssuesSection()

			self.maintenanceIssuesSection()

			Section("Manage files and folders") {
				NavigationLink(destination: ChangesView(userSettings: appState.userSettings)) {
					Label("Recent changes", systemImage: "clock.arrow.2.circlepath").badge(changesCount)
				}.disabled(changesCount == 0)
			}

			self.bookmarksSection()

			if appState.photoBackup.isReady {
				#if os(iOS)
					Section {
						PhotoBackupButton(photoBackup: appState.photoBackup)
					} footer: {
						PhotoBackupStatusView(photoBackup: appState.photoBackup)
					}
				#else
					Section {
						PhotoBackupButton(photoBackup: appState.photoBackup)
						PhotoBackupStatusView(photoBackup: appState.photoBackup)
					}
				#endif
			}
		}
		#if os(macOS)
			.formStyle(.grouped)
		#endif
		.navigationTitle("Start")
		#if os(iOS)
			.toolbar {
				ToolbarItem {
					NavigationLink(destination: SettingsView(userSettings: appState.userSettings)) {
						Image(systemName: "gear").accessibilityLabel("Settings")
					}
				}
			}
		#endif
		#if os(iOS)
			.fullScreenCover(isPresented: $showWaitScreen) {
				WaitView(isPresented: $showWaitScreen)
			}
		#endif
		.sheet(isPresented: Binding.isNotNil($fixingInaccessibleExternalFolder)) {
			if let fe = self.fixingInaccessibleExternalFolder {
				NavigationStack {
					ExternalFolderInaccessibleView(folder: fe)
						.navigationTitle(fe.displayName)
						.frame(minHeight: 300)
						.toolbar {
							SheetButton(role: .done) {
								self.fixingInaccessibleExternalFolder = nil
							}
						}
				}
			}
		}
		.sheet(isPresented: $showMaintenance) {
			MaintenanceView()
		}
		.alert(
			"An error has occurred", isPresented: Binding.isNotNil($showError),
			actions: {
				Button("OK") {
					showError = nil
				}
			},
			message: {
				Text(showError?.localizedDescription ?? "")
			}
		)
		.task(id: appState.eventCounter) {
			await self.update()
		}
		.onChange(of: appState.userSettings.ignoreLongTimeNoSeeDevices.count) { _, _ in
			Task {
				await self.update()
			}
		}
		.onChange(of: userSettings.longTimeNoSeeDeviceIntervals.value) {
			Task {
				await self.update()
			}
		}
		.onChange(of: showMaintenance) {
			Task {
				await self.update()
			}
		}
	}

	#if os(iOS)
		@ViewBuilder @available(iOS 26, *) private func continueInBackgroundMenu(untilFinished: Bool) -> some View {
			Section(untilFinished ? "Wait for completion" : "Synchronize in the background") {
				if !backgroundManager.canScheduleBackgroundTasks,
					let url = URL(string: UIApplication.openSettingsURLString)
				{
					Link("Enable background processing in Settings", destination: url)
				}
				Button("For 10 seconds", systemImage: "play.circle") {
					self.startBackgroundSyncFor(untilFinished ? .timeOrFinished(seconds: 10) : .time(seconds: 10))
				}.disabled(backgroundManager.runningContinuedTask != nil || !backgroundManager.canScheduleBackgroundTasks)

				Button("For 1 minute", systemImage: "play.circle") {
					self.startBackgroundSyncFor(untilFinished ? .timeOrFinished(seconds: 60) : .time(seconds: 60))
				}.disabled(backgroundManager.runningContinuedTask != nil || !backgroundManager.canScheduleBackgroundTasks)

				Button("For 10 minutes", systemImage: "play.circle") {
					self.startBackgroundSyncFor(untilFinished ? .timeOrFinished(seconds: 10 * 60) : .time(seconds: 10 * 60))
				}.disabled(backgroundManager.runningContinuedTask != nil || !backgroundManager.canScheduleBackgroundTasks)

				Button("For 1 hour", systemImage: "play.circle") {
					self.startBackgroundSyncFor(untilFinished ? .timeOrFinished(seconds: 3600) : .time(seconds: 3600))
				}.disabled(backgroundManager.runningContinuedTask != nil || !backgroundManager.canScheduleBackgroundTasks)

				if untilFinished {
					Divider()

					Button("Wait inside the app", systemImage: "hourglass.circle") {
						self.showWaitScreen = true
					}.disabled(appState.isFinished)
				}
			}
		}

		@available(iOS 26, *) private func startBackgroundSyncFor(_ type: ContinuedTaskType) {
			withAnimation {
				do {
					try backgroundManager.startContinuedSync(type)
				}
				catch {
					self.showError = error
				}
			}
		}
	#endif

	@ViewBuilder private func bookmarksSection() -> some View {
		if !self.userSettings.bookmarkedRoutes.isEmpty {
			Section("Bookmarks") {
				ForEach(self.appState.bookmarkedRoutesAsRoute, id: \.url.absoluteString) { bookmark in
					Button(bookmark.localizedTitle, systemImage: "bookmark.fill") {
						self.navigateTo(bookmark)
					}.contextMenu {
						if case .folder(folderID: let folderID, prefix: let prefix) = bookmark {
							// Rescan (sub)directory
							Button("Rescan subdirectory") {
								if let folder = self.appState.client.folder(withID: folderID) {
									try? folder.rescanSubdirectory(prefix)
								}
							}

							Divider()
						}

						Button("Remove bookmark", role: .destructive) {
							self.userSettings.bookmarkedRoutes.removeAll(where: { bookmarkedURL in
								guard let bookmarkedRoute = Route(url: bookmarkedURL) else {
									return true
								}

								return bookmarkedRoute == bookmark
							})
						}
					}
					#if os(macOS)
						.buttonStyle(.link)
					#endif
				}
			}
		}
	}

	@ViewBuilder private func gettingStartedFolders() -> some View {
		Section("Getting started") {
			VStack(alignment: .leading, spacing: 10) {
				Label("Add your first folder", systemImage: "folder.badge.plus").bold()
				Text(
					"To synchronize files, add a folder. Folders that have the same folder ID on multiple devices will be synchronized with eachother."
				)
				Button("Add folder...", systemImage: "plus") {
					addingFolder = AddFolder()
					showAddFolderSheet = true
				}
				#if os(macOS)
					.padding([.bottom], 5)
					.buttonStyle(.link)
				#endif
			}
			.sheet(
				isPresented: $showAddFolderSheet,
				onDismiss: {
					Task {
						await self.update()
					}
				}
			) {
				NavigationStack {
					AddFolderView(adding: addingFolder, shown: $showAddFolderSheet)
				}
			}
		}
	}

	@ViewBuilder private func gettingStartedDevices() -> some View {
		Section("Getting started") {
			VStack(alignment: .leading, spacing: 10) {
				Label("Add your first device", systemImage: "externaldrive.badge.plus")
					.bold()
				Text(
					"To synchronize files, first add a remote device. Either select a device from the list below, or add manually using the device ID."
				)
				Button("Add device...", systemImage: "plus") {
					addingDeviceID = ""
					addingDevice = true
				}
				#if os(macOS)
					.padding([.bottom], 5)
					.buttonStyle(.link)
				#endif
			}
			.sheet(
				isPresented: $addingDevice,
				onDismiss: {
					Task {
						await self.update()
					}
				}
			) {
				NavigationStack {
					AddDeviceView(suggestedDeviceID: $addingDeviceID, shown: $addingDevice)
				}
			}
		}
	}

	@ViewBuilder private func maintenanceIssuesSection() -> some View {
		if self.appState.maintenanceManager.isDatabaseMaintenanceRequired(warning: true) {
			Section {
				Button("Perform database maintenance", systemImage: "bubbles.and.sparkles") {
					showMaintenance = true
				}
				#if os(macOS)
					.buttonStyle(.link)
				#endif
			} header: {
				Text("Database maintenance")
			} footer: {
				if let lastDatabaseMaintenance = lastDatabaseMaintenance {
					Text(
						"Every once in a while, Synctrain needs to clean up its internal database. The last database maintenance was performed at \(lastDatabaseMaintenance.formatted(date: .abbreviated, time: .standard)). Tap the above button to start maintenance now."
					)
				}
				else {
					Text(
						"Every once in a while, Synctrain needs to clean up its internal database. No database maintenance has been performed yet. Tap the above button to start maintenance now."
					)
				}
			}
		}
	}

	@ViewBuilder private func deviceIssuesSection() -> some View {
		if showNoPeersEnabledWarning || !longTimeNotSeenDevices.isEmpty {
			Section("Devices that need your attention") {
				// All devices are disabled
				if showNoPeersEnabledWarning {
					VStack(alignment: .leading, spacing: 5) {
						Label(
							"All devices are paused",
							systemImage: "exclamationmark.triangle.fill"
						)
						.bold()
						.foregroundStyle(.orange)
						Text(
							"Synchronization is disabled for all associated devices. To restart synchronization, re-enable synchronization on the 'devices' page, or tap here to enable all devices."
						)
						.foregroundStyle(.orange)
					}
					.onTapGesture {
						Task {
							Log.info("Attempting to fix 'no devices are connected'")
							self.appState.userSettings.userPausedDevices.removeAll()
							#if os(iOS)
								await self.appState.suspend(false)
							#endif
							Log.info("Updating device suspension")
							await self.appState.updateDeviceSuspension()
							showNoPeersEnabledWarning = false
							Log.info("Done fixing 'no devices are connected'")
						}
					}
				}

				// Devices not seen for a while
				if !longTimeNotSeenDevices.isEmpty {
					ForEach(longTimeNotSeenDevices, id: \.id) { device in
						if let lastSeen = device.lastSeen()?.date() {
							NavigationLink(destination: DeviceView(device: device)) {
								Label(
									"Device '\(device.displayName)' has not connected since \(lastSeen.formatted())",
									systemImage: "exclamationmark.triangle.fill"
								)
								.foregroundStyle(.orange)
							}.contextMenu {
								Button("Ignore for this device") {
									appState.userSettings.ignoreLongTimeNoSeeDevices.insert(device.deviceID())
									Task {
										await self.update()
									}
								}
							}
						}
					}
				}
			}
		}
	}

	@ViewBuilder private func folderIssuesSection() -> some View {
		if !appState.foldersWithExtraFiles.isEmpty || !foldersWithIssues.isEmpty || !inaccessibleExternalFolders.isEmpty {
			Section("Folders that need your attention") {
				// External folders that have become inaccessible
				ForEach(inaccessibleExternalFolders, id: \.folderID) { folder in
					Button(action: {
						self.fixingInaccessibleExternalFolder = folder
					}) {
						Label(
							"Folder '\(folder.displayName)' is not accessible anymore",
							systemImage: "xmark.app"
						)
						.foregroundStyle(.red)
					}
					#if os(macOS)
						.buttonStyle(.link)
					#endif
				}

				// Folders with other configuration issues
				ForEach(foldersWithIssues, id: \.folderID) { folder in
					NavigationLink(destination: {
						FolderView(folder: folder)
					}) {
						let issue = folder.issue ?? String(localized: "unknown error")
						Label(
							"Folder '\(folder.displayName)' has an issue: \(issue)",
							systemImage: "exclamationmark.triangle.fill"
						)
						.foregroundStyle(.red)
					}
				}

				// Folders with extra files
				ForEach(appState.foldersWithExtraFiles, id: \.self) { folderID in
					if let folder = appState.client.folder(withID: folderID) {
						NavigationLink(destination: {
							ExtraFilesView(folder: folder)
						}) {
							Label(
								"Folder '\(folder.displayName)' has extra files",
								systemImage: "exclamationmark.triangle.fill"
							)
							.foregroundStyle(.orange)
						}
					}
					// Folder may have been recently deleted; in that case it cannot be accessed anymore
				}
			}
		}
	}

	private func update() async {
		self.lastDatabaseMaintenance = appState.client.lastMaintenanceTime()?.date()
		await self.updateFoldersWithIssues()

		// Check to see if there are peers connected
		let p = await self.appState.peers()
		self.peers = p
		self.folders = await self.appState.folders().sorted()
		self.longTimeNotSeenDevices = await self.appState.getPeersNotSeenForALongTime()

		isDiskSpaceSufficient = appState.client.isDiskSpaceSufficient()

		// Determine number of changes
		self.changesCount = appState.lastChanges.count(where: { change in
			guard let folder = appState.client.folder(withID: change.folderID) else {
				return false
			}

			if appState.userSettings.hideHiddenFolders && folder.isHidden == true {
				return false
			}

			guard let entry = try? folder.getFileInformation(change.path) else {
				return false
			}
			return !entry.isDirectory()
		})

		await self.appState.updateBadge()  // Updates extraneous files list
		let enabledPeerCount = p.count { !$0.isSelf() && !appState.userSettings.userPausedDevices.contains($0.deviceID()) }
		showNoPeersEnabledWarning = p.count > 1 && enabledPeerCount == 0
	}

	private func updateFoldersWithIssues() async {
		let folders = await self.appState.folders()

		// Find external folders that have become inaccessible
		self.inaccessibleExternalFolders = folders.filter { folder in
			if folder.isPaused() {
				return false
			}

			return folder.isExternal == true && !folder.isPhotoFolder
				&& !BookmarkManager.shared.hasBookmarkFor(folderID: folder.folderID)
		}

		// Find folders with other issues
		self.foldersWithIssues = folders.filter { folder in
			if folder.isPaused() {
				return false
			}
			var error: NSError? = nil
			let state = folder.state(&error)
			if !SushitrainFolder.knownGoodStates.contains(state) {
				// Do not list inaccessible external folders twice
				return !self.inaccessibleExternalFolders.contains(where: { $0.folderID == folder.folderID })
			}
			return false
		}
	}
}

private struct DiskSpaceWarningView: View {
	@State private var diskSpaceFree: Int64? = nil
	@State private var formatter = ByteCountFormatter()

	var body: some View {
		VStack(alignment: .leading, spacing: 5) {
			Label("Insufficient storage space", systemImage: "externaldrive.fill.badge.exclamationmark")
				.bold()
				.foregroundStyle(.red)
			if let b = diskSpaceFree {
				Text("There is only \(formatter.string(fromByteCount: b)) of free storage space left on this device.")
					.foregroundStyle(.red)
			}
			else {
				Text("There is little to no free storage space left on this device.")
					.foregroundStyle(.red)
			}
			Text(
				"To prevent issues, synchronization is temporarily disabled. To resume synchronization, free up space on the device by removing files, and/or by unselecting files for synchronization in selectively synced folders. If there is space available, empty the trash can, restart the app and the device."
			)
			.foregroundStyle(.red)
		}.task {
			self.update()
		}
	}

	private func update() {
		self.diskSpaceFree = Int64(SushitrainGetFreeDiskSpaceMegaBytes()) * 1024 * 1024
	}
}
