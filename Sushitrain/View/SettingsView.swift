// Copyright (C) 2024-2026 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
import Foundation
import SwiftUI
import SushitrainCore

#if os(iOS)
	private struct ExportButtonView: View {
		enum ShowAlert {
			case error(Error)
			case success
		}

		@Environment(AppState.self) private var appState
		@State private var showAlert: ShowAlert? = nil

		var body: some View {
			Button("Export configuration file") {
				do {
					try self.appState.client.exportConfigurationFile()
					showAlert = .success
				}
				catch {
					showAlert = .error(error)
				}
			}
			.disabled(self.appState.client.isUsingCustomConfiguration)
			.alert(isPresented: Binding.isNotNil($showAlert)) {
				switch self.showAlert {
				case .error(let error):
					Alert(
						title: Text("An error occurred"),
						message: Text(error.localizedDescription),
						dismissButton: .default(Text("OK")))
				case .success:
					Alert(
						title: Text("Custom configuration saved"),
						message: Text(
							"The configuration file has been saved in the application folder."),
						dismissButton: .default(Text("OK")))
				case .none:
					Alert(title: Text("An error occurred"))
				}
			}
		}
	}
#endif

#if os(macOS)
	struct ConfigurationSettingsView: View {
		@Environment(AppState.self) private var appState
		@State private var showHomeDirectorySelector = false
		@State private var currentPath: URL? = nil
		@State private var showRestartAlert: Bool = false

		var body: some View {
			Form {
				Section {
					HStack {
						if let p = currentPath {
							Text(p.path(percentEncoded: false))
								.frame(maxWidth: .infinity, alignment: .leading)
								.multilineTextAlignment(.leading)
							Button(
								openInFilesAppLabel,
								systemImage: "arrow.up.forward.app",
								action: {
									openURLInSystemFilesApp(url: p)
								}
							).labelStyle(.iconOnly)
						}
						else {
							Text("(Default location)")
								.frame(maxWidth: .infinity, alignment: .leading)
								.multilineTextAlignment(.leading)
							Button(
								openInFilesAppLabel,
								systemImage: "arrow.up.forward.app",
								action: {
									let url = URL(
										fileURLWithPath: self.appState.client
											.currentConfigDirectory())
									openURLInSystemFilesApp(url: url)
								}
							).labelStyle(.iconOnly)
						}
					}

					Button("Select configuration folder...") {
						self.showHomeDirectorySelector = true
					}
					.buttonStyle(.link)

					if currentPath != nil {
						Button("Use default configuration location") {
							self.setBookmark(nil)
						}
						.buttonStyle(.link)
					}
				} header: {
					Text("Configuration folder location")
				} footer: {
					Text(
						"The configuration folder contains the settings for the app, as well as the keys to communicate with other devices and bookkeeping of synchronized folders. By default, the configuration folder is managed by the app."
					)
				}
			}
			.formStyle(.grouped)
			.navigationTitle("Configuration settings")
			.fileImporter(isPresented: $showHomeDirectorySelector, allowedContentTypes: [.directory]) {
				result in
				switch result {
				case .success(let url):
					_ = url.startAccessingSecurityScopedResource()
					if let bookmark = try? url.bookmarkData(options: [.withSecurityScope]) {
						self.setBookmark(bookmark)
					}
				case .failure(let err):
					Log.info("Failed to select home dir: \(err.localizedDescription)")
				}
			}
			.alert(
				"Configuration folder changed", isPresented: $showRestartAlert,
				actions: {
					Button("Close the app") {
						exit(0)
					}
				},
				message: {
					Text(
						"The path to the configuration folder was changed and will be used when the app is restarted. The app will now close."
					)
				}
			)
			.task {
				self.updatePath()
			}
		}

		private func setBookmark(_ data: Data?) {
			UserDefaults.standard.setValue(data, forKey: "configDirectoryBookmark")
			self.updatePath()
			self.showRestartAlert = true
		}

		private func updatePath() {
			var isStale: Bool = false
			if let bd = UserDefaults.standard.data(forKey: "configDirectoryBookmark"),
				let url = try? URL(
					resolvingBookmarkData: bd, options: [.withSecurityScope, .withoutUI],
					bookmarkDataIsStale: &isStale), !isStale
			{
				self.currentPath = url
			}
			else {
				self.currentPath = nil
			}
		}
	}
#endif

