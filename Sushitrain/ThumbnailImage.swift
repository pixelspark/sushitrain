// Copyright (C) 2024 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
import Foundation
import SwiftUI
import SushitrainCore
import QuickLookThumbnailing
import AVKit

#if os(macOS)
	extension NSImage {
		static func fromCIImage(_ ciImage: CIImage) -> NSImage {
			let rep = NSCIImageRep(ciImage: ciImage)
			let nsImage = NSImage(size: rep.size)
			nsImage.addRepresentation(rep)
			return nsImage
		}
	}
#endif

enum ImageFetchError: Swift.Error {
	case failedToFetchImage
	case failedToDownsample
}

private func fetchQuicklookThumbnail(_ url: URL, size: CGSize) async -> AsyncImagePhase {
	#if os(iOS)
		let scale = await UIScreen.main.scale
	#else
		let scale = 1.0
	#endif
	let request = QLThumbnailGenerator.Request(fileAt: url, size: size, scale: scale, representationTypes: .all)
	do {
		let thumb = try await QLThumbnailGenerator.shared.generateBestRepresentation(for: request)
		#if os(iOS)
			return .success(Image(uiImage: thumb.uiImage))
		#else
			return .success(Image(decorative: thumb.cgImage, scale: 1, orientation: .up))
		#endif
	}
	catch {
		return .failure(error)
	}
}

private func fetchVideoThumbnail(url: URL, maxDimensionsInPixels: Int) async -> AsyncImagePhase {
	return await
		(Task {
			let asset = AVURLAsset(url: url)
			let avAssetImageGenerator = AVAssetImageGenerator(asset: asset)
			avAssetImageGenerator.appliesPreferredTrackTransform = true
			avAssetImageGenerator.requestedTimeToleranceAfter = CMTime(seconds: 30, preferredTimescale: 600)
			avAssetImageGenerator.requestedTimeToleranceBefore = CMTime(seconds: 15, preferredTimescale: 600)
			let thumbnailTime = CMTimeMake(value: 15, timescale: 1)
			do {
				let (cgThumbImage, _) = try await avAssetImageGenerator.image(at: thumbnailTime)
				let thumbnailSize = CGSizeMake(
					CGFloat(cgThumbImage.width), CGFloat(cgThumbImage.height)
				)
				.fitScale(maxDimension: CGFloat(maxDimensionsInPixels))

				if let downsampledImage = cgThumbImage.resize(size: thumbnailSize) {
					#if os(iOS)
						return AsyncImagePhase.success(
							Image(uiImage: UIImage(cgImage: downsampledImage)))
					#else
						return AsyncImagePhase.success(
							Image(nsImage: NSImage(cgImage: downsampledImage, size: .zero)))
					#endif
				}
				else {
					return AsyncImagePhase.empty
				}
			}
			catch {
				return AsyncImagePhase.failure(error)
			}
		}.value)
}

let fetchQueue = DispatchQueue(label: "fetchImageQueue", qos: .background)

private func fetchImageThumbnail(_ url: URL, maxDimensionsInPixels: Int?) async -> AsyncImagePhase {
	// This is here to fix "Thread running at User-initiated quality-of-service class waiting on a lower QoS thread
	// running at Default quality-of-service class. Investigate ways to avoid priority inversions" warning from
	// thread performance checker.
	await Task(priority: .background) {
		// For other files, fetch from URL
		let imageSourceOption = [kCGImageSourceShouldCache: false] as CFDictionary
		guard let imageSource = CGImageSourceCreateWithURL(url as CFURL, imageSourceOption) else {
			return .failure(ImageFetchError.failedToFetchImage)
		}

		if let maxDimensionsInPixels = maxDimensionsInPixels {
			let downsampledOptions =
				[
					kCGImageSourceCreateThumbnailFromImageAlways: true,
					kCGImageSourceShouldCache: true,
					kCGImageSourceCreateThumbnailWithTransform: true,
					kCGImageSourceThumbnailMaxPixelSize: maxDimensionsInPixels,
				] as CFDictionary

			guard
				let downsampledImage = CGImageSourceCreateThumbnailAtIndex(
					imageSource,
					0,
					downsampledOptions
				)
			else {
				return .failure(ImageFetchError.failedToDownsample)
			}

			#if os(iOS)
				return .success(Image(uiImage: UIImage(cgImage: downsampledImage)))
			#else
				return .success(Image(nsImage: NSImage(cgImage: downsampledImage, size: .zero)))
			#endif
		}
		else {
			let originalImageOptions =
				[
					kCGImageSourceShouldCache: true
				] as CFDictionary

			guard let originalImage = CGImageSourceCreateImageAtIndex(imageSource, 0, originalImageOptions) else {
				return .failure(ImageFetchError.failedToDownsample)
			}

			#if os(iOS)
				return .success(Image(uiImage: UIImage(cgImage: originalImage)))
			#else
				return .success(Image(nsImage: NSImage(cgImage: originalImage, size: .zero)))
			#endif
		}
	}.value
}

