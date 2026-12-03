// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package web

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/protocol/identity"
	"github.com/aren55555/token-rack-city/protocol/record"
	"github.com/aren55555/token-rack-city/protocol/signin"
	"github.com/aren55555/token-rack-city/server/internal/store"
)

// browser keeps cookies between requests to a handler, like a browser.
type browser struct {
	t       *testing.T
	h       http.Handler
	cookies map[string]string
}

func newBrowser(t *testing.T, h http.Handler) *browser {
	return &browser{t: t, h: h, cookies: map[string]string{}}
}

func (b *browser) do(method, path string, body []byte, header ...string) *httptest.ResponseRecorder {
	b.t.Helper()
	req := httptest.NewRequest(method, "https://board.example"+path, bytes.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	for k, v := range b.cookies {
		req.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	rec := httptest.NewRecorder()
	b.h.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c.Value
		}
	}
	return rec
}

func (b *browser) get(path string) (int, string, string) {
	b.t.Helper()
	rec := b.do("GET", path, nil)
	return rec.Code, rec.Body.String(), rec.Header().Get("Location")
}

// member joins the handler's instance with a fresh key.
func member(t *testing.T, h *Handler, name string, owner bool) (*store.Member, ed25519.PrivateKey) {
	t.Helper()
	now := time.Now()
	_, code, err := h.Store.CreateInvite(1, now.Add(time.Hour), owner, now)
	if err != nil {
		t.Fatal(err)
	}
	_, key, _ := ed25519.GenerateKey(nil)
	m, _, err := h.Store.Join(code, identity.Start(key, now), name, now)
	if err != nil {
		t.Fatal(err)
	}
	return m, key
}

func linkPath(t *testing.T, m *store.Member, key ed25519.PrivateKey, path string, at time.Time) string {
	t.Helper()
	link, err := signin.New("https://board.example", m.ID, path, key, at)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(link, "https://board.example")
}

func TestSigninLink(t *testing.T) {
	h, _ := handler(t)
	m, key := member(t, h, "Ada", true)
	b := newBrowser(t, h)

	if code, _, loc := b.get("/overview"); code != http.StatusSeeOther || loc != "/signin?next=%2Foverview" {
		t.Fatalf("signed out: %d → %s", code, loc)
	}
	link := linkPath(t, m, key, "/overview", time.Now())
	code, _, loc := b.get(link)
	if code != http.StatusSeeOther || loc != "/passkey?next=%2Foverview" {
		t.Fatalf("link: %d → %s", code, loc)
	}
	if _, ok := b.cookies["__Host-trc_session"]; !ok {
		t.Fatalf("no session cookie: %v", b.cookies)
	}
	if code, body, _ := b.get("/overview"); code != 200 || !strings.Contains(body, "The board in the last 7 days") {
		t.Errorf("signed in overview: %d", code)
	}

	// Used once only, and only as signed.
	other := newBrowser(t, h)
	if code, body, _ := other.get(link); code != http.StatusForbidden || !strings.Contains(body, "already used") {
		t.Errorf("reused link: %d", code)
	}
	tampered := strings.Replace(linkPath(t, m, key, "/overview", time.Now()), "overview", "compare", 1)
	if code, _, _ := other.get(tampered); code != http.StatusForbidden {
		t.Errorf("tampered link: %d", code)
	}
	if code, body, _ := other.get(linkPath(t, m, key, "/", time.Now().Add(-10*time.Minute))); code != http.StatusForbidden || !strings.Contains(body, "expired") {
		t.Errorf("old link: %d", code)
	}
	// A key the board doesn't know (e.g. rotated away) is refused.
	_, stranger, _ := ed25519.GenerateKey(nil)
	if code, _, _ := other.get(linkPath(t, m, stranger, "/", time.Now())); code != http.StatusForbidden {
		t.Errorf("unknown key: %d", code)
	}
	if len(other.cookies) != 0 {
		t.Errorf("failed links set cookies: %v", other.cookies)
	}

	// A browser that has this member's passkey goes straight to the page.
	b.cookies["__Host-trc_passkey"] = m.ID
	if _, _, loc := b.get(linkPath(t, m, key, "/compare", time.Now())); loc != "/compare" {
		t.Errorf("with a passkey: → %s", loc)
	}

	// Signing out, and cross-site posts are refused.
	if rec := b.do("POST", "/signout", nil, "Origin", "https://evil.example", "Sec-Fetch-Site", "cross-site"); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site sign-out: %d", rec.Code)
	}
	if rec := b.do("POST", "/signout", nil, "Origin", "https://board.example", "Sec-Fetch-Site", "same-origin"); rec.Code != http.StatusSeeOther {
		t.Errorf("sign-out: %d", rec.Code)
	}
	if code, _, _ := b.get("/overview"); code != http.StatusSeeOther {
		t.Error("still signed in after signing out")
	}
}

