// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package watch

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"
)

const (
	// maxWatched caps open descriptors. Each watched directory or file
	// needs one.
	maxWatched = 2048
	// activeFor is how recently a file must have changed to be watched.
	// Tools append to the sessions they're running; a new session is a new
	// file, which its directory's watch reports.
	activeFor = 24 * time.Hour
)

// kqueue watches every directory (for new and removed files) and each
// recently changed file (for appends), with a descriptor per item.
type kqueue struct {
	kq    int
	roots []string
	ch    notifier
	done  chan struct{}

	mu       sync.Mutex
	fds      map[string]int // path → descriptor
	paths    map[int]string
	dirs     map[int]bool
	complete bool
}

const vnodeFlags = syscall.NOTE_WRITE | syscall.NOTE_EXTEND | syscall.NOTE_DELETE | syscall.NOTE_RENAME

func newWatcher(roots []string) (Watcher, error) {
	kq, err := syscall.Kqueue()
	if err != nil {
		return nil, os.NewSyscallError("kqueue", err)
	}
	syscall.CloseOnExec(kq)
	// A user event, triggered by Close, wakes the event loop to exit.
	wake := syscall.Kevent_t{Filter: syscall.EVFILT_USER, Flags: syscall.EV_ADD | syscall.EV_CLEAR}
	if _, err := syscall.Kevent(kq, []syscall.Kevent_t{wake}, nil, nil); err != nil {
		syscall.Close(kq)
		return nil, os.NewSyscallError("kevent", err)
	}
	w := &kqueue{
		kq:    kq,
		roots: roots,
		ch:    newNotifier(),
		done:  make(chan struct{}),
		fds:   map[string]int{},
		paths: map[int]string{},
		dirs:  map[int]bool{},
	}
	w.Refresh()
	go w.loop()
	return w, nil
}

func (w *kqueue) Changes() <-chan struct{} { return w.ch }
func (w *kqueue) Kind() string             { return "kqueue" }

func (w *kqueue) Complete() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.complete
}

type item struct {
	path string
	dir  bool
	mod  time.Time
}

// Refresh watches every directory and recently changed file, and stops
// watching files that have gone quiet.
func (w *kqueue) Refresh() {
	cutoff := time.Now().Add(-activeFor)
	var items []item
	for _, root := range w.roots {
		filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return nil
			}
			if d.IsDir() || fi.ModTime().After(cutoff) {
				items = append(items, item{path, d.IsDir(), fi.ModTime()})
			}
			return nil
		})
	}
	// Directories first, then the newest files.
	slices.SortFunc(items, func(a, b item) int {
		if a.dir != b.dir {
			if a.dir {
				return -1
			}
			return 1
		}
		return b.mod.Compare(a.mod)
	})
	complete := len(items) <= maxWatched
	items = items[:min(len(items), maxWatched)]
	want := make(map[string]bool, len(items))
	for _, it := range items {
		want[it.path] = true
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	for path, fd := range w.fds {
		if !want[path] {
			w.forget(fd)
		}
	}
	for _, it := range items {
		if _, ok := w.fds[it.path]; !ok {
			w.watch(it.path, it.dir)
		}
	}
	w.complete = complete
}

// watch adds one item. The caller holds mu.
func (w *kqueue) watch(path string, dir bool) {
	fd, err := syscall.Open(path, syscall.O_EVTONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return
	}
	ev := syscall.Kevent_t{
		Ident:  uint64(fd),
		Filter: syscall.EVFILT_VNODE,
		Flags:  syscall.EV_ADD | syscall.EV_CLEAR,
		Fflags: vnodeFlags,
	}
	if _, err := syscall.Kevent(w.kq, []syscall.Kevent_t{ev}, nil, nil); err != nil {
		syscall.Close(fd)
		return
	}
	w.fds[path], w.paths[fd], w.dirs[fd] = fd, path, dir
}

// forget removes one item; closing its descriptor removes its event. The
// caller holds mu.
func (w *kqueue) forget(fd int) {
	delete(w.fds, w.paths[fd])
	delete(w.paths, fd)
	delete(w.dirs, fd)
	syscall.Close(fd)
}

func (w *kqueue) loop() {
	defer close(w.done)
	events := make([]syscall.Kevent_t, 64)
	for {
		n, err := syscall.Kevent(w.kq, nil, events, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return
		}
		dirChanged := false
		w.mu.Lock()
		for _, ev := range events[:n] {
			if ev.Filter == syscall.EVFILT_USER {
				w.mu.Unlock()
				return
			}
			fd := int(ev.Ident)
			if _, ok := w.paths[fd]; !ok {
				continue // forgotten since the event was queued
			}
			dirChanged = dirChanged || w.dirs[fd]
			if ev.Fflags&(syscall.NOTE_DELETE|syscall.NOTE_RENAME) != 0 {
				w.forget(fd)
				dirChanged = true
			}
		}
		w.mu.Unlock()
		if dirChanged {
			// Watch new files and directories before more is written.
			w.Refresh()
		}
		w.ch.notify()
	}
}

func (w *kqueue) Close() error {
	trigger := syscall.Kevent_t{Filter: syscall.EVFILT_USER, Fflags: syscall.NOTE_TRIGGER}
	if _, err := syscall.Kevent(w.kq, []syscall.Kevent_t{trigger}, nil, nil); err != nil {
		return os.NewSyscallError("kevent", err)
	}
	<-w.done
	w.mu.Lock()
	defer w.mu.Unlock()
	for fd := range w.paths {
		w.forget(fd)
	}
	return syscall.Close(w.kq)
}
