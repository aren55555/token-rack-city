// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package scrub reduces tool log lines to the fields trc's parsers read, so
// that users can contribute real log samples as test fixtures without
// sharing prompts, code, paths or other content.
//
// Scrubbing is an allowlist: only the paths below survive, and inside usage
// objects only numbers survive. Everything else is dropped.
package scrub

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
)

// keep lists the allowed fields. A nil value keeps a scalar field; a map
// recurses into an object; numbersOnly keeps an object's numeric leaves.
var keep = map[string]any{
	"type":        nil,
	"timestamp":   nil,
	"requestId":   nil,
	"sessionId":   nil,
	"isSidechain": nil,
	"message": map[string]any{
		"id":    nil,
		"type":  nil,
		"role":  nil,
		"model": nil,
		"usage": numbersOnly,
	},
	"payload": map[string]any{
		"type":      nil,
		"id":        nil,
		"model":     nil,
		"timestamp": nil,
		"info":      numbersOnly,
	},
}

type marker struct{}

var numbersOnly = marker{}

// Line scrubs one JSON line. Lines that aren't JSON objects become "{}".
func Line(b []byte) []byte {
	var v map[string]any
	if json.Unmarshal(b, &v) != nil {
		return []byte("{}")
	}
	out, _ := json.Marshal(reduce(v, keep))
	return out
}

func reduce(v map[string]any, allow map[string]any) map[string]any {
	out := map[string]any{}
	for k, rule := range allow {
		val, ok := v[k]
		if !ok {
			continue
		}
		switch r := rule.(type) {
		case nil:
			switch val.(type) {
			case string, float64, bool, nil:
				out[k] = val
			}
		case map[string]any:
			if m, ok := val.(map[string]any); ok {
				out[k] = reduce(m, r)
			}
		case marker:
			if n := numbers(val); n != nil {
				out[k] = n
			}
		}
	}
	return out
}

// numbers keeps the numeric leaves of v (and of nested objects), or returns
// nil if there are none.
func numbers(v any) any {
	switch t := v.(type) {
	case float64:
		return t
	case map[string]any:
		out := map[string]any{}
		for k, x := range t {
			if n := numbers(x); n != nil {
				out[k] = n
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	return nil
}

// Stream scrubs every line of r into w.
func Stream(w io.Writer, r io.Reader) error {
	br := bufio.NewReaderSize(r, 64<<10)
	bw := bufio.NewWriter(w)
	for {
		line, err := br.ReadBytes('\n')
		if l := bytes.TrimRight(line, "\r\n"); len(l) > 0 {
			bw.Write(Line(l))
			bw.WriteByte('\n')
		}
		if err == io.EOF {
			return bw.Flush()
		}
		if err != nil {
			return err
		}
	}
}
