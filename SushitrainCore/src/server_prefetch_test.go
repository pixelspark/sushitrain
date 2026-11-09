package sushitrain

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/syncthing/syncthing/lib/protocol"
)

func TestHTTPRangePrefetch(t *testing.T) {
	const blockSize = 128 * 1024
	content := make([]byte, 3*blockSize+17)
	file := protocol.FileInfo{Size: int64(len(content)), Blocks: make([]protocol.BlockInfo, 4)}
	for _, tc := range []struct {
		name, method, rangeHeader, ifRange, ifNoneMatch string
		status                                          int
		blocks                                          []int
	}{
		{name: "inside block", rangeHeader: "bytes=1-10", status: 206, blocks: []int{1}},
		{name: "block boundary", rangeHeader: "bytes=0-131071", status: 206, blocks: []int{1}},
		{name: "cross boundary", rangeHeader: "bytes=131070-131072", status: 206, blocks: []int{2}},
		{name: "next is final short block", rangeHeader: "bytes=262144-393215", status: 206, blocks: []int{3}},
		{name: "inside final block", rangeHeader: "bytes=393216-393217", status: 206},
		{name: "ends at EOF", rangeHeader: "bytes=393216-393232", status: 206},
		{name: "end past EOF", rangeHeader: "bytes=0-999999", status: 206},
		{name: "open end", rangeHeader: "bytes=1-", status: 206},
		{name: "suffix", rangeHeader: "bytes=-10", status: 206},
		{name: "multipart", rangeHeader: "bytes=0-10,131072-131080", status: 206, blocks: []int{1, 2}},
		{name: "same following block", rangeHeader: "bytes=0-10,20-30", status: 206, blocks: []int{1}},
		{name: "partly unsatisfiable", rangeHeader: "bytes=0-10,999999-1000000", status: 206, blocks: []int{1}},
		{name: "unsatisfiable", rangeHeader: "bytes=999999-1000000", status: 416},
		{name: "malformed", rangeHeader: "bytes=1-invalid", status: 416},
		{name: "invalid multipart", rangeHeader: "bytes=0-10,20-invalid", status: 416},
		{name: "no range", status: 200},
		{name: "HEAD", method: "HEAD", rangeHeader: "bytes=0-10", status: 206},
		{name: "If-Range mismatch", rangeHeader: "bytes=0-10", ifRange: `"old"`, status: 200},
		{name: "not modified", rangeHeader: "bytes=0-10", ifNoneMatch: `"current"`, status: 304},
	} {
		t.Run(tc.name, func(t *testing.T) {
			method := tc.method
			if method == "" {
				method = http.MethodGet
			}
			r := httptest.NewRequest(method, "/file", nil)
			r.Header.Set("Range", tc.rangeHeader)
			r.Header.Set("If-Range", tc.ifRange)
			r.Header.Set("If-None-Match", tc.ifNoneMatch)
			recorder := httptest.NewRecorder()
			recorder.Header().Set("Content-Type", "application/octet-stream")
			recorder.Header().Set("ETag", `"current"`)
			var queued []int
			w := &rangePrefetchResponseWriter{
				ResponseWriter: recorder,
				request:        r, info: file,
				prefetch: func(index int) { queued = append(queued, index) },
			}
			http.ServeContent(w, r, "file", time.Time{}, bytes.NewReader(content))
			if recorder.Code != tc.status || !reflect.DeepEqual(queued, tc.blocks) {
				t.Fatalf("status=%d blocks=%v; want status=%d blocks=%v", recorder.Code, queued, tc.status, tc.blocks)
			}
		})
	}
}

func TestHTTPPrefetchSurvivesResponseAndSharesDownload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	requestCtx, cancelRequest := context.WithCancel(ctx)
	defer cancelRequest()
	hash := []byte(t.Name())
	key := base64.StdEncoding.EncodeToString(hash)
	blockCache.Remove(key)
	defer blockCache.Remove(key)
	file := protocol.FileInfo{Size: 128*1024 + 5, Blocks: []protocol.BlockInfo{{Size: 128 * 1024}, {Hash: hash, Size: 5}}}
	release := make(chan struct{})
	leader := make(chan error, 1)
	go func() {
		_, err := outstandingBlocks.download(ctx, key, func(ctx context.Context) ([]byte, error) {
			select {
			case <-release:
				data := []byte("block")
				blockCache.Add(key, data)
				return data, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		leader <- err
	}()
	waitForBlockWaiters(t, &outstandingBlocks, key, 1)
	r := httptest.NewRequest(http.MethodGet, "/file", nil).WithContext(requestCtx)
	r.Header.Set("Range", "bytes=0-10")
	mp := &miniPuller{}
	w := &rangePrefetchResponseWriter{
		ResponseWriter: httptest.NewRecorder(), request: r, info: file,
		prefetch: func(index int) { mp.prefetchBlock(ctx, "folder", index, file) },
	}
	w.WriteHeader(http.StatusPartialContent)
	cancelRequest()
	waitForBlockWaiters(t, &outstandingBlocks, key, 2)

	// A later HTTP request uses a separate puller and joins the same request.
	next := make(chan error, 1)
	go func() {
		data, err := (&miniPuller{}).downloadBlock(ctx, "folder", 1, file)
		if err == nil && string(data) != "block" {
			err = errors.New("unexpected data")
		}
		next <- err
	}()
	waitForBlockWaiters(t, &outstandingBlocks, key, 3)
	close(release)
	if err := <-leader; err != nil {
		t.Fatal(err)
	}
	if err := <-next; err != nil {
		t.Fatal(err)
	}
	// Subsequent reads must use the cache (these pullers have no network internals).
	if data, err := mp.downloadBlock(ctx, "folder", 1, file); err != nil || string(data) != "block" {
		t.Fatalf("cached block: %q, %v", data, err)
	}
}

func TestPrefetchStopsWithServerContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	serverCtx, stopServer := context.WithCancel(ctx)
	defer stopServer()
	hash := []byte(t.Name())
	key := base64.StdEncoding.EncodeToString(hash)
	file := protocol.FileInfo{Blocks: []protocol.BlockInfo{{Hash: hash, Size: 5}}}
	done := make(chan error, 1)
	go func() {
		_, err := outstandingBlocks.download(ctx, key, func(ctx context.Context) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		done <- err
	}()
	waitForBlockWaiters(t, &outstandingBlocks, key, 1)
	(&miniPuller{}).prefetchBlock(serverCtx, "folder", 0, file)
	waitForBlockWaiters(t, &outstandingBlocks, key, 2)
	stopServer()
	waitForBlockWaiters(t, &outstandingBlocks, key, 1)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want cancellation", err)
	}
}
