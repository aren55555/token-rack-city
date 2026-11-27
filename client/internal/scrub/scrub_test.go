// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package scrub_test

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aren55555/token-rack-city/client/internal/index"
	"github.com/aren55555/token-rack-city/client/internal/scrub"
	"github.com/aren55555/token-rack-city/client/internal/source"
	"github.com/aren55555/token-rack-city/client/internal/source/claudecode"
	"github.com/aren55555/token-rack-city/client/internal/source/codex"
)

var secrets = []string{"must never leave", "secret-project", "tool output", "answer", "subagent work"}

// Scrubbing a fixture must remove all content while keeping exactly the
// usage trc collects from it.
func TestScrubKeepsUsageDropsContent(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		adapter func(dir string) source.Adapter
	}{
		{"claude-code", "../source/claudecode/testdata", func(d string) source.Adapter { return claudecode.Adapter{ConfigDir: d} }},
		{"codex", "../source/codex/testdata", func(d string) source.Adapter { return codex.Adapter{Home: d} }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dst := t.TempDir()
			err := filepath.WalkDir(c.src, func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				in, err := os.Open(p)
				if err != nil {
					return err
				}
				defer in.Close()
				var out bytes.Buffer
				if err := scrub.Stream(&out, in); err != nil {
					return err
				}
				for _, s := range secrets {
					if strings.Contains(out.String(), s) {
						t.Errorf("%s: scrubbed output still contains %q", p, s)
					}
				}
				rel, _ := filepath.Rel(c.src, p)
				target := filepath.Join(dst, rel)
				os.MkdirAll(filepath.Dir(target), 0o755)
				return os.WriteFile(target, out.Bytes(), 0o644)
			})
			if err != nil {
				t.Fatal(err)
			}
			orig, scrubbed := index.NewState(), index.NewState()
			index.Scan(context.Background(), orig, c.adapter(c.src))
			index.Scan(context.Background(), scrubbed, c.adapter(dst))
			if len(orig.Totals()) == 0 {
				t.Fatal("fixture produced no usage")
			}
			if fmt.Sprint(orig.Totals()) != fmt.Sprint(scrubbed.Totals()) {
				t.Errorf("scrubbing changed the totals:\noriginal %v\nscrubbed %v", orig.Totals(), scrubbed.Totals())
			}
		})
	}
}

func TestLineDropsUnknownFields(t *testing.T) {
	got := string(scrub.Line([]byte(`{"type":"assistant","cwd":"/home/me","message":{"model":"m","content":"hi","usage":{"input_tokens":3,"service_tier":"standard","cache_creation":{"ephemeral_5m_input_tokens":1}}}}`)))
	want := `{"message":{"model":"m","usage":{"cache_creation":{"ephemeral_5m_input_tokens":1},"input_tokens":3}},"type":"assistant"}`
	if got != want {
		t.Errorf("Line() =\n%s\nwant\n%s", got, want)
	}
	if got := string(scrub.Line([]byte("not json"))); got != "{}" {
		t.Errorf("Line(invalid) = %s", got)
	}
}
