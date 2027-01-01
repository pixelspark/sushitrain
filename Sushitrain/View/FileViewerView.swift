// Copyright (C) 2024 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
import SwiftUI
@preconcurrency import SushitrainCore
import QuickLook
import AVKit

struct FileViewerView: View {
	@State private var activePlayback: MediaPlayback?

	@State var file: SushitrainEntry? = nil
	let siblings: [SushitrainEntry]?
	let inSheet: Bool
	@Binding var isShown: Bool

	#if os(iOS)
		@State private var barHidden: Bool = false
	#endif

	#if os(macOS)
		@Environment(\.openWindow) private var openWindow
	#endif

	#if os(iOS)
		private var scrollableFiles: [SushitrainEntry] {
			if let s = siblings {
				return s
			}
			if let f = self.file {
				return [f]
			}
			return []
		}

		// iOS version has infinite scrolling
		var body: some View {
			NavigationStack {
				GeometryReader { reader in
					ScrollView(.horizontal, showsIndicators: false) {
						LazyHStack(spacing: 1.0) {
							ForEach(self.scrollableFiles) { sibling in
								FileViewerContentView(
									file: sibling, isShown: $isShown, playFile: sibling == self.file, activePlayback: $activePlayback
								)
								.frame(width: reader.size.width, height: reader.size.height)
								.tag(sibling)
								.id(sibling)
							}
						}
						.scrollTargetLayout()
					}
					.simultaneousGesture(
						TapGesture().onEnded {
							withAnimation {
								barHidden = !barHidden
							}
						}
					)
					.scrollTargetBehavior(.viewAligned)
					.scrollPosition(id: $file, anchor: .center)
				}
				// Keep audio controls above the home indicator. Other previews extend
				// behind the bars, while the navigation toolbar stays in the safe area.
				.ignoresSafeArea(.container, edges: file?.isAudio == true ? [.top, .horizontal] : .all)
				.toolbar {
					if let file = self.file {
						self.toolbarContent(file: file)
					}
				}
				.navigationTitle(file?.fileName() ?? "")
				.navigationBarTitleDisplayMode(.inline)
				.navigationBarHidden(barHidden)
			}
			.onAppear {
				barHidden = false
			}
		}
	#else
		// Mac version has back/forward buttons
		var body: some View {
			NavigationStack {
				if let file = file {
					FileViewerContentView(file: file, isShown: $isShown, playFile: true, activePlayback: $activePlayback)
						.navigationTitle(file.fileName())
						.toolbar {
							self.toolbarContent(file: file)
						}
						.modifier(SiblingNavigation(placement: .automatic, entry: file, siblings: siblings) { self.file = $0 })
				}
			}
			.presentationSizing(.fitted)
			.frame(minWidth: 640, minHeight: 480)
		}
	#endif

	@ToolbarContentBuilder private func toolbarContent(file: SushitrainEntry) -> some ToolbarContent {
		if inSheet {
			SheetButton(role: .done) {
				isShown = false
			}

			#if os(macOS)
				ToolbarItemGroup(placement: .automatic) {
					Button(
						"Open in new window",
						systemImage: "macwindow.on.rectangle"
					) {
						if let folder = file.folder {
							openWindow(
								id: "preview",
								value: Preview(
									folderID: folder
										.folderID,
									path: file.path()
								))
							isShown = false
						}
					}
				}
			#endif
		}

		if let playback = activePlayback, playback.waiting, playback.playbackError == nil {
			#if os(macOS)
				ToolbarItem(placement: .automatic) {
					BufferingButton(playback: playback).buttonStyle(.borderless)
				}
			#else
				ToolbarItem(placement: .topBarTrailing) { BufferingButton(playback: playback) }
			#endif
		}
	}
}

struct SiblingNavigation: ViewModifier {
	let placement: ToolbarItemPlacement
	let entry: SushitrainEntry
	let siblings: [SushitrainEntry]?
	let select: (SushitrainEntry) -> Void

	// macOS can retain a shortcut's action across toolbar updates. Read its target from live state.
	@State private var neighbors: (previous: SushitrainEntry?, next: SushitrainEntry?)?

	func body(content: Content) -> some View {
		content
			.onChange(of: entry, initial: true) { updateNeighbors() }
			.onChange(of: siblings) { updateNeighbors() }
			.toolbar {
				if neighbors != nil {
					ToolbarItemGroup(placement: placement) {
						Button("Previous", systemImage: "chevron.up") {
							if let previous = neighbors?.previous { select(previous) }
						}
						.disabled(neighbors?.previous == nil)
						.keyboardShortcut(.upArrow)

						Button("Next", systemImage: "chevron.down") {
							if let next = neighbors?.next { select(next) }
						}
						.disabled(neighbors?.next == nil)
						.keyboardShortcut(.downArrow)
					}
				}
			}
	}

