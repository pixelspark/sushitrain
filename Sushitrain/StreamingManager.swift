// Copyright (C) 2026 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import Foundation
import Combine

/// This class keeps track of whether streaming is going on
class StreamingManager {
	private var count: Int = 0
	private var lock = NSLock()
	@ObservationIgnored private(set) var changePublisher = PassthroughSubject<Bool, Never>()

	var isStreaming: Bool {
		return self.lock.withLock {
			return self.count != 0
		}
	}

	class StreamingAssertion {
		private weak var manager: StreamingManager?
		init(_ sm: StreamingManager) {
			self.manager = sm
			sm.start()
		}

		deinit {
			if let sm = self.manager {
				sm.stop()
			}
		}
	}

	func startStreaming() -> StreamingAssertion {
		return StreamingAssertion(self)
	}

	private func start() {
		self.lock.withLock {
			self.count += 1
			Log.info("Started streaming, now \(self.count) streams active")
			if self.count == 1 {
				// Signal the start of (first) streaming activity
				self.changePublisher.send(true)
			}
		}
	}

	private func stop() {
		self.lock.withLock {
			self.count -= 1
			Log.info("Ended streaming, now \(self.count) streams active")
			if self.count == 0 {
				// Signal the end of the (last) streaming activity
				self.changePublisher.send(false)
			}
		}
	}
}
