// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package api

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/aren55555/token-rack-city/protocol/callsig"
	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/protocol/identity"
	"github.com/aren55555/token-rack-city/server/internal/store"
)

// How each method is authenticated.
type authKind int

const (
	// memberAuth calls are signed by an active member's current key.
	memberAuth authKind = iota
	// anonymous calls need no signature; they're rate limited per address.
	anonymous
	// chainAuth calls are signed by the current key of the chain in the
	// request: joining, and rotating to a key the instance doesn't know yet.
	chainAuth
)

var methodAuth = map[string]authKind{
	trcv1.InstanceService_GetInstance_FullMethodName:          anonymous,
	trcv1.InstanceService_JoinInstance_FullMethodName:         chainAuth,
	trcv1.MemberService_RotateMemberKey_FullMethodName:        chainAuth,
	trcv1.KeyTransferService_CreateKeyTransfer_FullMethodName: anonymous,
	trcv1.KeyTransferService_GetKeyTransfer_FullMethodName:    anonymous,
}

type ctxKey int

const (
	memberCtx ctxKey = iota
	chainCtx
)

// caller returns the authenticated member of a memberAuth call.
func caller(ctx context.Context) *store.Member {
	m, _ := ctx.Value(memberCtx).(*store.Member)
	return m
}

// callerChain returns the verified chain of a chainAuth call.
func callerChain(ctx context.Context) identity.Chain {
	c, _ := ctx.Value(chainCtx).(identity.Chain)
	return c
}

// chainRequest is a request that carries a key chain.
type chainRequest interface{ GetKeyChain() *trcv1.KeyChain }

func (s *Server) interceptor(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	body, ok := s.digests.Take(req)
	if !ok {
		return nil, status.Error(codes.Internal, "request digest missing")
	}
	now := s.now()
	kind := methodAuth[info.FullMethod]
	if kind == anonymous {
		if !s.limits.allow("addr:"+peerHost(ctx), now, anonymousRate) {
			return nil, status.Error(codes.ResourceExhausted, "too many requests; slow down")
		}
		return handler(ctx, req)
	}

	call, err := callsig.FromContext(ctx)
	if errors.Is(err, callsig.ErrUnsigned) {
		return nil, status.Error(codes.Unauthenticated, "this call must be signed with your key")
	}
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, err.Error())
	}
	if !s.limits.allow("key:"+call.KeyID, now, memberRate) {
		return nil, status.Error(codes.ResourceExhausted, "too many requests; slow down")
	}

	switch kind {
	case chainAuth:
		// Anyone can make a new key per attempt, so also limit by address:
		// joining is where invite codes could be guessed.
		if !s.limits.allow("addr:"+peerHost(ctx), now, anonymousRate) {
			return nil, status.Error(codes.ResourceExhausted, "too many requests; slow down")
		}
		cr, ok := req.(chainRequest)
		if !ok {
			return nil, status.Error(codes.Internal, "method has no key chain")
		}
		chain := identity.FromProto(cr.GetKeyChain())
		if err := chain.Verify(); err != nil {
			return nil, status.Error(codes.InvalidArgument, "key chain: "+err.Error())
		}
		if err := call.Verify(chain.Current().PublicKey, info.FullMethod, body, now); err != nil {
			return nil, status.Error(codes.Unauthenticated, err.Error())
		}
		ctx = context.WithValue(ctx, chainCtx, chain)
	default:
		m, err := s.store.MemberByKey(call.KeyID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nil, status.Error(codes.PermissionDenied, "your key isn't a member of this instance; join with an invite first")
		case err != nil:
			return nil, status.Error(codes.Internal, err.Error())
		case m.Inactive:
			return nil, status.Error(codes.PermissionDenied, "you left this instance or were removed")
		}
		cur := m.Chain.Current().PublicKey
		if identity.Fingerprint(cur) != call.KeyID {
			return nil, status.Error(codes.PermissionDenied, "this key was rotated away; import your current key with \"trc key import\"")
		}
		if err := call.Verify(cur, info.FullMethod, body, now); err != nil {
			return nil, status.Error(codes.Unauthenticated, err.Error())
		}
		ctx = context.WithValue(ctx, memberCtx, m)
	}
	if !s.nonces.Fresh(call.Nonce, now) {
		return nil, status.Error(codes.Unauthenticated, "call was replayed")
	}
	return handler(ctx, req)
}

func peerHost(ctx context.Context) string {
	p, ok := peer.FromContext(ctx)
	if !ok || p.Addr == nil {
		return "unknown"
	}
	host, _, err := net.SplitHostPort(p.Addr.String())
	if err != nil {
		return p.Addr.String()
	}
	return host
}

// rate is a token bucket's refill rate and size.
type rate struct {
	perSecond float64
	burst     float64
}

var (
	// memberRate allows a first push of a year of hours (20 requests) at
	// once, then a steady trickle.
	memberRate    = rate{perSecond: 2, burst: 60}
	anonymousRate = rate{perSecond: 1, burst: 20}
)

// limiter keeps a token bucket per key.
type limiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	swept   time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

func (l *limiter) allow(key string, now time.Time, r rate) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buckets == nil {
		l.buckets = map[string]*bucket{}
	}
	if now.Sub(l.swept) > time.Minute {
		for k, b := range l.buckets {
			if now.Sub(b.last) > 10*time.Minute {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: r.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens = min(r.burst, b.tokens+now.Sub(b.last).Seconds()*r.perSecond)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
