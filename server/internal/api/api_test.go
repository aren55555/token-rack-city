// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package api

import (
	"context"
	"crypto/ed25519"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/aren55555/token-rack-city/protocol/callsig"
	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/protocol/identity"
	"github.com/aren55555/token-rack-city/protocol/record"
	"github.com/aren55555/token-rack-city/protocol/transfer"
	"github.com/aren55555/token-rack-city/server/internal/store"
)

type env struct {
	t      *testing.T
	st     *store.Store
	srv    *Server
	lis    *bufconn.Listener
	owner  *person
	invite string // a fresh invite code made by the owner's store call
}

// person is an identity with signed clients.
type person struct {
	key   ed25519.PrivateKey
	chain identity.Chain
	inst  trcv1.InstanceServiceClient
	mem   trcv1.MemberServiceClient
	inv   trcv1.InviteServiceClient
	use   trcv1.UsageServiceClient
	kt    trcv1.KeyTransferServiceClient
}

func (p *person) id() string     { return p.chain.ID() }
func (p *person) member() string { return "members/" + p.id() }

func newEnv(t *testing.T, policy store.LeavePolicy) *env {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	cfg := store.Config{DisplayName: "Test Board", WebURL: "https://board.example", LeavePolicy: policy, DiskBudget: store.MinDiskBudget}
	if err := store.Init(dir, cfg); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	lis := bufconn.Listen(1 << 20)
	g := srv.Register()
	go g.Serve(lis)
	t.Cleanup(g.Stop)
	e := &env{t: t, st: st, srv: srv, lis: lis}
	_, code, err := st.CreateInvite(1, time.Now().Add(time.Hour), true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	e.owner = e.person()
	e.join(e.owner, code, "Owner")
	return e
}

func (e *env) person() *person {
	e.t.Helper()
	_, k, _ := ed25519.GenerateKey(nil)
	p := &person{key: k, chain: identity.Start(k, time.Now())}
	e.dial(p, func(string) ed25519.PrivateKey { return p.key })
	return p
}

func (e *env) dial(p *person, sign callsig.Signer) {
	opts := append(callsig.DialOptions(sign),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return e.lis.DialContext(ctx) }))
	cc, err := grpc.NewClient("passthrough:///bufnet", opts...)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { cc.Close() })
	p.inst = trcv1.NewInstanceServiceClient(cc)
	p.mem = trcv1.NewMemberServiceClient(cc)
	p.inv = trcv1.NewInviteServiceClient(cc)
	p.use = trcv1.NewUsageServiceClient(cc)
	p.kt = trcv1.NewKeyTransferServiceClient(cc)
}

var ctx = context.Background()

func (e *env) join(p *person, code, name string) *trcv1.Member {
	e.t.Helper()
	resp, err := p.inst.JoinInstance(ctx, &trcv1.JoinInstanceRequest{Name: "instance", InviteCode: code, KeyChain: p.chain.Proto(), DisplayName: name})
	if err != nil {
		e.t.Fatalf("join %s: %v", name, err)
	}
	return resp.GetMember()
}

// member creates an invite as the owner and joins a new person with it.
func (e *env) member(name string) *person {
	e.t.Helper()
	inv, err := e.owner.inv.CreateInvite(ctx, &trcv1.CreateInviteRequest{Invite: &trcv1.Invite{}})
	if err != nil {
		e.t.Fatal(err)
	}
	p := e.person()
	e.join(p, inv.GetCode(), name)
	return p
}

func wantCode(t *testing.T, err error, code codes.Code, what string) {
	t.Helper()
	if status.Code(err) != code {
		t.Errorf("%s: got %v, want %s", what, err, code)
	}
}

func TestGetInstanceAnonymous(t *testing.T) {
	e := newEnv(t, store.DeleteData)
	anon := &person{}
	e.dial(anon, func(string) ed25519.PrivateKey { return nil })
	inst, err := anon.inst.GetInstance(ctx, &trcv1.GetInstanceRequest{Name: "instance"})
	if err != nil {
		t.Fatal(err)
	}
	if inst.DisplayName != "Test Board" || inst.MemberCount != 1 || inst.Owner != e.owner.member() || inst.LeavePolicy != trcv1.Instance_DELETE_DATA {
		t.Errorf("instance = %v", inst)
	}
	_, err = anon.mem.ListMembers(ctx, &trcv1.ListMembersRequest{})
	wantCode(t, err, codes.Unauthenticated, "unsigned ListMembers")
}

