// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package web serves the instance's web UI: the leaderboard and its views,
// sign-in with links from "trc open" and passkeys, invites for the owner,
// and the discovery document "trc join" reads.
//
// Pages are server-rendered and work without JavaScript; the one script
// adds passkeys (which need it) and tells the server the viewer's time
// zone.
package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/aren55555/token-rack-city/protocol/callsig"
	"github.com/aren55555/token-rack-city/protocol/discovery"
	"github.com/aren55555/token-rack-city/protocol/signin"
	"github.com/aren55555/token-rack-city/server/internal/buildinfo"
	"github.com/aren55555/token-rack-city/server/internal/pricing"
	"github.com/aren55555/token-rack-city/server/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// staticVersion changes when the static files do, so browsers can cache
// them for a long time.
var staticVersion = func() string {
	h := sha256.New()
	fs.WalkDir(staticFS, "static", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := staticFS.ReadFile(path)
			h.Write(b)
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}()

var funcs = template.FuncMap{
	"pct": func(f float64) string { return strconv.FormatFloat(f*100, 'f', 1, 64) + "%" },
	"mul": func(a, b float64) float64 { return a * b },
	"add": func(a, b int) int { return a + b },
	"static": func(name string) string {
		return "/static/" + name + "?v=" + staticVersion
	},
}

// pages holds one template set per page: the layout plus the page.
var pages = func() map[string]*template.Template {
	entries, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil {
		panic(err)
	}
	out := map[string]*template.Template{}
	for _, e := range entries {
		name := strings.TrimPrefix(e, "templates/")
		if name == "layout.html" {
			continue
		}
		out[name] = template.Must(template.New(name).Funcs(funcs).ParseFS(templateFS, "templates/layout.html", e))
	}
	return out
}()

// Handler serves the web UI.
type Handler struct {
	Store     *store.Store
	Discovery discovery.Document
	Prices    *pricing.Catalog // nil: costs show as $0.00 with a note
	Log       *slog.Logger
	Now       func() time.Time

	once  sync.Once
	mux   http.Handler
	wa    *webauthn.WebAuthn // nil if the instance URL can't have passkeys
	links callsig.Nonces     // used sign-in links
	cer   ceremonies
}

func (h *Handler) setup() {
	cfg := h.Store.Config()
	wa, err := newWebAuthn(cfg.WebURL, cfg.DisplayName)
	if err != nil {
		h.Log.Warn("passkeys are off", "err", err)
	} else {
		h.wa = wa
	}

	m := http.NewServeMux()
	m.HandleFunc("GET "+discovery.Path, h.wellKnown)
	m.Handle("GET /static/", h.static())
	m.HandleFunc("GET /join/{code}", h.join)
	m.HandleFunc("GET /signin", h.signinPage)
	m.HandleFunc("GET "+signin.Path, h.signinLink)
	m.HandleFunc("POST /signin/passkey/begin", h.loginBegin)
	m.HandleFunc("POST /signin/passkey/finish", h.loginFinish)
	m.HandleFunc("POST /signout", h.signout)
	m.HandleFunc("GET /passkey", h.signedIn(h.passkeyPage))
	m.HandleFunc("POST /passkey/begin", h.signedIn(h.registerBegin))
	m.HandleFunc("POST /passkey/finish", h.signedIn(h.registerFinish))
	m.HandleFunc("GET /account", h.signedIn(h.account))
	m.HandleFunc("POST /account/passkeys/{id}/delete", h.signedIn(h.deletePasskey))
	m.HandleFunc("GET /members/{id}", h.signedIn(h.member))
	m.HandleFunc("GET /compare", h.signedIn(h.compare))
	m.HandleFunc("GET /overview", h.signedIn(h.overview))
	m.HandleFunc("GET /invites", h.signedIn(h.invites))
	m.HandleFunc("POST /invites", h.signedIn(h.invites))
	m.HandleFunc("POST /invites/{id}/delete", h.signedIn(h.revokeInvite))
	m.HandleFunc("GET /{$}", h.home)
	m.HandleFunc("/", h.notFound)
	// Refuse cross-site form posts (CSRF), using the browser's Sec-Fetch-Site
	// and Origin headers.
	h.mux = http.NewCrossOriginProtection().Handler(m)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.once.Do(h.setup)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	if h.secure() {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	}
	h.mux.ServeHTTP(w, r)
}

func (h *Handler) static() http.Handler {
	sub, _ := fs.Sub(staticFS, "static")
	files := http.FileServerFS(sub)
	return http.StripPrefix("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("v") == staticVersion {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		if strings.HasSuffix(r.URL.Path, ".svg") {
			// The logo's colors follow light and dark mode with a style
			// sheet inside the file.
			w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
		}
		files.ServeHTTP(w, r)
	}))
}

func (h *Handler) wellKnown(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(h.Discovery)
}

// pageData is what every page's template gets.
type pageData struct {
	Instance    string
	Attribution string
	Version     string
	Me          *store.Member
	Nav         string
	Body        map[string]any
}

var navOf = map[string]string{
	"board.html":    "board",
	"overview.html": "overview",
	"compare.html":  "compare",
	"account.html":  "account",
	"passkey.html":  "account",
	"invites.html":  "invites",
}

func (h *Handler) render(w http.ResponseWriter, r *http.Request, status int, page string, me *store.Member, body map[string]any) {
	if body == nil {
		body = map[string]any{}
	}
	if _, ok := body["Title"]; !ok {
		body["Title"] = body["Heading"]
	}
	d := pageData{
		Instance:    h.Store.Config().DisplayName,
		Attribution: buildinfo.Attribution,
		Version:     buildinfo.String("trc-server"),
		Me:          me,
		Nav:         navOf[page],
		Body:        body,
	}
	t, ok := pages[page]
	if !ok {
		h.Log.Error("no such page", "page", page)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := t.ExecuteTemplate(w, "layout", d); err != nil {
		h.Log.Error("rendering page", "page", page, "err", err)
	}
}

func (h *Handler) notFound(w http.ResponseWriter, r *http.Request) {
	h.render(w, r, http.StatusNotFound, "message.html", h.viewer(r), map[string]any{
		"Heading": "Not found",
		"Text":    "There's nothing here.",
	})
}

func (h *Handler) serverError(w http.ResponseWriter, err error) {
	h.Log.Error("web request failed", "err", err)
	http.Error(w, "Something went wrong on the server. Its log has the details.", http.StatusInternalServerError)
}
