// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package api implements the trc.v1 gRPC services.
package api

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/aren55555/token-rack-city/protocol/callsig"
	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/protocol/record"
	"github.com/aren55555/token-rack-city/server/internal/store"
)

const (
	// MaxRecords bounds the records in one ReportUsage call.
	MaxRecords = 500
	// DefaultInviteTTL is how long an invite lasts unless the owner says.
	DefaultInviteTTL = 7 * 24 * time.Hour
	// MaxInviteTTL bounds how long an invite can last.
	MaxInviteTTL = 90 * 24 * time.Hour
	// MaxInviteUses bounds the uses of one invite.
	MaxInviteUses = 1000
)

// Server implements every trc.v1 service on one store.
type Server struct {
	trcv1.UnimplementedInstanceServiceServer
	trcv1.UnimplementedMemberServiceServer
	trcv1.UnimplementedInviteServiceServer
	trcv1.UnimplementedUsageServiceServer
	trcv1.UnimplementedKeyTransferServiceServer

	store     *store.Store
	log       *slog.Logger
	now       func() time.Time
	digests   callsig.Digests
	nonces    callsig.Nonces
	limits    limiter
	transfers transfers
}

// New returns a server for st.
func New(st *store.Store, log *slog.Logger) *Server {
	return &Server{store: st, log: log, now: time.Now}
}

// Register creates a gRPC server with every service registered.
func (s *Server) Register(opts ...grpc.ServerOption) *grpc.Server {
	opts = append(opts,
		grpc.ForceServerCodecV2(s.digests.Codec()),
		grpc.UnaryInterceptor(s.interceptor),
		grpc.MaxRecvMsgSize(4<<20),
	)
	g := grpc.NewServer(opts...)
	trcv1.RegisterInstanceServiceServer(g, s)
	trcv1.RegisterMemberServiceServer(g, s)
	trcv1.RegisterInviteServiceServer(g, s)
	trcv1.RegisterUsageServiceServer(g, s)
	trcv1.RegisterKeyTransferServiceServer(g, s)
	return g
}

func internal(err error) error {
	return status.Error(codes.Internal, err.Error())
}

// --- InstanceService ---

func (s *Server) instance() (*trcv1.Instance, error) {
	cfg := s.store.Config()
	members, err := s.store.Members()
	if err != nil {
		return nil, internal(err)
	}
	inst := &trcv1.Instance{
		Name:        "instance",
		DisplayName: cfg.DisplayName,
		WebUri:      cfg.WebURL,
		MemberCount: int32(len(members)),
		LeavePolicy: trcv1.Instance_DELETE_DATA,
	}
	if cfg.LeavePolicy == store.KeepInactive {
		inst.LeavePolicy = trcv1.Instance_KEEP_INACTIVE
	}
	for _, m := range members {
		if m.Owner {
			inst.Owner = "members/" + m.ID
		}
	}
	return inst, nil
}

func (s *Server) GetInstance(_ context.Context, req *trcv1.GetInstanceRequest) (*trcv1.Instance, error) {
	if req.GetName() != "instance" {
		return nil, status.Error(codes.NotFound, "the only instance is \"instance\"")
	}
	return s.instance()
}

// MaxDisplayName bounds display names, in characters.
const MaxDisplayName = 40

func validDisplayName(name string) (string, error) {
	name = strings.TrimSpace(name)
	n := utf8.RuneCountInString(name)
	if n == 0 || n > MaxDisplayName {
		return "", status.Errorf(codes.InvalidArgument, "display name must be 1 to %d characters", MaxDisplayName)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", status.Error(codes.InvalidArgument, "display name has control characters")
		}
	}
	return name, nil
}

