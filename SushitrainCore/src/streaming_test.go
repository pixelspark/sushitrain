package sushitrain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/syncthing/syncthing/lib/config"
	"github.com/syncthing/syncthing/lib/events"
	"github.com/syncthing/syncthing/lib/model"
	"github.com/syncthing/syncthing/lib/protocol"
)

type scheduledPeers struct {
	peers []model.Availability
	fetch func(context.Context, protocol.DeviceID, int) error
}

var twoPeers = []model.Availability{{ID: protocol.DeviceID{1}}, {ID: protocol.DeviceID{2}}}

func (p scheduledPeers) BlockAvailability(string, protocol.FileInfo, protocol.BlockInfo) ([]model.Availability, error) {
	if p.peers == nil {
		return twoPeers, nil
	}
	return p.peers, nil
}

func (scheduledPeers) IsConnectedTo(protocol.DeviceID) bool { return true }

func (p scheduledPeers) DownloadBlock(ctx context.Context, id protocol.DeviceID, _, _ string, index int, b protocol.BlockInfo, _ bool) ([]byte, error) {
	if p.fetch != nil {
		if err := p.fetch(ctx, id, index); err != nil {
			return nil, err
		}
	}
	return bytes.Repeat([]byte{byte(index)}, b.Size), nil
}

func streamTestEntry(t *testing.T, count int) *Entry {
	t.Helper()
	t.Cleanup(ClearBlockCache)
	const size = protocol.MinBlockSize
	info := protocol.FileInfo{Name: "clip.mov", Size: int64(count * size)}
	for i := range count {
		hash := []byte(fmt.Sprintf("%s/%d", t.Name(), i))
		info.Blocks = append(info.Blocks, protocol.BlockInfo{Size: size, Offset: int64(i * size), Hash: hash})
	}
	cfg := config.New(protocol.EmptyDeviceID)
	cfg.Folders = []config.FolderConfiguration{{ID: "test", Path: t.TempDir(), FilesystemType: config.FilesystemTypeBasic}}
	wrapper := config.Wrap("", cfg, protocol.EmptyDeviceID, events.NoopLogger)
	return &Entry{Folder: &Folder{client: &Client{config: wrapper, ctx: t.Context()}, FolderID: "test"}, info: info}
}

func testStream(t *testing.T, entry *Entry, source blockSource) *filePuller {
	t.Helper()
	s := entry.Folder.client.streaming.scheduler.open(entry)
	t.Cleanup(s.close)
	return &filePuller{ctx: t.Context(), entry: entry, source: source, stream: s}
}

func TestBlockCacheByteBudget(t *testing.T) {
	c := newBlockCache(8)
	load := func(key string, size int) {
		t.Helper()
		_, err := c.download(t.Context(), key, func(context.Context) ([]byte, error) {
			if size == 0 {
				t.Error("missing cached block")
			}
			return make([]byte, size), nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	load("a", 3)
	load("b", 4)
	load("a", 0)
	load("c", 5)
	load("large", 9)
	if c.lru.Contains("b") || c.lru.Contains("large") || c.bytes != 8 {
		t.Fatal("wrong eviction or byte accounting")
	}
	load("d", 8)
	if c.bytes != 8 || c.lru.Len() != 1 {
		t.Fatal("did not evict enough blocks")
	}
	c.lru.Purge()
	if c.bytes != 0 {
		t.Fatal("purge left bytes charged")
	}
}

func TestIndependentCancellation(t *testing.T) {
	for _, initiator := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			cache := newBlockCache(8)
			release := make(chan struct{})
			var calls atomic.Int32
			read := func() (context.CancelFunc, <-chan error) {
				ctx, cancel := context.WithCancel(t.Context())
				result := make(chan error, 1)
				go func() {
					_, err := cache.download(ctx, "hash", func(ctx context.Context) ([]byte, error) {
						calls.Add(1)
						select {
						case <-ctx.Done():
							return nil, ctx.Err()
						case <-release:
							return []byte("block"), nil
						}
					})
					result <- err
				}()
				synctest.Wait()
				return cancel, result
			}
			cancelA, a := read()
			cancelB, b := read()
			defer cancelA()
			defer cancelB()
			if initiator {
				cancelA()
			} else {
				cancelB()
				a, b = b, a
			}
			if err := <-a; err != context.Canceled {
				t.Fatalf("canceled caller got %v", err)
			}
			close(release)
			if err := <-b; err != nil || calls.Load() != 1 {
				t.Fatalf("other caller got %v, calls=%d", err, calls.Load())
			}
		})
	}
}

func TestCanceledOwnerFinishesBeforeRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newBlockCache(8)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var active atomic.Bool
		go func() {
			_, err := cache.download(ctx, "hash", func(ctx context.Context) ([]byte, error) {
				active.Store(true)
				defer active.Store(false)
				<-ctx.Done()
				time.Sleep(time.Second)
				return nil, ctx.Err()
			})
			if err != context.Canceled {
				t.Errorf("first request: %v", err)
			}
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		data, err := cache.download(t.Context(), "hash", func(context.Context) ([]byte, error) {
			if active.Load() {
				return nil, errors.New("overlapping downloads")
			}
			return []byte("block"), nil
		})
		if err != nil || string(data) != "block" || len(cache.pending) != 0 {
			t.Fatalf("replacement: %q, %v", data, err)
		}
	})
}

func TestArchiveReadsAndDownloads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const size = protocol.MinBlockSize
		entry := streamTestEntry(t, 3)
		entry.info.Blocks[2].Size = 17
		entry.info.Size = 2*size + 17
		var calls, active atomic.Int32
		var concurrent atomic.Bool
		source := scheduledPeers{fetch: func(ctx context.Context, id protocol.DeviceID, index int) error {
			calls.Add(1)
			deadline, _ := ctx.Deadline()
			if time.Until(deadline) < 30*time.Second {
				t.Error("ordinary download used streaming deadline")
			}
			if active.Add(1) == 2 {
				concurrent.Store(true)
			}
			defer active.Add(-1)
			time.Sleep(time.Duration(3-index) * time.Second)
			return nil
		}}
		reader := &filePuller{ctx: t.Context(), entry: entry, source: source}
		want := append(make([]byte, size), bytes.Repeat([]byte{1}, size)...)
		want = append(want, bytes.Repeat([]byte{2}, 17)...)
		for _, tc := range []struct{ off, length int }{
			{size - 5, 10}, {1, size}, {size, size}, {2*size - 5, 22}, {0, len(want)}, {2 * size, 18}, {len(want), 1}, {0, 0},
		} {
			buf := make([]byte, tc.length)
			n, err := reader.ReadAt(buf, int64(tc.off))
			end := min(tc.off+tc.length, len(want))
			var expected error
			if end < tc.off+tc.length {
				expected = io.EOF
			}
			if err != expected || !bytes.Equal(buf[:n], want[tc.off:end]) {
				t.Fatalf("range %+v: n=%d err=%v", tc, n, err)
			}
		}
		var out bytes.Buffer
		if err := reader.writeTo(&out); err != nil || !bytes.Equal(out.Bytes(), want) {
			t.Fatalf("download: %v, %d bytes", err, out.Len())
		}
		if calls.Load() != 3 || !concurrent.Load() {
			t.Fatalf("calls=%d concurrent=%v", calls.Load(), concurrent.Load())
		}
	})
}

func TestPullStopsOutstandingWorkers(t *testing.T) {
	for _, mode := range []string{"consumer stops", "lookup fails", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entry := streamTestEntry(t, 4)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var active atomic.Int32
				source := scheduledPeers{fetch: func(ctx context.Context, _ protocol.DeviceID, index int) error {
					if index == 0 {
						time.Sleep(time.Second)
						return nil
					}
					active.Add(1)
					defer active.Add(-1)
					<-ctx.Done()
					return ctx.Err()
				}}
				var expected error
				if mode == "canceled" {
					time.AfterFunc(time.Millisecond, cancel)
					expected = context.Canceled
				}
				if mode == "lookup fails" {
					source.peers = []model.Availability{}
				}
				p := &filePuller{ctx: ctx, entry: entry, source: source}
				for _, err := range p.blocks(0, 4) {
					if mode == "lookup fails" && err == nil || mode != "lookup fails" && err != expected {
						t.Fatalf("unexpected error %v", err)
					}
					break
				}
				if active.Load() != 0 {
					t.Fatal("outstanding work after iteration")
				}
			})
		})
	}
}

