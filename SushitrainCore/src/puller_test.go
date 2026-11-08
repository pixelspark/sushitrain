package sushitrain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/syncthing/syncthing/lib/protocol"
)

func TestOrderedBlockDownloadsPipeline(t *testing.T) {
	for _, concurrency := range []int{1, 2, 3} {
		t.Run(fmt.Sprint(concurrency), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			const count = 7
			started := make(chan int, count)
			completed := make(chan int, count)
			release := make([]chan struct{}, count)
			for i := range release {
				release[i] = make(chan struct{})
			}
			var active, peak atomic.Int32
			fetch := func(ctx context.Context, index int) ([]byte, error) {
				n := active.Add(1)
				defer active.Add(-1)
				for old := peak.Load(); n > old; old = peak.Load() {
					if peak.CompareAndSwap(old, n) {
						break
					}
				}
				started <- index
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-release[index]:
					completed <- index
					return []byte{byte(index)}, nil
				}
			}
			type outcome struct {
				indices []int
				err     error
			}
			done := make(chan outcome, 1)
			go func() {
				var out outcome
				for data, err := range orderedBlockDownloads(ctx, 0, count, concurrency, fetch) {
					if err != nil {
						out.err = err
						break
					}
					out.indices = append(out.indices, int(data[0]))
				}
				done <- out
			}()
			// Every slot must start before any download is allowed to finish.
			for range concurrency {
				select {
				case index := <-started:
					if index >= concurrency {
						t.Fatalf("started block %d outside initial window", index)
					}
				case <-ctx.Done():
					t.Fatal("downloads did not start concurrently")
				}
			}
			// Finish the initial window in reverse order to exercise ordered delivery.
			for i := concurrency - 1; i >= 0; i-- {
				close(release[i])
				select {
				case <-completed:
				case <-ctx.Done():
					t.Fatal("download did not finish")
				}
			}
			for i := concurrency; i < count; i++ {
				close(release[i])
			}
			select {
			case out := <-done:
				if out.err != nil || !reflect.DeepEqual(out.indices, []int{0, 1, 2, 3, 4, 5, 6}) {
					t.Fatalf("unexpected output: %+v", out)
				}
			case <-ctx.Done():
				t.Fatal("pipeline did not finish")
			}
			if peak.Load() != int32(concurrency) || active.Load() != 0 {
				t.Fatalf("peak=%d active=%d", peak.Load(), active.Load())
			}
		})
	}
}

func TestOrderedBlockDownloadsStopsWorkers(t *testing.T) {
	for _, mode := range []string{"consumer stops", "download fails", "context canceled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			secondStarted := make(chan struct{})
			secondStopped := make(chan struct{})
			failure := errors.New("download failed")
			fetch := func(ctx context.Context, index int) ([]byte, error) {
				if index == 0 {
					select {
					case <-secondStarted:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					if mode == "download fails" {
						return nil, failure
					}
					if mode == "context canceled" {
						cancel()
						return nil, ctx.Err()
					}
					return []byte{0}, nil
				}
				if index == 1 {
					close(secondStarted)
					defer close(secondStopped)
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}
			var gotErr error
			for _, err := range orderedBlockDownloads(ctx, 0, 4, 2, fetch) {
				gotErr = err
				break
			}
			if mode == "download fails" && !errors.Is(gotErr, failure) {
				t.Fatalf("got %v, want download failure", gotErr)
			}
			if mode == "context canceled" && !errors.Is(gotErr, context.Canceled) {
				t.Fatalf("got %v, want cancellation", gotErr)
			}
			if mode == "consumer stops" && gotErr != nil {
				t.Fatal(gotErr)
			}
			select {
			case <-secondStopped:
			default:
				t.Fatal("returned before outstanding download stopped")
			}
		})
	}
}

func TestDownloadRangeDoesNotFetchBeyondRange(t *testing.T) {
	data := make([]byte, 128*1024)
	data[1] = 42
	hash := sha256.Sum256(data)
	key := base64.StdEncoding.EncodeToString(hash[:])
	blockCache.Add(key, data)
	defer blockCache.Remove(key)
	file := protocol.FileInfo{
		Size: int64(2 * len(data)),
		Blocks: []protocol.BlockInfo{
			{Offset: 0, Size: len(data), Hash: hash[:]},
			{Offset: int64(len(data)), Size: len(data), Hash: []byte("uncached")},
		},
	}
	// No internals: fetching the uncached next block would fail.
	mp := &miniPuller{}
	dest := make([]byte, 1)
	n, err := mp.downloadRange(context.Background(), nil, "folder", file, dest, 1)
	if err != nil || n != 1 || dest[0] != 42 {
		t.Fatalf("got %v, %d, %v", dest, n, err)
	}
}

func TestDownloadRangeAcrossBlocks(t *testing.T) {
	const blockSize = 128 * 1024
	content := append(bytes.Repeat([]byte{1}, blockSize), bytes.Repeat([]byte{2}, blockSize)...)
	content = append(content, bytes.Repeat([]byte{3}, 17)...)
	file := protocol.FileInfo{Size: int64(len(content))}
	for offset := 0; offset < len(content); offset += blockSize {
		data := content[offset:min(offset+blockSize, len(content))]
		hash := sha256.Sum256(data)
		key := base64.StdEncoding.EncodeToString(hash[:])
		blockCache.Add(key, data)
		defer blockCache.Remove(key)
		file.Blocks = append(file.Blocks, protocol.BlockInfo{Offset: int64(offset), Size: len(data), Hash: hash[:]})
	}
	mp := &miniPuller{maxConcurrentDownloads: 3}
	for _, tc := range []struct{ offset, size int }{
		{blockSize - 5, 10},
		{1, blockSize},
		{blockSize, blockSize},
		{2*blockSize - 5, 22},
		{0, len(content)},
	} {
		dest := make([]byte, tc.size)
		n, err := mp.downloadRange(context.Background(), nil, "folder", file, dest, int64(tc.offset))
		if err != nil || n != int64(tc.size) || !bytes.Equal(dest, content[tc.offset:tc.offset+tc.size]) {
			t.Fatalf("range %+v: n=%d err=%v", tc, n, err)
		}
	}
	var dest bytes.Buffer
	if err := mp.downloadInto(context.Background(), &dest, "folder", file); err != nil || !bytes.Equal(dest.Bytes(), content) {
		t.Fatalf("downloadInto: length=%d err=%v", dest.Len(), err)
	}
}