func report(t *testing.T, h *Handler, m *store.Member, hour time.Time, model string, output int64) {
	t.Helper()
	r := &trcv1.HourRecord{HourTime: timestamppb.New(hour), Counts: []*trcv1.HourRecord_Count{
		{Tool: "claude-code", Model: model, TokenType: trcv1.TokenType_INPUT, Count: output / 10},
		{Tool: "claude-code", Model: model, TokenType: trcv1.TokenType_OUTPUT, Count: output},
	}}
	record.Normalize(r)
	if _, err := h.Store.Report(m.ID, "dev1", []*trcv1.HourRecord{r}, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestPages(t *testing.T) {
	h, _ := handler(t)
	ada, key := member(t, h, "Ada", true)
	bob, _ := member(t, h, "Bob <script>", false)
	now := time.Now().Truncate(time.Hour)
	report(t, h, ada, now, "claude-opus-4-7-20260416", 1_500_000)
	report(t, h, bob, now.Add(-2*time.Hour), "gpt-5.1-codex", 2_000)
	report(t, h, bob, now.Add(-40*24*time.Hour), "gpt-5.1-codex", 7_000)

	b := newBrowser(t, h)
	b.cookies["__Host-trc_passkey"] = ada.ID
	b.get(linkPath(t, ada, key, "/", time.Now()))

	for _, tc := range []struct {
		path string
		want []string
	}{
		{"/", []string{">1.5<", "Bob &lt;script&gt;", "Claude Opus 4.7", "GPT-5.1 Codex", ">01<", ">02<", "1.5</span> racks of output tokens across the board in the last 7 days", "Output (racks)",
			"favicon.svg", `alt="token-rack-city"`, ">Mayor<", ">New in Town<", "A rack is a million tokens."}},
		{"/?metric=tokens&period=24h", []string{">1.6<", "All tokens"}},
		{"/?metric=cost", []string{"Cost leaves out models without a known price", "$0.00"}},
		{"/?period=1y", []string{">0.009<"}},
		{"/overview", []string{"2 of 2 members active", "Claude Opus 4.7", "claude-code", "by hour of day"}},
		{"/members/" + bob.ID, []string{"Bob &lt;script&gt;", "GPT-5.1 Codex", "the last 52 weeks", "Compare with you"}},
		{"/members/" + bob.ID + "?period=1y&metric=input", []string{"0.0009 racks"}},
		{"/compare?m=" + ada.ID + "&m=" + bob.ID, []string{"Ada", "Bob &lt;script&gt;", `class="s1"`, "polyline"}},
		{"/account", []string{"No passkeys yet", "Sign out"}},
		{"/invites", []string{"Create invite", "Outstanding"}},
	} {
		code, body, loc := b.get(tc.path)
		if code != 200 {
			t.Errorf("%s: %d → %s", tc.path, code, loc)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %q", tc.path, w)
			}
		}
		if strings.Contains(body, "<script>") && !strings.Contains(body, `<script src="/static/app.js`) {
			t.Errorf("%s has an unescaped script", tc.path)
		}
	}
	if code, _, _ := b.get("/members/nobody"); code != 404 {
		t.Errorf("unknown member: %d", code)
	}

	// Only the owner manages invites.
	bb := newBrowser(t, h)
	_, bobKey := member(t, h, "Cy", false)
	cy, _ := h.Store.MemberByKey(identity.Fingerprint(bobKey.Public().(ed25519.PublicKey)))
	bb.get(linkPath(t, cy, bobKey, "/", time.Now()))
	if code, _, _ := bb.get("/invites"); code != http.StatusForbidden {
		t.Errorf("member's /invites: %d", code)
	}

	// The owner creates and revokes an invite.
	rec := b.do("POST", "/invites", []byte("uses=3&days=2"), "Content-Type", "application/x-www-form-urlencoded")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "https://board.example/join/") {
		t.Fatalf("create invite: %d\n%s", rec.Code, rec.Body.String())
	}
	invs, _ := h.Store.Invites(time.Now())
	var made *store.Invite
	for _, inv := range invs {
		if inv.MaxUses == 3 {
			made = &inv
		}
	}
	if made == nil {
		t.Fatal("invite not stored")
	}
	if rec := b.do("POST", "/invites/"+made.ID+"/delete", nil); rec.Code != http.StatusSeeOther {
		t.Errorf("revoke: %d", rec.Code)
	}
	if _, err := h.Store.Invite(made.ID); err == nil {
		t.Error("invite not revoked")
	}
	if rec := b.do("POST", "/invites", []byte("uses=0&days=2"), "Content-Type", "application/x-www-form-urlencoded"); !strings.Contains(rec.Body.String(), "Uses must be") {
		t.Error("bad invite accepted")
	}
}