	private func updateNeighbors() {
		// A folder refresh can replace the entry objects while a preview is open.
		let id = entry.id
		guard let siblings,
			let index = siblings.firstIndex(where: { $0 === entry }) ?? siblings.firstIndex(where: { $0.id == id })
		else {
			neighbors = nil
			return
		}
		neighbors = (
			previous: index > 0 ? siblings[index - 1] : nil,
			next: index + 1 < siblings.count ? siblings[index + 1] : nil
		)
	}
}

private struct FileViewerContentView: View {
	@Environment(AppState.self) private var appState
	var file: SushitrainEntry
	@Binding var isShown: Bool
	let playFile: Bool
	@Binding var activePlayback: MediaPlayback?

	@State private var error: (any Error)? = nil
	@State private var loading: Bool = true
	@State private var streamingAssertion: StreamingManager.StreamingAssertion? = nil

	var body: some View {
		Group {
			if let e = error {
				ContentUnavailableView(
					"Cannot preview this file", systemImage: "exclamationmark.triangle.fill",
					description: Text(e.localizedDescription)
				)
				.onTapGesture {
					self.error = nil
				}
			}
			else if !playFile {
				// Placeholder is shown while this view is not yet fully scrolled into view
				ZStack {
					if file.isVideo {
						Rectangle().frame(maxWidth: .infinity, maxHeight: .infinity)
							.foregroundStyle(.black)
							.ignoresSafeArea()
					}
					ThumbnailView(
						file: file, showFileName: false, showErrorMessages: false, scaleToFill: false, generateOnDemand: true
					)
					.opacity(0.5)
					.blur(radius: 10.0)
				}
			}
			else {
				if file.isVideo || file.isAudio {
					FileMediaPlayer(file: file, visible: $isShown, activePlayback: $activePlayback)
						.id(file)
				}
				else if file.isWebPreviewable {
					ZStack {
						WebView(
							url: url, trustFingerprints: [], verticallyCenter: !file.isPDF, isLoading: self.$loading.animation(),
							error: self.$error
						)
						.id(url)
						#if os(iOS)
							.ignoresSafeArea()
							.opacity(loading ? 0.0 : 1.0)
						#endif

						if loading {
							ThumbnailView(
								file: file, showFileName: false, showErrorMessages: false, scaleToFill: false, generateOnDemand: false
							)
							.opacity(0.5)
							.blur(radius: 10.0)
							ProgressView()
								.progressViewStyle(.circular).controlSize(.extraLarge)
						}
					}
				}
				else {
					ContentUnavailableView(
						"Cannot preview this file", systemImage: "document",
						description: Text("Cannot show a preview for this type of file."))
				}
			}
		}
		.onChange(of: file, initial: true) { (_, nv) in
			self.error = nil
			self.loading = true
			let isLocallyPresent = nv.isLocallyPresent()
			self.streamingAssertion = isLocallyPresent ? nil : self.appState.streamingManager.startStreaming()
		}
		.onDisappear {
			// Just to be sure, it seems the state is destroyed automatically but future SwiftUI may do unexpected things sometimes
			self.streamingAssertion = nil
		}
	}

	private var url: URL {
		return file.localNativeFileURL ?? URL(string: file.onDemandURL())!
	}
}

private struct BufferingButton: View {
	let playback: MediaPlayback
	@State private var showDetails = false

	private var status: Text {
		playback.downloadFirst
			? Text("Downloading…") : Text("Buffered \(playback.bufferedSeconds, specifier: "%.1f") seconds")
	}

	var body: some View {
		Button {
			showDetails.toggle()
		} label: {
			Group {
				if playback.downloadFirst {
					ProgressView().controlSize(.small)
				}
				else {
					ZStack {
						Circle().stroke(.secondary.opacity(0.3), lineWidth: 3)
						Circle().trim(from: 0, to: playback.progress)
							.stroke(.tint, style: StrokeStyle(lineWidth: 3, lineCap: .round))
							.rotationEffect(.degrees(-90))
					}
				}
			}
			.frame(width: 18, height: 18)
			.padding(3)
			.contentShape(Rectangle())
		}
		.accessibilityLabel(status)
		.popover(isPresented: $showDetails) {
			VStack(spacing: 12) {
				if playback.downloadFirst {
					ProgressView { status }
					Button("Back to streaming") { playback.downloadFirst = false }
				}
				else {
					ProgressView(value: playback.progress) { status.monospacedDigit() }
						.progressViewStyle(.linear)
					HStack {
						Button("Play now") { playback.playNow() }
							.disabled(!playback.canStart)
						Button("Download first") { playback.downloadFirst = true }
					}
				}
			}
			.buttonStyle(.bordered)
			.padding()
			.frame(idealWidth: 280)
			.presentationCompactAdaptation(.popover)
		}
	}
}