enum ThumbnailStrategy {
	case image
	case video
}

private func fetchZIMThumbnail(_ file: SushitrainEntry) async -> AsyncImagePhase {
	await Task.detached(priority: .background) {
		do {
			let data = try file.zimThumbnail()
			guard
				let source = CGImageSourceCreateWithData(data as CFData, nil),
				let image = CGImageSourceCreateThumbnailAtIndex(
					source, 0,
					[
						kCGImageSourceCreateThumbnailFromImageAlways: true,
						kCGImageSourceCreateThumbnailWithTransform: true,
						kCGImageSourceThumbnailMaxPixelSize: maxThumbnailDimensionsInPixels,
					] as CFDictionary)
			else {
				return .failure(ImageFetchError.failedToFetchImage)
			}
			#if os(iOS)
				return .success(Image(uiImage: UIImage(cgImage: image)))
			#else
				return .success(Image(nsImage: NSImage(cgImage: image, size: .zero)))
			#endif
		}
		catch {
			return .failure(error)
		}
	}.value
}

private let maxThumbnailDimensionsInPixels = 255

private enum ThumbnailImageError: Error {
	case invalidCacheKey
	case invalidLocalURL
}

struct ThumbnailImage<Content>: View where Content: View {
	private let entry: SushitrainEntry
	@ViewBuilder var content: (AsyncImagePhase) -> Content

	@State private var phase: AsyncImagePhase = .empty

	init(
		entry: SushitrainEntry,
		@ViewBuilder content: @escaping (AsyncImagePhase) -> Content
	) {
		self.entry = entry
		self.content = content
	}

	var body: some View {
		self.content(phase)
			.task(id: self.entry.cacheKey) {
				self.phase = .empty
				self.phase = await fetchOrCached()
			}
	}

	private func fetchOrCached() async -> AsyncImagePhase {
		return await ImageCache.forFolder(entry.folder).getThumbnail(file: self.entry, forceCache: false)
	}
}

enum PersistentCacheType {
	case localDirectory(url: URL)
	case folder(folder: SushitrainFolder, path: String)

	var localPath: URL? {
		switch self {
		case .localDirectory(let url):
			return url
		case .folder(let folder, let path):
			return folder.localNativeURL?.appendingPathComponent(path, isDirectory: true)
		}
	}

	fileprivate func entryFor(cacheKey: String) -> SushitrainEntry? {
		assert(cacheKey.count > 3, "cache key too short")

		switch self {
		case .folder(let folder, let path):
			let prefixA = String(cacheKey.prefix(1))
			let prefixB = String(cacheKey.prefix(2).suffix(1))
			let fileName = cacheKey.suffix(cacheKey.count - 2) + ".jpg"
			let itemPath = path + "/" + prefixA + "/" + prefixB + "/" + fileName
			return try? folder.getFileInformation(itemPath)

		case .localDirectory(url: _):
			return nil
		}
	}

	/** Returns the path on the local disk where a thumbnail should be placed for the given cache key (it is not
	 guaranteed to exist however) */
	fileprivate func localPathFor(cacheKey: String) -> URL? {
		assert(cacheKey.count > 3, "cache key too short")
		let prefixA = String(cacheKey.prefix(1))
		let prefixB = String(cacheKey.prefix(2).suffix(1))
		let fileName = cacheKey.suffix(cacheKey.count - 2)

		return self.localPath?
			.appendingPathComponent(prefixA, isDirectory: true)
			.appendingPathComponent(prefixB, isDirectory: true)
			.appendingPathComponent("\(fileName).jpg", isDirectory: false)
	}

