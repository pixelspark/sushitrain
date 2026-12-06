package sushitrain

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"iter"
	"math"
	"slices"
	"sync"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/syncthing/syncthing/lib/model"
	"github.com/syncthing/syncthing/lib/protocol"
	"github.com/syncthing/syncthing/lib/syncthing"
	"golang.org/x/exp/slog"
)

// Global cache of downloaded blocks. Block hash -> block data
// Blocks are between 128 KiB and 16 MiB size, this will use 1 GiB at most
var blockCache, _ = lru.New[string, []byte](64)

const defaultMaxConcurrentDownloads = 2

type miniPuller struct {
	// Maximum downloads per pipeline. Set before starting downloads; zero uses the default.
	maxConcurrentDownloads int
	measurements           *Measurements
	experiences            *experiences
	internals              *syncthing.Internals
}

func ClearBlockCache() {
	slog.Info("Purging blocks cache", "entries", blockCache.Len())
	blockCache.Purge()
}

// Download a range. Will retry until cancelled, and fail if there is no way a peer will come online to provide us the range
func (mp *miniPuller) downloadRange(ctx context.Context, m *syncthing.Internals, folderID string, file protocol.FileInfo, dest []byte, offset int64) (n int64, e error) {
	if len(dest) == 0 {
		return 0, nil
	}
	blockSize := int64(file.BlockSize())
	startBlock := offset / int64(blockSize)
	endBlock := min(ceilDiv(offset+int64(len(dest)), blockSize), int64(len(file.Blocks)))

	var written int64 = 0
	blockIndex := startBlock
	for buf, err := range mp.downloadBlocks(ctx, folderID, file, int(startBlock), int(endBlock)) {
		block := file.Blocks[blockIndex]
		if err != nil {
			slog.Warn("error downloading block", "index", blockIndex, "total", len(file.Blocks), "cause", err)
			return 0, err
		}

		bufStart := int64(0)
		bufEnd := int64(len(buf))

		if block.Offset < offset {
			bufStart = offset - block.Offset
		}

		blockEnd := (block.Offset + int64(block.Size))
		rangeEnd := (int64(len(dest)) + offset)
		if blockEnd > rangeEnd {
			bufEnd = rangeEnd - block.Offset
		}
		if bufEnd < 0 {
			break
		}

		copy(dest[written:], buf[bufStart:bufEnd])
		written += bufEnd - bufStart
		blockIndex++
	}

	return written, nil
}

type experiences struct {
	data  map[protocol.DeviceID]bool
	rates map[protocol.DeviceID]float64 // Successful bytes/second, including request latency.
	mutex sync.Mutex
}

func (exp *experiences) get(device protocol.DeviceID) (wasGood bool, haveExperience bool) {
	exp.mutex.Lock()
	defer exp.mutex.Unlock()
	wasGood, haveExperience = exp.data[device]
	return
}

func (exp *experiences) set(device protocol.DeviceID, wasGood bool) {
	exp.mutex.Lock()
	defer exp.mutex.Unlock()
	exp.data[device] = wasGood
}