func TestPlaybackURLPrefetch(t *testing.T) {
	entry := streamTestEntry(t, 2)
	client := entry.Folder.client
	if err := client.RestartStreamingServer(); err != nil {
		t.Fatal(err)
	}
	defer client.streaming.listener.Close()

	video := entry.PlaybackURL()
	thumbnail := entry.OnDemandURL()
	entry.info.Name = "song.mp3"
	for _, tc := range []struct{ name, url, prefetch string }{
		{"video playback", video, "1"},
		{"video thumbnail", thumbnail, ""},
		{"audio playback", entry.PlaybackURL(), ""},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.url, nil)
		q := r.URL.Query()
		if q.Get("prefetch") != tc.prefetch || q.Has("playback") {
			t.Errorf("%s: unexpected prefetch or playback parameter", tc.name)
		}
	}
}

func TestLocalReadsAndPeerFallback(t *testing.T) {
	entry := streamTestEntry(t, 1)
	entry.info.Name = "café.mov"
	path, err := entry.LocalNativePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte{42}, int(entry.Size())), 0600); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	source := scheduledPeers{fetch: func(context.Context, protocol.DeviceID, int) error {
		requests.Add(1)
		return nil
	}}
	readRange := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/file", nil)
		r.Header.Set("Range", "bytes=0-1")
		w := httptest.NewRecorder()
		p := &filePuller{ctx: r.Context(), entry: entry, source: source}
		p.serveHTTP(w, r, false, nil)
		return w
	}
	if w := readRange(); w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), []byte{42, 42}) {
		t.Fatalf("local range: status %d, body %v", w.Code, w.Body.Bytes())
	}
	p := &filePuller{ctx: t.Context(), entry: entry, source: source}
	buf := make([]byte, 2)
	if _, err := p.ReadAt(buf, 0); err != nil || !bytes.Equal(buf, []byte{42, 42}) {
		t.Fatalf("local archive read: %v, %v", buf, err)
	}

	// A non-directory parent forces a lookup error even with full permissions.
	entry.info.Name += "/child.jpg"
	if w := readRange(); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed local range: status %d", w.Code)
	}
	if _, err := p.ReadAt(buf, 0); err == nil {
		t.Fatal("expected local archive read error")
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("requested %d peer blocks for local files or failed lookups", got)
	}

	entry.info.Name = "missing.jpg"
	if w := readRange(); w.Code != http.StatusPartialContent || requests.Load() != 1 {
		t.Fatalf("remote range: status %d, requests %d", w.Code, requests.Load())
	}
}

func TestHTTPStreamAcceptedRanges(t *testing.T) {
	for _, tc := range []struct {
		name, method, header, ifRange, ifNone string
		status                                int
		blocks                                []int
	}{
		{name: "whole file", status: 200, blocks: []int{0, 1, 2, 3}},
		{name: "open", header: "bytes=131072-", status: 206, blocks: []int{1, 2, 3}},
		{name: "suffix", header: "bytes=-131073", status: 206, blocks: []int{2, 3}},
		{name: "bounded", header: "bytes=131072-393215", status: 206, blocks: []int{1, 2}},
		{name: "probe", header: "bytes=0-1", status: 206, blocks: []int{0, 1}},
		{name: "boundary", header: "bytes=0-131071", status: 206, blocks: []int{0, 1}},
		{name: "cross boundary", header: "bytes=131070-131072", status: 206, blocks: []int{0, 1}},
		{name: "final block", header: "bytes=393216-393217", status: 206, blocks: []int{3}},
		{name: "past EOF", header: "bytes=0-999999", status: 206, blocks: []int{0, 1, 2, 3}},
		{name: "unsatisfiable", header: "bytes=999999-", status: 416},
		{name: "malformed", header: "bytes=1-invalid", status: 416},
		{name: "multipart", header: "bytes=0-1,262144-262145", status: 206, blocks: []int{0, 1, 2, 3}},
		{name: "same following block", header: "bytes=0-10,20-30", status: 206, blocks: []int{0, 1}},
		{name: "partly unsatisfiable", header: "bytes=0-10,999999-1000000", status: 206, blocks: []int{0, 1}},
		{name: "invalid multipart", header: "bytes=0-10,20-invalid", status: 416},
		{name: "HEAD", method: "HEAD", header: "bytes=0-10", status: 206},
		{name: "If-Range mismatch", header: "bytes=0-10", ifRange: `"old"`, status: 200, blocks: []int{0, 1, 2, 3}},
		{name: "not modified", header: "bytes=0-10", ifNone: `"current"`, status: 304},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entry := streamTestEntry(t, 4)
				r := httptest.NewRequest(tc.method, "/file", nil)
				r.Header.Set("Range", tc.header)
				r.Header.Set("If-Range", tc.ifRange)
				r.Header.Set("If-None-Match", tc.ifNone)
				w := httptest.NewRecorder()
				w.Header().Set("ETag", `"current"`)
				var mu sync.Mutex
				var got []int
				source := scheduledPeers{fetch: func(_ context.Context, _ protocol.DeviceID, index int) error {
					mu.Lock()
					got = append(got, index)
					mu.Unlock()
					return nil
				}}
				p := &filePuller{ctx: r.Context(), entry: entry, source: source}
				var sent int64
				p.serveHTTP(w, r, true, func(n int64) { sent += n })
				synctest.Wait()
				if len(tc.blocks) == 0 && sent != 0 {
					t.Errorf("counted %d bytes for empty or rejected range", sent)
				}
				slices.Sort(got)
				if w.Code != tc.status || !slices.Equal(got, tc.blocks) {
					t.Fatalf("status=%d blocks=%v, want %d/%v", w.Code, got, tc.status, tc.blocks)
				}
			})
		})
	}
}