	var isWritable: Bool {
		switch self {
		case .localDirectory(url: _): return true
		case .folder(let folder, path: _):
			return folder.isRegularFolder && !folder.isReceiveEncryptedFolder && !folder.isReceiveOnlyFolder
		}
	}
}

@MainActor class ImageCache {
	static let shared = ImageCache()
	private static var byFolder: [String: ImageCache] = [:]

	static func forFolder(_ folder: SushitrainFolder?) -> ImageCache {
		guard let folder = folder else {
			return Self.shared
		}

		let settings = FolderSettingsManager.shared.settingsFor(folderID: folder.folderID).thumbnailGeneration
		switch settings {
		case .global:
			Self.byFolder.removeValue(forKey: folder.folderID)
			return Self.shared

		case .deviceLocal, .inside(_), .disabled:
			let folderImageCache: ImageCache
			if let ic = Self.byFolder[folder.folderID] {
				folderImageCache = ic
			}
			else {
				folderImageCache = ImageCache()
				Self.byFolder[folder.folderID] = folderImageCache
			}

			folderImageCache.configure(settings, folder: folder)
			return folderImageCache
		}
	}

	private var cache: [String: Image] = [:]
	private var maxCacheSize = 255
	private var minDiskFreeBytes = 1024 * 1024 * 1024 * 1  // 1 GiB
	var diskCacheEnabled: Bool = true
	var customPersistentCache: PersistentCacheType? = nil

	private func configure(_ settings: ThumbnailGeneration, folder: SushitrainFolder) {
		switch settings {
		case .disabled:
			self.diskCacheEnabled = false

		case .global:
			// Unreachable because for these folders we return the global cache
			self.diskCacheEnabled = false
			self.customPersistentCache = nil

		case .deviceLocal:
			let folderSpecificPath = URL.cachesDirectory.appendingPathComponent("thumbnails", isDirectory: true)
				.appendingPathComponent(folder.folderID, isDirectory: true)
			self.customPersistentCache = PersistentCacheType.localDirectory(url: folderSpecificPath)
			self.diskCacheEnabled = true

		case .inside(var path):
			if path.isEmpty {
				path = ThumbnailGeneration.defaultInsideFolderThumbnailPath
			}
			self.customPersistentCache = PersistentCacheType.folder(folder: folder, path: path)
			self.diskCacheEnabled = true
		}
	}

	private var persistentCache: PersistentCacheType {
		if let cc = self.customPersistentCache {
			return cc
		}
		return PersistentCacheType.localDirectory(
			url: URL.cachesDirectory.appendingPathComponent("thumbnails", isDirectory: true))
	}

	func diskHasSpace() async -> Bool {
		let localPath = self.persistentCache.localPath
		let minDiskFreeBytes = self.minDiskFreeBytes
		return await Task.detached(priority: .utility) {
			guard let localPath = localPath else {
				Log.warn("Could not get free disk space - there is no local path")
				return true
			}

			if let vals = try? localPath.resourceValues(forKeys: [.volumeAvailableCapacityKey]) {
				if let f = vals.volumeAvailableCapacity {
					return f > minDiskFreeBytes
				}
				else {
					Log.warn("Did not get volume capacity")
				}
			}
			else {
				Log.warn("Could not get free disk space - resourceValues call failed")
			}
			return true
		}.value
	}

	// Clears in-memory image caches
	static func clearMemoryCache() {
		self.shared.cache.removeAll()
		for (_, cache) in self.byFolder {
			cache.cache.removeAll()
		}
	}

	func clear() async {
		let localPath = self.persistentCache.localPath
		self.cache.removeAll()

		await Task.detached(priority: .utility) {
			guard let localPath = localPath else {
				return
			}

			do {
				// Remove folders inside the cache path that have a name that consists of just one character
				let fileManager = FileManager.default
				let fileURLs = try fileManager.contentsOfDirectory(
					at: localPath, includingPropertiesForKeys: nil, options: .skipsSubdirectoryDescendants)
				for url in fileURLs {
					if url.lastPathComponent.count == 1 {
						try fileManager.removeItem(at: url)
					}
				}
			}
			catch {
				Log.warn("Could not clear cache: \(error.localizedDescription)")
			}
		}.value
	}

