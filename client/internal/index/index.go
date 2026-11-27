// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package index scans each tool's log files incrementally and accumulates
// usage into a persistent State.
//
// Each file is read from where the previous scan stopped. A file is read from
// the start again if it shrank or if its first bytes changed (it was replaced);
// the Ledger makes re-reading harmless. Compressed files can't be resumed
// mid-stream, so they are re-read whole whenever they change.
package index

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"

	"github.com/aren55555/token-rack-city/client/internal/source"
)

// headSize is how many leading bytes identify a file across scans.
const headSize = 1024

// Stats describes one scan.
type Stats struct {
	Files     int   // log files found
	Read      int   // files with new data that were read
	Lines     int   // complete lines parsed
	Bytes     int64 // bytes read
	Deltas    int   // usage deltas added to the totals
	Restarted int   // files read again from the start
	Errors    []error
}

// Scan reads new data from every adapter's log files into st.
func Scan(ctx context.Context, st *State, adapters ...source.Adapter) Stats {
	var stats Stats
	present := map[string]bool{}
	for _, a := range adapters {
		for _, root := range a.Roots() {
			err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					if errors.Is(err, fs.ErrNotExist) {
						return nil
					}
					stats.Errors = append(stats.Errors, err)
					return nil
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if d.IsDir() || !a.Match(path) {
					return nil
				}
				stats.Files++
				present[path] = true
				if err := scanFile(st, a, path, &stats); err != nil {
					stats.Errors = append(stats.Errors, fmt.Errorf("%s: %w", path, err))
				}
				return nil
			})
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				stats.Errors = append(stats.Errors, err)
			}
		}
	}
	if ctx.Err() == nil {
		// Forget positions for deleted logs. Their usage stays in the totals.
		for path := range st.Files {
			if !present[path] {
				delete(st.Files, path)
			}
		}
	}
	return stats
}

func scanFile(st *State, a source.Adapter, path string, stats *Stats) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	fsState := st.Files[path]
	if fsState != nil && fsState.Size == info.Size() && fsState.ModTime.Equal(info.ModTime()) {
		return nil // unchanged
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	if strings.HasSuffix(path, ".zst") {
		fsState = &FileState{Tool: a.Tool(), Meta: map[string]string{}}
		if err := readCompressed(st, a, path, f, fsState, stats); err != nil {
			return err
		}
	} else {
		if fsState == nil || info.Size() < fsState.Offset || !sameHead(f, fsState) {
			if fsState != nil {
				stats.Restarted++
			}
			fsState = &FileState{Tool: a.Tool(), Meta: map[string]string{}}
		}
		if err := readPlain(st, a, path, f, fsState, stats); err != nil {
			return err
		}
		if fsState.HeadLen < headSize && fsState.Offset > fsState.HeadLen {
			if fsState.Head, fsState.HeadLen, err = hashHead(f, min(fsState.Offset, headSize)); err != nil {
				return err
			}
		}
	}
	stats.Read++
	// Record the size and mtime seen before reading: if the file grew while
	// it was being read, the next scan sees a difference and continues.
	fsState.Size, fsState.ModTime = info.Size(), info.ModTime()
	st.Files[path] = fsState
	return nil
}

func readPlain(st *State, a source.Adapter, path string, f *os.File, fsState *FileState, stats *Stats) error {
	if _, err := f.Seek(fsState.Offset, io.SeekStart); err != nil {
		return err
	}
	p := a.NewParser(path, st, fsState.Meta)
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			// An unterminated last line may still be being written; leave it
			// for the next scan.
			return nil
		}
		if err != nil {
			return err
		}
		fsState.Offset += int64(len(line))
		stats.Bytes += int64(len(line))
		parseLine(st, p, line, stats)
	}
}

func readCompressed(st *State, a source.Adapter, path string, f *os.File, fsState *FileState, stats *Stats) error {
	zr, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
	if err != nil {
		return err
	}
	defer zr.Close()
	p := a.NewParser(path, st, fsState.Meta)
	r := bufio.NewReaderSize(zr, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		stats.Bytes += int64(len(line))
		if len(line) > 0 {
			// A compressed file is complete, so a final line without a
			// newline is still a whole line.
			parseLine(st, p, line, stats)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func parseLine(st *State, p source.Parser, line []byte, stats *Stats) {
	line = bytes.TrimRight(line, "\r\n")
	if len(line) == 0 {
		return
	}
	stats.Lines++
	for _, d := range p.Line(line) {
		st.totals.Add(d)
		stats.Deltas++
	}
}

func sameHead(f *os.File, fsState *FileState) bool {
	if fsState.HeadLen == 0 {
		return true
	}
	h, n, err := hashHead(f, fsState.HeadLen)
	return err == nil && n == fsState.HeadLen && h == fsState.Head
}

func hashHead(f *os.File, n int64) (string, int64, error) {
	buf := make([]byte, n)
	read, err := f.ReadAt(buf, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", 0, err
	}
	sum := sha256.Sum256(buf[:read])
	return hex.EncodeToString(sum[:]), int64(read), nil
}
