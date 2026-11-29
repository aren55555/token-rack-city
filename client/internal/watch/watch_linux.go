// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package watch

import (
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// inotify watches directories; a directory's watch also reports writes to
// the files in it. New subdirectories are added as they appear.
type inotify struct {
	f     *os.File
	fd    int // f's descriptor; calling f.Fd() would make it blocking
	roots []string
	ch    notifier

	mu   sync.Mutex
	wds  map[int32]string // watch descriptor → directory
	full bool             // hit fs.inotify.max_user_watches
	done chan struct{}
}

const inotifyMask = syscall.IN_MODIFY | syscall.IN_CLOSE_WRITE | syscall.IN_CREATE |
	syscall.IN_DELETE | syscall.IN_MOVED_FROM | syscall.IN_MOVED_TO |
	syscall.IN_DELETE_SELF | syscall.IN_MOVE_SELF | syscall.IN_ONLYDIR

func newWatcher(roots []string) (Watcher, error) {
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return nil, os.NewSyscallError("inotify_init1", err)
	}
	// A non-blocking descriptor in an os.File uses Go's poller, so Close
	// interrupts a pending Read.
	w := &inotify{
		f:     os.NewFile(uintptr(fd), "inotify"),
		fd:    fd,
		roots: roots,
		ch:    newNotifier(),
		wds:   map[int32]string{},
		done:  make(chan struct{}),
	}
	w.Refresh()
	go w.loop()
	return w, nil
}

func (w *inotify) Changes() <-chan struct{} { return w.ch }
func (w *inotify) Kind() string             { return "inotify" }

func (w *inotify) Complete() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.full
}

// Refresh adds watches for directories that don't have one yet.
func (w *inotify) Refresh() {
	for _, r := range w.roots {
		w.addTree(r)
	}
}

func (w *inotify) addTree(root string) {
	filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		w.add(path)
		return nil
	})
}

func (w *inotify) add(dir string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// Adding an already-watched directory returns its existing descriptor.
	wd, err := syscall.InotifyAddWatch(w.fd, dir, inotifyMask)
	if errors.Is(err, syscall.ENOSPC) {
		w.full = true
		return
	}
	if err == nil {
		w.wds[int32(wd)] = dir
	}
}

func (w *inotify) loop() {
	defer close(w.done)
	buf := make([]byte, 16*1024)
	for {
		n, err := w.f.Read(buf)
		if err != nil {
			return // closed
		}
		var newDirs []string
		for off := 0; off+syscall.SizeofInotifyEvent <= n; {
			wd := int32(binary.NativeEndian.Uint32(buf[off:]))
			mask := binary.NativeEndian.Uint32(buf[off+4:])
			nameLen := int(binary.NativeEndian.Uint32(buf[off+12:]))
			name := buf[off+syscall.SizeofInotifyEvent : off+syscall.SizeofInotifyEvent+nameLen]
			off += syscall.SizeofInotifyEvent + nameLen

			switch {
			case mask&syscall.IN_IGNORED != 0:
				w.mu.Lock()
				delete(w.wds, wd)
				w.mu.Unlock()
			case mask&syscall.IN_ISDIR != 0 && mask&(syscall.IN_CREATE|syscall.IN_MOVED_TO) != 0:
				w.mu.Lock()
				parent := w.wds[wd]
				w.mu.Unlock()
				if parent != "" {
					if i := indexZero(name); i >= 0 {
						name = name[:i]
					}
					newDirs = append(newDirs, filepath.Join(parent, string(name)))
				}
			}
		}
		// Watch new directories, and anything already written inside them.
		for _, d := range newDirs {
			w.addTree(d)
		}
		w.ch.notify()
	}
}

func indexZero(b []byte) int {
	for i, c := range b {
		if c == 0 {
			return i
		}
	}
	return -1
}

func (w *inotify) Close() error {
	err := w.f.Close()
	<-w.done
	return err
}