	nonisolated func diskCacheSizeBytes() async throws -> UInt {
		return try await Task(priority: .utility) {
			if let localPath = await self.persistentCache.localPath {
				return try await FileManager.default.sizeOfFolder(path: localPath)
			}
			return 0  // No local path, so no local disk usage
		}.value
	}

	func remove(cacheKey: String) async throws {
		if cacheKey.count < 3 {
			return
		}
		self.cache.removeValue(forKey: cacheKey)
		let diskCacheEnabled = self.diskCacheEnabled
		let localPath = self.persistentCache.localPathFor(cacheKey: cacheKey)
		if diskCacheEnabled, let localPath = localPath {
			try await Task.detached(priority: .utility) {
				try FileManager.default.removeItem(atPath: localPath.path(percentEncoded: false))
			}.value
		}
	}

	subscript(cacheKey: String) -> Image? {
		get {
			return self.memoryImage(for: cacheKey)
		}
		set {
			guard let image = newValue else {
				self.cache.removeValue(forKey: cacheKey)
				return
			}
			self.setMemoryCacheOnly(image: image, cacheKey: cacheKey)
			Task.detached(priority: .background) {
				await self.writeToDiskCache(image: image, cacheKey: cacheKey)
			}
		}
	}

	func cachedImage(for cacheKey: String) async -> Image? {
		if let img = self.memoryImage(for: cacheKey) {
			return img
		}

		if self.diskCacheEnabled, let url = self.persistentCache.localPathFor(cacheKey: cacheKey) {
			let path = url.path(percentEncoded: false)
			if await Self.diskImageExists(path: path) {
				if let image = await Self.loadDiskImage(path: path) {
					self.setMemoryCacheOnly(image: image, cacheKey: cacheKey)
					return image
				}
				else {
					Log.warn("Could not load cached thumbnail: for \(cacheKey) at \(path)")
				}
			}
		}

		if self !== Self.shared {
			return await Self.shared.cachedImage(for: cacheKey)
		}

		return nil
	}

	private nonisolated static func diskImageExists(path: String) async -> Bool {
		return await Task.detached(priority: .utility) {
			FileManager.default.fileExists(atPath: path)
		}.value
	}

	private nonisolated static func loadDiskImage(path: String) async -> Image? {
		guard
			let data = await Task.detached(
				priority: .utility,
				operation: {
					try? Data(contentsOf: URL(fileURLWithPath: path))
				}
			).value
		else {
			return nil
		}

		#if os(iOS)
			if let img = UIImage(data: data) {
				return Image(uiImage: img)
			}
		#elseif os(macOS)
			if let img = NSImage(data: data), img.isValid {
				return Image(nsImage: img)
			}
		#endif

		return nil
	}

	func memoryImage(for cacheKey: String) -> Image? {
		if cacheKey.count < 3 {
			return nil
		}
		if let img = self.cache[cacheKey] {
			return img
		}
		if self !== Self.shared {
			return Self.shared.memoryImage(for: cacheKey)
		}
		return nil
	}

	private func setMemoryCacheOnly(image: Image, cacheKey: String) {
		if cacheKey.count < 3 {
			return
		}

		while cache.count >= maxCacheSize {
			_ = self.cache.popFirst()
		}
		self.cache[cacheKey] = image
	}

	func hasCachedThumbnail(for cacheKey: String) async -> Bool {
		if self.memoryImage(for: cacheKey) != nil {
			return true
		}

		if self.diskCacheEnabled,
			let url = self.persistentCache.localPathFor(cacheKey: cacheKey)
		{
			let path = url.path(percentEncoded: false)
			if await Task.detached(priority: .utility, operation: { FileManager.default.fileExists(atPath: path) }).value {
				return true
			}
		}

		if self !== Self.shared {
			return await Self.shared.hasCachedThumbnail(for: cacheKey)
		}

		return false
	}

