// Copyright (C) 2024-2026 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
package sushitrain

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"iter"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/golang-lru/v2/simplelru"
	"github.com/syncthing/syncthing/lib/fs"
	"github.com/syncthing/syncthing/lib/model"
	"github.com/syncthing/syncthing/lib/osutil"
	"github.com/syncthing/syncthing/lib/protocol"
)

// The localhost player and the authenticated folder server share the same
// HTTP range handling and per-client scheduler. Only localhost is throttled.
type streamingServer struct {
	mu         sync.Mutex
	listener   net.Listener
	publicKey  ed25519.PublicKey
	privateKey ed25519.PrivateKey
	limit      atomic.Int64
	scheduler  streamScheduler
}

func (c *Client) SetStreamingLimit(mbps int64) {
	c.streaming.limit.Store(mbps)
}

// RestartStreamingServer also rebinds the listener after the app wakes up.
func (c *Client) RestartStreamingServer() error {
	s := &c.streaming
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.privateKey == nil {
		pub, priv, err := ed25519.GenerateKey(nil)
		if err != nil {
			return err
		}
		s.publicKey, s.privateKey = pub, priv
	}
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		return err
	}
	if s.listener != nil {
		s.listener.Close()
	}
	s.listener = listener
	mux := http.NewServeMux()
	mux.HandleFunc("/file", c.serveFile)
	go http.Serve(listener, mux)
	return nil
}

func (e *Entry) OnDemandURL() string {
	return e.fileURL(false)
}

// PlaybackURL opts video players into prefetching, including their initial probes.
// Thumbnails and downloads use OnDemandURL even for video files.
func (e *Entry) PlaybackURL() string {
	return e.fileURL(strings.HasPrefix(e.MIMEType(), "video/"))
}

func (e *Entry) fileURL(prefetch bool) string {
	s := &e.Folder.client.streaming
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener == nil {
		return ""
	}
	u := url.URL{Scheme: "http", Host: fmt.Sprintf("localhost:%d", s.listener.Addr().(*net.TCPAddr).Port), Path: "/file"}
	q := url.Values{"folder": {e.Folder.FolderID}, "path": {e.Path()}}
	if prefetch {
		q.Set("prefetch", "1")
	}
	signature := ed25519.Sign(s.privateKey, []byte(u.RawPath+"/"+q.Encode()))
	q.Set("signature", base64.StdEncoding.EncodeToString(signature))
	u.RawQuery = q.Encode()
	return u.String()
}

