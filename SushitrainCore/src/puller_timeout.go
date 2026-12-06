package sushitrain

import (
	"context"
	"math"
	"time"

	"github.com/syncthing/syncthing/lib/protocol"
)

const maxBlockTimeout = 30 * time.Minute

func (mp *miniPuller) prefetchTimeoutFor(block *protocol.BlockInfo) time.Duration {
	return min(maxBlockTimeout, 2*mp.timeoutFor(block, protocol.DeviceID{}, 0))
}

// Whole blocks arrive atomically, so a short inactivity timeout cannot distinguish
// a slow transfer from a dead peer. Start conservatively and learn from successes.
func (mp *miniPuller) timeoutFor(block *protocol.BlockInfo, peer protocol.DeviceID, timeouts int) time.Duration {
	rate := float64(128_000 / 8) // Cold-start estimate: 128 kbit/s.
	if mp.experiences != nil {
		mp.experiences.mutex.Lock()
		if observed := mp.experiences.rates[peer]; observed > 0 {
			rate = observed
		}
		mp.experiences.mutex.Unlock()
	}
	concurrency := mp.maxConcurrentDownloads
	if concurrency <= 0 {
		concurrency = defaultMaxConcurrentDownloads
	}
	latency := 5.0 // Also covers unknown or stale latency measurements.
	if mp.measurements != nil {
		if measured := mp.measurements.LatencyFor(peer.String()); !math.IsNaN(measured) && !math.IsInf(measured, 0) {
			latency = max(latency, 4*measured)
		}
	}
	// Allow bandwidth sharing and rate variation. Learned rates already include
	// latency/contention; keeping this margin also tolerates subsequent slowdowns.
	seconds := max(30.0, latency+2*float64(block.Size)*float64(concurrency)/rate)
	seconds *= math.Exp2(float64(min(max(timeouts, 0), 6)))
	return time.Duration(min(seconds, maxBlockTimeout.Seconds()) * float64(time.Second))
}

func (exp *experiences) recordRate(peer protocol.DeviceID, size int, elapsed time.Duration) {
	if size <= 0 || elapsed <= 0 {
		return
	}
	rate := float64(size) / elapsed.Seconds()
	exp.mutex.Lock()
	defer exp.mutex.Unlock()
	if exp.rates == nil {
		exp.rates = make(map[protocol.DeviceID]float64)
	}
	// React immediately to slower transfers, but cautiously to faster samples.
	if previous := exp.rates[peer]; previous > 0 && rate > previous {
		rate = previous*0.75 + rate*0.25
	}
	exp.rates[peer] = rate
}

func blockRetryDelay(attempt int) time.Duration {
	return min(30*time.Second, 700*time.Millisecond*time.Duration(1<<min(max(attempt-1, 0), 6)))
}

func waitBlockRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}