	fileprivate func writeToDiskCache(image: Image, cacheKey: String) async {
		let hasSpace = await diskHasSpace()
		if diskCacheEnabled && self.persistentCache.isWritable && hasSpace,
			let url = self.persistentCache.localPathFor(cacheKey: cacheKey)
		{
			let dirURL = url.deletingLastPathComponent()
			let renderer = ImageRenderer(content: image)
			renderer.isOpaque = true

			#if os(iOS)
				// We're using JPEG for now, because HEIC leads to distorted thumbnails for HDR videos
				if let data = renderer.uiImage?.jpegData(compressionQuality: 0.8) {
					await self.writeDiskCacheData(data, dirURL: dirURL, url: url)
				}
			#else
				// Let's do things the more old-fashioned way on macOS
				if let nsImage = renderer.nsImage {
					if let tiff = nsImage.tiffRepresentation,
						let rep = NSBitmapImageRep(data: tiff),
						let jpegData = rep.representation(using: .jpeg, properties: [.compressionFactor: 0.8])
					{
						await self.writeDiskCacheData(jpegData, dirURL: dirURL, url: url)
					}
					else {
						Log.warn("Could not generate JPEG")
					}
				}
			#endif
		}
	}

	private func writeDiskCacheData(_ data: Data, dirURL: URL, url: URL) async {
		let shouldSetFileProtection = self.customPersistentCache == nil
		await Task.detached(priority: .utility) {
			do {
				try FileManager.default.createDirectory(at: dirURL, withIntermediateDirectories: true)
				try data.write(to: url)

				// If we're using the default thumbnails directory, set complete protection for thumbnails
				if shouldSetFileProtection {
					try (url as NSURL).setResourceValue(URLFileProtection.complete, forKey: .fileProtectionKey)
				}
			}
			catch {
				Log.warn("Could not write to cache file \(url.path()): \(error.localizedDescription)")
			}
		}.value
	}

	let remoteThumbnailDownloadLimiter = ConcurrentActor<AsyncImagePhase>(maxConcurrent: 5)

	nonisolated func getThumbnail(file: SushitrainEntry, forceCache: Bool) async -> AsyncImagePhase {
		let cacheKey = file.cacheKey
		if cacheKey.count < 6 {
			return AsyncImagePhase.failure(ThumbnailImageError.invalidCacheKey)
		}

		// If we have a cached thumbnail, use that
		if let cached = await self.cachedImage(for: cacheKey) {
			if forceCache {
				await self.writeToDiskCache(image: cached, cacheKey: cacheKey)
			}
			return .success(cached)
		}

		// For local files, ask QuickLook (and bypass our cache)
		if file.isLocallyPresent() && !file.isZIM {
			if let url = file.localNativeFileURL {
				let result = await Task {
					return await fetchQuicklookThumbnail(
						url,
						size: CGSize(
							width: maxThumbnailDimensionsInPixels,
							height: maxThumbnailDimensionsInPixels))
				}.value

				// For local files: save successful result to disk cache only if forceCache is set
				// Normally, asking QuickLook for local files is fast and we don't need to waste space
				// but if we are writing to a custom folder (that is shared as thumbnail cache with other
				// devices) then we should write.
				if case .success(let image) = result, forceCache {
					Task.detached(priority: .background) {
						await self.writeToDiskCache(image: image, cacheKey: cacheKey)
					}
				}

				return result
			}
			else {
				return AsyncImagePhase.failure(ThumbnailImageError.invalidLocalURL)
			}
		}

		// We need to talk to remotes to get either a thumbnail, or generate our own thumbnail from (parts of) remote files
		let strategy = file.thumbnailStrategy
		let url = URL(string: file.onDemandURL())!

		let ph = await remoteThumbnailDownloadLimiter.dispatch {
			dispatchPrecondition(condition: .notOnQueue(.main))

			// If we are storing thumbnails in a folder, we may be able to fetch the thumbnail from a remote
			if let entry = await self.persistentCache.entryFor(cacheKey: cacheKey), !entry.isDeleted() {
				Log.info("Fetching remote thumbnail: \(entry.path())")
				let result = await fetchImageThumbnail(URL(string: entry.onDemandURL())!, maxDimensionsInPixels: nil)
				switch result {
				case .failure(let error):
					Log.warn("Remote thumbnail fetch failed, error: \(error)")
				case .success(_):
					return result
				default: break
				}
			}

			// We need to generate the thumbnail from the remote original file
			if file.isZIM {
				return await fetchZIMThumbnail(file)
			}
			switch strategy {
			case .image:
				return await fetchImageThumbnail(
					url, maxDimensionsInPixels: maxThumbnailDimensionsInPixels)
			case .video:
				return await fetchVideoThumbnail(
					url: url, maxDimensionsInPixels: maxThumbnailDimensionsInPixels)
			}
		}

		// Save remote thumbnail to in-memory cache
		if case .success(let image) = ph {
			await self.setMemoryCacheOnly(image: image, cacheKey: cacheKey)

			// Always write to disk cache: remote thumbnails are expensive to generate
			Task.detached(priority: .background) {
				await self.writeToDiskCache(image: image, cacheKey: cacheKey)
			}
		}
		return ph
	}
}