func (c *Client) serveFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	signature, err := base64.StdEncoding.DecodeString(q.Get("signature"))
	q.Del("signature")
	if err != nil || !ed25519.Verify(c.streaming.publicKey, []byte(r.URL.RawPath+"/"+q.Encode()), signature) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	folder := c.FolderWithID(q.Get("folder"))
	if folder == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	entry, err := folder.GetFileInformation(q.Get("path"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if entry == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	start := time.Now()
	var sent int64
	entry.reader(r.Context()).serveHTTP(w, r, q.Get("prefetch") == "1", func(n int64) {
		if c.Delegate != nil {
			c.Delegate.OnStreamChunk(n)
		}
		sent += n
		if limit := c.streaming.limit.Load(); limit > 0 {
			due := time.Duration(sent*8/limit) * time.Microsecond
			if delay := due - time.Since(start); delay > 0 {
				waitForDelay(r.Context(), delay)
			}
		}
	})
}

// Entry readers support concurrent random access for archives, ordered writes
// for downloads, and a persistent read-ahead window for video playback.
type filePuller struct {
	ctx     context.Context
	entry   *Entry
	source  blockSource
	stream  *streamRequest // HTTP only
	mu      sync.Mutex
	history map[protocol.DeviceID]peerHistory
}

type blockSource interface {
	BlockAvailability(string, protocol.FileInfo, protocol.BlockInfo) ([]model.Availability, error)
	IsConnectedTo(protocol.DeviceID) bool
	DownloadBlock(context.Context, protocol.DeviceID, string, string, int, protocol.BlockInfo, bool) ([]byte, error)
}

func (e *Entry) reader(ctx context.Context) *filePuller {
	return &filePuller{ctx: ctx, entry: e, source: e.Folder.client.app.Internals}
}

// openLocal returns (nil, nil) when the indexed version needs to be fetched
// from peers. Errors accessing a native file must not trigger a download.
func (e *Entry) openLocal() (fs.File, error) {
	ffs, err := e.Folder.filesystem()
	if err != nil {
		return nil, err
	}
	name := e.Path()
	native := ffs.Type() == fs.FilesystemTypeBasic
	if native {
		name = osutil.NativeFilename(name)
	}
	file, err := ffs.Open(name)
	if err != nil {
		if !native || fs.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if info.Size() != e.Size() {
		file.Close()
		return nil, nil
	}
	return file, nil
}

func (p *filePuller) ReadAt(buf []byte, off int64) (int, error) {
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	if off < 0 {
		return 0, errors.New("negative read offset")
	}
	if len(buf) == 0 {
		return 0, nil
	}
	if off >= p.entry.Size() {
		return 0, io.EOF
	}
	if p.stream == nil {
		file, err := p.entry.openLocal()
		if err != nil {
			return 0, err
		}
		if file != nil {
			defer file.Close()
			return file.ReadAt(buf, off)
		}
	}

	size := int64(p.entry.info.BlockSize())
	end := off + min(int64(len(buf)), p.entry.Size()-off)
	n, skip := 0, off%size
	for data, err := range p.blocks(int(off/size), int((end-1)/size)+1) {
		if err != nil {
			return n, err
		}
		if skip >= int64(len(data)) {
			return n, io.ErrUnexpectedEOF
		}
		n += copy(buf[n:], data[skip:])
		skip = 0
	}
	if n < len(buf) {
		return n, io.EOF
	}
	return n, nil
}

func (p *filePuller) writeTo(w io.Writer) error {
	for data, err := range p.blocks(0, len(p.entry.info.Blocks)) {
		if err != nil {
			return err
		}
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n != len(data) {
			return io.ErrShortWrite
		}
	}
	return nil
}

func (p *filePuller) serveHTTP(w http.ResponseWriter, r *http.Request, prefetch bool, onBytes func(int64)) {
	e := p.entry
	contentType := cmp.Or(e.MIMEType(), "application/octet-stream")
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")
	if e.Size() == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	file, err := e.openLocal()
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if file != nil {
		defer file.Close()
		http.ServeContent(w, r, e.Path(), e.info.ModTime(), file)
		return
	}

	p.stream = e.Folder.client.streaming.scheduler.open(e)
	defer p.stream.close()
	reader := &streamReader{filePuller: p}
	defer reader.stopPipeline()
	writer := &streamResponse{
		ResponseWriter: w, request: r, reader: reader,
		prefetch: prefetch && strings.HasPrefix(contentType, "video/"),
		onBytes: func(n int64) {
			p.stream.file.delivered.Add(n)
			if onBytes != nil {
				onBytes(n)
			}
		},
	}
	http.ServeContent(writer, r, e.Path(), e.info.ModTime(), reader)
}

type streamResponse struct {
	http.ResponseWriter
	request  *http.Request
	reader   *streamReader
	prefetch bool
	onBytes  func(int64)
}

func (w *streamResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *streamResponse) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	if n > 0 && w.onBytes != nil {
		w.onBytes(int64(n))
	}
	return n, err
}

// ServeContent has validated Range and If-Range, sought to the accepted
// start and set the exact response length. Multipart has no single end.
func (w *streamResponse) WriteHeader(status int) {
	w.ResponseWriter.WriteHeader(status)
	if status != http.StatusOK && status != http.StatusPartialContent {
		w.onBytes = nil // Error bodies aren't streamed file data.
		return
	}
	r := w.request
	if !w.prefetch || r.Method != http.MethodGet || r.Context().Err() != nil {
		return
	}
	reader := w.reader
	info := reader.entry.info
	if streamWindow(info.BlockSize()) == 1 {
		return // Another block would exceed the read-ahead budget.
	}
	if status == http.StatusOK || w.Header().Get("Content-Range") != "" {
		length, _ := strconv.ParseInt(w.Header().Get("Content-Length"), 10, 64)
		if length <= 0 {
			return
		}
		size := int64(info.BlockSize())
		reader.endBlock = int((reader.offset+length-1)/size) + 1
		if reader.endBlock > int(reader.offset/size)+1 {
			return // The pipeline already reads ahead within this range.
		}
	}
	if status == http.StatusPartialContent {
		for _, index := range blocksAfterHTTPRanges(r.Header.Get("Range"), info) {
			reader.prefetch(index)
		}
	}
}

// blocksAfterHTTPRanges is called only after ServeContent validates the header.
// Range ends are inclusive; prefetch the block following the one containing the
// final byte. Suffix and open-ended ranges reach EOF and need no prefetch.
func blocksAfterHTTPRanges(header string, file protocol.FileInfo) []int {
	ranges, ok := strings.CutPrefix(header, "bytes=")
	if !ok || file.Size <= 0 {
		return nil
	}
	var blocks []int
	seen := make(map[int]bool)
	for value := range strings.SplitSeq(ranges, ",") {
		startText, endText, ok := strings.Cut(strings.TrimSpace(value), "-")
		startText, endText = strings.TrimSpace(startText), strings.TrimSpace(endText)
		if !ok || startText == "" || endText == "" {
			continue
		}
		start, startErr := strconv.ParseInt(startText, 10, 64)
		end, endErr := strconv.ParseInt(endText, 10, 64)
		if startErr != nil || endErr != nil || start < 0 || start >= file.Size || end < start || end >= file.Size-1 {
			continue
		}
		index := int(end/int64(file.BlockSize()) + 1)
		if index < len(file.Blocks) && !seen[index] {
			seen[index] = true
			blocks = append(blocks, index)
		}
	}
	return blocks
}

// ServeContent reads in small chunks. Keep a single ordered iterator for
// the accepted range, retaining the unread tail between calls to Read.
type streamReader struct {
	*filePuller
	offset   int64
	endBlock int
	next     func() ([]byte, error, bool)
	stop     func()
	pending  []byte
}

func (r *streamReader) stopPipeline() {
	if r.stop != nil {
		r.stop()
		r.next, r.stop, r.pending = nil, nil, nil
	}
}

func (r *streamReader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += r.offset
	case io.SeekStart:
	case io.SeekEnd:
		offset += r.entry.Size()
	default:
		return r.offset, errors.New("unsupported whence value")
	}
	if offset < 0 {
		return r.offset, errors.New("negative seek offset")
	}
	if offset != r.offset {
		r.stopPipeline()
		r.offset = offset
	}
	return offset, nil
}