// authenticator is a software passkey.
type authenticator struct {
	key    *ecdsa.PrivateKey
	credID []byte
	user   []byte
	count  uint32
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func clientData(t *testing.T, typ, challenge string) []byte {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"type": typ, "challenge": challenge, "origin": "https://board.example"})
	return b
}

func (a *authenticator) authData(attested bool) []byte {
	rp := sha256.Sum256([]byte("board.example"))
	flags := byte(0x01 | 0x04) // user present, verified
	if attested {
		flags |= 0x40
	}
	a.count++
	d := append(rp[:], flags)
	d = binary.BigEndian.AppendUint32(d, a.count)
	if attested {
		d = append(d, make([]byte, 16)...) // AAGUID
		d = binary.BigEndian.AppendUint16(d, uint16(len(a.credID)))
		d = append(d, a.credID...)
		pub := a.key.PublicKey
		raw, _ := pub.Bytes() // uncompressed point: 0x04 | x | y
		cose, _ := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: raw[1:33], -3: raw[33:]})
		d = append(d, cose...)
	}
	return d
}

func (a *authenticator) create(t *testing.T, options []byte) []byte {
	t.Helper()
	var opts struct {
		PublicKey struct {
			Challenge string `json:"challenge"`
			User      struct {
				ID string `json:"id"`
			} `json:"user"`
			RP struct {
				ID string `json:"id"`
			} `json:"rp"`
			AuthenticatorSelection struct {
				ResidentKey string `json:"residentKey"`
			} `json:"authenticatorSelection"`
		} `json:"publicKey"`
	}
	if err := json.Unmarshal(options, &opts); err != nil {
		t.Fatalf("%v: %s", err, options)
	}
	if opts.PublicKey.RP.ID != "board.example" || opts.PublicKey.AuthenticatorSelection.ResidentKey != "required" {
		t.Errorf("creation options: %s", options)
	}
	a.user, _ = base64.RawURLEncoding.DecodeString(opts.PublicKey.User.ID)
	att, _ := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": a.authData(true)})
	body, _ := json.Marshal(map[string]any{
		"id": b64(a.credID), "rawId": b64(a.credID), "type": "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64(clientData(t, "webauthn.create", opts.PublicKey.Challenge)),
			"attestationObject": b64(att),
		},
	})
	return body
}

func (a *authenticator) get(t *testing.T, options []byte) []byte {
	t.Helper()
	var opts struct {
		PublicKey struct {
			Challenge string `json:"challenge"`
		} `json:"publicKey"`
	}
	if err := json.Unmarshal(options, &opts); err != nil {
		t.Fatalf("%v: %s", err, options)
	}
	cd := clientData(t, "webauthn.get", opts.PublicKey.Challenge)
	ad := a.authData(false)
	h := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte(nil), ad...), h[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"id": b64(a.credID), "rawId": b64(a.credID), "type": "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64(cd),
			"authenticatorData": b64(ad),
			"signature":         b64(sig),
			"userHandle":        b64(a.user),
		},
	})
	return body
}

