// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package callsig

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/protocol/identity"
)

type instanceServer struct {
	trcv1.UnimplementedInstanceServiceServer
}

func (instanceServer) GetInstance(context.Context, *trcv1.GetInstanceRequest) (*trcv1.Instance, error) {
	return &trcv1.Instance{Name: "instance"}, nil
}

// serve starts a server whose interceptor verifies against pub and reports
// the result on errs.
func serve(t *testing.T, pub ed25519.PublicKey, nonces *Nonces) (chan error, func(Signer) *grpc.ClientConn) {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	var digests Digests
	errs := make(chan error, 10)
	srv := grpc.NewServer(
		grpc.ForceServerCodecV2(digests.Codec()),
		grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
			body, ok := digests.Take(req)
			if !ok {
				t.Error("no digest recorded for request")
			}
			call, err := FromContext(ctx)
			if err == nil {
				err = call.Verify(pub, info.FullMethod, body, time.Now())
			}
			if err == nil && !nonces.Fresh(call.Nonce, time.Now()) {
				err = errReplay
			}
			errs <- err
			return h(ctx, req)
		}),
	)
	trcv1.RegisterInstanceServiceServer(srv, instanceServer{})
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)
	dial := func(s Signer) *grpc.ClientConn {
		opts := append(DialOptions(s),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }))
		cc, err := grpc.NewClient("passthrough:///bufnet", opts...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cc.Close() })
		return cc
	}
	return errs, dial
}

type replayError struct{}

func (replayError) Error() string { return "replayed nonce" }

var errReplay = replayError{}

func TestSignedCallVerifies(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	errs, dial := serve(t, pub, &Nonces{})
	cc := dial(func(string) ed25519.PrivateKey { return key })
	if _, err := trcv1.NewInstanceServiceClient(cc).GetInstance(context.Background(), &trcv1.GetInstanceRequest{Name: "instance"}); err != nil {
		t.Fatal(err)
	}
	if err := <-errs; err != nil {
		t.Errorf("server rejected a signed call: %v", err)
	}
}

func TestOtherKeyRejected(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(nil)
	_, other, _ := ed25519.GenerateKey(nil)
	errs, dial := serve(t, pub, &Nonces{})
	cc := dial(func(string) ed25519.PrivateKey { return other })
	trcv1.NewInstanceServiceClient(cc).GetInstance(context.Background(), &trcv1.GetInstanceRequest{Name: "instance"})
	if err := <-errs; err == nil {
		t.Error("server accepted a call signed by another key")
	}
}

func TestUnsignedCall(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(nil)
	errs, dial := serve(t, pub, &Nonces{})
	cc := dial(func(string) ed25519.PrivateKey { return nil })
	trcv1.NewInstanceServiceClient(cc).GetInstance(context.Background(), &trcv1.GetInstanceRequest{Name: "instance"})
	if err := <-errs; err != ErrUnsigned {
		t.Errorf("unsigned call: %v, want ErrUnsigned", err)
	}
}

func TestVerifyChecks(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	body := sha256.Sum256([]byte("request"))
	now := time.Now()
	nonce := make([]byte, nonceSize)
	c := Call{
		KeyID: identity.Fingerprint(pub),
		Unix:  now.Unix(),
		Nonce: nonce,
	}
	c.Signature = ed25519.Sign(key, Payload("/m", c.Unix, nonce, body))
	if err := c.Verify(pub, "/m", body, now); err != nil {
		t.Fatal(err)
	}
	if c.Verify(pub, "/other", body, now) == nil {
		t.Error("signature verified for another method")
	}
	if c.Verify(pub, "/m", sha256.Sum256([]byte("changed")), now) == nil {
		t.Error("signature verified for another body")
	}
	if c.Verify(pub, "/m", body, now.Add(MaxSkew+time.Minute)) == nil {
		t.Error("old call accepted")
	}
	if c.Verify(pub, "/m", body, now.Add(-MaxSkew-time.Minute)) == nil {
		t.Error("future call accepted")
	}
	otherPub, _, _ := ed25519.GenerateKey(nil)
	if c.Verify(otherPub, "/m", body, now) == nil {
		t.Error("verified with a key whose ID doesn't match")
	}
}

func TestNonces(t *testing.T) {
	var n Nonces
	now := time.Now()
	a := []byte("aaaaaaaaaaaaaaaa")
	if !n.Fresh(a, now) {
		t.Fatal("first use not fresh")
	}
	if n.Fresh(a, now.Add(time.Minute)) {
		t.Error("replayed nonce accepted")
	}
	// Long after, the entry is pruned; the timestamp check stops replays then.
	n.Fresh([]byte("bbbbbbbbbbbbbbbb"), now.Add(3*MaxSkew))
	if len(n.seen) != 1 {
		t.Errorf("old nonces not pruned: %d left", len(n.seen))
	}
}