func (r *streamReader) Read(buf []byte) (int, error) {
	if len(buf) == 0 {
		return 0, nil
	}
	if err := r.ctx.Err(); err != nil {
		r.stopPipeline()
		return 0, err
	}
	if r.endBlock == 0 { // On-demand reads, multipart ranges or large blocks.
		n, err := r.ReadAt(buf, r.offset)
		r.offset += int64(n)
		return n, err
	}
	size := int64(r.entry.info.BlockSize())
	if r.next == nil {
		r.next, r.stop = iter.Pull2(r.blocks(int(r.offset/size), r.endBlock))
	}
	if len(r.pending) == 0 {
		block, err, ok := r.next()
		if err != nil {
			return 0, err
		}
		if !ok {
			return 0, io.EOF
		}
		if r.offset%size >= int64(len(block)) {
			return 0, io.ErrUnexpectedEOF
		}
		r.pending = block[r.offset%size:]
	}
	n := copy(buf, r.pending)
	r.pending = r.pending[n:]
	r.offset += int64(n)
	return n, nil
}

const (
	maxStreamDownloads   = 12
	maxStreamReadAhead   = 4 << 20
	maxStreamBlocksAhead = 24
	bulkDownloads        = 2
)

func streamWindow(blockSize int) int {
	return min(maxStreamDownloads, max(1, maxStreamReadAhead/blockSize))
}

// Bound both concurrent work and the distance ahead of the first missing
// block. Out-of-order completions free a slot without reordering the output.
func (p *filePuller) blocks(start, end int) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		if end > len(p.entry.info.Blocks) {
			yield(nil, io.ErrUnexpectedEOF)
			return
		}
		window := bulkDownloads
		if p.stream != nil {
			p.stream.head.Store(int64(start))
			defer p.stream.head.Store(-1)
			window = min(maxStreamBlocksAhead, max(1, maxStreamReadAhead/p.entry.info.BlockSize()))
		}
		if end == start+1 {
			yield(p.block(p.ctx, start, false))
			return
		}
		ctx, cancel := context.WithCancel(p.ctx)
		var workers sync.WaitGroup
		defer func() {
			cancel()
			workers.Wait()
		}()
		type result struct {
			index int
			data  []byte
			err   error
		}
		results := make(chan result, window)
		ready := make(map[int]result)
		head, next, active := start, start, 0
		fill := func() {
			limit := bulkDownloads
			if p.stream != nil {
				limit = p.stream.limit()
			}
			for active < limit && next < min(end, head+window) && ctx.Err() == nil {
				index := next
				next++
				active++
				workers.Go(func() {
					data, err := p.block(ctx, index, false)
					results <- result{index, data, err}
				})
			}
		}
		fill()
		for head < end {
			res, ok := ready[head]
			if !ok {
				select {
				case <-ctx.Done():
					yield(nil, ctx.Err())
					return
				case res = <-results:
					active--
				}
				if res.index != head {
					ready[res.index] = res
					fill()
					continue
				}
			}
			if res.err != nil {
				yield(nil, res.err)
				return
			}
			delete(ready, head)
			head++
			if head < end {
				if p.stream != nil {
					p.stream.head.Store(int64(head))
				}
				fill() // Overlap the next transfer with consumption of this block.
			}
			if !yield(res.data, nil) {
				return
			}
		}
	}
}

// A hash has one owner across HTTP ranges, prefetches and archive reads.
// A single lock covers cache lookup and registration of a pending download.
var blockCache = newBlockCache(32 << 20)

type cachedBlocks struct {
	mu            sync.Mutex
	lru           *simplelru.LRU[string, []byte]
	bytes, budget int
	pending       map[string]*blockRequest
}

type blockRequest struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	data    []byte
	err     error
}

func newBlockCache(budget int) *cachedBlocks {
	c := &cachedBlocks{budget: budget, pending: make(map[string]*blockRequest)}
	c.lru, _ = simplelru.NewLRU(4096, func(_ string, data []byte) { c.bytes -= cap(data) })
	return c
}

func ClearBlockCache() {
	blockCache.mu.Lock()
	defer blockCache.mu.Unlock()
	blockCache.lru.Purge()
}

