// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package watch

import (
	"errors"
	"fmt"
	"sync"

	"golang.org/x/sys/windows"
)

// rdcw watches each root recursively with one ReadDirectoryChangesW handle.
type rdcw struct {
	ch   notifier
	stop windows.Handle // manual-reset event set by Close
	wg   sync.WaitGroup
}

const notifyFilter = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME |
	windows.FILE_NOTIFY_CHANGE_SIZE | windows.FILE_NOTIFY_CHANGE_LAST_WRITE

func newWatcher(roots []string) (Watcher, error) {
	stop, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, fmt.Errorf("CreateEvent: %w", err)
	}
	w := &rdcw{ch: newNotifier(), stop: stop}
	var handles []windows.Handle
	for _, root := range roots {
		p, err := windows.UTF16PtrFromString(root)
		if err != nil {
			continue
		}
		h, err := windows.CreateFile(p, windows.FILE_LIST_DIRECTORY,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
			windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED, 0)
		if err != nil {
			for _, h := range handles {
				windows.CloseHandle(h)
			}
			windows.CloseHandle(stop)
			return nil, fmt.Errorf("watching %s: %w", root, err)
		}
		handles = append(handles, h)
	}
	for _, h := range handles {
		w.wg.Add(1)
		go w.watchRoot(h)
	}
	return w, nil
}

func (w *rdcw) watchRoot(h windows.Handle) {
	defer w.wg.Done()
	defer windows.CloseHandle(h)
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return
	}
	defer windows.CloseHandle(ev)
	// The kernel writes into buf and ol until the read completes or is
	// cancelled; both stay referenced until then.
	buf := make([]byte, 64*1024)
	ol := new(windows.Overlapped)
	for {
		*ol = windows.Overlapped{HEvent: ev}
		if err := windows.ReadDirectoryChanges(h, &buf[0], uint32(len(buf)), true, notifyFilter, nil, ol, 0); err != nil {
			return
		}
		r, err := windows.WaitForMultipleObjects([]windows.Handle{ev, w.stop}, false, windows.INFINITE)
		var n uint32
		if err != nil || r != windows.WAIT_OBJECT_0 {
			windows.CancelIoEx(h, ol)
			windows.GetOverlappedResult(h, ol, &n, true) // wait for the cancellation
			return
		}
		if err := windows.GetOverlappedResult(h, ol, &n, false); err != nil &&
			!errors.Is(err, windows.ERROR_NOTIFY_ENUM_DIR) {
			return
		}
		// n == 0 or ERROR_NOTIFY_ENUM_DIR: too many changes to list, which
		// still means something changed.
		w.ch.notify()
	}
}

func (w *rdcw) Changes() <-chan struct{} { return w.ch }
func (w *rdcw) Refresh()                 {} // the watches are recursive
func (w *rdcw) Complete() bool           { return true }
func (w *rdcw) Kind() string             { return "ReadDirectoryChangesW" }

func (w *rdcw) Close() error {
	err := windows.SetEvent(w.stop)
	w.wg.Wait()
	windows.CloseHandle(w.stop)
	return err
}
