// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package api

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/protocol/transfer"
)

const (
	// TransferTTL is how long a key transfer lasts.
	TransferTTL = 10 * time.Minute
	// maxTransfers bounds outstanding transfers, which anyone can create.
	maxTransfers = 1000
	// maxSealed bounds a sealed identity's size.
	maxSealed = 64 << 10
)

// transfers holds key transfers in memory only: they last minutes, and a
// restart just means starting the transfer again.
type transfers struct {
	mu sync.Mutex
	m  map[string]*trcv1.KeyTransfer
}

var transferIDEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// sweep drops expired transfers. Callers hold mu. Handlers return copies,
// since gRPC encodes the response after the lock is released.
func (t *transfers) sweep(now time.Time) {
	for id, kt := range t.m {
		if !now.Before(kt.GetExpireTime().AsTime()) {
			delete(t.m, id)
		}
	}
}

func (s *Server) CreateKeyTransfer(_ context.Context, req *trcv1.CreateKeyTransferRequest) (*trcv1.KeyTransfer, error) {
	pub := req.GetKeyTransfer().GetReceiverPublicKey()
	if len(pub) != transfer.KeySize {
		return nil, status.Errorf(codes.InvalidArgument, "receiver_public_key must be %d bytes", transfer.KeySize)
	}
	now := s.now()
	t := &s.transfers
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		t.m = map[string]*trcv1.KeyTransfer{}
	}
	t.sweep(now)
	if len(t.m) >= maxTransfers {
		return nil, status.Error(codes.ResourceExhausted, "too many key transfers in progress; try again in a few minutes")
	}
	b := make([]byte, transfer.IDBytes)
	rand.Read(b)
	kt := &trcv1.KeyTransfer{
		Name:              "keyTransfers/" + transferIDEncoding.EncodeToString(b),
		ReceiverPublicKey: pub,
		ExpireTime:        timestamppb.New(now.Add(TransferTTL)),
	}
	t.m[kt.Name] = kt
	return proto.Clone(kt).(*trcv1.KeyTransfer), nil
}

func (s *Server) getTransfer(name string) (*trcv1.KeyTransfer, error) {
	if !strings.HasPrefix(name, "keyTransfers/") {
		return nil, status.Errorf(codes.InvalidArgument, "%q is not a key transfer name", name)
	}
	t := &s.transfers
	t.sweep(s.now())
	kt, ok := t.m[name]
	if !ok {
		return nil, status.Error(codes.NotFound, "no such key transfer; it may have expired")
	}
	return kt, nil
}

func (s *Server) GetKeyTransfer(_ context.Context, req *trcv1.GetKeyTransferRequest) (*trcv1.KeyTransfer, error) {
	s.transfers.mu.Lock()
	defer s.transfers.mu.Unlock()
	kt, err := s.getTransfer(req.GetName())
	if err != nil {
		return nil, err
	}
	return proto.Clone(kt).(*trcv1.KeyTransfer), nil
}

func (s *Server) SealKeyTransfer(ctx context.Context, req *trcv1.SealKeyTransferRequest) (*trcv1.KeyTransfer, error) {
	if len(req.GetSenderPublicKey()) != transfer.KeySize || len(req.GetSealedIdentity()) == 0 || len(req.GetSealedIdentity()) > maxSealed {
		return nil, status.Error(codes.InvalidArgument, "sender_public_key or sealed_identity is malformed")
	}
	s.transfers.mu.Lock()
	defer s.transfers.mu.Unlock()
	kt, err := s.getTransfer(req.GetName())
	if err != nil {
		return nil, err
	}
	if len(kt.GetSealedIdentity()) > 0 {
		return nil, status.Error(codes.FailedPrecondition, "this key transfer was already sealed")
	}
	kt.SenderPublicKey = req.GetSenderPublicKey()
	kt.SealedIdentity = req.GetSealedIdentity()
	s.log.Info("key transfer sealed", "member", caller(ctx).ID)
	return proto.Clone(kt).(*trcv1.KeyTransfer), nil
}