func (c *cachedBlocks) download(ctx context.Context, hash string, fetch func(context.Context) ([]byte, error)) ([]byte, error) {
	for ctx.Err() == nil {
		c.mu.Lock()
		if data, ok := c.lru.Get(hash); ok {
			c.mu.Unlock()
			return data, nil
		}
		req := c.pending[hash]
		if req != nil && req.waiters == 0 {
			// A canceled owner must finish before another fetch can start.
			c.mu.Unlock()
			select {
			case <-req.done:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if req == nil {
			shared, cancel := context.WithCancel(context.WithoutCancel(ctx))
			req = &blockRequest{done: make(chan struct{}), cancel: cancel}
			c.pending[hash] = req
			go func() {
				defer cancel()
				data, err := fetch(shared)
				c.mu.Lock()
				defer c.mu.Unlock()
				if err == nil && cap(data) <= c.budget {
					for c.bytes+cap(data) > c.budget {
						c.lru.RemoveOldest()
					}
					c.bytes += cap(data)
					c.lru.Add(hash, data)
				}
				req.data, req.err = data, err
				delete(c.pending, hash)
				close(req.done)
			}()
		}
		req.waiters++
		c.mu.Unlock()
		select {
		case <-req.done:
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return req.data, req.err
		case <-ctx.Done():
			c.mu.Lock()
			req.waiters--
			last := req.waiters == 0
			c.mu.Unlock()
			if last {
				req.cancel()
				<-req.done
			}
			return nil, ctx.Err()
		}
	}
	return nil, ctx.Err()
}

func (p *filePuller) block(ctx context.Context, index int, prefetch bool) ([]byte, error) {
	block := p.entry.info.Blocks[index]
	return blockCache.download(ctx, string(block.Hash), func(ctx context.Context) ([]byte, error) {
		return p.fetch(ctx, index, prefetch)
	})
}

// Probes often finish before the next range starts. Let their prefetch
// outlive the response, but bound its lifetime by the client's context.
func (p *filePuller) prefetch(index int) {
	ctx := p.entry.Folder.client.ctx
	timeout := 2 * streamTimeout(p.entry.info.Blocks[index].Size, 0)
	go func() {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		p.block(ctx, index, true)
	}()
}

const maxBlockTimeout = 30 * time.Minute

func streamTimeout(size, failures int) time.Duration {
	base := 4 * time.Second * time.Duration(max(size, protocol.MinBlockSize)) / protocol.MinBlockSize
	return min(maxBlockTimeout, base<<min(failures, 3))
}

func waitForDelay(ctx context.Context, delay time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(delay):
	}
}

// Refresh availability between attempts. Every peer gets at most one try
// per round, including a second peer racing a slow playback block.
func (p *filePuller) fetch(ctx context.Context, index int, prefetch bool) ([]byte, error) {
	tried := make(map[protocol.DeviceID]bool)
	timeouts := make(map[protocol.DeviceID]int)
	round := 0
	for ctx.Err() == nil {
		peers, err := p.candidates(index, tried)
		if err != nil {
			return nil, err
		}
		if len(peers) == 0 {
			if round == 0 && len(tried) == 0 {
				return nil, errors.New("no peer available")
			}
			waitForDelay(ctx, min(30*time.Second, 700*time.Millisecond<<min(round, 6)))
			clear(tried)
			round++
			continue
		}

		var data []byte
		if p.stream == nil {
			peer := peers[0]
			tried[peer.ID] = true
			data, err = p.fetchBulk(ctx, index, peer, timeouts[peer.ID])
			if errors.Is(err, context.DeadlineExceeded) {
				timeouts[peer.ID]++
			}
		} else {
			data, err = p.race(ctx, index, prefetch, round, peers, tried)
			if errors.Is(err, errStreamPeerStarting) {
				// No request was sent. Wait for fresh stats without backing off.
				waitForDelay(ctx, streamStatsInterval)
				clear(tried)
			}
		}
		if err == nil {
			return data, nil
		}
	}
	return nil, ctx.Err()
}

func (p *filePuller) candidates(index int, tried map[protocol.DeviceID]bool) ([]model.Availability, error) {
	e := p.entry
	available, err := p.source.BlockAvailability(e.Folder.FolderID, e.info, e.info.Blocks[index])
	if err != nil {
		return nil, err
	}
	peers := make([]model.Availability, 0, len(available))
	for _, a := range available {
		if !tried[a.ID] && p.source.IsConnectedTo(a.ID) {
			peers = append(peers, a)
		}
	}
	if p.stream != nil {
		p.stream.registerPeers(p.source, peers)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	slices.SortStableFunc(peers, func(a, b model.Availability) int {
		if rank := cmp.Compare(p.history[a.ID].rank, p.history[b.ID].rank); rank != 0 {
			return rank
		}
		return cmp.Compare(p.latency(a.ID), p.latency(b.ID))
	})
	return peers, nil
}

func (p *filePuller) latency(id protocol.DeviceID) float64 {
	if m := p.entry.Folder.client.Measurements; m != nil {
		if latency := m.LatencyFor(id.String()); !math.IsNaN(latency) {
			return latency
		}
	}
	return math.Inf(1)
}

func (p *filePuller) transfer(ctx context.Context, index int, peer model.Availability, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	e := p.entry
	block := e.info.Blocks[index]
	data, err := p.source.DownloadBlock(ctx, peer.ID, e.Folder.FolderID, e.Path(), index, block, peer.FromTemporary)
	if err != nil {
		return nil, cmp.Or(ctx.Err(), err)
	}
	if len(data) != block.Size {
		return nil, io.ErrUnexpectedEOF
	}
	return data, nil
}

// Ordinary downloads and archive reads use conservative deadlines. A peer
// returns a whole block at once, so allow for bandwidth sharing and slow links.
type peerHistory struct {
	rank int     // Successful, unknown, failed.
	rate float64 // Bytes per second including request latency.
}

func (p *filePuller) fetchBulk(ctx context.Context, index int, peer model.Availability, timeouts int) ([]byte, error) {
	id := peer.ID
	p.mu.Lock()
	rate := p.history[id].rate
	p.mu.Unlock()
	if rate == 0 {
		rate = 16000 // 128 kbit/s cold start
	}
	margin := 5.0
	if latency := p.latency(id); !math.IsInf(latency, 0) {
		margin = max(margin, 4*latency)
	}
	size := p.entry.info.Blocks[index].Size
	seconds := max(30, margin+2*float64(size)*bulkDownloads/rate) * math.Exp2(float64(min(timeouts, 6)))
	start := time.Now()
	data, err := p.transfer(ctx, index, peer, time.Duration(min(seconds, maxBlockTimeout.Seconds())*float64(time.Second)))
	elapsed := time.Since(start)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.history == nil {
		p.history = make(map[protocol.DeviceID]peerHistory)
	}
	h := p.history[id]
	h.rank = 1
	if err == nil {
		h.rank = -1
		if elapsed > 0 && len(data) > 0 {
			sample := float64(len(data)) / elapsed.Seconds()
			if h.rate > 0 && sample > h.rate {
				sample = h.rate*0.75 + sample*0.25
			}
			h.rate = sample
		}
	}
	p.history[id] = h
	return data, err
}

var errStreamPeerStarting = errors.New("peer transport still starting")

// Only race a stalled transfer if the player needs this small block now.
// Both attempts use normal capacity and only the cache owner races.
func (p *filePuller) race(ctx context.Context, index int, prefetch bool, round int, peers []model.Availability, tried map[protocol.DeviceID]bool) ([]byte, error) {
	primary := &streamSlot{request: p.stream, index: index, prefetch: prefetch, candidates: peers}
	if !primary.acquire(ctx) {
		return nil, ctx.Err()
	}
	tried[primary.peer.ID] = true
	size := p.entry.info.Blocks[index].Size
	timeout := streamTimeout(size, round)
	if size > 512<<10 {
		return p.attempt(ctx, primary, timeout)
	}

	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() {
		cancel()
		workers.Wait()
	}()
	type result struct {
		slot *streamSlot
		data []byte
		err  error
	}
	results := make(chan result, 2)
	start := func(slot *streamSlot) {
		workers.Go(func() {
			if slot.hedge && !slot.acquire(ctx) {
				return
			}
			data, err := p.attempt(ctx, slot, timeout)
			results <- result{slot, data, err}
		})
	}
	start(primary)
	const interval = 150 * time.Millisecond
	tick := time.After(interval)
	pending := 1
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case res := <-results:
			tried[res.slot.peer.ID] = true
			pending--
			if res.err == nil || pending == 0 {
				return res.data, res.err
			}
		case <-tick:
			// A seek, new range or draining buffer can change urgency in flight.
			s := p.stream.scheduler
			s.mu.Lock()
			f := p.stream.file
			needed := f.isHead(index)
			left := f.playback.hedgeDelay(index) - time.Since(primary.started)
			s.mu.Unlock()
			if !needed {
				tick = time.After(interval)
			} else if left > 0 {
				tick = time.After(min(left, interval))
			} else {
				tick = nil
				if alternatives, err := p.candidates(index, tried); err == nil && len(alternatives) > 0 {
					pending++
					start(&streamSlot{request: p.stream, index: index, hedge: true, candidates: alternatives})
				}
			}
		}
	}
}

