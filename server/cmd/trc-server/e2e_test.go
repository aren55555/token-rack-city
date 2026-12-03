// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aren55555/token-rack-city/protocol/discovery"
	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/server/internal/store"
)

// buildTRC compiles the trc client into dir.
func buildTRC(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "trc")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	// Prefer the toolchain running this test; fall back to go on the PATH.
	goTool := "go"
	if root := runtime.GOROOT(); root != "" {
		if p, err := exec.LookPath(filepath.Join(root, "bin", "go")); err == nil {
			goTool = p
		}
	}
	cmd := exec.Command(goTool, "build", "-o", bin, "./cmd/trc")
	cmd.Dir = filepath.Join("..", "..", "..", "client")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building trc: %v\n%s", err, out)
	}
	return bin
}

// machine is one computer running trc, with its own home directory.
type machine struct {
	t    *testing.T
	bin  string
	home string
}

var fixtures = filepath.Join("..", "..", "..", "client", "internal", "source")

// newMachine makes a machine whose Claude Code logs are a copy of the
// fixtures, so the test can add to them.
func newMachine(t *testing.T, bin, home string) *machine {
	t.Helper()
	if err := os.CopyFS(filepath.Join(home, "claude"), os.DirFS(filepath.Join(fixtures, "claudecode", "testdata"))); err != nil {
		t.Fatal(err)
	}
	return &machine{t: t, bin: bin, home: home}
}

func (m *machine) env() []string {
	abs := func(p string) string { a, _ := filepath.Abs(p); return a }
	return append(os.Environ(),
		"HOME="+m.home, "USERPROFILE="+m.home, "XDG_CONFIG_HOME=", "AppData="+m.home,
		"TRC_HOME="+filepath.Join(m.home, "trc"),
		"TRC_NO_SERVICE=1", // never install a real service from a test
		"TRC_NO_BROWSER=1", // or open a browser
		"CLAUDE_CONFIG_DIR="+filepath.Join(m.home, "claude"),
		"CODEX_HOME="+abs(filepath.Join(fixtures, "codex", "testdata")),
	)
}

// session is the machine's main Claude Code transcript.
func (m *machine) session() string {
	return filepath.Join(m.home, "claude", "projects", "-home-user-proj", "sess-1.jsonl")
}