func TestHTTPReadsWithoutPrefetch(t *testing.T) {
	for _, tc := range []struct {
		name, file, header string
		prefetch           bool
		wantBytes          int
	}{
		{"video thumbnail", "clip.mov", "bytes=0-1", false, 2},
		{"video download", "clip.mov", "", false, 4 * protocol.MinBlockSize},
		{"audio probe", "song.mp3", "bytes=0-1", true, 2},
		{"audio playback", "song.mp3", "bytes=0-", true, 4 * protocol.MinBlockSize},
		{"document preview", "file.pdf", "bytes=0-1", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entry := streamTestEntry(t, 4)
				entry.info.Name = tc.file
				var calls atomic.Int32
				source := scheduledPeers{fetch: func(context.Context, protocol.DeviceID, int) error {
					calls.Add(1)
					return nil
				}}
				r := httptest.NewRequest(http.MethodGet, "/file", nil)
				r.Header.Set("Range", tc.header)
				w := httptest.NewRecorder()
				p := &filePuller{ctx: r.Context(), entry: entry, source: source}
				var sent int64
				p.serveHTTP(w, r, tc.prefetch, func(n int64) {
					if sent == 0 {
						// Let any speculative downloads run before the next Read.
						synctest.Wait()
						if got := calls.Load(); got != 1 {
							t.Errorf("fetched %d blocks for the first read, want 1", got)
						}
					}
					sent += n
				})
				if sent != int64(tc.wantBytes) || w.Body.Len() != tc.wantBytes {
					t.Fatalf("sent %d bytes, body length %d, want %d", sent, w.Body.Len(), tc.wantBytes)
				}
			})
		})
	}
}

func TestHTTPStreamPipeline(t *testing.T) {
	// With four initial slots, 24 blocks take six rounds despite small,
	// unaligned reads. The test finishes before the first adaptive sample.
	synctest.Test(t, func(t *testing.T) {
		const size = protocol.MinBlockSize
		entry := streamTestEntry(t, 26)
		var calls atomic.Int32
		peer := scheduledPeers{fetch: func(ctx context.Context, _ protocol.DeviceID, index int) error {
			if index < 1 || index > 24 {
				t.Errorf("downloaded block %d outside range", index)
			}
			calls.Add(1)
			time.Sleep(100 * time.Millisecond)
			return nil
		}}
		r := httptest.NewRequest(http.MethodGet, "/file", nil)
		r.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", size+7, 25*size-4))
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "video/quicktime")
		start := time.Now()
		var sent int64
		p := &filePuller{ctx: r.Context(), entry: entry, source: peer}
		p.serveHTTP(w, r, true, func(n int64) {
			sent += n
		})
		if elapsed := time.Since(start); elapsed != 600*time.Millisecond || calls.Load() != 24 {
			t.Fatalf("elapsed=%v, downloads=%d", elapsed, calls.Load())
		}
		var want []byte
		for i := 1; i <= 24; i++ {
			want = append(want, bytes.Repeat([]byte{byte(i)}, size)...)
		}
		want = want[7 : len(want)-3]
		if w.Code != http.StatusPartialContent || sent != int64(len(want)) || !bytes.Equal(w.Body.Bytes(), want) {
			t.Fatalf("incorrect response: status=%d bytes=%d callback=%d", w.Code, w.Body.Len(), sent)
		}
	})
}

func TestStreamPipelineStopsOnSeekAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entry := streamTestEntry(t, 24)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var active atomic.Int32
		peer := scheduledPeers{fetch: func(ctx context.Context, _ protocol.DeviceID, index int) error {
			if index == 0 || index == 16 {
				return nil
			}
			active.Add(1)
			defer active.Add(-1)
			<-ctx.Done()
			return ctx.Err()
		}}
		mp := testStream(t, entry, peer)
		mp.ctx = ctx
		reader := &streamReader{filePuller: mp}
		reader.endBlock = len(entry.info.Blocks)
		defer reader.stopPipeline()
		checkByte := func(want byte) {
			t.Helper()
			buf := make([]byte, 1)
			if n, err := reader.Read(buf); err != nil || n != 1 || buf[0] != want {
				t.Fatalf("read %d bytes %v, want %d, err=%v", n, buf, want, err)
			}
		}
		checkByte(0)
		synctest.Wait()
		if n := active.Load(); n != 4 {
			t.Fatalf("expected 4 outstanding downloads, got %d", n)
		}
		if _, err := reader.Seek(16*protocol.MinBlockSize+3, io.SeekStart); err != nil || active.Load() != 0 {
			t.Fatalf("seek left active downloads: %d, %v", active.Load(), err)
		}
		checkByte(16)
		synctest.Wait()
		if n := active.Load(); n != 4 {
			t.Fatalf("expected 4 outstanding downloads, got %d", n)
		}
		cancel()
		if _, err := reader.Read(make([]byte, 1)); err != context.Canceled || active.Load() != 0 {
			t.Fatalf("read after cancellation: active=%d err=%v", active.Load(), err)
		}
	})
}

func TestStreamWindow(t *testing.T) {
	for size, want := range map[int]int{128 << 10: 12, 512 << 10: 8, 1 << 20: 4, 4 << 20: 1, 16 << 20: 1} {
		if got := streamWindow(size); got != want {
			t.Errorf("streamWindow(%d) = %d, want %d", size, got, want)
		}
	}
}

func TestStreamSharedLimits(t *testing.T) {
	for _, sameFile := range []bool{true, false} {
		t.Run(map[bool]string{true: "overlapping ranges", false: "two files sharing a peer"}[sameFile], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entry := streamTestEntry(t, 24)

				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var active atomic.Int32
				var wg sync.WaitGroup
				start := func(name string, first, last int, peer byte) {
					source := scheduledPeers{peers: []model.Availability{{ID: protocol.DeviceID{peer}}}, fetch: func(ctx context.Context, _ protocol.DeviceID, _ int) error {
						active.Add(1)
						defer active.Add(-1)
						<-ctx.Done()
						return ctx.Err()
					}}
					file := *entry
					file.info.Name = name
					r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/file", nil)
					r.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", first*protocol.MinBlockSize, last*protocol.MinBlockSize-1))
					w := httptest.NewRecorder()
					p := &filePuller{ctx: ctx, entry: &file, source: source}
					wg.Go(func() { p.serveHTTP(w, r, true, nil) })
					synctest.Wait()
				}
				start("clip.mov", 0, 16, 1)
				if sameFile {
					// Each range has a different peer. A per-peer limit alone would allow eight.
					start("clip.mov", 8, 24, 2)
				} else {
					start("second.mov", 16, 24, 1)
				}
				s := &entry.Folder.client.streaming.scheduler
				if active.Load() != 4 || len(s.queued) != 4 {
					t.Fatalf("active=%d queued=%d", active.Load(), len(s.queued))
				}
				if sameFile && len(s.files[streamKey{"test", "clip.mov"}].requests) != 2 {
					t.Fatal("missing HTTP request")
				}
				cancel()
				wg.Wait()
				if active.Load() != 0 || len(s.queued) != 0 {
					t.Fatal("cancellation leaked downloads or permits")
				}
			})
		})
	}
}