// A peer can disconnect or change transports while waiting for a slot.
func (p *filePuller) attempt(ctx context.Context, slot *streamSlot, timeout time.Duration) ([]byte, error) {
	id := slot.peer.ID
	s := slot.request.scheduler
	s.refreshConnections(p.source)
	s.mu.Lock()
	conn := s.peers[id].connection
	s.mu.Unlock()
	if conn.pending || conn.disconnected || !p.source.IsConnectedTo(id) || ctx.Err() != nil {
		slot.finish(0, context.Canceled)
		if conn.pending {
			return nil, errStreamPeerStarting
		}
		return nil, protocol.ErrClosed
	}
	data, err := p.transfer(ctx, slot.index, slot.peer, timeout)
	slot.finish(len(data), err)
	return data, err
}

func (r *streamRequest) registerPeers(source blockSource, peers []model.Availability) {
	s := r.scheduler
	s.mu.Lock()
	for _, a := range peers {
		r.file.peers[a.ID] = true
		s.peerLocked(a.ID)
	}
	s.mu.Unlock()
	s.refreshConnections(source)
}

// One scheduler per client, shared by the localhost player and folder servers.
// Admission covers real peer calls, after cache lookup and block coalescing.
type streamScheduler struct {
	mu          sync.Mutex
	refreshMu   sync.Mutex
	files       map[streamKey]*streamFile
	peers       map[protocol.DeviceID]*streamPeer
	queued      []*streamSlot
	lastRefresh time.Time
}