func (s *Server) JoinInstance(ctx context.Context, req *trcv1.JoinInstanceRequest) (*trcv1.JoinInstanceResponse, error) {
	if req.GetName() != "instance" {
		return nil, status.Error(codes.NotFound, "the only instance is \"instance\"")
	}
	chain := callerChain(ctx)
	name := req.GetDisplayName()
	if _, err := s.store.Member(chain.ID()); errors.Is(err, store.ErrNotFound) || req.GetInviteCode() != "" {
		var err error
		if name, err = validDisplayName(name); err != nil {
			return nil, err
		}
	}
	m, created, err := s.store.Join(req.GetInviteCode(), chain, name, s.now())
	switch {
	case errors.Is(err, store.ErrBadInvite):
		if req.GetInviteCode() == "" {
			return nil, status.Error(codes.PermissionDenied, "you aren't a member yet; join with an invite URL")
		}
		return nil, status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, store.ErrOwnerExists):
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	case err != nil:
		return nil, internal(err)
	}
	if created {
		s.log.Info("member joined", "member", m.ID, "display_name", m.DisplayName, "owner", m.Owner)
		return &trcv1.JoinInstanceResponse{Member: memberProto(m)}, nil
	}
	// An existing member joining from another device: its chain may be
	// newer than ours (rotated there first), or hold a rotated-away key.
	switch {
	case m.Chain.HasPrefix(chain) && len(chain) < len(m.Chain):
		return nil, status.Error(codes.PermissionDenied, "this key was rotated away; import your current key with \"trc key import\"")
	case !m.Chain.HasPrefix(chain):
		if m, err = s.store.RotateKey(m.ID, chain); err != nil {
			return nil, status.Error(codes.FailedPrecondition, err.Error())
		}
	}
	return &trcv1.JoinInstanceResponse{Member: memberProto(m)}, nil
}

// --- MemberService ---

func memberProto(m *store.Member) *trcv1.Member {
	p := &trcv1.Member{
		Name:        "members/" + m.ID,
		DisplayName: m.DisplayName,
		KeyChain:    m.Chain.Proto(),
		Owner:       m.Owner,
		CreateTime:  timestamppb.New(m.CreateTime),
	}
	if !m.LastReportTime.IsZero() {
		p.LastReportTime = timestamppb.New(m.LastReportTime)
	}
	return p
}

func memberID(name string) (string, error) {
	id, ok := strings.CutPrefix(name, "members/")
	if !ok || id == "" || strings.Contains(id, "/") {
		return "", status.Errorf(codes.InvalidArgument, "%q is not a member name (members/{member})", name)
	}
	return id, nil
}

func (s *Server) activeMember(name string) (*store.Member, error) {
	id, err := memberID(name)
	if err != nil {
		return nil, err
	}
	m, err := s.store.Member(id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && m.Inactive) {
		return nil, status.Errorf(codes.NotFound, "%s not found", name)
	}
	if err != nil {
		return nil, internal(err)
	}
	return m, nil
}

func (s *Server) GetMember(_ context.Context, req *trcv1.GetMemberRequest) (*trcv1.Member, error) {
	m, err := s.activeMember(req.GetName())
	if err != nil {
		return nil, err
	}
	return memberProto(m), nil
}

// page applies AIP-158 pagination to items sorted by key: the token is the
// last key returned.
func page[T any](items []T, key func(T) string, size int32, token string) ([]T, string) {
	if size <= 0 || size > 1000 {
		size = 100
	}
	start, _ := slices.BinarySearchFunc(items, token, func(it T, tok string) int { return strings.Compare(key(it), tok) })
	if token != "" && start < len(items) && key(items[start]) == token {
		start++
	}
	items = items[start:]
	if len(items) <= int(size) {
		return items, ""
	}
	return items[:size], key(items[size-1])
}

func (s *Server) ListMembers(_ context.Context, req *trcv1.ListMembersRequest) (*trcv1.ListMembersResponse, error) {
	ms, err := s.store.Members()
	if err != nil {
		return nil, internal(err)
	}
	ms, next := page(ms, func(m store.Member) string { return m.ID }, req.GetPageSize(), req.GetPageToken())
	resp := &trcv1.ListMembersResponse{NextPageToken: next}
	for i := range ms {
		resp.Members = append(resp.Members, memberProto(&ms[i]))
	}
	return resp, nil
}

func (s *Server) DeleteMember(ctx context.Context, req *trcv1.DeleteMemberRequest) (*emptypb.Empty, error) {
	me := caller(ctx)
	m, err := s.activeMember(req.GetName())
	if err != nil {
		return nil, err
	}
	switch {
	case m.Owner:
		return nil, status.Error(codes.FailedPrecondition, "the owner can't leave or be removed")
	case m.ID != me.ID && !me.Owner:
		return nil, status.Error(codes.PermissionDenied, "only the owner can remove other members")
	}
	if err := s.store.RemoveMember(m.ID); err != nil {
		return nil, internal(err)
	}
	s.log.Info("member removed", "member", m.ID, "by", me.ID, "policy", s.store.Config().LeavePolicy)
	return &emptypb.Empty{}, nil
}

