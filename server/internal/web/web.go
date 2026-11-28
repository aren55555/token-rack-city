// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package web serves the instance's web pages. For now that is discovery
// for "trc join" and a plain join page; the leaderboard comes in M5.
package web

import (
	"embed"
	"encoding/json"
	"html/template"
	"log/slog"
	"net/http"
	"time"

	"github.com/aren55555/token-rack-city/protocol/discovery"
	"github.com/aren55555/token-rack-city/server/internal/buildinfo"
	"github.com/aren55555/token-rack-city/server/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

var pages = template.Must(template.ParseFS(templateFS, "templates/*.html"))

// Handler serves the web pages.
type Handler struct {
	Store     *store.Store
	Discovery discovery.Document
	Log       *slog.Logger
	Now       func() time.Time
}

func (h *Handler) mux() *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("GET "+discovery.Path, h.wellKnown)
	m.HandleFunc("GET /join/{code}", h.join)
	m.HandleFunc("GET /{$}", h.home)
	return m
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	h.mux().ServeHTTP(w, r)
}

func (h *Handler) wellKnown(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(h.Discovery)
}

type pageData struct {
	Instance    string
	Attribution string
	Version     string
	JoinURL     string
	Valid       bool
	Expires     time.Time
}

func (h *Handler) page(d pageData) pageData {
	d.Instance = h.Store.Config().DisplayName
	d.Attribution = buildinfo.Attribution
	d.Version = buildinfo.String("trc-server")
	return d
}

func (h *Handler) render(w http.ResponseWriter, status int, name string, d pageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := pages.ExecuteTemplate(w, name, h.page(d)); err != nil {
		h.Log.Error("rendering page", "page", name, "err", err)
	}
}

func (h *Handler) home(w http.ResponseWriter, _ *http.Request) {
	h.render(w, http.StatusOK, "home.html", pageData{})
}

func (h *Handler) join(w http.ResponseWriter, r *http.Request) {
	code := store.NormalizeCode(r.PathValue("code"))
	inv, err := h.Store.InviteByCode(code)
	d := pageData{JoinURL: h.Store.Config().WebURL + "/join/" + r.PathValue("code")}
	if err == nil && inv.Usable(h.Now()) {
		d.Valid, d.Expires = true, inv.ExpireTime
	}
	status := http.StatusOK
	if !d.Valid {
		status = http.StatusNotFound
	}
	h.render(w, status, "join.html", d)
}