type streamKey struct{ folder, path string }

type streamFile struct {
	window         adaptiveWindow
	playback       streamPlayback
	started        time.Time
	delivered      atomic.Int64
	requests       map[*streamRequest]struct{}
	active, hedges int
	last           time.Time
	missing        map[protocol.DeviceID]time.Time
	peers          map[protocol.DeviceID]bool
}

// Estimate the blocks covering the playhead, contiguous buffer and next
// second. Variable bitrate makes this a scheduling hint, never a read limit.
type streamPlayback struct {
	first, last          int
	bufferedMs, targetMs int64
	updated              time.Time
}

func (p streamPlayback) near(index int) bool {
	return time.Since(p.updated) < time.Second && index >= p.first && index <= p.last
}

func (p streamPlayback) hedgeDelay(index int) time.Duration {
	if p.near(index) {
		switch {
		case p.bufferedMs < 500:
			return 150 * time.Millisecond
		case p.bufferedMs <= 1500:
			return 300 * time.Millisecond
		}
	} else if index == 0 {
		return 250 * time.Millisecond
	}
	return 750 * time.Millisecond
}

// UpdatePlayback supplies the contiguous buffer and returns the startup target in milliseconds.
// A negative position clears the previous session before opening an asset.
func (entry *Entry) UpdatePlayback(positionMs, bufferedMs, durationMs int64) int64 {
	s := &entry.Folder.client.streaming.scheduler
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.files[streamKey{entry.Folder.FolderID, entry.info.Name}]
	if f == nil {
		return 5000
	}
	if positionMs < 0 {
		f.playback = streamPlayback{}
		f.started = time.Now()
		f.delivered.Store(0)
		return 5000
	}
	if durationMs <= 0 || entry.Size() <= 0 {
		return 5000
	}
	blocksPerMs := float64(entry.Size()) / float64(entry.info.BlockSize()) / float64(durationMs)
	target := f.playback.targetMs
	if positionMs == 0 || target == 0 {
		target = startupBufferMs(durationMs, entry.Size(), f.delivered.Load(), time.Since(f.started))
	}
	f.playback = streamPlayback{
		first:      int(float64(positionMs) * blocksPerMs),
		last:       int(float64(positionMs+bufferedMs+1000) * blocksPerMs),
		bufferedMs: bufferedMs, targetMs: target, updated: time.Now(),
	}
	return target
}

// Cover the estimated shortfall over the clip plus half a second of jitter.
// Wait for a meaningful sample and never require more than the forward buffer.
func startupBufferMs(durationMs, size, delivered int64, elapsed time.Duration) int64 {
	maximum := min(durationMs, int64(5000))
	if elapsed < 2*time.Second || size <= 0 {
		return maximum
	}
	ratio := float64(delivered) * float64(durationMs) / (float64(size) * float64(elapsed.Milliseconds()))
	return min(maximum, max(1500, 500+int64(float64(durationMs)*(1-min(1, ratio)))))
}

type streamPeer struct {
	window            adaptiveWindow
	active            int
	last, failedUntil time.Time
	latency           time.Duration
	connection        streamConnection
}

type streamRequest struct {
	scheduler *streamScheduler
	file      *streamFile
	head      atomic.Int64
}

type streamSlot struct {
	request         *streamRequest
	index           int
	prefetch, hedge bool
	candidates      []model.Availability
	granted         chan struct{}
	peer            model.Availability
	started         time.Time
	connection      streamConnection
}

type adaptiveWindow struct {
	limit, ceiling int
	since          time.Time
	bytes          int64
	samples        int
	latency        time.Duration
	rate, meanMs   float64
	saturated      bool
}

func newWindow(maximum int) adaptiveWindow {
	return adaptiveWindow{limit: min(4, maximum), ceiling: maximum}
}

// Compare whole windows of concurrent transfers. Single-block speed includes
// queueing and alone cannot tell whether adding another request helped.
func (w *adaptiveWindow) begin(now time.Time, active int) {
	if active == 1 && now.Sub(w.since) >= time.Second {
		w.since = time.Time{}
		w.bytes, w.samples, w.latency, w.saturated = 0, 0, 0, false
	}
	if w.since.IsZero() {
		w.since = now
	}
	w.saturated = w.saturated || active >= w.limit
}