func (s *Server) RotateMemberKey(ctx context.Context, req *trcv1.RotateMemberKeyRequest) (*trcv1.Member, error) {
	chain := callerChain(ctx)
	if req.GetName() != "members/"+chain.ID() {
		return nil, status.Error(codes.PermissionDenied, "the key chain belongs to another member")
	}
	if _, err := s.activeMember(req.GetName()); err != nil {
		return nil, err
	}
	m, err := s.store.RotateKey(chain.ID(), chain)
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	s.log.Info("member key rotated", "member", m.ID, "keys", len(m.Chain))
	return memberProto(m), nil
}

// --- InviteService ---

func (s *Server) requireOwner(ctx context.Context) error {
	if !caller(ctx).Owner {
		return status.Error(codes.PermissionDenied, "only the owner can manage invites")
	}
	return nil
}

func (s *Server) inviteProto(inv *store.Invite, code string) *trcv1.Invite {
	p := &trcv1.Invite{
		Name:       "invites/" + inv.ID,
		MaxUses:    int32(inv.MaxUses),
		UseCount:   int32(inv.UseCount),
		Expiration: &trcv1.Invite_ExpireTime{ExpireTime: timestamppb.New(inv.ExpireTime)},
		CreateTime: timestamppb.New(inv.CreateTime),
		Owner:      inv.Owner,
	}
	if code != "" {
		p.Code = code
		p.Uri = JoinURL(s.store.Config().WebURL, code)
	}
	return p
}

// JoinURL is the URL an invitee opens.
func JoinURL(webURL, code string) string {
	return strings.TrimRight(webURL, "/") + "/join/" + code
}

func (s *Server) CreateInvite(ctx context.Context, req *trcv1.CreateInviteRequest) (*trcv1.Invite, error) {
	if err := s.requireOwner(ctx); err != nil {
		return nil, err
	}
	now := s.now()
	in := req.GetInvite()
	uses := int(in.GetMaxUses())
	if uses == 0 {
		uses = 1
	}
	if uses < 0 || uses > MaxInviteUses {
		return nil, status.Errorf(codes.InvalidArgument, "max_uses must be 1 to %d", MaxInviteUses)
	}
	expire := now.Add(DefaultInviteTTL)
	switch e := in.GetExpiration().(type) {
	case *trcv1.Invite_ExpireTime:
		expire = e.ExpireTime.AsTime()
	case *trcv1.Invite_Ttl:
		expire = now.Add(e.Ttl.AsDuration())
	}
	if !expire.After(now) || expire.Sub(now) > MaxInviteTTL {
		return nil, status.Errorf(codes.InvalidArgument, "invites must expire within %d days", int(MaxInviteTTL.Hours()/24))
	}
	inv, code, err := s.store.CreateInvite(uses, expire, false, now)
	if err != nil {
		return nil, internal(err)
	}
	s.log.Info("invite created", "invite", inv.ID, "max_uses", uses, "expires", inv.ExpireTime)
	return s.inviteProto(&inv, code), nil
}

func inviteID(name string) (string, error) {
	id, ok := strings.CutPrefix(name, "invites/")
	if !ok || id == "" {
		return "", status.Errorf(codes.InvalidArgument, "%q is not an invite name (invites/{invite})", name)
	}
	return id, nil
}

func (s *Server) GetInvite(ctx context.Context, req *trcv1.GetInviteRequest) (*trcv1.Invite, error) {
	if err := s.requireOwner(ctx); err != nil {
		return nil, err
	}
	id, err := inviteID(req.GetName())
	if err != nil {
		return nil, err
	}
	inv, err := s.store.Invite(id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, status.Errorf(codes.NotFound, "%s not found", req.GetName())
	}
	if err != nil {
		return nil, internal(err)
	}
	return s.inviteProto(inv, ""), nil
}

func (s *Server) ListInvites(ctx context.Context, req *trcv1.ListInvitesRequest) (*trcv1.ListInvitesResponse, error) {
	if err := s.requireOwner(ctx); err != nil {
		return nil, err
	}
	invs, err := s.store.Invites(s.now())
	if err != nil {
		return nil, internal(err)
	}
	// Newest first, but page on ID; sort by ID for stable pages.
	slices.SortFunc(invs, func(a, b store.Invite) int { return strings.Compare(a.ID, b.ID) })
	invs, next := page(invs, func(i store.Invite) string { return i.ID }, req.GetPageSize(), req.GetPageToken())
	slices.SortStableFunc(invs, func(a, b store.Invite) int { return b.CreateTime.Compare(a.CreateTime) })
	resp := &trcv1.ListInvitesResponse{NextPageToken: next}
	for i := range invs {
		resp.Invites = append(resp.Invites, s.inviteProto(&invs[i], ""))
	}
	return resp, nil
}

