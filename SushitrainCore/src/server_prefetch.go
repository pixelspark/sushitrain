package sushitrain

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/syncthing/syncthing/lib/protocol"
)

// Wait for ServeContent to accept the ranges before queuing speculative work.
// This excludes invalid ranges, conditional responses, and ignored Range headers.
type rangePrefetchResponseWriter struct {
	http.ResponseWriter
	request  *http.Request
	info     protocol.FileInfo
	prefetch func(int)
}

func (w *rangePrefetchResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *rangePrefetchResponseWriter) WriteHeader(status int) {
	w.ResponseWriter.WriteHeader(status)
	if status == http.StatusPartialContent && w.request.Method == http.MethodGet && w.request.Context().Err() == nil {
		for _, index := range blocksAfterHTTPRanges(w.request.Header.Get("Range"), w.info) {
			w.prefetch(index)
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