func (w *adaptiveWindow) finish(now time.Time, elapsed time.Duration, n int, failed bool, active int) {
	if failed {
		// A single lost connection may fail the entire window at once.
		if !w.since.IsZero() {
			*w = adaptiveWindow{limit: max(min(2, w.ceiling), w.limit/2), ceiling: w.ceiling}
		}
		return
	}
	if w.since.IsZero() {
		return
	}
	if n > 0 {
		w.bytes += int64(n)
		w.samples++
		w.latency += elapsed
	}
	span := now.Sub(w.since)
	if w.samples > 0 && span >= time.Second {
		rate := float64(w.bytes) * 8 / span.Seconds() / 1e6
		latency := float64(w.latency) / float64(w.samples) / 1e6
		if w.saturated {
			switch {
			case w.rate > 0 && rate < w.rate*0.85 && latency > w.meanMs*1.15:
				w.limit = max(min(2, w.ceiling), w.limit/2)
			case w.samples >= w.limit && (w.rate == 0 || rate > w.rate*1.05):
				w.limit = min(w.ceiling, w.limit+2)
			}
		}
		w.rate, w.meanMs = rate, latency
		w.since = now
		w.bytes, w.samples, w.latency = 0, 0, 0
		w.saturated = active >= w.limit
	}
}

func (s *streamScheduler) open(entry *Entry) *streamRequest {
	key := streamKey{entry.Folder.FolderID, entry.Path()}
	req := &streamRequest{scheduler: s}
	req.head.Store(-1)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if s.files == nil {
		s.files = make(map[streamKey]*streamFile)
		s.peers = make(map[protocol.DeviceID]*streamPeer)
	}
	for k, f := range s.files {
		if len(f.requests) == 0 && f.active == 0 && now.Sub(f.last) > time.Minute {
			delete(s.files, k)
		}
	}
	for id, p := range s.peers {
		if p.active == 0 && now.Sub(p.last) > time.Minute {
			delete(s.peers, id)
		}
	}
	f := s.files[key]
	if f == nil {
		f = &streamFile{
			started: now, window: newWindow(streamWindow(entry.info.BlockSize())),
			requests: make(map[*streamRequest]struct{}),
			missing:  make(map[protocol.DeviceID]time.Time), peers: make(map[protocol.DeviceID]bool),
		}
		s.files[key] = f
	}
	f.requests[req] = struct{}{}
	f.last = now
	req.file = f
	return req
}

func (r *streamRequest) close() {
	s := r.scheduler
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(r.file.requests, r)
	r.file.last = time.Now()
}

func (s *streamScheduler) peerLocked(id protocol.DeviceID) *streamPeer {
	p := s.peers[id]
	if p == nil {
		p = &streamPeer{window: newWindow(maxStreamDownloads), last: time.Now()}
		s.peers[id] = p
		s.lastRefresh = time.Time{}
	}
	return p
}

// A probe can finish while its prefetch is still running. Once another
// range needs that block, promote the existing transfer instead of making
// the reader wait behind other speculative work. Caller holds scheduler.mu.
func (f *streamFile) isHead(index int) bool {
	for r := range f.requests {
		if r.head.Load() == int64(index) {
			return true
		}
	}
	return false
}

func (slot *streamSlot) priority() int {
	f := slot.request.file
	head := f.isHead(slot.index)
	if slot.prefetch && !head {
		return math.MaxInt
	}
	// Promote nearby demand across HTTP ranges, including read-ahead
	// that closes a gap before a distant range's first block.
	boost := 0
	if f.playback.near(slot.index) {
		boost = maxStreamBlocksAhead + 2
	}
	if slot.hedge {
		return -1 - boost
	}
	if head {
		return -boost
	}
	return max(0, slot.index-int(slot.request.head.Load())) - boost
}

// Choose from currently available peers rather than holding a video slot
// while waiting for capacity on a particular peer.
func (s *streamScheduler) choose(slot *streamSlot, now time.Time) (model.Availability, bool) {
	f := slot.request.file
	if f.active >= f.window.limit || (slot.hedge && f.hedges > 0) {
		return model.Availability{}, false
	}
	best := math.Inf(1)
	var chosen model.Availability
	for _, candidate := range slot.candidates {
		p := s.peerLocked(candidate.ID)
		if p.active >= p.window.limit {
			continue
		}
		cost := p.latency.Seconds()
		if cost == 0 {
			cost = 0.25
		}
		cost *= 1 + float64(p.active)/float64(p.window.limit)
		if p.window.rate > 0 {
			cost += 1 / p.window.rate
		}
		if now.Before(p.failedUntil) || now.Before(f.missing[candidate.ID]) {
			cost += 60
		}
		if p.connection.pending || p.connection.disconnected {
			cost += 120
		}
		if cost < best {
			chosen, best = candidate, cost
		}
	}
	return chosen, !math.IsInf(best, 1)
}

