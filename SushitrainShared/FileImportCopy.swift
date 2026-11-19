// Copyright (C) 2026 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
import Foundation

/// Copies while a file provider and the source sandbox grant remain available.
/// FileManager deliberately rejects name collisions; imports never replace existing files.
enum FileImportCopy {
	nonisolated static func copy(_ source: URL, to destination: URL) throws {
		let scoped = source.startAccessingSecurityScopedResource()
		defer {
			if scoped { source.stopAccessingSecurityScopedResource() }
		}

		var coordinationError: NSError?
		var copyError: Error?
		NSFileCoordinator().coordinate(readingItemAt: source, options: [], error: &coordinationError) { url in
			do {
				try FileManager.default.copyItem(at: url, to: destination)
			}
			catch {
				copyError = error
			}
		}

		if let coordinationError {
			throw coordinationError
		}

		if let copyError {
			throw copyError
		}
	}
}

/// Owns only UUID-named staging directories directly inside the shared cache.
enum ShareStaging {
	nonisolated static var cacheDirectory: URL? {
		guard let group = Bundle.main.object(forInfoDictionaryKey: "SynctrainAppGroup") as? String else {
			return nil
		}

		return FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: group)?
			.appendingPathComponent("Library/Caches", isDirectory: true)
	}

	nonisolated private static func isStagingDirectory(_ directory: URL, cache: URL) -> Bool {
		let name = directory.lastPathComponent
		guard directory.standardizedFileURL.deletingLastPathComponent() == cache.standardizedFileURL,
			name.hasPrefix("SynctrainShare-"), UUID(uuidString: String(name.dropFirst("SynctrainShare-".count))) != nil,
			let values = try? directory.resourceValues(forKeys: [.isDirectoryKey, .isSymbolicLinkKey]),
			values.isDirectory == true, values.isSymbolicLink != true
		else {
			return false
		}
		return true
	}

	nonisolated static func remove(_ source: URL, cache: URL? = cacheDirectory) {
		guard source.isFileURL, let cache else {
			return
		}

		let directory = source.standardizedFileURL.deletingLastPathComponent()
		guard isStagingDirectory(directory, cache: cache) else {
			return
		}
		removeDirectory(directory)
	}

	nonisolated private static func removeDirectory(_ directory: URL) {
		do {
			try FileManager.default.removeItem(at: directory)
		}
		catch {
			NSLog("Could not remove share staging directory: %@", error.localizedDescription)
		}
	}

	/// A week allows delayed handoffs; queued files (including failed imports) never expire.
	nonisolated static func removeAbandoned(excluding sources: [URL], cache: URL? = cacheDirectory, now: Date = Date()) {
		guard let cache,
			let directories = try? FileManager.default.contentsOfDirectory(
				at: cache,
				includingPropertiesForKeys: [.contentModificationDateKey, .isDirectoryKey, .isSymbolicLinkKey]
			)
		else {
			return
		}

		let active = Set(
			sources.map {
				$0.standardizedFileURL.deletingLastPathComponent()
			})

		let cutoff = now.addingTimeInterval(-7 * 24 * 60 * 60)
		for directory in directories {
			guard !active.contains(directory.standardizedFileURL), isStagingDirectory(directory, cache: cache),
				let values = try? directory.resourceValues(forKeys: [.contentModificationDateKey]),
				let modified = values.contentModificationDate, modified < cutoff
			else {
				continue
			}
			removeDirectory(directory)
		}
	}
}
