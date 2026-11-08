package sushitrain

import (
	"context"
	"encoding/base64"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/syncthing/syncthing/lib/protocol"
)

func waitForBlockWaiters(t *testing.T, requests *blockRequests, hash string, count int) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		requests.mutex.Lock()
		request := requests.pending[hash]
		matches := request != nil && request.waiters == count
		requests.mutex.Unlock()
		if matches {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("did not reach %d waiters for %q", count, hash)
		case <-tick.C:
		}
	}
}

func TestBlockRequestsShareAcrossPullers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	hash := []byte(t.Name())
	key := base64.StdEncoding.EncodeToString(hash)
	blockCache.Remove(key)
	defer blockCache.Remove(key)
	file := protocol.FileInfo{Blocks: []protocol.BlockInfo{{Hash: hash, Size: 5}}}
	release := make(chan struct{})
	results := make(chan error, 3)
	go func() {
		_, err := outstandingBlocks.download(ctx, key, func(ctx context.Context) ([]byte, error) {
			select {
			case <-release:
				return []byte("block"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		results <- err
	}()
	waitForBlockWaiters(t, &outstandingBlocks, key, 1)
	for range 2 {
		go func() {
			// No internals: these must join the registered request, not fetch again.
			mp := &miniPuller{}
			data, err := mp.downloadBlock(ctx, "folder", 0, file)
			if err == nil && string(data) != "block" {
				err = errors.New("incorrect shared data")
			}
			results <- err
		}()
	}
	waitForBlockWaiters(t, &outstandingBlocks, key, 3)
	close(release)
	for range 3 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
}

func TestBlockRequestsIndependentCancellation(t *testing.T) {
	for _, cancelFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "initiator", false: "follower"}[cancelFirst], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			firstCtx, cancelFirstCtx := context.WithCancel(ctx)
			defer cancelFirstCtx()
			secondCtx, cancelSecondCtx := context.WithCancel(ctx)
			defer cancelSecondCtx()
			var requests blockRequests
			var calls atomic.Int32
			release := make(chan struct{})
			fetch := func(ctx context.Context) ([]byte, error) {
				calls.Add(1)
				select {
				case <-release:
					return []byte("block"), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			first, second := make(chan error, 1), make(chan error, 1)
			go func() { _, err := requests.download(firstCtx, "hash", fetch); first <- err }()
			waitForBlockWaiters(t, &requests, "hash", 1)
			go func() { _, err := requests.download(secondCtx, "hash", fetch); second <- err }()
			waitForBlockWaiters(t, &requests, "hash", 2)
			canceled, remaining := first, second
			if cancelFirst {
				cancelFirstCtx()
			} else {
				cancelSecondCtx()
				canceled, remaining = second, first
			}
			if err := <-canceled; !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled caller got %v", err)
			}
			close(release)
			if err := <-remaining; err != nil {
				t.Fatalf("remaining caller got %v", err)
			}
			if calls.Load() != 1 {
				t.Fatalf("fetched %d times", calls.Load())
			}
		})
	}
}

func TestBlockRequestsWaitForCanceledDownloadBeforeRetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	firstCtx, cancelFirst := context.WithCancel(ctx)
	defer cancelFirst()
	var requests blockRequests
	stopping, release := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	var active atomic.Int32
	go func() {
		_, err := requests.download(firstCtx, "hash", func(downloadCtx context.Context) ([]byte, error) {
			active.Add(1)
			defer active.Add(-1)
			<-downloadCtx.Done()
			close(stopping)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil, downloadCtx.Err()
		})
		first <- err
	}()
	waitForBlockWaiters(t, &requests, "hash", 1)
	cancelFirst()
	<-stopping
	waitForBlockWaiters(t, &requests, "hash", 0)
	second := make(chan error, 1)
	go func() {
		_, err := requests.download(ctx, "hash", func(context.Context) ([]byte, error) {
			if active.Load() != 0 {
				return nil, errors.New("overlapping downloads")
			}
			return []byte("block"), nil
		})
		second <- err
	}()
	close(release)
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("first download: %v", err)
	}
	if err := <-second; err != nil {
		t.Fatalf("replacement download: %v", err)
	}
	requests.mutex.Lock()
	defer requests.mutex.Unlock()
	if len(requests.pending) != 0 {
		t.Fatal("completed requests retained")
	}
}

func TestBlockRequestsFailureCanRetry(t *testing.T) {
	var requests blockRequests
	failure := errors.New("peer unavailable")
	_, err := requests.download(context.Background(), "hash", func(context.Context) ([]byte, error) {
		return nil, failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("got %v, want failure", err)
	}
	data, err := requests.download(context.Background(), "hash", func(context.Context) ([]byte, error) {
		return []byte("retry"), nil
	})
	if err != nil || string(data) != "retry" {
		t.Fatalf("retry: %q, %v", data, err)
	}
}