// Called with mu held. Reserve both slots in one operation. Within each
// playback priority, range heads beat read-ahead and ties are FIFO.
func (s *streamScheduler) dispatch() {
	now := time.Now()
	for len(s.queued) > 0 {
		best := -1
		priority := math.MaxInt
		for i, q := range s.queued {
			rank := q.priority()
			if best >= 0 && rank >= priority {
				continue
			}
			if peer, ok := s.choose(q, now); ok {
				q.peer = peer
				best, priority = i, rank
			}
		}
		if best < 0 {
			return
		}
		q := s.queued[best]
		s.queued = slices.Delete(s.queued, best, best+1)
		q.started = now
		f, p := q.request.file, s.peers[q.peer.ID]
		q.connection = p.connection
		f.peers[q.peer.ID] = true
		if q.hedge {
			f.hedges++
		}
		f.active++
		p.active++
		f.window.begin(now, f.active)
		p.window.begin(now, p.active)
		close(q.granted)
	}
}

func (q *streamSlot) acquire(ctx context.Context) bool {
	s := q.request.scheduler
	s.mu.Lock()
	if ctx.Err() != nil {
		s.mu.Unlock()
		return false
	}
	q.granted = make(chan struct{})
	s.queued = append(s.queued, q)
	s.dispatch()
	s.mu.Unlock()
	select {
	case <-q.granted:
		return true
	case <-ctx.Done():
		s.mu.Lock()
		defer s.mu.Unlock()
		if i := slices.Index(s.queued, q); i >= 0 {
			s.queued = slices.Delete(s.queued, i, i+1)
			return false
		}
		// The slot was granted concurrently with cancellation.
		return true
	}
}

func (q *streamSlot) finish(n int, err error) {
	s := q.request.scheduler
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	elapsed := now.Sub(q.started)
	f, id := q.request.file, q.peer.ID
	p := s.peers[id]
	p.active--
	f.active--
	if q.hedge {
		f.hedges--
	}
	p.last, f.last = now, now
	if p.connection == q.connection {
		failed := err != nil && !errors.Is(err, context.Canceled)
		switch {
		case err == nil:
			delete(f.missing, id)
			if p.latency == 0 {
				p.latency = elapsed
			} else {
				p.latency = (3*p.latency + elapsed) / 4
			}
		case errors.Is(err, protocol.ErrNoSuchFile):
			// Scope availability failures to this file, never to the entire peer.
			f.missing[id] = now.Add(10 * time.Second)
			failed = false
		case failed:
			p.failedUntil = now.Add(3 * time.Second)
		}
		// Isolate a failing peer while another healthy source can serve the file.
		fileFailed := failed
		if failed {
			for other := range f.peers {
				if alt := s.peers[other]; other != id && alt != nil && !alt.connection.pending &&
					!alt.connection.disconnected && !now.Before(alt.failedUntil) && !now.Before(f.missing[other]) {
					fileFailed = false
					break
				}
			}
		}
		f.window.finish(now, elapsed, n, fileFailed, f.active)
		p.window.finish(now, elapsed, n, failed, p.active)
	}
	s.dispatch()
}

func (r *streamRequest) limit() int {
	r.scheduler.mu.Lock()
	defer r.scheduler.mu.Unlock()
	return r.file.window.limit
}

type streamConnection struct {
	count                 int
	started               time.Time
	pending, disconnected bool
}

type streamConnectionSource interface {
	ConnectionStatsPerDevice() map[string]model.ConnectionStats
}

const streamStatsInterval = 250 * time.Millisecond

// Syncthing routes block requests over secondary connections when present.
// Do not select a newly registered transport while it is still starting.
func connectionInfo(stats model.ConnectionStats) streamConnection {
	if !stats.Connected {
		return streamConnection{disconnected: true}
	}
	if len(stats.Secondary) == 0 {
		started := stats.Primary.StartedAt
		return streamConnection{count: 1, started: started, pending: started.IsZero()}
	}
	c := streamConnection{count: 1 + len(stats.Secondary)}
	for _, sec := range stats.Secondary {
		c.pending = c.pending || sec.StartedAt.IsZero()
		if sec.StartedAt.After(c.started) {
			c.started = sec.StartedAt
		}
	}
	return c
}

func (s *streamScheduler) refreshConnections(m blockSource) {
	source, ok := m.(streamConnectionSource)
	if !ok {
		return
	}
	// A second block must not race past the first connection snapshot.
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	now := time.Now()
	s.mu.Lock()
	if now.Sub(s.lastRefresh) < streamStatsInterval {
		s.mu.Unlock()
		return
	}
	s.lastRefresh = now
	s.mu.Unlock()
	stats := source.ConnectionStatsPerDevice()
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, p := range s.peers {
		c := connectionInfo(stats[id.String()])
		if c == p.connection {
			continue
		}
		*p = streamPeer{connection: c, window: newWindow(maxStreamDownloads), active: p.active, last: now}
		for _, f := range s.files {
			delete(f.missing, id)
		}
	}
	s.dispatch()
}
