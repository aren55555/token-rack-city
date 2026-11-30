// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package web

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/aren55555/token-rack-city/protocol/identity"
	"github.com/aren55555/token-rack-city/protocol/signin"
	"github.com/aren55555/token-rack-city/server/internal/store"
)

// SessionTTL is how long a browser stays signed in.
const SessionTTL = 30 * 24 * time.Hour

// Cookies. On https instances the session cookie has the __Host- prefix,
// which browsers only accept from that exact host, over https, for "/".
const (
	sessionCookie  = "trc_session"
	passkeyCookie  = "trc_passkey"  // this browser has a passkey for the member it names
	ceremonyCookie = "trc_ceremony" // an unfinished passkey registration or sign-in
)

func (h *Handler) secure() bool { return strings.HasPrefix(h.Store.Config().WebURL, "https://") }

func (h *Handler) cookieName(name string) string {
	if h.secure() {
		return "__Host-" + name
	}
	return name
}

func (h *Handler) setCookie(w http.ResponseWriter, name, value string, maxAge time.Duration) {
	c := &http.Cookie{
		Name:     h.cookieName(name),
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   h.secure(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(maxAge.Seconds()),
	}
	if maxAge < 0 {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

func (h *Handler) cookie(r *http.Request, name string) string {
	c, err := r.Cookie(h.cookieName(name))
	if err != nil {
		return ""
	}
	return c.Value
}

// viewer is the signed-in member, or nil.
func (h *Handler) viewer(r *http.Request) *store.Member {
	token := h.cookie(r, sessionCookie)
	if token == "" {
		return nil
	}
	s, err := h.Store.Session(token, h.Now())
	if err != nil {
		return nil
	}
	m, err := h.Store.Member(s.Member)
	if err != nil || m.Inactive {
		return nil
	}
	return m
}

// signedIn wraps a page that needs a member.
func (h *Handler) signedIn(fn func(http.ResponseWriter, *http.Request, *store.Member)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m := h.viewer(r)
		if m == nil {
			http.Redirect(w, r, query("/signin", "next", r.URL.RequestURI()), http.StatusSeeOther)
			return
		}
		fn(w, r, m)
	}
}

func (h *Handler) startSession(w http.ResponseWriter, member string) error {
	token, err := h.Store.CreateSession(member, SessionTTL, h.Now())
	if err != nil {
		return err
	}
	h.setCookie(w, sessionCookie, token, SessionTTL)
	return nil
}

// next returns the "next" parameter if it's a path on this site.
func next(r *http.Request) string {
	if p := r.FormValue("next"); signin.ValidPath(p) {
		return p
	}
	return "/"
}

func (h *Handler) signinPage(w http.ResponseWriter, r *http.Request) {
	if h.viewer(r) != nil {
		http.Redirect(w, r, next(r), http.StatusSeeOther)
		return
	}
	h.render(w, r, http.StatusOK, "signin.html", nil, map[string]any{"Next": next(r), "Passkeys": h.wa != nil})
}

// signinLink handles a link from "trc open".
func (h *Handler) signinLink(w http.ResponseWriter, r *http.Request) {
	fail := func(msg string) {
		h.render(w, r, http.StatusForbidden, "message.html", nil, map[string]any{
			"Heading": "Can't sign in with this link",
			"Text":    msg,
		})
	}
	l, err := signin.Parse(h.Store.Config().WebURL, r.URL.Query())
	if err != nil {
		fail(err.Error())
		return
	}
	m, err := h.Store.Member(l.Member)
	if err != nil || m.Inactive {
		fail("You aren't a member of this board.")
		return
	}
	cur := m.Chain.Current().PublicKey
	if identity.Fingerprint(cur) != l.KeyID {
		fail("The link was signed with a key this board no longer accepts. Run \"trc push\" to send your key rotation, or import your current key.")
		return
	}
	now := h.Now()
	if err := l.Verify(cur, now); err != nil {
		fail(err.Error())
		return
	}
	if !h.links.Fresh(l.Nonce, now) {
		fail("This link was already used. Run \"trc open\" for a new one.")
		return
	}
	if err := h.startSession(w, m.ID); err != nil {
		h.serverError(w, err)
		return
	}
	h.Log.Info("signed in with a link", "member", m.ID)
	dest := l.Path
	if h.wa != nil && h.cookie(r, passkeyCookie) != m.ID {
		dest = query("/passkey", "next", l.Path)
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func (h *Handler) signout(w http.ResponseWriter, r *http.Request) {
	if token := h.cookie(r, sessionCookie); token != "" {
		h.Store.DeleteSession(token)
	}
	h.setCookie(w, sessionCookie, "", -1)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// Passkeys (WebAuthn).

// waUser adapts a member for the webauthn package. The user handle is the
// member ID, which is not personal.
type waUser struct {
	m     *store.Member
	creds []webauthn.Credential
}

func (u waUser) WebAuthnID() []byte                         { return []byte(u.m.ID) }
func (u waUser) WebAuthnName() string                       { return u.m.DisplayName }
func (u waUser) WebAuthnDisplayName() string                { return u.m.DisplayName }
func (u waUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func (h *Handler) user(m *store.Member) (waUser, error) {
	u := waUser{m: m}
	ps, err := h.Store.Passkeys(m.ID)
	if err != nil {
		return u, err
	}
	for _, p := range ps {
		var c webauthn.Credential
		if err := json.Unmarshal(p.Credential, &c); err != nil {
			return u, err
		}
		u.creds = append(u.creds, c)
	}
	return u, nil
}

// ceremonies keeps unfinished passkey registrations and sign-ins for a few
// minutes, keyed by a random ID in a cookie.
type ceremonies struct {
	mu sync.Mutex
	m  map[string]ceremony
}

type ceremony struct {
	data    webauthn.SessionData
	member  string // registering member; empty for sign-in
	next    string
	expires time.Time
}

const ceremonyTTL = 5 * time.Minute

func (c *ceremonies) put(cer ceremony, now time.Time) string {
	b := make([]byte, 18)
	rand.Read(b)
	id := base64.RawURLEncoding.EncodeToString(b)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]ceremony{}
	}
	for k, v := range c.m {
		if now.After(v.expires) {
			delete(c.m, k)
		}
	}
	if len(c.m) > 10_000 {
		return "" // someone is starting ceremonies without finishing them
	}
	cer.expires = now.Add(ceremonyTTL)
	c.m[id] = cer
	return id
}

func (c *ceremonies) take(id string, now time.Time) (ceremony, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cer, ok := c.m[id]
	delete(c.m, id)
	return cer, ok && now.Before(cer.expires)
}

func (h *Handler) jsonError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (h *Handler) passkeysOff(w http.ResponseWriter) bool {
	if h.wa == nil {
		h.jsonError(w, http.StatusServiceUnavailable, "passkeys aren't available on this instance")
		return true
	}
	return false
}

func (h *Handler) passkeyPage(w http.ResponseWriter, r *http.Request, m *store.Member) {
	h.render(w, r, http.StatusOK, "passkey.html", m, map[string]any{"Next": next(r), "Passkeys": h.wa != nil})
}

func (h *Handler) registerBegin(w http.ResponseWriter, r *http.Request, m *store.Member) {
	if h.passkeysOff(w) {
		return
	}
	u, err := h.user(m)
	if err != nil {
		h.serverError(w, err)
		return
	}
	var exclude []protocol.CredentialDescriptor
	for _, c := range u.creds {
		exclude = append(exclude, c.Descriptor())
	}
	opts, data, err := h.wa.BeginRegistration(u,
		webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired),
		webauthn.WithExclusions(exclude),
	)
	if err != nil {
		h.serverError(w, err)
		return
	}
	id := h.cer.put(ceremony{data: *data, member: m.ID, next: next(r)}, h.Now())
	if id == "" {
		h.jsonError(w, http.StatusServiceUnavailable, "too many passkey requests; try again in a few minutes")
		return
	}
	h.setCookie(w, ceremonyCookie, id, ceremonyTTL)
	writeJSON(w, opts)
}

func (h *Handler) registerFinish(w http.ResponseWriter, r *http.Request, m *store.Member) {
	if h.passkeysOff(w) {
		return
	}
	cer, ok := h.cer.take(h.cookie(r, ceremonyCookie), h.Now())
	h.setCookie(w, ceremonyCookie, "", -1)
	if !ok || cer.member != m.ID {
		h.jsonError(w, http.StatusBadRequest, "this passkey request expired; try again")
		return
	}
	u, err := h.user(m)
	if err != nil {
		h.serverError(w, err)
		return
	}
	cred, err := h.wa.FinishRegistration(u, cer.data, r)
	if err != nil {
		h.jsonError(w, http.StatusBadRequest, "the passkey wasn't accepted: "+webauthnMessage(err))
		return
	}
	data, err := json.Marshal(cred)
	if err != nil {
		h.serverError(w, err)
		return
	}
	now := h.Now().UTC()
	if err := h.Store.PutPasskey(store.Passkey{ID: cred.ID, Member: m.ID, Name: deviceName(r.UserAgent()), Credential: data, CreateTime: now, LastUseTime: now}); err != nil {
		h.serverError(w, err)
		return
	}
	h.Log.Info("passkey added", "member", m.ID)
	h.setCookie(w, passkeyCookie, m.ID, 400*24*time.Hour)
	writeJSON(w, map[string]string{"next": cer.next})
}

func (h *Handler) loginBegin(w http.ResponseWriter, r *http.Request) {
	if h.passkeysOff(w) {
		return
	}
	opts, data, err := h.wa.BeginDiscoverableLogin()
	if err != nil {
		h.serverError(w, err)
		return
	}
	id := h.cer.put(ceremony{data: *data, next: next(r)}, h.Now())
	if id == "" {
		h.jsonError(w, http.StatusServiceUnavailable, "too many sign-in requests; try again in a few minutes")
		return
	}
	h.setCookie(w, ceremonyCookie, id, ceremonyTTL)
	writeJSON(w, opts)
}

func (h *Handler) loginFinish(w http.ResponseWriter, r *http.Request) {
	if h.passkeysOff(w) {
		return
	}
	cer, ok := h.cer.take(h.cookie(r, ceremonyCookie), h.Now())
	h.setCookie(w, ceremonyCookie, "", -1)
	if !ok || cer.member != "" {
		h.jsonError(w, http.StatusBadRequest, "this sign-in expired; try again")
		return
	}
	var found *store.Passkey
	user, cred, err := h.wa.FinishPasskeyLogin(func(rawID, userHandle []byte) (webauthn.User, error) {
		p, err := h.Store.Passkey(rawID)
		if err != nil || p.Member != string(userHandle) {
			return nil, errors.New("unknown passkey")
		}
		m, err := h.Store.Member(p.Member)
		if err != nil || m.Inactive {
			return nil, errors.New("not a member")
		}
		var c webauthn.Credential
		if err := json.Unmarshal(p.Credential, &c); err != nil {
			return nil, err
		}
		found = p
		return waUser{m: m, creds: []webauthn.Credential{c}}, nil
	}, cer.data, r)
	if err != nil || found == nil {
		h.Log.Info("passkey sign-in refused", "err", err)
		h.jsonError(w, http.StatusForbidden, "this passkey isn't registered here. Sign in once with \"trc open\" to add one")
		return
	}
	member := user.(waUser).m
	if data, err := json.Marshal(cred); err == nil {
		found.Credential = data // the authenticator's new signature count
	}
	found.LastUseTime = h.Now().UTC()
	if err := h.Store.PutPasskey(*found); err != nil {
		h.serverError(w, err)
		return
	}
	if err := h.startSession(w, member.ID); err != nil {
		h.serverError(w, err)
		return
	}
	h.setCookie(w, passkeyCookie, member.ID, 400*24*time.Hour)
	writeJSON(w, map[string]string{"next": cer.next})
}

func (h *Handler) deletePasskey(w http.ResponseWriter, r *http.Request, m *store.Member) {
	id, err := base64.RawURLEncoding.DecodeString(r.PathValue("id"))
	if err == nil {
		err = h.Store.DeletePasskey(m.ID, id)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		h.serverError(w, err)
		return
	}
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

func webauthnMessage(err error) string {
	var pe *protocol.Error
	if errors.As(err, &pe) && pe.Details != "" {
		return pe.Details
	}
	return err.Error()
}

// deviceName guesses a name for a passkey from the browser's user agent,
// e.g. "Safari on macOS", so members can tell their passkeys apart.
func deviceName(ua string) string {
	browser := "Browser"
	for _, b := range []struct{ token, name string }{
		{"Edg/", "Edge"}, {"Firefox/", "Firefox"}, {"Chrome/", "Chrome"}, {"Safari/", "Safari"},
	} {
		if strings.Contains(ua, b.token) {
			browser = b.name
			break
		}
	}
	os := ""
	for _, o := range []struct{ token, name string }{
		{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android"}, {"Mac OS X", "macOS"},
		{"Windows", "Windows"}, {"CrOS", "ChromeOS"}, {"Linux", "Linux"},
	} {
		if strings.Contains(ua, o.token) {
			os = o.name
			break
		}
	}
	if os == "" {
		return browser
	}
	return browser + " on " + os
}

// newWebAuthn configures passkeys for the instance's web URL.
func newWebAuthn(webURL, name string) (*webauthn.WebAuthn, error) {
	u, err := url.Parse(webURL)
	if err != nil {
		return nil, err
	}
	return webauthn.New(&webauthn.Config{
		RPID:          u.Hostname(),
		RPDisplayName: name,
		RPOrigins:     []string{u.Scheme + "://" + u.Host},
	})
}
