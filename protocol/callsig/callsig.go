// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package callsig signs gRPC calls with a member's Ed25519 key.
//
// Each signed call carries, in metadata, the key ID, a timestamp, a random
// nonce and a signature over:
//
//	context | method | timestamp | nonce | SHA-256 of the request bytes
//
// The hash covers the exact bytes sent. The client encodes deterministically
// and hashes that encoding; the server hashes the bytes it received before
// decoding them, so the check doesn't depend on both sides encoding a
// message the same way.
package callsig

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/aren55555/token-rack-city/protocol/identity"
)

// Metadata keys.
const (
	KeyIDHeader     = "trc-key-id"
	TimeHeader      = "trc-time"
	NonceHeader     = "trc-nonce-bin"
	SignatureHeader = "trc-signature-bin"
)

// MaxSkew is how far a call's timestamp may be from the server's clock.
const MaxSkew = 5 * time.Minute

const nonceSize = 16

const signContext = "token-rack-city/v1/call\x00"

// Payload returns the bytes a call signature covers.
func Payload(method string, unix int64, nonce []byte, body [sha256.Size]byte) []byte {
	b := []byte(signContext)
	b = binary.AppendUvarint(b, uint64(len(method)))
	b = append(b, method...)
	b = binary.BigEndian.AppendUint64(b, uint64(unix))
	b = append(b, nonce...)
	return append(b, body[:]...)
}

// codec encodes protobuf messages deterministically, so the client
// interceptor's hash matches the bytes gRPC sends.
type codec struct{}

var marshalOptions = proto.MarshalOptions{Deterministic: true}

func (codec) Marshal(v any) (mem.BufferSlice, error) {
	m, ok := v.(proto.Message)
	if !ok {
		return nil, fmt.Errorf("callsig: can't encode %T", v)
	}
	b, err := marshalOptions.Marshal(m)
	if err != nil {
		return nil, err
	}
	return mem.BufferSlice{mem.SliceBuffer(b)}, nil
}

func (codec) Unmarshal(data mem.BufferSlice, v any) error {
	m, ok := v.(proto.Message)
	if !ok {
		return fmt.Errorf("callsig: can't decode into %T", v)
	}
	return proto.Unmarshal(data.Materialize(), m)
}

func (codec) Name() string { return "proto" }

// Signer returns the key to sign a call with, or nil to send it unsigned.
type Signer func(method string) ed25519.PrivateKey

// DialOptions returns the options a client needs to sign its calls.
func DialOptions(sign Signer) []grpc.DialOption {
	return []grpc.DialOption{
		grpc.WithDefaultCallOptions(grpc.ForceCodecV2(codec{})),
		grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			key := sign(method)
			if key == nil {
				return invoker(ctx, method, req, reply, cc, opts...)
			}
			m, ok := req.(proto.Message)
			if !ok {
				return fmt.Errorf("callsig: can't sign %T", req)
			}
			body, err := marshalOptions.Marshal(m)
			if err != nil {
				return err
			}
			nonce := make([]byte, nonceSize)
			rand.Read(nonce)
			now := time.Now().Unix()
			sig := ed25519.Sign(key, Payload(method, now, nonce, sha256.Sum256(body)))
			ctx = metadata.AppendToOutgoingContext(ctx,
				KeyIDHeader, identity.Fingerprint(key.Public().(ed25519.PublicKey)),
				TimeHeader, strconv.FormatInt(now, 10),
				NonceHeader, string(nonce),
				SignatureHeader, string(sig),
			)
			return invoker(ctx, method, req, reply, cc, opts...)
		}),
	}
}

// Digests remembers the hash of each request's received bytes until the
// server's interceptor takes it.
type Digests struct {
	m sync.Map // request message pointer -> [32]byte
}

// Codec returns a server codec that records digests.
func (d *Digests) Codec() encoding.CodecV2 { return digestCodec{d} }

// Take returns and forgets the digest of req's received bytes.
func (d *Digests) Take(req any) ([sha256.Size]byte, bool) {
	v, ok := d.m.LoadAndDelete(req)
	if !ok {
		return [sha256.Size]byte{}, false
	}
	return v.([sha256.Size]byte), true
}

type digestCodec struct{ d *Digests }

func (c digestCodec) Marshal(v any) (mem.BufferSlice, error) { return codec{}.Marshal(v) }

func (c digestCodec) Unmarshal(data mem.BufferSlice, v any) error {
	b := data.Materialize()
	if err := (codec{}).Unmarshal(mem.BufferSlice{mem.SliceBuffer(b)}, v); err != nil {
		return err
	}
	c.d.m.Store(v, sha256.Sum256(b))
	return nil
}

func (digestCodec) Name() string { return "proto" }

// Call is a signed call's metadata.
type Call struct {
	KeyID     string
	Unix      int64
	Nonce     []byte
	Signature []byte
}

// ErrUnsigned reports a call without signature metadata.
var ErrUnsigned = errors.New("call is not signed")

// FromContext reads a call's signature metadata.
func FromContext(ctx context.Context) (Call, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	get := func(k string) string {
		if v := md.Get(k); len(v) == 1 {
			return v[0]
		}
		return ""
	}
	c := Call{KeyID: get(KeyIDHeader), Nonce: []byte(get(NonceHeader)), Signature: []byte(get(SignatureHeader))}
	if c.KeyID == "" && len(c.Signature) == 0 {
		return c, ErrUnsigned
	}
	unix, err := strconv.ParseInt(get(TimeHeader), 10, 64)
	if err != nil || len(c.Nonce) != nonceSize || len(c.Signature) != ed25519.SignatureSize {
		return c, errors.New("call signature metadata is malformed")
	}
	c.Unix = unix
	return c, nil
}

// Verify checks the call's signature with pub, and that its timestamp is
// within MaxSkew of now.
func (c Call) Verify(pub ed25519.PublicKey, method string, body [sha256.Size]byte, now time.Time) error {
	if d := now.Sub(time.Unix(c.Unix, 0)); d > MaxSkew || d < -MaxSkew {
		return fmt.Errorf("call timestamp is %s from the server's clock; check your clock", d.Round(time.Second))
	}
	if identity.Fingerprint(pub) != c.KeyID {
		return errors.New("call key ID doesn't match the key")
	}
	if !ed25519.Verify(pub, Payload(method, c.Unix, c.Nonce, body), c.Signature) {
		return errors.New("call signature is invalid")
	}
	return nil
}

// Nonces rejects nonces seen within the last 2×MaxSkew, so a captured call
// can't be replayed. Older calls fail the timestamp check instead.
type Nonces struct {
	mu   sync.Mutex
	seen map[string]time.Time
	last time.Time
}

// Fresh records nonce and reports whether it is new.
func (n *Nonces) Fresh(nonce []byte, now time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.seen == nil {
		n.seen = make(map[string]time.Time)
	}
	if now.Sub(n.last) > MaxSkew {
		for k, t := range n.seen {
			if now.Sub(t) > 2*MaxSkew {
				delete(n.seen, k)
			}
		}
		n.last = now
	}
	if _, ok := n.seen[string(nonce)]; ok {
		return false
	}
	n.seen[string(nonce)] = now
	return true
}