private struct FileMediaPlayer: View {
	let file: SushitrainEntry
	@Binding var visible: Bool
	@Binding var activePlayback: MediaPlayback?
	@State private var playback = MediaPlayback()

	var body: some View {
		ZStack {
			if let error = playback.playbackError {
				VStack {
					Text(error)
					if playback.downloadFirst {
						Button("Back to streaming") { playback.downloadFirst = false }
					}
					else if file.localNativeFileURL == nil {
						Button("Download first") { playback.downloadFirst = true }
					}
				}
				.padding().background(.regularMaterial, in: RoundedRectangle(cornerRadius: 16))
			}
			else if let player = playback.player {
				#if os(macOS)
					MacMediaPlayerView(player: player, showsFullScreenToggleButton: file.isVideo)
				#else
					IOSMediaPlayerView(player: player)
				#endif
			}
			else {
				Color.black.onTapGesture {
					if !playback.waiting { visible = false }
				}
			}
		}
		.frame(maxWidth: .infinity, maxHeight: .infinity)
		.background(.black)
		.task(id: playback.downloadFirst) {
			guard !Task.isCancelled else { return }
			activePlayback = playback
			await playback.startPlayer(file: file) { visible = false }
		}
		.onDisappear {
			if activePlayback === playback { activePlayback = nil }
			playback.stopPlayer()
		}
	}
}

@MainActor @Observable private final class MediaPlayback {
	private(set) var player: AVPlayer?
	private(set) var waiting = false
	private(set) var bufferedSeconds: Double = 0
	private(set) var canStart = false
	private(set) var playbackError: String?
	var downloadFirst = false

	private var temporaryFile: URL?
	private var preparingPlayback = false
	private static let forwardBuffer: Double = 5
	private var bufferTarget = MediaPlayback.forwardBuffer

	#if os(iOS)
		private let session = AVAudioSession.sharedInstance()
	#endif

	var progress: Double { min(bufferedSeconds / bufferTarget, 1) }

	func playNow() {
		guard let player, canStart, preparingPlayback || player.timeControlStatus == .waitingToPlayAtSpecifiedRate else {
			return
		}
		preparingPlayback = false
		player.playImmediately(atRate: 1)
	}

	private func activateSession() {
		#if os(iOS)
			try? session.setCategory(.playback, mode: .default)
			try? session.setActive(true, options: .notifyOthersOnDeactivation)
			try? session.overrideOutputAudioPort(.speaker)
		#endif
	}

	private func deactivateSession() {
		#if os(iOS)
			do {
				try session.setActive(false, options: .notifyOthersOnDeactivation)
			}
			catch let error as NSError {
				Log.warn("Failed to deactivate audio session: \(error.localizedDescription)")
			}
		#endif
	}

	func stopPlayer() {
		if let player = self.player {
			player.pause()
			player.replaceCurrentItem(with: nil)
			self.player = nil
			self.deactivateSession()
		}
		if let temporaryFile {
			try? FileManager.default.removeItem(at: temporaryFile)
			self.temporaryFile = nil
		}
	}

	// Downloads share the player's peer limits but don't need playback read-ahead.
	private func download(_ remote: URL, file: SushitrainEntry) async throws -> URL {
		let (location, response) = try await URLSession.shared.download(from: remote)
		try Task.checkCancellation()

		guard (response as? HTTPURLResponse)?.statusCode == 200,
			try location.resourceValues(forKeys: [.fileSizeKey]).fileSize.map(Int64.init) == file.size()
		else {
			throw URLError(.badServerResponse)
		}

		let url = FileManager.default.temporaryDirectory
			.appendingPathComponent(UUID().uuidString)
			.appendingPathExtension((file.fileName() as NSString).pathExtension)
		try FileManager.default.moveItem(at: location, to: url)
		temporaryFile = url
		return url
	}