func TestStreamHedgesOnlyHeadAndKeepsReadingAhead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entry := streamTestEntry(t, 30)
		var canceled, hedged atomic.Bool
		var calls atomic.Int32
		source := scheduledPeers{fetch: func(ctx context.Context, id protocol.DeviceID, index int) error {
			calls.Add(1)
			if index == 0 && !hedged.Swap(true) {
				<-ctx.Done()
				canceled.Store(true)
				return ctx.Err()
			}
			return nil
		}}

		mp := testStream(t, entry, source)
		started := time.Now()
		done := make(chan int, 1)
		go func() {
			n := 0
			for _, err := range mp.blocks(0, 30) {
				if err != nil {
					t.Errorf("stream failed: %v", err)
					break
				}
				n++
			}
			done <- n
		}()
		synctest.Wait()
		if calls.Load() != 24 {
			t.Fatalf("calls=%d", calls.Load())
		}
		n := <-done
		if n != 30 || calls.Load() != 31 || !canceled.Load() || time.Since(started) != 250*time.Millisecond {
			t.Fatalf("blocks=%d calls=%d canceled=%v elapsed=%s", n, calls.Load(), canceled.Load(), time.Since(started))
		}
		if mp.stream.file.active != 0 || mp.stream.file.hedges != 0 {
			t.Fatal("hedge leaked a permit")
		}
	})
}

func TestStreamDemandPromotesPrefetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entry := streamTestEntry(t, 2)
		var calls atomic.Int32
		source := scheduledPeers{fetch: func(ctx context.Context, id protocol.DeviceID, _ int) error {
			calls.Add(1)
			if id == twoPeers[0].ID {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}}

		probe := testStream(t, entry, source)
		probe.prefetch(1)
		probe.stream.close()
		time.Sleep(time.Second)
		if calls.Load() != 1 {
			t.Fatal("speculative transfer was hedged without a reader")
		}
		reader := testStream(t, entry, source)
		start := time.Now()
		for buf, err := range reader.blocks(1, 2) {
			if err != nil || len(buf) != protocol.MinBlockSize {
				t.Fatalf("read failed: %v", err)
			}
		}
		synctest.Wait()
		if time.Since(start) > 200*time.Millisecond || calls.Load() != 2 || reader.stream.file.active != 0 {
			t.Fatalf("elapsed=%s calls=%d active=%d", time.Since(start), calls.Load(), reader.stream.file.active)
		}
	})
}

func TestPrefetchLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entry := streamTestEntry(t, 2)
		client, stop := context.WithCancel(t.Context())
		defer stop()
		entry.Folder.client.ctx = client
		request, cancel := context.WithCancel(client)
		defer cancel()
		var active atomic.Bool
		source := scheduledPeers{fetch: func(ctx context.Context, _ protocol.DeviceID, index int) error {
			if index == 0 {
				return nil
			}
			active.Store(true)
			defer active.Store(false)
			<-ctx.Done()
			return ctx.Err()
		}}
		r := httptest.NewRequestWithContext(request, http.MethodGet, "/file", nil)
		r.Header.Set("Range", "bytes=0-1")
		p := &filePuller{ctx: request, entry: entry, source: source}
		p.serveHTTP(httptest.NewRecorder(), r, true, nil)
		cancel()
		synctest.Wait()
		if !active.Load() {
			t.Fatal("ending the probe canceled its prefetch")
		}
		stop()
		synctest.Wait()
		if active.Load() {
			t.Fatal("prefetch outlived its client")
		}
	})
}

func TestStreamFailoverAndArchiveCacheHit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entry := streamTestEntry(t, 1)
		start := time.Now()
		var calls int
		p := testStream(t, entry, scheduledPeers{fetch: func(ctx context.Context, id protocol.DeviceID, _ int) error {
			calls++
			if id == twoPeers[0].ID {
				return protocol.ErrNoSuchFile
			}
			return nil
		}})
		if _, err := p.block(t.Context(), 0, false); err != nil || calls != 2 || time.Since(start) != 0 {
			t.Fatalf("expected immediate failover, calls=%d err=%v elapsed=%s", calls, err, time.Since(start))
		}
		// No network source: the archive must reuse the successful download.
		reader := &filePuller{ctx: t.Context(), entry: entry}
		if _, err := reader.ReadAt(make([]byte, 1), 0); err != nil {
			t.Fatal(err)
		}
	})
}

func TestStreamDeadlineRetriesSinglePeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entry := streamTestEntry(t, 1)
		var calls int
		source := scheduledPeers{peers: []model.Availability{{ID: protocol.DeviceID{1}}}, fetch: func(ctx context.Context, _ protocol.DeviceID, index int) error {
			calls++
			deadline, _ := ctx.Deadline()
			if left := time.Until(deadline); left != time.Duration(calls)*4*time.Second {
				t.Errorf("deadline in %s", left)
			}
			if calls == 1 {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}}

		mp := testStream(t, entry, source)
		start := time.Now()
		if _, err := mp.block(t.Context(), 0, false); err != nil || time.Since(start) != 4700*time.Millisecond || calls != 2 {
			t.Fatalf("error=%v duration=%s calls=%d", err, time.Since(start), calls)
		}
	})
}

func TestStreamPlaybackFeedback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entry := streamTestEntry(t, 100)

		open := func() *streamRequest { return entry.Folder.client.streaming.scheduler.open(entry) }
		near, far := open(), open()
		defer near.close()
		defer far.close()
		near.head.Store(20)
		far.head.Store(80)
		next := &streamSlot{request: near, index: 21}
		probe := &streamSlot{request: far, index: 80}
		entry.UpdatePlayback(2000, 400, 10000)
		if next.priority() >= probe.priority() || far.file.playback.hedgeDelay(80) != 750*time.Millisecond {
			t.Fatal("distant probe took priority over the shared playback region")
		}
		for buffered, delay := range map[int64]time.Duration{499: 150, 500: 300, 1500: 300, 1501: 750} {
			entry.UpdatePlayback(2000, buffered, 10000)
			if got := near.file.playback.hedgeDelay(20); got != delay*time.Millisecond {
				t.Fatalf("buffer=%dms delay=%s", buffered, got)
			}
		}
		entry.UpdatePlayback(8000, 100, 10000)
		if near.file.playback.near(20) || !near.file.playback.near(80) {
			t.Fatal("seek did not move the playback region")
		}
		time.Sleep(time.Second)
		if near.file.playback.near(80) {
			t.Fatal("stale playback feedback is still active")
		}

		// Lower the buffer while a head block is already in flight.
		source := scheduledPeers{fetch: func(ctx context.Context, id protocol.DeviceID, _ int) error {
			if id == twoPeers[0].ID {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}}
		mp := &filePuller{ctx: t.Context(), entry: entry, source: source, stream: near}
		entry.UpdatePlayback(2000, 2000, 10000)
		start := time.Now()
		time.AfterFunc(100*time.Millisecond, func() { entry.UpdatePlayback(2000, 300, 10000) })
		if _, err := mp.block(t.Context(), 20, false); err != nil || time.Since(start) != 150*time.Millisecond {
			t.Fatalf("low-buffer hedge took %v, err=%v", time.Since(start), err)
		}
	})
}

func TestStreamStartupTarget(t *testing.T) {
	// A 43.44 Mbit/s clip, including half a second of headroom.
	if ms := startupBufferMs(21318, 136579712, 16290000, 3*time.Second); ms < 3700 || ms > 3800 {
		t.Fatalf("unexpected target %dms", ms)
	}
	for _, tc := range []struct{ duration, delivered, want int64 }{
		{10000, 0, 5000}, {10000, 5000, 1500}, {900, 0, 900},
	} {
		if got := startupBufferMs(tc.duration, 10000, tc.delivered, 3*time.Second); got != tc.want {
			t.Errorf("target %dms, want %dms", got, tc.want)
		}
	}
}

func TestStreamAdaptiveWindow(t *testing.T) {
	w := newWindow(12)
	now := time.Now()
	sample := func(count int, latency time.Duration, want int) {
		t.Helper()
		w.begin(now, w.limit)
		now = now.Add(time.Second)
		for i := 0; i < count; i++ {
			w.finish(now.Add(time.Duration(i-count+1)*time.Millisecond), latency, protocol.MinBlockSize, false, w.limit-1)
		}
		if w.limit != want {
			t.Fatalf("limit=%d want %d", w.limit, want)
		}
	}
	sample(10, 100*time.Millisecond, 6)
	sample(16, 120*time.Millisecond, 8)
	sample(16, 130*time.Millisecond, 8)
	sample(8, 270*time.Millisecond, 4)
}

type streamStats map[string]model.ConnectionStats

func (s streamStats) ConnectionStatsPerDevice() map[string]model.ConnectionStats { return s }