func (s *Server) DeleteInvite(ctx context.Context, req *trcv1.DeleteInviteRequest) (*emptypb.Empty, error) {
	if err := s.requireOwner(ctx); err != nil {
		return nil, err
	}
	id, err := inviteID(req.GetName())
	if err != nil {
		return nil, err
	}
	if err := s.store.DeleteInvite(id); errors.Is(err, store.ErrNotFound) {
		return nil, status.Errorf(codes.NotFound, "%s not found", req.GetName())
	} else if err != nil {
		return nil, internal(err)
	}
	s.log.Info("invite revoked", "invite", id)
	return &emptypb.Empty{}, nil
}

// --- UsageService ---

var deviceIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// deviceName splits members/{member}/devices/{device}.
func deviceName(name string) (member, device string, err error) {
	parts := strings.Split(name, "/")
	if len(parts) != 4 || parts[0] != "members" || parts[2] != "devices" || parts[1] == "" || !deviceIDPattern.MatchString(parts[3]) {
		return "", "", status.Errorf(codes.InvalidArgument, "%q is not a device name (members/{member}/devices/{device})", name)
	}
	return parts[1], parts[3], nil
}

func deviceProto(d *store.Device) *trcv1.Device {
	return &trcv1.Device{
		Name:           "members/" + d.Member + "/devices/" + d.ID,
		CreateTime:     timestamppb.New(d.CreateTime),
		LastReportTime: timestamppb.New(d.LastReportTime),
	}
}

func (s *Server) GetDevice(_ context.Context, req *trcv1.GetDeviceRequest) (*trcv1.Device, error) {
	member, device, err := deviceName(req.GetName())
	if err != nil {
		return nil, err
	}
	d, err := s.store.Device(member, device)
	if errors.Is(err, store.ErrNotFound) {
		return nil, status.Errorf(codes.NotFound, "%s not found", req.GetName())
	}
	if err != nil {
		return nil, internal(err)
	}
	return deviceProto(d), nil
}

func (s *Server) ListDevices(_ context.Context, req *trcv1.ListDevicesRequest) (*trcv1.ListDevicesResponse, error) {
	m, err := s.activeMember(req.GetParent())
	if err != nil {
		return nil, err
	}
	ds, err := s.store.Devices(m.ID)
	if err != nil {
		return nil, internal(err)
	}
	ds, next := page(ds, func(d store.Device) string { return d.ID }, req.GetPageSize(), req.GetPageToken())
	resp := &trcv1.ListDevicesResponse{NextPageToken: next}
	for i := range ds {
		resp.Devices = append(resp.Devices, deviceProto(&ds[i]))
	}
	return resp, nil
}

func (s *Server) ReportUsage(ctx context.Context, req *trcv1.ReportUsageRequest) (*trcv1.ReportUsageResponse, error) {
	me := caller(ctx)
	member, device, err := deviceName(req.GetDevice())
	if err != nil {
		return nil, err
	}
	if member != me.ID {
		return nil, status.Error(codes.PermissionDenied, "you can only report usage for your own devices")
	}
	if n := len(req.GetRecords()); n == 0 || n > MaxRecords {
		return nil, status.Errorf(codes.InvalidArgument, "a report needs 1 to %d records", MaxRecords)
	}
	pub := me.Chain.Current().PublicKey
	seen := map[int64]bool{}
	for i, r := range req.GetRecords() {
		if err := record.Verify(pub, me.ID, device, r); err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "record %d: %v", i, err)
		}
		h := r.GetHourTime().GetSeconds()
		if seen[h] {
			return nil, status.Errorf(codes.InvalidArgument, "record %d repeats an hour", i)
		}
		seen[h] = true
	}
	now := s.now()
	res, err := s.store.Report(me.ID, device, req.GetRecords(), now)
	if err != nil {
		return nil, internal(err)
	}
	if did, err := s.store.Enforce(now); err != nil {
		s.log.Warn("over disk budget", "err", err)
	} else if len(did) > 0 {
		s.log.Info("freed disk space", "actions", did)
	}
	resp := &trcv1.ReportUsageResponse{AcceptedCount: int32(res.Accepted)}
	for _, h := range res.Old {
		resp.OldHourTimes = append(resp.OldHourTimes, timestamppb.New(h))
	}
	for _, h := range res.Rejected {
		resp.RejectedHourTimes = append(resp.RejectedHourTimes, timestamppb.New(h))
	}
	return resp, nil
}