	func startPlayer(file: SushitrainEntry, onUnplayable: () -> Void) async {
		stopPlayer()
		playbackError = nil
		bufferedSeconds = 0
		bufferTarget = Self.forwardBuffer
		preparingPlayback = false
		canStart = false

		do {
			guard var url = file.localNativeFileURL ?? URL(string: downloadFirst ? file.onDemandURL() : file.playbackURL())
			else { throw URLError(.badURL) }
			waiting = !url.isFileURL
			if downloadFirst && !url.isFileURL {
				url = try await download(url, file: file)
			}

			guard !Task.isCancelled else { return }
			if !url.isFileURL {
				_ = file.updatePlayback(-1, bufferedMs: 0, durationMs: 0)
			}

			let avAsset = AVURLAsset(url: url)

			let playable = try await withTaskCancellationHandler {
				try await avAsset.load(.isPlayable)
			} onCancel: {
				avAsset.cancelLoading()
			}

			guard !Task.isCancelled else { return }
			guard playable else { return onUnplayable() }

			let item = AVPlayerItem(asset: avAsset)
			if !url.isFileURL {
				item.preferredForwardBufferDuration = Self.forwardBuffer
			}

			let player = AVPlayer(playerItem: item)
			// External players cannot reach the signed localhost URL.
			player.allowsExternalPlayback = false
			player.audiovisualBackgroundPlaybackPolicy = .automatic
			player.preventsDisplaySleepDuringVideoPlayback = !file.isAudio

			activateSession()
			self.player = player

			if url.isFileURL {
				waiting = false
				player.playImmediately(atRate: 1)
			}
			else {
				player.automaticallyWaitsToMinimizeStalling = true
				preparingPlayback = true
				await monitorPlayback(player, item: item, file: file)
			}
		}
		catch {
			guard !Task.isCancelled else { return }
			Log.warn("Error starting player: \(error.localizedDescription)")
			playbackError = error.localizedDescription
		}
	}

	private func monitorPlayback(_ player: AVPlayer, item: AVPlayerItem, file: SushitrainEntry) async {
		let start = ContinuousClock.now
		var lastGrowth = start

		// Sample wall time, since a playback time observer stops firing during stalls.
		while !Task.isCancelled && self.player === player {
			if item.status == .failed {
				playbackError = item.error?.localizedDescription ?? String(localized: "Playback failed")
				return
			}

			let now = ContinuousClock.now
			let position = player.currentTime()
			let status = player.timeControlStatus

			// Once playback is requested, never override a subsequent user pause.
			if status != .paused { preparingPlayback = false }

			waiting = preparingPlayback || status == .waitingToPlayAtSpecifiedRate
			// A seek can leave several disjoint ranges. Only count data reachable
			// from the playhead without crossing a gap.
			var end = position
			let ranges = item.loadedTimeRanges.map(\.timeRangeValue).sorted { $0.start < $1.start }
			for range in ranges {
				if range.start > end { break }
				end = max(end, range.end)
			}

			let buffered = end - position
			let seconds = buffered.isNumeric ? max(0, buffered.seconds) : 0
			let positionMs = position.isNumeric ? position.convertScale(1000, method: .default).value : -1
			let durationMs = item.duration.isNumeric ? item.duration.convertScale(1000, method: .default).value : -1
			let bufferedMs = Int64(seconds * 1000)
			var targetMs = Int64(Self.forwardBuffer * 1000)

			if positionMs >= 0 && (waiting || status == .playing) {
				targetMs = file.updatePlayback(positionMs, bufferedMs: bufferedMs, durationMs: durationMs)
			}

			if waiting {
				if seconds > bufferedSeconds { lastGrowth = now }
				bufferedSeconds = seconds
				bufferTarget = preparingPlayback ? Double(targetMs) / 1000 : Self.forwardBuffer
				canStart = item.status == .readyToPlay && seconds > 0
			}

			let ready = preparingPlayback && canStart && bufferedMs >= targetMs

			// Some assets stop loading while paused. Hand buffering back to AVPlayer
			// if progress stops, and bound the extra startup wait on slow links.
			let fallback = preparingPlayback && (now - lastGrowth >= .seconds(2) || now - start >= .seconds(8))

			if ready {
				playNow()
			}
			else if fallback {
				preparingPlayback = false
				player.play()
			}

			try? await Task.sleep(for: .milliseconds(250))
		}
	}
}

#if os(iOS)
	private struct IOSMediaPlayerView: UIViewControllerRepresentable {
		let player: AVPlayer

		func makeUIViewController(context: Context) -> AVPlayerViewController {
			let controller = AVPlayerViewController()
			controller.player = player
			controller.videoGravity = .resizeAspect
			// Inset the controls while keeping the video at the full view size.
			controller.additionalSafeAreaInsets.bottom = 16
			return controller
		}

		func updateUIViewController(_ controller: AVPlayerViewController, context: Context) {
			if controller.player !== player {
				controller.player = player
			}
		}
	}
#endif

#if os(macOS)
	private struct MacMediaPlayerView: NSViewRepresentable {
		let player: AVPlayer
		let showsFullScreenToggleButton: Bool

		func makeNSView(context: Context) -> AVPlayerView {
			let view = AVPlayerView()
			view.player = player
			view.controlsStyle = .inline
			view.showsFullScreenToggleButton = showsFullScreenToggleButton
			view.videoGravity = .resizeAspect
			view.wantsLayer = true
			view.layer?.backgroundColor = NSColor.black.cgColor
			return view
		}

		func updateNSView(_ nsView: AVPlayerView, context: Context) {
			nsView.player = player
			nsView.showsFullScreenToggleButton = showsFullScreenToggleButton
		}
	}
#endif