type connectedStreamPeers struct {
	scheduledPeers
	streamStats
}

func TestStreamWaitsForStartingSecondary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entry := streamTestEntry(t, 1)
		id := protocol.DeviceID{1}
		stats := model.ConnectionStats{Connected: true}
		stats.Primary.StartedAt = time.Now()
		stats.Secondary = []model.ConnectionInfo{{Type: "quic-client"}}
		start := time.Now()
		var calls atomic.Int32
		source := connectedStreamPeers{
			streamStats: streamStats{id.String(): stats},
			scheduledPeers: scheduledPeers{
				peers: []model.Availability{{ID: id}},
				fetch: func(ctx context.Context, _ protocol.DeviceID, _ int) error {
					calls.Add(1)
					deadline, _ := ctx.Deadline()
					if time.Since(start) != 500*time.Millisecond || time.Until(deadline) != 4*time.Second {
						t.Errorf("called at %s with timeout %s", time.Since(start), time.Until(deadline))
					}
					time.Sleep(1100 * time.Millisecond)
					return nil
				},
			},
		}

		mp := testStream(t, entry, source)
		done := make(chan error, 1)
		go func() {
			_, err := mp.block(t.Context(), 0, false)
			done <- err
		}()
		time.Sleep(400 * time.Millisecond)
		synctest.Wait()
		s := mp.stream.scheduler
		s.mu.Lock()
		if calls.Load() != 0 || mp.stream.file.active != 0 {
			t.Error("starting connection consumed transfer slots")
		}
		s.mu.Unlock()
		s.refreshMu.Lock()
		stats.Secondary[0].StartedAt = time.Now()
		s.refreshMu.Unlock()
		if err := <-done; err != nil || calls.Load() != 1 {
			t.Fatalf("calls=%d err=%v", calls.Load(), err)
		}
	})
}

func TestStreamConnectionChangeAndFileErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s streamScheduler
		entry := streamTestEntry(t, 1)
		r := s.open(entry)
		defer r.close()
		entry.info.Name = "other"
		other := s.open(entry)
		defer other.close()
		a, b := protocol.DeviceID{1}, protocol.DeviceID{2}
		peers := []model.Availability{{ID: a}, {ID: b}}
		p := s.peerLocked(a)
		stats := model.ConnectionStats{Connected: true}
		stats.Primary.StartedAt = time.Now()
		stats.Primary.Type = "tcp-client"
		source := connectedStreamPeers{streamStats: streamStats{a.String(): stats, b.String(): stats}}
		s.refreshConnections(source)
		q := &streamSlot{request: r, candidates: peers}
		if !q.acquire(t.Context()) || q.peer.ID != a {
			t.Fatal("expected first peer")
		}
		q.finish(0, protocol.ErrNoSuchFile)
		if chosen, _ := s.choose(q, time.Now()); chosen.ID != b {
			t.Fatal("did not deprioritize missing file")
		}
		q.request = other
		if chosen, _ := s.choose(q, time.Now()); chosen.ID != a {
			t.Fatal("file error penalized unrelated request")
		}
		p.window.limit = 10
		r.file.window.limit = 10
		r.file.peers[b] = true
		failure := &streamSlot{request: r, candidates: peers[:1]}
		if !failure.acquire(t.Context()) {
			t.Fatal("failed to acquire transfer")
		}
		failure.finish(0, protocol.ErrClosed)
		if r.limit() != 10 || p.window.limit != 5 {
			t.Fatal("single peer failure reduced shared video limit")
		}
		stats.Secondary = []model.ConnectionInfo{{Type: "quic-client"}}
		source.streamStats[a.String()] = stats
		time.Sleep(time.Second)
		s.refreshConnections(source)
		if !p.connection.pending || p.connection.count != 2 || p.window.limit != 4 || r.limit() != 10 {
			t.Fatalf("expected a peer-only reset: %+v, file limit %d", p, r.limit())
		}
		if chosen, _ := s.choose(q, time.Now()); chosen.ID != b {
			t.Fatal("selected a transport still starting")
		}
		stats.Secondary[0].StartedAt = time.Now()
		time.Sleep(time.Second)
		s.refreshConnections(source)
		if p.connection.pending || p.connection.started != stats.Secondary[0].StartedAt || len(r.file.missing) != 0 {
			t.Fatalf("unexpected peer after reconnect: %+v", p)
		}
	})
}
