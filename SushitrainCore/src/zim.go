// Copyright (C) 2026 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
package sushitrain

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/stazelabs/gozim/zim"
)

// NewZIMServer serves a ZIM entry using the folder server's HTTPS and authentication.
func NewZIMServer(client *Client, folderID, path string) *FolderServer {
	srv := NewFolderServer(client, folderID, path)
	if srv != nil {
		srv.zim = true
	}
	return srv
}

// ZIMThumbnail reads the embedded illustration without downloading the archive.
// A nil result means the archive does not contain a supported illustration.
func (e *Entry) ZIMThumbnail() ([]byte, error) {
	puller := newMiniPuller(e.Folder.client.Measurements, e.Folder.client.app.Internals)
	a, err := zim.NewReader(&zimEntryReader{e, puller, e.Folder.client.ctx}, e.Size())
	if err != nil {
		return nil, err
	}
	defer a.Close()
	return zimThumbnail(a)
}

func zimThumbnail(a *zim.Archive) ([]byte, error) {
	for _, size := range []int{256, 128, 96, 64, 48, 32} {
		data, err := a.Illustration(size)
		if !errors.Is(err, zim.ErrNotFound) {
			return data, err
		}
	}
	// Older archives store their favicon in a well-known namespace instead.
	for _, path := range []string{"W/favicon", "-/favicon", "I/favicon", "C/favicon.ico"} {
		entry, err := a.EntryByPath(path)
		if errors.Is(err, zim.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return entry.ReadContent()
	}
	return nil, nil
}

func (srv *FolderServer) zimHandler(ctx context.Context) http.Handler {
	return newZIMHandler(func() (*zim.Archive, error) {
		folder := srv.client.FolderWithID(srv.folderID)
		if folder == nil {
			return nil, zim.ErrNotFound
		}
		entry, err := folder.GetFileInformation(srv.subdirectory)
		if err != nil {
			return nil, err
		}
		if entry == nil || entry.IsDeleted() || entry.IsDirectory() || entry.IsSymlink() {
			return nil, zim.ErrNotFound
		}
		puller := newMiniPuller(srv.client.Measurements, srv.client.app.Internals)
		return zim.NewReader(&zimEntryReader{entry, puller, ctx}, entry.Size())
	}, slog.Default().With("folderID", srv.folderID, "archive", srv.subdirectory))
}

// Each read gets its own seek position; the existing puller shares cached blocks.
type zimEntryReader struct {
	entry  *Entry
	puller *miniPuller
	ctx    context.Context
}

func (r *zimEntryReader) ReadAt(p []byte, off int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if off < 0 {
		return 0, errors.New("negative ZIM offset")
	}
	reader := newEntryReadSeeker(r.entry.info, r.puller, r.entry, r.ctx, nil)
	reader.offset = off
	return io.ReadFull(reader, p)
}

func newZIMHandler(open func() (*zim.Archive, error), logger *slog.Logger) http.Handler {
	var mutex sync.Mutex
	var archive *zim.Archive
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logger := logger.With("method", r.Method, "path", r.URL.Path)
		// Retry failed opens (for example after a peer reconnects).
		mutex.Lock()
		var err error
		if archive == nil {
			archive, err = open()
		}
		a := archive
		mutex.Unlock()
		if err != nil {
			zimHTTPError(w, logger, "open archive", err)
			return
		}

		path := strings.TrimPrefix(r.URL.Path, "/")
		var entry zim.Entry
		if path == "" {
			entry, err = a.MainEntry()
		} else {
			entry, err = a.EntryByPath(path)
			// Modern archives also use URLs without the content namespace.
			if errors.Is(err, zim.ErrNotFound) {
				entry, err = a.EntryByPath("C/" + path)
			}
		}
		if err == nil {
			entry, err = entry.Resolve()
		}
		if err != nil {
			zimHTTPError(w, logger, "resolve entry", err)
			return
		}
		// Use the canonical URL so relative resources resolve against the target.
		if path != entry.FullPath() {
			target := url.URL{Path: "/" + entry.FullPath(), RawQuery: r.URL.RawQuery}
			http.Redirect(w, r, target.String(), http.StatusFound)
			return
		}
		content, err := entry.ContentReader()
		if err != nil {
			zimHTTPError(w, logger, "open content", err)
			return
		}
		reader, ok := content.(io.ReadSeeker)
		if !ok {
			zimHTTPError(w, logger, "seek content", errors.New("ZIM content reader does not support seeking"))
			return
		}
		w.Header().Set("Content-Type", entry.MIMEType())
		http.ServeContent(w, r, entry.Path(), time.Time{}, &zimLoggingReader{ReadSeeker: reader, logger: logger})
	})
}

func zimHTTPError(w http.ResponseWriter, logger *slog.Logger, operation string, err error) {
	status := http.StatusInternalServerError
	if errors.Is(err, zim.ErrNotFound) {
		status = http.StatusNotFound
	} else {
		logger.Error("ZIM request failed", "operation", operation, "status", status, "cause", err)
	}
	http.Error(w, err.Error(), status)
}

// ServeContent can encounter errors after opening the content, including while
// seeking to determine its size or streaming a decompressed cluster.
type zimLoggingReader struct {
	io.ReadSeeker
	logger *slog.Logger
}

func (r *zimLoggingReader) Read(p []byte) (int, error) {
	n, err := r.ReadSeeker.Read(p)
	if err != nil && err != io.EOF {
		r.logger.Error("ZIM request failed", "operation", "read content", "cause", err)
	}
	return n, err
}

func (r *zimLoggingReader) Seek(offset int64, whence int) (int64, error) {
	pos, err := r.ReadSeeker.Seek(offset, whence)
	if err != nil {
		r.logger.Error("ZIM request failed", "operation", "seek content", "offset", offset, "whence", whence, "cause", err)
	}
	return pos, err
}