func TestPasskeys(t *testing.T) {
	h, _ := handler(t)
	m, key := member(t, h, "Ada", true)
	b := newBrowser(t, h)
	b.get(linkPath(t, m, key, "/overview", time.Now()))
	if code, body, _ := b.get("/passkey?next=/overview"); code != 200 || !strings.Contains(body, `id="passkey-add"`) {
		t.Fatalf("passkey page: %d", code)
	}

	pk, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	a := &authenticator{key: pk, credID: []byte("credential-1")}
	json := []string{"Content-Type", "application/json", "Origin", "https://board.example", "Sec-Fetch-Site", "same-origin"}
	rec := b.do("POST", "/passkey/begin?next=/overview", []byte("{}"), json...)
	if rec.Code != 200 {
		t.Fatalf("register begin: %d %s", rec.Code, rec.Body.String())
	}
	created := a.create(t, rec.Body.Bytes())
	rec = b.do("POST", "/passkey/finish", created, json...)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"next":"/overview"`) {
		t.Fatalf("register finish: %d %s", rec.Code, rec.Body.String())
	}
	if string(a.user) != m.ID {
		t.Errorf("user handle = %q, want the member ID", a.user)
	}
	ps, _ := h.Store.Passkeys(m.ID)
	if len(ps) != 1 || ps[0].Name == "" {
		t.Fatalf("passkeys = %+v", ps)
	}
	if b.cookies["__Host-trc_passkey"] != m.ID {
		t.Error("no passkey cookie")
	}
	// The ceremony can't be replayed.
	if rec := b.do("POST", "/passkey/finish", created, json...); rec.Code != http.StatusBadRequest {
		t.Errorf("replayed registration: %d", rec.Code)
	}

	// Sign in with it from a fresh browser.
	nb := newBrowser(t, h)
	rec = nb.do("POST", "/signin/passkey/begin?next=/compare", []byte("{}"), json...)
	if rec.Code != 200 {
		t.Fatalf("login begin: %d %s", rec.Code, rec.Body.String())
	}
	rec = nb.do("POST", "/signin/passkey/finish", a.get(t, rec.Body.Bytes()), json...)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"next":"/compare"`) {
		t.Fatalf("login finish: %d %s", rec.Code, rec.Body.String())
	}
	if code, _, _ := nb.get("/compare"); code != 200 {
		t.Errorf("signed in with a passkey, /compare = %d", code)
	}
	ps, _ = h.Store.Passkeys(m.ID)
	if ps[0].LastUseTime.IsZero() {
		t.Error("last use not recorded")
	}

	// A wrong signature doesn't sign in.
	bad := newBrowser(t, h)
	rec = bad.do("POST", "/signin/passkey/begin", []byte("{}"), json...)
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	forged := &authenticator{key: other, credID: a.credID, user: a.user, count: a.count}
	rec = bad.do("POST", "/signin/passkey/finish", forged.get(t, rec.Body.Bytes()), json...)
	if rec.Code != http.StatusForbidden {
		t.Errorf("forged passkey: %d", rec.Code)
	}
	if code, _, _ := bad.get("/compare"); code != http.StatusSeeOther {
		t.Error("forged passkey signed in")
	}

	// Removing it on the account page.
	rec = b.do("POST", "/account/passkeys/"+b64(a.credID)+"/delete", nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("remove: %d", rec.Code)
	}
	if ps, _ := h.Store.Passkeys(m.ID); len(ps) != 0 {
		t.Error("passkey not removed")
	}
}

func TestDeviceName(t *testing.T) {
	for ua, want := range map[string]string{
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15": "Safari on macOS",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36 Edg/131.0": "Edge on Windows",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Version/18.0 Mobile Safari/604.1":          "Safari on iPhone",
		"Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0":                                                "Firefox on Linux",
		"curl/8": "Browser",
	} {
		if got := deviceName(ua); got != want {
			t.Errorf("deviceName(%q) = %q, want %q", ua, got, want)
		}
	}
}