struct AdvancedSettingsView: View {
	@Environment(AppState.self) private var appState
	@ObservedObject var userSettings: AppUserSettings
	@State private var diskCacheSizeBytes: UInt? = nil
	@State private var showListeningAddresses = false
	@State private var showDiscoveryAddresses = false
	@State private var showSTUNAddresses = false
	@State private var folders: [SushitrainFolder] = []
	@State private var confirmClearThumbnailCache = false

	@State private var updateCounter = 0  // Used to force update after binding set... ugly

	#if os(macOS)
		@State private var showConfigurationSettings = false
		@State private var showTroubleshooting = false
	#endif

	var body: some View {
		Form {
			Section {
				Toggle(
					"Listen for incoming connections",
					isOn: Binding(
						get: {
							return appState.client.isListening()
						},
						set: { listening in
							try? appState.client.setListening(listening)
							self.updateCounter += 1
						}))

				// Listening addresses popup sheet
				Button("Listening addresses...", systemImage: "envelope.front") {
					showListeningAddresses = true
				}
				.disabled(!appState.client.isListening())
				#if os(macOS)
					.buttonStyle(.link)
				#endif
				.sheet(isPresented: $showListeningAddresses) {
					NavigationStack {
						AsyncAddressesView(addressType: .listening)
							.navigationTitle("Listening addresses")
							.toolbar {
								SheetButton(role: .save) {
									showListeningAddresses = false
								}
							}
					}
				}
			} header: {
				Text("Connectivity")
			} footer: {
				if appState.client.isListening() {
					Text(
						"Added devices can connect to this device on their initiative, while the app is running. This may cause additional battery drain. It is advisable to enable this only if you experience difficulty connecting to other devices."
					)
				}
				else {
					Text(
						"Connections to other devices can only be initiated by this device, not by the other added devices."
					)
				}
			}

			Section {
				Toggle(
					"One connection is enough",
					isOn: Binding(
						get: {
							return appState.client.getEnoughConnections() == 1
						},
						set: { enough in
							try! appState.client.setEnoughConnections(enough ? 1 : 0)
						}))
			} footer: {
				Text(
					"When this setting is enabled, the app will not attempt to connect to more devices after one connection has been established."
				)
			}

			Section("Discovery") {
				Toggle(
					"Announce on local networks",
					isOn: Binding(
						get: {
							return appState.client.isLocalAnnounceEnabled()
						},
						set: { nv in
							try? appState.client.setLocalAnnounceEnabled(nv)
							self.updateCounter += 1
						}))

				Toggle(
					"Announce LAN addresses",
					isOn: Binding(
						get: {
							return appState.client.isAnnounceLANAddressesEnabled()
						},
						set: { nv in
							try? appState.client.setAnnounceLANAddresses(nv)
							self.updateCounter += 1
						}))

				Toggle(
					"Announce globally",
					isOn: Binding(
						get: {
							return appState.client.isGlobalAnnounceEnabled()
						},
						set: { nv in
							try? appState.client.setGlobalAnnounceEnabled(nv)
							self.updateCounter += 1
						}))

				// Global announce addresses popup sheet
				Button("Global announce servers...", systemImage: "megaphone.fill") {
					showDiscoveryAddresses = true
				}
				.sheet(isPresented: $showDiscoveryAddresses) {
					NavigationStack {
						AsyncAddressesView(addressType: .discovery)
							.navigationTitle("Global announce servers")
							.toolbar {
								SheetButton(role: .save) {
									showDiscoveryAddresses = false
								}
							}
					}
				}
				.disabled(!appState.client.isGlobalAnnounceEnabled())
				#if os(macOS)
					.buttonStyle(.link)
				#endif
			}

			Section("Network traversal") {
				Toggle(
					"Enable relaying",
					isOn: Binding(
						get: {
							return appState.client.isRelaysEnabled()
						},
						set: { nv in
							try? appState.client.setRelaysEnabled(nv)
							self.updateCounter += 1
						}))

				Toggle(
					"Enable NAT-PMP / UPnP",
					isOn: Binding(
						get: {
							return appState.client.isNATEnabled()
						},
						set: { nv in
							try? appState.client.setNATEnabled(nv)
							self.updateCounter += 1
						}))

				Toggle(
					"Enable STUN",
					isOn: Binding(
						get: {
							return appState.client.isSTUNEnabled()
						},
						set: { nv in
							try? appState.client.setSTUNEnabled(nv)
							self.updateCounter += 1
						}))

				// STUN server addresses popup sheet
				Button("STUN Servers...", systemImage: "arrow.trianglehead.swap") {
					showSTUNAddresses = true
				}
				.sheet(isPresented: $showSTUNAddresses) {
					NavigationStack {
						AsyncAddressesView(addressType: .stun)
							.navigationTitle("STUN servers")
							.toolbar {
								SheetButton(role: .save) {
									showSTUNAddresses = false
								}
							}
					}
				}
				.disabled(!appState.client.isSTUNEnabled())
				#if os(macOS)
					.buttonStyle(.link)
				#endif
			}

			Section {
				Toggle("Ignore certain system files", isOn: userSettings.$ignoreExtraneousDefaultFiles)
			} header: {
				Text("System files")
			} footer: {
				Text(
					"When enabled, certain files that are created by the system (such as .DS_Store) will not be noticed as 'new files' in folders that are selectively synced. These files will still be synced in folders that are fully synchronized and when they are created by other devices."
				)
			}

			Section {
				Toggle("Cache thumbnails on disk", isOn: userSettings.$cacheThumbnailsToDisk)

				// Select thumbnail folder
				Picker("Cache location", selection: userSettings.$cacheThumbnailsToFolderID) {
					Text("On this device").tag("")
					ForEach(folders, id: \.folderID) { folder in
						Text(folder.displayName).tag(folder.folderID)
					}
					if !folders.contains(where: {
						$0.folderID == userSettings.cacheThumbnailsToFolderID
					}) {
						Text(userSettings.cacheThumbnailsToFolderID).disabled(true)
					}
				}
				.pickerStyle(.menu).disabled(!userSettings.cacheThumbnailsToDisk)

				// Clear thumbnail cache button
				if userSettings.cacheThumbnailsToFolderID == "" {
					Button("Clear thumbnail cache") {
						confirmClearThumbnailCache = true

					}.confirmationDialog(
						"Are you sure you want to clear the thumbnail cache?",
						isPresented: $confirmClearThumbnailCache, titleVisibility: .visible
					) {
						Button("Clear thumbnail cache", role: .destructive) {
							Task {
								await ImageCache.shared.clear()
								self.diskCacheSizeBytes = nil
							}
						}
					}
				}
			} header: {
				Text("File previews")
			} footer: {
				self.cacheText
			}

			#if os(iOS)
				Section {
					ExportButtonView().disabled(self.appState.client.isUsingCustomConfiguration)
				} footer: {
					if self.appState.client.isUsingCustomConfiguration {
						Text(
							"The app is currently using a custom configuration from config.xml in the application directory. Remove it and restart the app to revert back to the default configuration."
						)
					}
					else {
						Text(
							"You can export the current configuration to the application directory. When a configuration file exists in the application directory (config.xml) when the app starts, it will be used instead of the internal configuration."
						)
					}
				}
			#endif

			#if os(macOS)
				Section {
					Button("Troubleshooting") {
						self.showTroubleshooting = true
					}
				}.buttonStyle(.link)
					.sheet(isPresented: $showTroubleshooting) {
						NavigationStack {
							TroubleshootingView(userSettings: userSettings)
								.toolbar {
									SheetButton(role: .done) {
										showTroubleshooting = false
									}
								}
						}
					}

				Section {
					Button("Configuration settings") {
						self.showConfigurationSettings = true
					}
				}.buttonStyle(.link)
					.sheet(isPresented: $showConfigurationSettings) {
						ConfigurationSettingsView()
							.toolbar {
								SheetButton(role: .done) {
									showConfigurationSettings = false
								}
							}
					}
			#else
				NavigationLink(destination: TroubleshootingView(userSettings: userSettings)) {
					Label("Troubleshooting", systemImage: "book.and.wrench")
				}
			#endif
		}
		.task {
			await self.update()
		}
		.onDisappear {
			appState.applySettings()
		}
		// This needs to be here to make sure the view refreshes after changing something
		.onChange(of: self.updateCounter) { _, _ in
			Log.info("Update counter changed")
		}
		.navigationTitle("Advanced settings")
		#if os(macOS)
			.formStyle(.grouped)
		#endif
		#if os(iOS)
			.navigationBarTitleDisplayMode(.inline)
		#endif
	}

