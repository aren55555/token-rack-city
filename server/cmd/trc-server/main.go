// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Command trc-server runs a token-rack-city leaderboard instance: the
// group's always-on peer. See docs/DESIGN.md.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // viewers' time zones, even where the system has no zone database

	"golang.org/x/crypto/acme/autocert"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/aren55555/token-rack-city/protocol/discovery"
	"github.com/aren55555/token-rack-city/server/internal/api"
	"github.com/aren55555/token-rack-city/server/internal/buildinfo"
	"github.com/aren55555/token-rack-city/server/internal/pricing"
	"github.com/aren55555/token-rack-city/server/internal/store"
	"github.com/aren55555/token-rack-city/server/internal/web"
)

const usageText = `trc-server runs a token-rack-city leaderboard instance.

Usage:
  trc-server <command> [flags]

Commands:
  init           Create an instance and print the owner's invite
  run            Serve the instance
  owner-invite   Print a new owner invite, if the owner hasn't joined yet
  version        Show version information

Run "trc-server <command> -h" for a command's flags.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return 2
	}
	var err error
	switch args[0] {
	case "version", "-version", "--version", "-v":
		fmt.Fprintln(stdout, buildinfo.String("trc-server"))
		fmt.Fprintln(stdout, buildinfo.Attribution)
		return 0
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usageText)
		return 0
	case "init":
		err = cmdInit(args[1:], stdout, stderr)
	case "owner-invite":
		err = cmdOwnerInvite(args[1:], stdout, stderr)
	case "run":
		err = cmdRun(ctx, args[1:], stderr)
	default:
		fmt.Fprint(stderr, usageText)
		err = fmt.Errorf("unknown command %q", args[0])
	}
	if errors.Is(err, flag.ErrHelp) {
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "trc-server:", err)
		return 1
	}
	return 0
}

func dataFlag(fs *flag.FlagSet) *string {
	return fs.String("data", "trc-data", "instance data `directory`")
}

func cmdInit(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc-server init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := dataFlag(fs)
	name := fs.String("name", "", "the instance's display name, e.g. \"Acme Engineering\" (required)")
	webURL := fs.String("url", "", "public URL of the web UI, e.g. https://board.example.com (required)")
	budget := fs.String("disk-budget", "", "most disk space the data may use, e.g. 200MB or 2GB (required)")
	onLeave := fs.String("on-leave", "delete", "what happens to a member's usage when they leave: delete or keep")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *name == "" || *webURL == "" || *budget == "" {
		fs.Usage()
		return errors.New("--name, --url and --disk-budget are required; there's no default disk budget")
	}
	u, err := url.Parse(*webURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return fmt.Errorf("--url must be like https://board.example.com, not %q", *webURL)
	}
	size, err := parseSize(*budget)
	if err != nil {
		return err
	}
	cfg := store.Config{
		DisplayName: strings.TrimSpace(*name),
		WebURL:      u.Scheme + "://" + u.Host,
		LeavePolicy: store.LeavePolicy(*onLeave),
		DiskBudget:  size,
		CreateTime:  time.Now().UTC(),
	}
	if err := store.Init(*data, cfg); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Created instance %q in %s.\n\n", cfg.DisplayName, *data)
	return printOwnerInvite(*data, stdout)
}

func cmdOwnerInvite(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc-server owner-invite", flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := dataFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	return printOwnerInvite(*data, stdout)
}

func printOwnerInvite(data string, stdout io.Writer) error {
	st, err := store.Open(data)
	if err != nil {
		return err
	}
	defer st.Close()
	now := time.Now()
	inv, code, err := st.CreateInvite(1, now.Add(api.DefaultInviteTTL), true, now)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Owner invite (single use, expires %s):\n\n  trc join %s\n\n",
		inv.ExpireTime.Local().Format("Mon 2 Jan 15:04"), api.JoinURL(st.Config().WebURL, code))
	fmt.Fprintln(stdout, "Run that on your own machine to become the owner, then start the server with \"trc-server run\".")
	return nil
}

func cmdRun(ctx context.Context, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc-server run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := dataFlag(fs)
	webListen := fs.String("web-listen", "", "web UI listen address (default :443 for https URLs, the URL's port for http)")
	grpcListen := fs.String("grpc-listen", ":7443", "gRPC API listen address")
	grpcAdvertise := fs.String("grpc-advertise", "", "host:port clients use for the gRPC API (default: the URL's host and the gRPC port)")
	tlsCert := fs.String("tls-cert", "", "TLS certificate `file`; without it, https instances get certificates from Let's Encrypt")
	tlsKey := fs.String("tls-key", "", "TLS private key `file`")
	httpListen := fs.String("http-listen", "", "also serve plain HTTP here, e.g. :80, to redirect to https and answer ACME HTTP challenges")
	pricesURL := fs.String("prices-url", pricing.DefaultURL, "LiteLLM model catalog to download daily for cost estimates; empty to never download")
	if err := fs.Parse(args); err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	st, err := store.Open(*data)
	if err != nil {
		return err
	}
	defer st.Close()
	u, err := url.Parse(st.Config().WebURL)
	if err != nil {
		return err
	}
	secure := u.Scheme == "https"

	var tlsConfig *tls.Config
	var acme *autocert.Manager
	switch {
	case !secure:
		log.Warn("serving without TLS because the instance URL is http://; use this only for testing or behind a TLS proxy")
	case *tlsCert != "" || *tlsKey != "":
		cert, err := tls.LoadX509KeyPair(*tlsCert, *tlsKey)
		if err != nil {
			return err
		}
		tlsConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	default:
		acme = &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: autocert.HostWhitelist(u.Hostname()),
			Cache:      autocert.DirCache(filepath.Join(*data, "autocert")),
		}
		tlsConfig = acme.TLSConfig()
	}

	if *webListen == "" {
		*webListen = ":443"
		if !secure {
			*webListen = ":" + cmpOr(u.Port(), "80")
		}
	}
	webLis, err := net.Listen("tcp", *webListen)
	if err != nil {
		return err
	}
	grpcLis, err := net.Listen("tcp", *grpcListen)
	if err != nil {
		webLis.Close()
		return err
	}
	if *grpcAdvertise == "" {
		_, port, _ := net.SplitHostPort(grpcLis.Addr().String())
		*grpcAdvertise = net.JoinHostPort(u.Hostname(), port)
	}
	var extra []func(context.Context) error
	if *httpListen != "" {
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, st.Config().WebURL+r.URL.RequestURI(), http.StatusMovedPermanently)
		})
		if acme != nil {
			h = acme.HTTPHandler(h)
		}
		srv := &http.Server{Addr: *httpListen, Handler: h, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("plain HTTP server stopped", "err", err)
			}
		}()
		extra = append(extra, srv.Shutdown)
	}
	prices := &pricing.Catalog{URL: *pricesURL, Cache: filepath.Join(*data, "prices.json"), Log: log}
	if err := prices.Load(); err != nil {
		log.Warn("reading saved model prices", "err", err)
	}
	go prices.Run(ctx)
	err = serve(ctx, st, prices, log, webLis, grpcLis, tlsConfig, discovery.Document{GRPCTarget: *grpcAdvertise, TLS: secure})
	for _, stop := range extra {
		stop(context.Background())
	}
	return err
}

// serve runs the web and gRPC servers on the given listeners until ctx is
// done.
func serve(ctx context.Context, st *store.Store, prices *pricing.Catalog, log *slog.Logger, webLis, grpcLis net.Listener, tlsConfig *tls.Config, disc discovery.Document) error {
	var opts []grpc.ServerOption
	if tlsConfig != nil {
		gt := tlsConfig.Clone()
		gt.NextProtos = []string{"h2"}
		opts = append(opts, grpc.Creds(credentials.NewTLS(gt)))
		webLis = tls.NewListener(webLis, tlsConfig)
	}
	g := api.New(st, log).Register(opts...)
	h := &web.Handler{Store: st, Discovery: disc, Prices: prices, Log: log, Now: time.Now}
	httpSrv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}

	errs := make(chan error, 2)
	go func() { errs <- g.Serve(grpcLis) }()
	go func() {
		if err := httpSrv.Serve(webLis); !errors.Is(err, http.ErrServerClosed) {
			errs <- err
		}
	}()
	go enforceHourly(ctx, st, log)
	log.Info("serving", "instance", st.Config().DisplayName, "web", st.Config().WebURL,
		"web_listen", webLis.Addr().String(), "grpc_listen", grpcLis.Addr().String(), "grpc_advertised", disc.GRPCTarget)

	var err error
	select {
	case <-ctx.Done():
	case err = <-errs:
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	httpSrv.Shutdown(shutdown)
	stopped := make(chan struct{})
	go func() { g.GracefulStop(); close(stopped) }()
	select {
	case <-stopped:
	case <-shutdown.Done():
		g.Stop()
	}
	log.Info("stopped")
	return err
}

// enforceHourly keeps the data within the disk budget even when nobody
// reports, e.g. after the budget was lowered.
func enforceHourly(ctx context.Context, st *store.Store, log *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if did, err := st.Enforce(time.Now()); err != nil {
			log.Warn("over disk budget", "err", err)
		} else if len(did) > 0 {
			log.Info("freed disk space", "actions", did)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// parseSize parses sizes like 200MB, 1.5GB or 512MiB. KB, MB, GB and TB are
// powers of 1000; KiB, MiB, GiB and TiB powers of 1024.
func parseSize(s string) (int64, error) {
	units := []struct {
		suffix string
		mult   float64
	}{
		{"KIB", 1 << 10}, {"MIB", 1 << 20}, {"GIB", 1 << 30}, {"TIB", 1 << 40},
		{"KB", 1e3}, {"MB", 1e6}, {"GB", 1e9}, {"TB", 1e12}, {"B", 1},
	}
	up := strings.ToUpper(strings.TrimSpace(s))
	for _, u := range units {
		if num, ok := strings.CutSuffix(up, u.suffix); ok {
			n, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
			if err != nil || n <= 0 {
				break
			}
			return int64(n * u.mult), nil
		}
	}
	return 0, fmt.Errorf("can't read disk budget %q; use a size like 200MB or 2GB", s)
}