// blockDownloadAttempts determines availability and yields connected peers in attempt order.
// Experience is checked lazily, but each peer is tried at most once per round
// so a failure cannot bypass the retry backoff by moving into the bad-peer pass.
func (mp *miniPuller) blockDownloadAttempts(ctx context.Context, folderID string, file protocol.FileInfo, blockIndex int) (iter.Seq2[model.Availability, string], error) {
	availables, err := mp.internals.BlockAvailability(folderID, file, file.Blocks[blockIndex])
	if err != nil {
		return nil, err
	}
	if len(availables) == 0 {
		return nil, errors.New("no peer available")
	}

	slog.Debug("download block", "index", blockIndex, "availablePeers", len(availables))

	// Sort availables by latency
	slices.SortFunc(availables, func(a model.Availability, b model.Availability) int {
		latencyA := mp.measurements.LatencyFor(a.ID.String())
		latencyB := mp.measurements.LatencyFor(b.ID.String())
		if math.IsNaN(latencyA) && math.IsNaN(latencyB) {
			return 0
		} else if math.IsNaN(latencyA) {
			return 1 // a > b
		} else if math.IsNaN(latencyB) {
			return -1 // b > a
		} else if latencyA > latencyB {
			return 1
		} else if latencyB > latencyA {
			return -1
		} else {
			return 0
		}
	})

	return func(yield func(model.Availability, string) bool) {
		tried := make(map[protocol.DeviceID]bool)
		for _, kind := range []string{"good", "unknown", "bad"} {
			for _, available := range availables {
				if ctx.Err() != nil {
					return
				}

				good, known := mp.experiences.get(available.ID)
				matches := (kind == "good" && known && good) ||
					(kind == "unknown" && !known) ||
					(kind == "bad" && known && !good)
				if !matches || tried[available.ID] || !mp.internals.IsConnectedTo(available.ID) {
					continue
				}
				tried[available.ID] = true
				if !yield(available, kind) {
					return
				}
			}
		}
	}, nil
}

// Download a block. Will retry until cancelled, and fail if there is no way a peer will come online to provide us the block
func (mp *miniPuller) downloadBlock(ctx context.Context, folderID string, blockIndex int, file protocol.FileInfo) ([]byte, error) {
	block := file.Blocks[blockIndex]
	blockHashString := base64.StdEncoding.EncodeToString([]byte(block.Hash))

	// Do we have this file in the local cache?
	if cached, ok := blockCache.Get(blockHashString); ok {
		slog.Debug("cache hit for block", "hash", blockHashString)
		return cached, nil
	}

	return outstandingBlocks.download(ctx, blockHashString, func(downloadCtx context.Context) ([]byte, error) {
		// A prior request may have filled the cache between our first lookup
		// and registering this download.
		if cached, ok := blockCache.Get(blockHashString); ok {
			return cached, nil
		}
		buf, err := mp.fetchBlock(downloadCtx, folderID, blockIndex, file)
		if err == nil {
			blockCache.Add(blockHashString, buf)
		}
		return buf, err
	})
}

// prefetchBlock warms the shared cache without delaying the response. Use the
// server context so finishing the HTTP request does not cancel the prefetch.
func (mp *miniPuller) prefetchBlock(ctx context.Context, folderID string, blockIndex int, file protocol.FileInfo) {
	if blockIndex < 0 || blockIndex >= len(file.Blocks) || ctx.Err() != nil {
		return
	}
	go func() {
		// Allow a conservative full-block transfer even on a cold, slow connection.
		ctx, cancel := context.WithTimeout(ctx, mp.prefetchTimeoutFor(&file.Blocks[blockIndex]))
		defer cancel()
		if _, err := mp.downloadBlock(ctx, folderID, blockIndex, file); err != nil {
			slog.Debug("block prefetch failed", "blockIndex", blockIndex, "cause", err)
		}
	}()
}