// run runs trc and returns its combined output.
func (m *machine) run(args ...string) (string, error) {
	m.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.bin, args...)
	cmd.Env = m.env()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (m *machine) must(args ...string) string {
	m.t.Helper()
	out, err := m.run(args...)
	if err != nil {
		m.t.Fatalf("trc %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func contains(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
}

var urlPattern = regexp.MustCompile(`http://\S+/join/\S+`)

func TestEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the trc binary")
	}
	tmp := t.TempDir()
	bin := buildTRC(t, tmp)

	webLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	webURL := "http://" + webLis.Addr().String()
	data := filepath.Join(tmp, "data")

	var out bytes.Buffer
	if code := run(context.Background(), []string{"init", "--data", data, "--name", "E2E Board", "--url", webURL, "--disk-budget", "50MB"}, &out, &out); code != 0 {
		t.Fatalf("init: %s", out.String())
	}
	ownerURL := urlPattern.FindString(out.String())
	if ownerURL == "" {
		t.Fatalf("no owner invite in:\n%s", out.String())
	}

	st, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() {
		served <- serve(ctx, st, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), webLis, grpcLis, nil,
			discovery.Document{GRPCTarget: grpcLis.Addr().String()})
	}()
	defer func() {
		cancel()
		if err := <-served; err != nil {
			t.Errorf("serve: %v", err)
		}
	}()

	output := func(member string) int64 {
		t.Helper()
		tot, err := st.Totals(time.Time{}, time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		var n int64
		for k, v := range tot {
			if k.Member == member && k.Type == trcv1.TokenType_OUTPUT {
				n += v
			}
		}
		return n
	}
	idOf := func(m *machine) string {
		t.Helper()
		return regexp.MustCompile(`Identity: +(\S+)`).FindStringSubmatch(m.must("key", "show"))[1]
	}
	machineNamed := func(name string) *machine { return newMachine(t, bin, filepath.Join(tmp, name)) }

	// The owner joins and pushes the fixtures' usage.
	laptop := machineNamed("laptop")
	o := laptop.must("join", ownerURL, "--name", "Olive")
	contains(t, o, "Created your identity", "Board: E2E Board", `Joined as "Olive" (owner)`, "sent ")
	ownerID := idOf(laptop)
	// 364 output tokens across the Claude Code and Codex fixtures.
	if got := output(ownerID); got != 364 {
		t.Errorf("owner output on the board = %d, want 364", got)
	}
	contains(t, laptop.must("push"), "up to date")
	contains(t, laptop.must("status"), "Boards", "pushed ")

	// The owner invites Bea.
	inv := laptop.must("admin", "invite", "--uses", "2")
	beaURL := urlPattern.FindString(inv)
	if beaURL == "" {
		t.Fatalf("no invite URL in:\n%s", inv)
	}
	contains(t, laptop.must("admin", "invite", "list"), "0 of 2")
	bea := machineNamed("bea")
	contains(t, bea.must("join", beaURL, "--name", "Bea"), `Joined as "Bea" (member)`)
	beaID := idOf(bea)
	contains(t, laptop.must("members"), "Olive (owner) (you)", "Bea")
	out2, err := bea.run("admin", "invite")
	if err == nil || !strings.Contains(out2, "only the owner") {
		t.Errorf("member creating an invite: %v\n%s", err, out2)
	}

	// The owner moves the identity to a desktop through the board. The
	// desktop sees the same logs (as if ~/.claude were copied), but its
	// history mustn't be counted again.
	desktop := machineNamed("desktop")
	recv := exec.Command(bin, "key", "receive", webURL)
	recv.Env = desktop.env()
	pipe, _ := recv.StdoutPipe()
	recv.Stderr = recv.Stdout
	if err := recv.Start(); err != nil {
		t.Fatal(err)
	}
	var recvOut strings.Builder
	sc := bufio.NewScanner(pipe)
	code := ""
	for sc.Scan() {
		recvOut.WriteString(sc.Text() + "\n")
		if f := strings.Fields(sc.Text()); len(f) == 4 && f[0] == "trc" && f[2] == "send" {
			code = f[3]
			break
		}
	}
	if code == "" {
		t.Fatalf("no transfer code from receive:\n%s", recvOut.String())
	}
	contains(t, laptop.must("key", "send", code), "Sent identity "+ownerID)
	rest, _ := io.ReadAll(pipe)
	recvOut.Write(rest)
	if err := recv.Wait(); err != nil {
		t.Fatalf("receive: %v\n%s", err, recvOut.String())
	}
	contains(t, recvOut.String(), "Received your identity", "already reports to this board from another device")
	if idOf(desktop) != ownerID {
		t.Error("desktop has a different identity")
	}
	contains(t, desktop.must("push"), "up to date")
	if got := output(ownerID); got != 364 {
		t.Errorf("owner output after adding a desktop = %d, want 364 (no double count)", got)
	}

	// Rotating on the laptop retires the key the desktop holds.
	contains(t, laptop.must("key", "rotate"), "now uses the new key")
	contains(t, laptop.must("push"), "up to date")
	stale, err := desktop.run("push")
	if err == nil || !strings.Contains(stale, "rotated away") {
		t.Errorf("push with a rotated-away key: %v\n%s", err, stale)
	}

	// The daemon pushes new usage by itself, with the rotated key.
	daemon := exec.Command(bin, "daemon", "--quiet", "200ms", "--max-wait", "1s", "--poll", "300ms")
	daemon.Env = laptop.env()
	var daemonLog bytes.Buffer
	daemon.Stdout, daemon.Stderr = &daemonLog, &daemonLog
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	stopDaemon := func() {
		if daemon.Process == nil || daemon.ProcessState != nil {
			return
		}
		if runtime.GOOS == "windows" {
			daemon.Process.Kill()
		} else {
			daemon.Process.Signal(os.Interrupt)
		}
		daemon.Wait()
	}
	defer stopDaemon()
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s; daemon log:\n%s", what, daemonLog.String())
			}
		}
	}
	waitFor("the daemon to start", func() bool { return strings.Contains(laptop.must("status"), "Daemon: running") })
	line := `{"type":"assistant","timestamp":"` + time.Now().UTC().Format(time.RFC3339) + `","sessionId":"sess-1","requestId":"req_daemon","message":{"id":"msg_daemon","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":1,"output_tokens":1000}}}` + "\n"
	f, err := os.OpenFile(laptop.session(), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(line)
	f.Close()
	waitFor("the daemon to push the new response", func() bool { return output(ownerID) == 1364 })
	stopDaemon()
	contains(t, laptop.must("status"), "Daemon: not running")

	// "trc open" signs a browser in to the web UI.
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	linkPattern := regexp.MustCompile(`http://\S+/signin/link\?\S+`)
	webGet := func(u string) (int, string) {
		t.Helper()
		resp, err := browser.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if status, _ := webGet(webURL + "/"); status != 200 {
		t.Errorf("landing page: %d", status)
	}
	link := linkPattern.FindString(laptop.must("open", "--print"))
	if link == "" {
		t.Fatal("no sign-in link from trc open")
	}
	// Passkeys need a domain name, not 127.0.0.1, so the link goes
	// straight to the board instead of offering to add one.
	status, page := webGet(link)
	if status != 200 {
		t.Errorf("after the sign-in link: %d", status)
	}
	contains(t, page, "Olive", "Bea", ">0.001<") // 1,000 output tokens, in racks
	if resp, err := (&http.Client{}).Get(link); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Error("a used sign-in link worked again")
	}
	link = linkPattern.FindString(laptop.must("open", "compare", "bea", "--print"))
	_, page = webGet(link)
	contains(t, page, "Olive", "Bea", "polyline", `value="`+beaID+`" checked`)

	// Bea leaves; her usage goes with her.
	if output(beaID) != 364 {
		t.Errorf("Bea's output = %d, want 364", output(beaID))
	}
	contains(t, bea.must("leave"), "Left E2E Board", "deleted your usage")
	if got := output(beaID); got != 0 {
		t.Errorf("Bea's output after leaving = %d", got)
	}
	contains(t, laptop.must("members"), "Olive")
	if strings.Contains(laptop.must("members"), "Bea") {
		t.Error("Bea still listed after leaving")
	}
}