extension SushitrainEntry {
	var cacheKey: String {
		return self.blocksHash().lowercased().replacingOccurrences(
			of: "[^a-z0-9]", with: "", options: .regularExpression)
	}
}

actor ConcurrentActor<Result: Sendable> {
	struct Item {
		var block: () async -> Result
		var continuation: CheckedContinuation<Result, Never>
	}

	private var queue: [Item] = []
	let maxConcurrent: Int
	private var activeTasks: Int = 0

	init(maxConcurrent: Int) {
		self.maxConcurrent = maxConcurrent
	}

	func dispatch(_ block: @escaping () async -> Result) async -> Result {
		return await withCheckedContinuation { cb in
			queue.append(Item(block: block, continuation: cb))
			startTasksIfNeeded()
		}
	}

	private func startTasksIfNeeded() {
		while activeTasks < maxConcurrent && !queue.isEmpty {
			let task = queue.removeFirst()
			activeTasks += 1
			Task {
				let result = await task.block()
				task.continuation.resume(returning: result)
				activeTasks -= 1
				startTasksIfNeeded()
			}
		}
	}
}

typealias GenerateStatusCallback = @MainActor (_ thumbnail: AsyncImagePhase?) -> Void

func generateThumbnailsFor(
	folder: SushitrainFolder, prefix: String?, userSettings: AppUserSettings, generation tg: ThumbnailGeneration,
	callback: GenerateStatusCallback? = nil
) async throws {
	let ic = await ImageCache.forFolder(folder)
	let cacheThumbnailsToFolderID = await userSettings.cacheThumbnailsToFolderID

	// If thumbnails are written to a custom folder, also write thumbnails for local images
	let forceCachingLocalFiles: Bool
	switch tg {
	case .global:
		forceCachingLocalFiles = !cacheThumbnailsToFolderID.isEmpty
	case .disabled:
		forceCachingLocalFiles = false
	case .deviceLocal:
		forceCachingLocalFiles = false
	case .inside(_):
		forceCachingLocalFiles = true
	}

	// Iterate over this folder's entries
	let files = try folder.list(prefix, directories: false, recurse: false)

	for idx in 0..<files.count() {
		let filePath = files.item(at: idx)
		if Task.isCancelled {
			Log.info("Thumbnail generate task cancelled")
			return
		}

		let fullPath = (prefix ?? "") + "/" + filePath

		if case .inside(path: let insidePath) = tg, fullPath.withoutStartingSlash.starts(with: insidePath) {
			Log.info("Skipping file \(fullPath), inside thumbnail directory")
			continue
		}

		if let file = try? folder.getFileInformation(fullPath) {
			// Recurse into subdirectories (depth-first)
			if file.isDirectory() {
				try await generateThumbnailsFor(
					folder: folder, prefix: file.path(), userSettings: userSettings, generation: tg, callback: callback)
			}

			// Generate thumbnail for files that are not locally present (otherwise QuickLook will manage it for us)
			// except when we are writing to a custom thumbnail folder (this device can then generate thumbnails for
			// another from local files)
			if file.canThumbnail && (forceCachingLocalFiles || !file.isLocallyPresent()) {
				let thumb = await ic.getThumbnail(file: file, forceCache: forceCachingLocalFiles)
				await callback?(thumb)
			}
			else {
				await callback?(nil)
			}
		}
		else {
			Log.warn("Could not get file entry for path \(filePath)")
		}
	}
}