func TestJoin(t *testing.T) {
	e := newEnv(t, store.DeleteData)
	inv, err := e.owner.inv.CreateInvite(ctx, &trcv1.CreateInviteRequest{Invite: &trcv1.Invite{MaxUses: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if inv.Uri != "https://board.example/join/"+inv.Code {
		t.Errorf("invite URI = %q", inv.Uri)
	}

	p := e.person()
	_, err = p.inst.JoinInstance(ctx, &trcv1.JoinInstanceRequest{Name: "instance", KeyChain: p.chain.Proto(), DisplayName: "P"})
	wantCode(t, err, codes.PermissionDenied, "join without a code")
	_, err = p.inst.JoinInstance(ctx, &trcv1.JoinInstanceRequest{Name: "instance", InviteCode: inv.Code, KeyChain: p.chain.Proto(), DisplayName: "  "})
	wantCode(t, err, codes.InvalidArgument, "join with a blank name")

	// Signed by a key other than the chain's.
	imposter := e.person()
	_, err = imposter.inst.JoinInstance(ctx, &trcv1.JoinInstanceRequest{Name: "instance", InviteCode: inv.Code, KeyChain: p.chain.Proto(), DisplayName: "P"})
	wantCode(t, err, codes.Unauthenticated, "join signed by another key")

	m := e.join(p, inv.Code, "  Pat ")
	if m.Name != p.member() || m.DisplayName != "Pat" || m.Owner {
		t.Errorf("member = %v", m)
	}
	// The same identity from a second device: no code needed.
	second := &person{key: p.key, chain: p.chain}
	e.dial(second, func(string) ed25519.PrivateKey { return p.key })
	if again := e.join(second, "", ""); again.DisplayName != "Pat" {
		t.Errorf("rejoin = %v", again)
	}
	_, err = e.person().inst.JoinInstance(ctx, &trcv1.JoinInstanceRequest{Name: "instance", InviteCode: inv.Code, KeyChain: e.person().chain.Proto(), DisplayName: "Q"})
	wantCode(t, err, codes.Unauthenticated, "join with a chain the caller doesn't hold")
}

func TestInvitesOwnerOnly(t *testing.T) {
	e := newEnv(t, store.DeleteData)
	p := e.member("P")
	_, err := p.inv.CreateInvite(ctx, &trcv1.CreateInviteRequest{Invite: &trcv1.Invite{}})
	wantCode(t, err, codes.PermissionDenied, "member creating an invite")

	inv, err := e.owner.inv.CreateInvite(ctx, &trcv1.CreateInviteRequest{Invite: &trcv1.Invite{
		MaxUses:    5,
		Expiration: &trcv1.Invite_Ttl{Ttl: durationpb.New(48 * time.Hour)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := inv.GetExpireTime().AsTime(); time.Until(got) < 47*time.Hour || time.Until(got) > 49*time.Hour {
		t.Errorf("expire time = %v", got)
	}
	list, err := e.owner.inv.ListInvites(ctx, &trcv1.ListInvitesRequest{})
	if err != nil || len(list.Invites) != 1 || list.Invites[0].Code != "" {
		t.Fatalf("list = %v, %v (codes must not be listed)", list, err)
	}
	if _, err := e.owner.inv.DeleteInvite(ctx, &trcv1.DeleteInviteRequest{Name: inv.Name}); err != nil {
		t.Fatal(err)
	}
	_, err = e.person().inst.JoinInstance(ctx, &trcv1.JoinInstanceRequest{Name: "instance", InviteCode: inv.Code})
	if err == nil {
		t.Error("joined with a revoked invite")
	}
	_, err = e.owner.inv.CreateInvite(ctx, &trcv1.CreateInviteRequest{Invite: &trcv1.Invite{
		Expiration: &trcv1.Invite_Ttl{Ttl: durationpb.New(365 * 24 * time.Hour)},
	}})
	wantCode(t, err, codes.InvalidArgument, "invite lasting a year")
}

func signed(t *testing.T, p *person, device string, hour time.Time, output int64) *trcv1.HourRecord {
	t.Helper()
	r := &trcv1.HourRecord{HourTime: timestamppb.New(hour), Counts: []*trcv1.HourRecord_Count{
		{Tool: "claude-code", Model: "m", TokenType: trcv1.TokenType_OUTPUT, Count: output},
	}}
	if err := record.Sign(p.key, p.id(), device, r); err != nil {
		t.Fatal(err)
	}
	return r
}

func (e *env) output(p *person) int64 {
	tot, err := e.st.Totals(time.Time{}, time.Now().Add(2*time.Hour))
	if err != nil {
		e.t.Fatal(err)
	}
	return tot[store.TotalKey{Member: p.id(), Tool: "claude-code", Model: "m", Type: trcv1.TokenType_OUTPUT}]
}

func TestReportUsage(t *testing.T) {
	e := newEnv(t, store.DeleteData)
	p := e.member("P")
	h := time.Now().Truncate(time.Hour)
	dev := p.member() + "/devices/laptop"
	resp, err := p.use.ReportUsage(ctx, &trcv1.ReportUsageRequest{Device: dev, Records: []*trcv1.HourRecord{
		signed(t, p, "laptop", h, 10), signed(t, p, "laptop", h.Add(-time.Hour), 5),
	}})
	if err != nil || resp.AcceptedCount != 2 {
		t.Fatalf("report = %v, %v", resp, err)
	}
	if got := e.output(p); got != 15 {
		t.Errorf("stored output = %d", got)
	}

	_, err = p.use.ReportUsage(ctx, &trcv1.ReportUsageRequest{Device: dev, Records: []*trcv1.HourRecord{signed(t, p, "desktop", h, 99)}})
	wantCode(t, err, codes.InvalidArgument, "record signed for another device")
	forged := signed(t, p, "laptop", h, 99)
	forged.Counts[0].Count = 1000
	_, err = p.use.ReportUsage(ctx, &trcv1.ReportUsageRequest{Device: dev, Records: []*trcv1.HourRecord{forged}})
	wantCode(t, err, codes.InvalidArgument, "record altered after signing")
	_, err = e.owner.use.ReportUsage(ctx, &trcv1.ReportUsageRequest{Device: dev, Records: []*trcv1.HourRecord{signed(t, e.owner, "laptop", h, 1)}})
	wantCode(t, err, codes.PermissionDenied, "reporting into another member's device")
	_, err = p.use.ReportUsage(ctx, &trcv1.ReportUsageRequest{Device: p.member() + "/devices/Bad_ID", Records: []*trcv1.HourRecord{signed(t, p, "Bad_ID", h, 1)}})
	wantCode(t, err, codes.InvalidArgument, "invalid device ID")

	resp, err = p.use.ReportUsage(ctx, &trcv1.ReportUsageRequest{Device: dev, Records: []*trcv1.HourRecord{signed(t, p, "laptop", h, 4)}})
	if err != nil || len(resp.RejectedHourTimes) != 1 {
		t.Errorf("shrinking report = %v, %v", resp, err)
	}
	d, err := p.use.GetDevice(ctx, &trcv1.GetDeviceRequest{Name: dev})
	if err != nil || d.LastReportTime == nil {
		t.Errorf("device = %v, %v", d, err)
	}
	m, _ := p.mem.GetMember(ctx, &trcv1.GetMemberRequest{Name: p.member()})
	if m.GetLastReportTime() == nil {
		t.Error("member has no last report time")
	}
}

func TestRotateKey(t *testing.T) {
	e := newEnv(t, store.DeleteData)
	p := e.member("P")
	_, next, _ := ed25519.GenerateKey(nil)
	rotated, err := p.chain.Rotate(p.key, next, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	newP := &person{key: next, chain: rotated}
	e.dial(newP, func(string) ed25519.PrivateKey { return next })
	if _, err := newP.mem.RotateMemberKey(ctx, &trcv1.RotateMemberKeyRequest{Name: p.member(), KeyChain: rotated.Proto()}); err != nil {
		t.Fatal(err)
	}
	_, err = p.mem.ListMembers(ctx, &trcv1.ListMembersRequest{})
	wantCode(t, err, codes.PermissionDenied, "call with a rotated-away key")
	if err != nil && !strings.Contains(err.Error(), "rotated away") {
		t.Errorf("error doesn't explain the rotation: %v", err)
	}
	if _, err := newP.mem.ListMembers(ctx, &trcv1.ListMembersRequest{}); err != nil {
		t.Errorf("call with the new key: %v", err)
	}
	_, err = p.inst.JoinInstance(ctx, &trcv1.JoinInstanceRequest{Name: "instance", KeyChain: p.chain.Proto()})
	wantCode(t, err, codes.PermissionDenied, "rejoin from a device with the old key")

	// Someone else can't hijack the member by "rotating" to their chain.
	stranger := e.person()
	_, err = stranger.mem.RotateMemberKey(ctx, &trcv1.RotateMemberKeyRequest{Name: p.member(), KeyChain: stranger.chain.Proto()})
	wantCode(t, err, codes.PermissionDenied, "rotating someone else's member")
}

// Joining from a device that rotated first applies the rotation.
func TestJoinAppliesNewerChain(t *testing.T) {
	e := newEnv(t, store.DeleteData)
	p := e.member("P")
	_, next, _ := ed25519.GenerateKey(nil)
	rotated, _ := p.chain.Rotate(p.key, next, time.Now())
	newP := &person{key: next, chain: rotated}
	e.dial(newP, func(string) ed25519.PrivateKey { return next })
	if m := e.join(newP, "", ""); len(m.KeyChain.Links) != 2 {
		t.Errorf("join didn't apply the newer chain: %d keys", len(m.KeyChain.Links))
	}
}

func TestLeaveAndRemove(t *testing.T) {
	e := newEnv(t, store.DeleteData)
	a, b := e.member("A"), e.member("B")
	h := time.Now().Truncate(time.Hour)
	a.use.ReportUsage(ctx, &trcv1.ReportUsageRequest{Device: a.member() + "/devices/d", Records: []*trcv1.HourRecord{signed(t, a, "d", h, 10)}})

	_, err := a.mem.DeleteMember(ctx, &trcv1.DeleteMemberRequest{Name: b.member()})
	wantCode(t, err, codes.PermissionDenied, "member removing another")
	_, err = e.owner.mem.DeleteMember(ctx, &trcv1.DeleteMemberRequest{Name: e.owner.member()})
	wantCode(t, err, codes.FailedPrecondition, "owner leaving")
	if _, err := a.mem.DeleteMember(ctx, &trcv1.DeleteMemberRequest{Name: a.member()}); err != nil {
		t.Fatalf("leave: %v", err)
	}
	if e.output(a) != 0 {
		t.Error("usage survived leaving under the delete policy")
	}
	_, err = a.mem.ListMembers(ctx, &trcv1.ListMembersRequest{})
	wantCode(t, err, codes.PermissionDenied, "call after leaving")
	if _, err := e.owner.mem.DeleteMember(ctx, &trcv1.DeleteMemberRequest{Name: b.member()}); err != nil {
		t.Fatalf("owner removing B: %v", err)
	}
	list, _ := e.owner.mem.ListMembers(ctx, &trcv1.ListMembersRequest{})
	if len(list.Members) != 1 {
		t.Errorf("members after removals: %v", list.Members)
	}
}

func TestKeepInactive(t *testing.T) {
	e := newEnv(t, store.KeepInactive)
	a := e.member("A")
	h := time.Now().Truncate(time.Hour)
	a.use.ReportUsage(ctx, &trcv1.ReportUsageRequest{Device: a.member() + "/devices/d", Records: []*trcv1.HourRecord{signed(t, a, "d", h, 10)}})
	if _, err := a.mem.DeleteMember(ctx, &trcv1.DeleteMemberRequest{Name: a.member()}); err != nil {
		t.Fatal(err)
	}
	if e.output(a) != 10 {
		t.Error("usage deleted under the keep policy")
	}
	_, err := a.mem.ListMembers(ctx, &trcv1.ListMembersRequest{})
	wantCode(t, err, codes.PermissionDenied, "call after leaving")
}

func TestListMembersPages(t *testing.T) {
	e := newEnv(t, store.DeleteData)
	for _, n := range []string{"A", "B", "C", "D"} {
		e.member(n)
	}
	var names []string
	token := ""
	for range 10 {
		resp, err := e.owner.mem.ListMembers(ctx, &trcv1.ListMembersRequest{PageSize: 2, PageToken: token})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range resp.Members {
			names = append(names, m.Name)
		}
		if token = resp.NextPageToken; token == "" {
			break
		}
	}
	if len(names) != 5 {
		t.Errorf("paged through %d members, want 5: %v", len(names), names)
	}
}

func TestKeyTransfer(t *testing.T) {
	e := newEnv(t, store.DeleteData)
	p := e.member("P")
	newMachine := &person{}
	e.dial(newMachine, func(string) ed25519.PrivateKey { return nil })

	recv, _ := transfer.NewReceiver()
	kt, err := newMachine.kt.CreateKeyTransfer(ctx, &trcv1.CreateKeyTransferRequest{KeyTransfer: &trcv1.KeyTransfer{ReceiverPublicKey: recv.PublicKey().Bytes()}})
	if err != nil {
		t.Fatal(err)
	}
	code, _ := transfer.Code(kt.Name, recv.PublicKey())

	// The old machine, signed as a member, seals the identity.
	name, hash, err := transfer.ParseCode(code)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.kt.GetKeyTransfer(ctx, &trcv1.GetKeyTransferRequest{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	senderPub, sealed, err := transfer.Seal(name, hash, got.ReceiverPublicKey, []byte("the identity"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = newMachine.kt.SealKeyTransfer(ctx, &trcv1.SealKeyTransferRequest{Name: name, SenderPublicKey: senderPub, SealedIdentity: sealed})
	wantCode(t, err, codes.Unauthenticated, "unsigned seal")
	if _, err := p.kt.SealKeyTransfer(ctx, &trcv1.SealKeyTransferRequest{Name: name, SenderPublicKey: senderPub, SealedIdentity: sealed}); err != nil {
		t.Fatal(err)
	}
	_, err = p.kt.SealKeyTransfer(ctx, &trcv1.SealKeyTransferRequest{Name: name, SenderPublicKey: senderPub, SealedIdentity: sealed})
	wantCode(t, err, codes.FailedPrecondition, "second seal")

	done, err := newMachine.kt.GetKeyTransfer(ctx, &trcv1.GetKeyTransferRequest{Name: kt.Name})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := transfer.Open(kt.Name, recv, done.SenderPublicKey, done.SealedIdentity)
	if err != nil || string(plain) != "the identity" {
		t.Errorf("open = %q, %v", plain, err)
	}

	// Transfers expire.
	e.srv.now = func() time.Time { return time.Now().Add(TransferTTL + time.Minute) }
	_, err = newMachine.kt.GetKeyTransfer(ctx, &trcv1.GetKeyTransferRequest{Name: kt.Name})
	wantCode(t, err, codes.NotFound, "expired transfer")
}

func TestAnonymousRateLimit(t *testing.T) {
	e := newEnv(t, store.DeleteData)
	anon := &person{}
	e.dial(anon, func(string) ed25519.PrivateKey { return nil })
	var limited bool
	for range int(anonymousRate.burst) + 5 {
		_, err := anon.inst.GetInstance(ctx, &trcv1.GetInstanceRequest{Name: "instance"})
		if status.Code(err) == codes.ResourceExhausted {
			limited = true
			break
		}
	}
	if !limited {
		t.Error("anonymous calls were never rate limited")
	}
}