	private func update() async {
		self.folders = await appState.folders().sorted()
		Task {
			do {
				self.diskCacheSizeBytes = try await ImageCache.shared.diskCacheSizeBytes()
			}
			catch {
				Log.warn("Could not determine thumbnail cache size: \(error.localizedDescription)")
			}
		}
	}

	private var cacheText: Text {
		let formatter = ByteCountFormatter()
		var text = Text(
			"When the cache is enabled, thumbnails will load quicker and use less data when viewed more than once."
		)

		if let bytes = self.diskCacheSizeBytes {
			text =
				text
				+ Text(
					"Currently the thumbnail cache is using \(formatter.string(fromByteCount: Int64(bytes))) of disk space."
				)
		}

		if appState.userSettings.cacheThumbnailsToFolderID == "" {
			text =
				text + Text(" ")
				+ Text(
					"When disk space is scarce, the system may decide to remove some thumbnails in order to free up space."
				)
		}

		return text
	}
}

#if os(iOS)
	struct BackgroundSchedulingControls<Content: View>: View {
		@ObservedObject var backgroundManager: BackgroundManager
		@Environment(\.openURL) private var openURL
		@ViewBuilder var content: () -> Content

		var body: some View {
			content().disabled(!backgroundManager.canScheduleBackgroundTasks)
			if !backgroundManager.canScheduleBackgroundTasks {
				Text(backgroundManager.backgroundUnavailableMessage).font(.footnote).foregroundStyle(.secondary)
				Button("Open Settings", systemImage: "gear") {
					if let url = URL(string: UIApplication.openSettingsURLString) { openURL(url) }
				}
			}
		}
	}

	struct BackgroundSettingsView: View {
		@Environment(AppState.self) private var appState
		@ObservedObject var backgroundManager: BackgroundManager
		@ObservedObject var userSettings: AppUserSettings

		private let durationFormatter = DateComponentsFormatter()
		@State private var alertShown = false
		@State private var alertMessage = ""
		@State private var authorizationStatus: UNAuthorizationStatus = .notDetermined
		@State private var showError: Error? = nil

		init(userSettings: AppUserSettings, backgroundManager: BackgroundManager) {
			self.userSettings = userSettings
			self.backgroundManager = backgroundManager
			durationFormatter.allowedUnits = [.day, .hour, .minute]
			durationFormatter.unitsStyle = .abbreviated
		}

		var body: some View {
			Form {
				Section {
					BackgroundSchedulingControls(backgroundManager: backgroundManager) {
						Toggle("While charging (long)", isOn: userSettings.$longBackgroundSyncEnabled)
						Toggle("While on battery (short)", isOn: userSettings.$shortBackgroundSyncEnabled)
					}
					Toggle("Briefly after leaving app", isOn: userSettings.$lingeringEnabled)
				} header: {
					Text("Background synchronization")
				} footer: {
					Text(
						"The operating system will periodically grant the app a few minutes of time in the background, depending on network connectivity and battery status."
					)
				}

				if #available(iOS 26, *) {
					Section {
						if backgroundManager.runningContinuedTask != nil {
							Button(
								"Will continue in the background",
								systemImage: backgroundManager.stopRunningContinuedTask ? "stop.circle.fill" : "stop.circle"
							) {
								backgroundManager.stopContinuedSync()
							}.disabled(backgroundManager.stopRunningContinuedTask)
						}
						else {
							Menu("Start background synchronization now") {
								Button("For 10 seconds", systemImage: "play.circle") {
									self.startBackgroundSyncFor(.time(seconds: 10))
								}.disabled(backgroundManager.runningContinuedTask != nil)

								Button("For 1 minute", systemImage: "play.circle") {
									self.startBackgroundSyncFor(.time(seconds: 60))
								}.disabled(backgroundManager.runningContinuedTask != nil)

								Button("For 10 minutes", systemImage: "play.circle") {
									self.startBackgroundSyncFor(.time(seconds: 10 * 60))
								}.disabled(backgroundManager.runningContinuedTask != nil)

								Button("For 1 hour", systemImage: "play.circle") {
									self.startBackgroundSyncFor(.time(seconds: 60 * 60))
								}.disabled(backgroundManager.runningContinuedTask != nil)
							}.disabled(!backgroundManager.canScheduleBackgroundTasks)
						}
					} footer: {
						Text(
							"At your request, the app can synchronize in the background for a specific amount of time. You can also access these options by long-pressing the status item on the start screen."
						)
					}.alert(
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
				}

				Section {
					if self.authorizationStatus == .notDetermined {
						Button("Enable notifications") {
							AppState.requestNotificationPermissionIfNecessary()
							self.updateNotificationStatus()
						}
					}
					else {
						Toggle(
							"When background synchronization completes",
							isOn: userSettings.$notifyWhenBackgroundSyncCompletes
						)
						.disabled(
							!backgroundManager.canScheduleBackgroundTasks
								|| (!userSettings.longBackgroundSyncEnabled
									&& !userSettings.shortBackgroundSyncEnabled)
								|| (authorizationStatus != .authorized
									&& authorizationStatus != .provisional)
						)
					}
				} header: {
					Text("Notifications")
				}

				Section {
					if self.authorizationStatus != .notDetermined {
						Toggle(
							"When last synchronization happened long ago",
							isOn: userSettings.$watchdogNotificationEnabled
						)
						.disabled(
							!backgroundManager.canScheduleBackgroundTasks
								|| (authorizationStatus != .authorized && authorizationStatus != .provisional)
						)
						.onChange(of: userSettings.watchdogNotificationEnabled) {
							self.updateNotificationStatus()
						}

						if userSettings.watchdogNotificationEnabled {
							Stepper(
								"After \(userSettings.watchdogIntervalHours) hours",
								value: userSettings.$watchdogIntervalHours, in: 1...(24 * 7)
							).disabled(!backgroundManager.canScheduleBackgroundTasks)
						}
					}
				} footer: {
					if self.authorizationStatus == .denied {
						Text("Go to the Settings app to alllow notifications.")
					}
				}

				Section("Last background synchronization") {
					if let lastSyncRun = self.appState.backgroundManager.lastBackgroundSyncRun {
						Text("Started").badge(lastSyncRun.started.formatted(date: .abbreviated, time: .shortened))

						if let lastSyncEnded = lastSyncRun.ended {
							Text("Ended").badge(lastSyncEnded.formatted(date: .abbreviated, time: .shortened))

							Text("Duration").badge(
								durationFormatter.string(from: lastSyncEnded.timeIntervalSince(lastSyncRun.started))
							)

							if let taskType = lastSyncRun.taskType {
								Text("Type").badge(taskType.localizedTypeName)
							}
						}
					}
					else {
						Text("Started").badge("Never")
					}
				}

				let backgroundSyncs = appState.backgroundManager.backgroundSyncRuns
				if !backgroundSyncs.isEmpty {
					Section(
						"During the last 24 hours (\(durationFormatter.string(from: self.totalBackgroundSyncTime24Hours) ?? "0s"))"
					) {
						ForEach(backgroundSyncs, id: \.started) { (log: BackgroundSyncRun) in
							Text(log.asString)
						}
					}
				}

				Section {
					Text("Uptime").badge(
						durationFormatter.string(
							from: Date.now.timeIntervalSince(appState.launchedAt)))
				}
			}
			.task {
				updateNotificationStatus()
			}
			.onDisappear {
				Task.detached {
					_ = await self.appState.backgroundManager.scheduleBackgroundSync()
					await self.appState.backgroundManager.rescheduleWatchdogNotification()
				}
			}
			.navigationTitle("Background synchronization")
			.navigationBarTitleDisplayMode(.inline)
			.alert(
				isPresented: $alertShown,
				content: {
					Alert(title: Text("Background synchronization"), message: Text(alertMessage))
				})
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

		private var totalBackgroundSyncTime24Hours: TimeInterval {
			var totalDuration: TimeInterval = 0.0
			for run in appState.backgroundManager.backgroundSyncRuns {
				if let ended = run.ended {
					totalDuration += ended.timeIntervalSince(run.started)
				}
			}
			return totalDuration
		}

		private func updateNotificationStatus() {
			UNUserNotificationCenter.current().getNotificationSettings { settings in
				let authorizationStatus = settings.authorizationStatus
				DispatchQueue.main.async {
					self.authorizationStatus = authorizationStatus
				}
			}
		}
	}
#endif

private struct BandwidthSettingsView: View {
	@Environment(AppState.self) private var appState
	@ObservedObject var userSettings: AppUserSettings

	@State private var downLimitMbitsPerSec: Int = 0
	@State private var upLimitMbitsPerSec: Int = 0
	@State private var isNetworkTrafficLowPriority = false

	private func update() {
		self.downLimitMbitsPerSec = appState.client.getBandwidthLimitDownMbitsPerSec()
		self.upLimitMbitsPerSec = appState.client.getBandwidthLimitUpMbitsPerSec()
		self.isNetworkTrafficLowPriority = appState.client.isNetworkTrafficLowPriority()
	}

	private func save() {
		try! appState.client.setBandwidthLimitsMbitsPerSec(downLimitMbitsPerSec, up: upLimitMbitsPerSec)
		try! appState.client.setNetworkTrafficLowPriority(self.isNetworkTrafficLowPriority)
	}

	var body: some View {
		Form {
			Section("Limit file transfer bandwidth") {
				// Global down
				Toggle(
					"Limit receiving bandwidth",
					isOn: Binding(
						get: {
							return self.downLimitMbitsPerSec > 0
						},
						set: { self.downLimitMbitsPerSec = $0 ? 10 : 0 }
					))

				if downLimitMbitsPerSec > 0 {
					Stepper(
						"\(downLimitMbitsPerSec) Mbit/s",
						value: $downLimitMbitsPerSec, in: 1...100)
				}

				// Global up
				Toggle(
					"Limit sending bandwidth",
					isOn: Binding(
						get: {
							return self.upLimitMbitsPerSec > 0
						},
						set: { self.upLimitMbitsPerSec = $0 ? 10 : 0 }
					))

				if upLimitMbitsPerSec > 0 {
					Stepper(
						"\(upLimitMbitsPerSec) Mbit/s",
						value: $upLimitMbitsPerSec, in: 1...100)
				}

				// LAN bandwidth limit
				if upLimitMbitsPerSec > 0 || downLimitMbitsPerSec > 0 {
					Toggle(
						"Also limit in local networks",
						isOn: Binding(
							get: {
								return appState.client.isBandwidthLimitedInLAN()
							},
							set: { nv in
								try? appState.client.setBandwidthLimitedInLAN(nv)
							}))
				}
			}.task {
				self.update()
			}
			.onChange(of: [self.downLimitMbitsPerSec, self.upLimitMbitsPerSec]) { _, _ in
				self.save()
			}

			Section("Limit streaming") {
				Toggle(
					"Limit streaming bandwidth",
					isOn: Binding(
						get: {
							userSettings.streamingLimitMbitsPerSec > 0
						},
						set: { nv in
							if nv {
								userSettings.streamingLimitMbitsPerSec = 15
							}
							else {
								userSettings.streamingLimitMbitsPerSec = 0
							}
						}))

				if userSettings.streamingLimitMbitsPerSec > 0 {
					Stepper(
						"\(userSettings.streamingLimitMbitsPerSec) Mbit/s",
						value: userSettings.$streamingLimitMbitsPerSec, in: 1...100)
				}
			}

			// Thumbnail settings
			Section("Previews") {
				Toggle(
					"Show image previews",
					isOn: Binding(
						get: {
							return userSettings.maxBytesForPreview > 0
						},
						set: { nv in
							if nv {
								userSettings.maxBytesForPreview = 3 * 1024 * 1024  // 3 MiB
							}
							else {
								userSettings.maxBytesForPreview = 0
							}
						}))

				if userSettings.maxBytesForPreview > 0 {
					Stepper(
						"\(userSettings.maxBytesForPreview / 1024 / 1024) MB",
						value: Binding(
							get: {
								userSettings.maxBytesForPreview / 1024 / 1024
							},
							set: { nv in
								userSettings.maxBytesForPreview = nv * 1024 * 1024
							}), in: 1...100)
				}
			}

			Section {
				Toggle("Show video previews", isOn: userSettings.$previewVideos)
			}

			Section {
				if deviceHasCellularCapability() {
					Toggle("On cellular networks", isOn: userSettings.$disableDevicesOnCellular)
				}

				Toggle("On metered networks", isOn: userSettings.$disableDevicesOnMetered)
				Toggle("In low power mode", isOn: userSettings.$disableDevicesInLowPowerMode)
			} header: {
				Text("Limit connectivity")
			} footer: {
				Text(
					"When the app detects that the system's internet connection is of the selected types, it will temporarily disable network connections to other devices. This will cause synchronization to be paused, and on-demand access to be disabled."
				)
			}

			Section {
				Toggle("Prioritize streaming", isOn: userSettings.$prioritizeStreaming)
			} footer: {
				Text(
					"When enabled, Synctrain will not attempt to download files for synchronization while streaming or on-demand viewing of files. This improves the streaming experience on slower connections."
				)
			}

			Section {
				Toggle("Low priority traffic", isOn: $isNetworkTrafficLowPriority).onChange(of: self.isNetworkTrafficLowPriority) {
					_, _ in
					self.save()
				}
			} footer: {
				Text(
					"When this is enabled, other network traffic may be prioritized over this app's traffic by supported networks. This may help on congested networks."
				)
			}
		}
		.navigationTitle("Bandwidth limitations")
		#if os(macOS)
			.formStyle(.grouped)
		#endif
		#if os(iOS)
			.navigationBarTitleDisplayMode(.inline)
		#endif
	}
}

#if os(macOS)
	struct TabbedSettingsView: View {
		@Environment(AppState.self) private var appState
		@Binding var hideInDock: Bool
		@State private var selection: String = "general"

		var body: some View {
			TabView(selection: $selection) {
				if appState.startupState == .started {
					Tab(
						value: "general",
						content: {
							GeneralSettingsView(userSettings: appState.userSettings, hideInDock: $hideInDock)
						},
						label: {
							Label("General", systemImage: "app.badge.checkmark.fill")
						})

					Tab(
						value: "bandwidth",
						content: {
							BandwidthSettingsView(userSettings: appState.userSettings)
						},
						label: {
							Label("Bandwidth", systemImage: "tachometer")
						})

					Tab(
						value: "photo",
						content: {
							PhotoBackupSettingsView(photoBackup: appState.photoBackup)
						},
						label: {
							Label("Photo back-up", systemImage: "photo")
						})

					Tab(
						value: "advanced",
						content: {
							AdvancedSettingsView(userSettings: appState.userSettings)
						},
						label: {
							Label("Advanced", systemImage: "gear")
						})
				}
			}
			.frame(minWidth: 500, minHeight: 450)
			.windowResizeBehavior(.automatic)
			.formStyle(.grouped)
		}
	}

	struct GeneralSettingsView: View {
		@Environment(AppState.self) private var appState
		@ObservedObject var userSettings: AppUserSettings
		@Binding var hideInDock: Bool

		var body: some View {
			Form {
				Section {
					TextField(
						"Device name",
						text: Binding(
							get: {
								var err: NSError? = nil
								return appState.client.getName(&err)
							},
							set: { nn in
								try? appState.client.setName(nn)
							}))
				}

				Section {
					Toggle(isOn: $hideInDock) {
						Label("Hide dock menu icon", systemImage: "eye.slash")
					}
				}

				Section {
					Picker("Folder access from menu", selection: userSettings.$menuFolderAction) {
						Text("Do not show folders").tag(MenuFolderAction.hide)
						Text("Open in Finder").tag(MenuFolderAction.finder)
						Text("Open in the app").tag(MenuFolderAction.browser)
						Text("Open in Finder, except selectively synced folders").tag(
							MenuFolderAction.finderExceptSelective)
					}.disabled(!hideInDock)
				}

				Section {
					AutoStartToggleView()
				}

				Section("View settings") {
					ViewSettingsView(userSettings: appState.userSettings)
				}
			}
		}
	}
#endif

#if os(iOS)
	struct SettingsView: View {
		@Environment(AppState.self) private var appState
		@ObservedObject var userSettings: AppUserSettings

		var limitsEnabled: Bool {
			return self.appState.userSettings.streamingLimitMbitsPerSec > 0
				|| self.appState.client.getBandwidthLimitUpMbitsPerSec() > 0
				|| self.appState.client.getBandwidthLimitDownMbitsPerSec() > 0
				|| self.userSettings.disableDevicesOnMetered
				|| self.userSettings.disableDevicesOnCellular
				|| self.userSettings.disableDevicesInLowPowerMode
		}

		var body: some View {
			Form {
				Section("Device name") {
					TextField(
						"Host name",
						text: Binding(
							get: {
								var err: NSError? = nil
								return appState.client.getName(&err)
							},
							set: { nn in
								try? appState.client.setName(nn)
							})
					)
					.autocorrectionDisabled()
					.textInputAutocapitalization(.never)
					.keyboardType(.asciiCapable)
				}

				Section {
					NavigationLink("View settings") {
						ViewSettingsView(userSettings: userSettings)
					}

					NavigationLink(destination: BandwidthSettingsView(userSettings: userSettings)) {
						Text("Bandwidth limitations").badge(limitsEnabled ? "On" : "Off")
					}

					#if os(iOS)
						NavigationLink(
							destination: BackgroundSettingsView(userSettings: userSettings, backgroundManager: appState.backgroundManager)
						) {
							Text("Background synchronization").badge(
								userSettings.longBackgroundSyncEnabled || userSettings.shortBackgroundSyncEnabled ? "On" : "Off")
						}
					#endif

					NavigationLink(destination: PhotoBackupSettingsView(photoBackup: appState.photoBackup)) {
						Text("Photo back-up")
							.badge(appState.photoBackup.isReady && appState.photoBackup.enableBackgroundCopy ? "On" : "Off")
					}

					NavigationLink("Advanced settings") {
						AdvancedSettingsView(userSettings: userSettings)
					}
				}

				Section {
					NavigationLink(destination: TotalStatisticsView(appPersistentStatistics: appState.appPersistentStatistics)) {
						Label("Statistics", systemImage: "chart.pie")
					}
				}

				Section {
					#if os(iOS)
						NavigationLink(destination: SupportView()) {
							Label("Questions, support & feedback", systemImage: "lifepreserver")
						}
					#endif

					NavigationLink(destination: AboutView()) {
						Label("About this app", systemImage: "info.circle")
					}
				}
			}
			.navigationTitle("Settings")
			#if os(macOS)
				.formStyle(.grouped)
			#endif
		}
	}
#endif

struct ViewSettingsView: View {
	@ObservedObject var userSettings: AppUserSettings

	var body: some View {
		Form {
			Section {
				Toggle("Preview files on tap", isOn: userSettings.$tapFileToPreview)
			}

			Section {
				Toggle("Automatically switch to grid view", isOn: userSettings.$automaticallySwitchViewStyle)
			} footer: {
				Text("When a folder contains only images, it will automatically be shown as a grid instead of a list.")
			}

			Section {
				Toggle("Automatically display web pages", isOn: userSettings.$automaticallyShowWebpages)
			} footer: {
				Text("When a folder contains a file named 'index.html', it will automatically be shown as a web page.")
			}

			Section {
				Toggle("Hide dotfiles", isOn: userSettings.$dotFilesHidden)
			} footer: {
				Text(
					"When enabled, files and directories whose name start with a dot will not be shown when browsing a folder. These files and directories will remain visible in search results."
				)
			}

			Section {
				Toggle("Automatically hide hidden folders", isOn: userSettings.$rehideHiddenFoldersOnActivate)
			} footer: {
				#if os(macOS)
					Text(
						"When enabled, hidden folders will be hidden in the folder list again after the app has been inactive for 30 seconds."
					)
				#else
					Text(
						"When enabled, hidden folders will be hidden in the folder list again each time the app comes to the foreground.")
				#endif
			}
		}
		.navigationTitle("View settings")
		#if os(iOS)
			.navigationBarTitleDisplayMode(.inline)
		#endif
	}
}

private struct AsyncAddressesView: View {
	@Environment(AppState.self) var appState

	let addressType: AddressType

	@State private var loading = true
	@State private var addresses: [String] = []

	var body: some View {
		ZStack {
			if self.loading {
				ProgressView()
			}
			else {
				AddressesView(
					addresses: addresses,
					onChange: {
						if !self.loading {
							self.addresses = $0
							self.write()
						}
					},
					addressType: self.addressType
				)
			}
		}
		.task {
			await self.update()
		}
		.onDisappear {
			self.write()
		}
		#if os(iOS)
			.navigationBarTitleDisplayMode(.inline)
		#endif
	}

	private func update() async {
		self.loading = true
		let client = self.appState.client
		let addressType = self.addressType
		self.addresses = await Task.detached {
			switch addressType {
			case .discovery:
				return client.discoveryAddresses()?.asArray() ?? []
			case .listening:
				return client.listenAddresses()?.asArray() ?? []
			case .device:
				// not supported
				return []
			case .stun:
				return client.stunAddresses()?.asArray() ?? []
			}
		}.value
		self.addresses.sort()
		Log.info("Loaded addresses \(self.addresses)")
		self.loading = false
	}

	private func write() {
		let addresses = self.addresses
		let appState = self.appState
		Task.detached {
			do {
				switch addressType {
				case .discovery:
					try appState.client.setDiscoveryAddresses(
						SushitrainListOfStrings.from(addresses))
				case .listening:
					Log.info("Writing listening addresses: \(addresses)")
					try appState.client.setListenAddresses(SushitrainListOfStrings.from(addresses))
				case .device:
					// not supported
					abort()
				case .stun:
					try appState.client.setStunAddresses(
						SushitrainListOfStrings.from(addresses))
				}
			}
			catch {
				Log.warn("Failed to write \(self.addressType) addresses: \(error)")
			}
		}
	}
}

#if os(macOS)
	import ServiceManagement

	struct AutoStartToggleView: View {
		@State private var autoStart: Bool = false

		var body: some View {
			Toggle(isOn: $autoStart) {
				Label("Launch at login", systemImage: "autostartstop")
			}
			.onChange(of: autoStart) { _, nv in
				if nv {
					try? SMAppService.mainApp.register()
				}
				else {
					try? SMAppService.mainApp.unregister()
				}
				self.update()
			}
			.onAppear {
				self.update()
			}
		}

		private func update() {
			self.autoStart = SMAppService.mainApp.status == .enabled
		}
	}

#endif
