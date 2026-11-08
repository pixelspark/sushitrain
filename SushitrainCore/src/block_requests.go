package sushitrain

import (
	"context"
	"sync"
)

// Shared across pullers, just like the block cache, so overlapping HTTP requests
// and archive reads can reuse the same download.
var outstandingBlocks blockRequests

type blockRequest struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int // Protected by blockRequests.mutex.
	data    []byte
	err     error
}

type blockRequests struct {
	mutex   sync.Mutex
	pending map[string]*blockRequest
}

// download shares an outstanding request by block hash. Each caller retains its
// own deadline; the underlying download is canceled when the last caller leaves.
func (requests *blockRequests) download(ctx context.Context, hash string, fetch func(context.Context) ([]byte, error)) ([]byte, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		requests.mutex.Lock()
		request := requests.pending[hash]
		if request != nil && request.waiters == 0 {
			// The previous download is shutting down. Keep it registered until
			// it exits so a replacement cannot overlap it.
			requests.mutex.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-request.done:
				continue
			}
		}
		if request == nil {
			if requests.pending == nil {
				requests.pending = make(map[string]*blockRequest)
			}
			downloadCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
			request = &blockRequest{done: make(chan struct{}), cancel: cancel}
			requests.pending[hash] = request
			go func() {
				defer cancel()
				data, err := fetch(downloadCtx)
				requests.mutex.Lock()
				request.data, request.err = data, err
				delete(requests.pending, hash)
				close(request.done)
				requests.mutex.Unlock()
			}()
		}
		request.waiters++
		requests.mutex.Unlock()

		defer func() {
			requests.mutex.Lock()
			request.waiters--
			last := request.waiters == 0
			if last {
				request.cancel()
			}
			requests.mutex.Unlock()
			if last {
				// Preserve pipeline shutdown: do not leave an unobserved download running.
				<-request.done
			}
		}()

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-request.done:
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return request.data, request.err
		}
	}
}