// fetchBlock performs the peer requests for a block not in the cache or already in flight.
func (mp *miniPuller) fetchBlock(ctx context.Context, folderID string, blockIndex int, file protocol.FileInfo) ([]byte, error) {
	block := file.Blocks[blockIndex]
	attempts, err := mp.blockDownloadAttempts(ctx, folderID, file, blockIndex)
	if err != nil {
		return nil, err
	}

	timeouts := make(map[protocol.DeviceID]int)
	for attempt := 1; ; attempt++ {
		slog.Debug("downloadBlock", "attempt", attempt)

		for available, kind := range attempts {
			downloadBlockCtx, cancelDownloadBlock := context.WithTimeout(ctx, mp.timeoutFor(&block, available.ID, timeouts[available.ID]))
			slog.Debug("downloadBlock fetch", "peerKind", kind, "blockIndex", blockIndex, "from", available.ID)
			started := time.Now()
			buf, err := mp.internals.DownloadBlock(downloadBlockCtx, available.ID, folderID, file.Name, blockIndex, block, available.FromTemporary)
			timedOut := errors.Is(downloadBlockCtx.Err(), context.DeadlineExceeded)
			cancelDownloadBlock()

			// Cancellation of the whole operation is not a failure of the peer.
			if ctx.Err() == nil {
				mp.experiences.set(available.ID, err == nil)
				if err != nil && timedOut {
					timeouts[available.ID]++
				}
			}
			if err == nil {
				mp.experiences.recordRate(available.ID, len(buf), time.Since(started))
				return buf, nil
			}
			slog.Info("peer download failed", "peerKind", kind, "id", available.ID, "error", err, "bufferSize", len(buf))
		}

		retryTime := blockRetryDelay(attempt)
		slog.Debug("waiting for retry", "retryTime", retryTime)
		if err := waitBlockRetry(ctx, retryTime); err != nil {
			return nil, err
		}
	}
}

func newMiniPuller(measurements *Measurements, internals *syncthing.Internals) *miniPuller {
	return &miniPuller{
		maxConcurrentDownloads: defaultMaxConcurrentDownloads,
		experiences:            newExperiences(),
		measurements:           measurements,
		internals:              internals,
	}
}

// downloadBlocks pipelines the half-open block range [start, end), yielding data in file order.
func (mp *miniPuller) downloadBlocks(ctx context.Context, folderID string, file protocol.FileInfo, start, end int) iter.Seq2[[]byte, error] {
	concurrency := mp.maxConcurrentDownloads
	if concurrency <= 0 {
		concurrency = defaultMaxConcurrentDownloads
	}
	return orderedBlockDownloads(ctx, start, end, concurrency, func(ctx context.Context, index int) ([]byte, error) {
		return mp.downloadBlock(ctx, folderID, index, file)
	})
}

// orderedBlockDownloads bounds both concurrent requests and buffered results.
// Stopping iteration cancels and joins all outstanding downloads.
func orderedBlockDownloads(ctx context.Context, start, end, concurrency int, fetch func(context.Context, int) ([]byte, error)) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		if start >= end {
			return
		}
		ctx, cancel := context.WithCancel(ctx)
		var wg sync.WaitGroup
		defer func() {
			cancel()
			wg.Wait()
		}()

		type result struct {
			data []byte
			err  error
		}
		window := min(max(1, concurrency), end-start)
		pending := make([]chan result, window)
		startDownload := func(index int) chan result {
			ch := make(chan result, 1)
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := ctx.Err(); err != nil {
					ch <- result{err: err}
					return
				}
				data, err := fetch(ctx, index)
				ch <- result{data: data, err: err}
			}()
			return ch
		}
		for i := range window {
			pending[i] = startDownload(start + i)
		}

		for index := start; index < end; index++ {
			slot := (index - start) % window
			var downloaded result
			select {
			case <-ctx.Done():
				yield(nil, ctx.Err())
				return
			case downloaded = <-pending[slot]:
			}
			if downloaded.err != nil {
				yield(nil, downloaded.err)
				return
			}
			// Refill before yielding so downloading overlaps consumption too.
			if next := index + window; next < end {
				pending[slot] = startDownload(next)
			}
			if !yield(downloaded.data, nil) {
				return
			}
		}
	}
}

func (mp *miniPuller) downloadInto(ctx context.Context, w io.Writer, folderID string, info protocol.FileInfo) error {
	for block, err := range mp.downloadBlocks(ctx, folderID, info, 0, len(info.Blocks)) {
		if err != nil {
			return err
		}
		n, err := w.Write(block)
		if err != nil {
			return err
		}
		if n != len(block) {
			return io.ErrShortWrite
		}
	}
	return nil
}

func newExperiences() *experiences {
	return &experiences{
		data:  map[protocol.DeviceID]bool{},
		rates: map[protocol.DeviceID]float64{},
	}
}
