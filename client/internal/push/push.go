// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package push sends collected usage to boards as signed hour records.
package push

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/aren55555/token-rack-city/client/internal/board"
	"github.com/aren55555/token-rack-city/client/internal/config"
	"github.com/aren55555/token-rack-city/client/internal/keystore"
	"github.com/aren55555/token-rack-city/client/internal/usage"
	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/protocol/record"
)

// BatchSize is the most records sent in one call.
const BatchSize = 500

var tokenTypes = map[string]trcv1.TokenType{
	usage.Input:      trcv1.TokenType_INPUT,
	usage.Output:     trcv1.TokenType_OUTPUT,
	usage.CacheRead:  trcv1.TokenType_CACHE_READ,
	usage.CacheWrite: trcv1.TokenType_CACHE_WRITE,
	usage.Reasoning:  trcv1.TokenType_REASONING,
}

// Records turns collected totals into one unsigned, normalized record per
// hour, for hours at or after since.
func Records(totals usage.Totals, since time.Time) map[int64]*trcv1.HourRecord {
	out := map[int64]*trcv1.HourRecord{}
	for k, n := range totals {
		if n <= 0 || k.Hour < since.Unix() {
			continue
		}
		typ, ok := tokenTypes[k.Type]
		if !ok {
			continue
		}
		r, ok := out[k.Hour]
		if !ok {
			r = &trcv1.HourRecord{HourTime: timestamppb.New(time.Unix(k.Hour, 0))}
			out[k.Hour] = r
		}
		r.Counts = append(r.Counts, &trcv1.HourRecord_Count{Tool: k.Tool, Model: k.Model, TokenType: typ, Count: n})
	}
	for _, r := range out {
		record.Normalize(r)
	}
	return out
}

// digest identifies a record's counts, to tell which hours changed since
// the last push.
func digest(member, device string, r *trcv1.HourRecord) (string, error) {
	p, err := record.Payload(member, device, r)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(p)
	return hex.EncodeToString(sum[:16]), nil
}

// State remembers what a board already has.
type State struct {
	// Hours maps an hour (Unix seconds) to the digest of the record the
	// board last accepted, or refused for good.
	Hours     map[int64]string `json:"hours"`
	LastPush  time.Time        `json:"last_push,omitzero"`
	LastError string           `json:"last_error,omitempty"`
}

// StatePath is where a board's push state lives.
func StatePath(home, boardName string) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '_'
	}, strings.ToLower(boardName))
	return filepath.Join(home, "state", "push", safe+".json")
}

// LoadState reads a board's push state; a missing file is empty.
func LoadState(path string) (*State, error) {
	st := &State{Hours: map[int64]string{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if st.Hours == nil {
		st.Hours = map[int64]string{}
	}
	return st, nil
}

// Save writes the state atomically.
func (st *State) Save(path string) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".push-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Result summarizes a push.
type Result struct {
	Sent, Accepted int
	// Old hours were older than the board keeps; Rejected hours had lower
	// counts than the board already holds. Neither is sent again.
	Old, Rejected int
}

// Push sends every hour that changed since the board last accepted it.
// State is updated after each successful batch, so an interrupted push
// resumes where it stopped.
func Push(ctx context.Context, c *board.Client, b config.Board, id *keystore.Identity, device string, totals usage.Totals, st *State) (Result, error) {
	var res Result
	memberID := id.ID()
	if b.Member != "members/"+memberID {
		return res, fmt.Errorf("board %s has member %s, but this machine's identity is %s; run \"trc join %s\" again", b.Name, b.Member, memberID, b.URL)
	}
	recs := Records(totals, b.Since)
	type pending struct {
		hour   int64
		digest string
		rec    *trcv1.HourRecord
	}
	var todo []pending
	for h, r := range recs {
		d, err := digest(memberID, device, r)
		if err != nil {
			return res, fmt.Errorf("hour %s: %w", time.Unix(h, 0).UTC(), err)
		}
		if st.Hours[h] != d {
			todo = append(todo, pending{h, d, r})
		}
	}
	slices.SortFunc(todo, func(a, b pending) int { return int(a.hour - b.hour) })

	name := b.Member + "/devices/" + device
	for len(todo) > 0 {
		batch := todo[:min(BatchSize, len(todo))]
		todo = todo[len(batch):]
		req := &trcv1.ReportUsageRequest{Device: name, RequestId: NewRequestID()}
		for _, p := range batch {
			if err := record.Sign(id.Key, memberID, device, p.rec); err != nil {
				return res, err
			}
			req.Records = append(req.Records, p.rec)
		}
		resp, err := c.Usage.ReportUsage(ctx, req)
		if err != nil {
			return res, err
		}
		res.Sent += len(batch)
		res.Accepted += int(resp.GetAcceptedCount())
		res.Old += len(resp.GetOldHourTimes())
		res.Rejected += len(resp.GetRejectedHourTimes())
		for _, p := range batch {
			st.Hours[p.hour] = p.digest
		}
	}
	return res, nil
}

// NewRequestID returns a random UUID v4 for AIP-155.
func NewRequestID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// DeviceID returns this install's random device ID, creating it on first
// use. It lives in the state directory, so it isn't copied with the
// identity: each machine reports its own totals.
func DeviceID(home string) (string, error) {
	path := filepath.Join(home, "state", "device-id")
	if b, err := os.ReadFile(path); err == nil {
		if id := strings.TrimSpace(string(b)); id != "" {
			return id, nil
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	raw := make([]byte, 10)
	rand.Read(raw)
	id := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	return id, os.WriteFile(path, []byte(id+"\n"), 0o600)
}
