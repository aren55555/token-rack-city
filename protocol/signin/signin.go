// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package signin makes and checks sign-in links: short-lived URLs, signed
// with a member's key, that sign a browser in to an instance's web UI.
// "trc open" makes one; the browser then registers a passkey so it can sign
// in on its own later.
//
// A link is
//
//	<web URL>/signin/link?m=<member>&k=<key ID>&t=<unix>&n=<nonce>&p=<path>&s=<signature>
//
// where the nonce and signature are unpadded base64url. The signature
// covers:
//
//	context | len+web URL | len+member | len+key ID | len+path | unix | nonce
//
// The server accepts a link once, within MaxAge of its time.
package signin

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aren55555/token-rack-city/protocol/identity"
)

// Path is the link's path on the web UI.
const Path = "/signin/link"

// MaxAge is how far a link's time may be from the server's clock.
const MaxAge = 5 * time.Minute

const nonceSize = 16

const signContext = "token-rack-city/v1/signin\x00"

// Link is a parsed sign-in link.
type Link struct {
	WebURL string // e.g. https://board.example.com
	Member string // identity ID
	KeyID  string
	Path   string // where to go after signing in; starts with "/"
	Time   time.Time
	Nonce  []byte
	Sig    []byte
}

func (l Link) payload() []byte {
	b := []byte(signContext)
	for _, s := range []string{l.WebURL, l.Member, l.KeyID, l.Path} {
		b = binary.AppendUvarint(b, uint64(len(s)))
		b = append(b, s...)
	}
	b = binary.BigEndian.AppendUint64(b, uint64(l.Time.Unix()))
	return append(b, l.Nonce...)
}

// ValidPath reports whether p is a path on the same site: it starts with a
// single "/" and has no backslashes, so it can't redirect elsewhere.
func ValidPath(p string) bool {
	return strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") && !strings.ContainsAny(p, "\\\r\n")
}

// New returns a signed link for member to the web UI at webURL, going to
// path after signing in.
func New(webURL, member, path string, key ed25519.PrivateKey, now time.Time) (string, error) {
	if path == "" {
		path = "/"
	}
	if !ValidPath(path) {
		return "", fmt.Errorf("signin: bad path %q", path)
	}
	l := Link{
		WebURL: strings.TrimSuffix(webURL, "/"),
		Member: member,
		KeyID:  identity.Fingerprint(key.Public().(ed25519.PublicKey)),
		Path:   path,
		Time:   time.Unix(now.Unix(), 0),
		Nonce:  make([]byte, nonceSize),
	}
	rand.Read(l.Nonce)
	l.Sig = ed25519.Sign(key, l.payload())
	q := url.Values{}
	q.Set("m", l.Member)
	q.Set("k", l.KeyID)
	q.Set("t", strconv.FormatInt(l.Time.Unix(), 10))
	q.Set("n", base64.RawURLEncoding.EncodeToString(l.Nonce))
	q.Set("p", l.Path)
	q.Set("s", base64.RawURLEncoding.EncodeToString(l.Sig))
	return l.WebURL + Path + "?" + q.Encode(), nil
}

// Parse reads a link's query parameters. webURL is the instance's own web
// URL, which the signature covers.
func Parse(webURL string, q url.Values) (Link, error) {
	l := Link{WebURL: strings.TrimSuffix(webURL, "/"), Member: q.Get("m"), KeyID: q.Get("k"), Path: q.Get("p")}
	unix, err := strconv.ParseInt(q.Get("t"), 10, 64)
	if err != nil {
		return l, errors.New("sign-in link has no time")
	}
	l.Time = time.Unix(unix, 0)
	if l.Nonce, err = base64.RawURLEncoding.DecodeString(q.Get("n")); err != nil || len(l.Nonce) != nonceSize {
		return l, errors.New("sign-in link nonce is malformed")
	}
	if l.Sig, err = base64.RawURLEncoding.DecodeString(q.Get("s")); err != nil || len(l.Sig) != ed25519.SignatureSize {
		return l, errors.New("sign-in link signature is malformed")
	}
	if l.Member == "" || l.KeyID == "" {
		return l, errors.New("sign-in link is incomplete")
	}
	if !ValidPath(l.Path) {
		return l, errors.New("sign-in link has a bad path")
	}
	return l, nil
}

// Verify checks the link's signature with pub and that it is within MaxAge
// of now. The caller also checks that pub is the member's current key and
// that the nonce wasn't used before.
func (l Link) Verify(pub ed25519.PublicKey, now time.Time) error {
	if d := now.Sub(l.Time); d > MaxAge || d < -MaxAge {
		if d > 0 {
			return errors.New("this sign-in link has expired; run \"trc open\" again")
		}
		return fmt.Errorf("this sign-in link is from %s in the future; check your computer's clock", (-d).Round(time.Second))
	}
	if identity.Fingerprint(pub) != l.KeyID {
		return errors.New("sign-in link key ID doesn't match the key")
	}
	if !ed25519.Verify(pub, l.payload(), l.Sig) {
		return errors.New("sign-in link signature is wrong")
	}
	return nil
}
