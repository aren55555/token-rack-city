// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package board connects to leaderboard instances.
package board

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/aren55555/token-rack-city/client/internal/buildinfo"
	"github.com/aren55555/token-rack-city/protocol/callsig"
	"github.com/aren55555/token-rack-city/protocol/discovery"
	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
)

// ParseURL splits an invite URL (https://host/join/CODE) into the board's
// web URL and the invite code. A plain board URL has no code.
func ParseURL(s string) (base, code string, err error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", "", fmt.Errorf("%q isn't a board or invite URL, like https://board.example.com/join/XXXX-XXXX-XXXX", s)
	}
	base = u.Scheme + "://" + u.Host
	switch path := strings.Trim(u.Path, "/"); {
	case path == "":
	case strings.HasPrefix(path, "join/") && !strings.Contains(path[5:], "/") && len(path) > 5:
		code = path[5:]
	default:
		return "", "", fmt.Errorf("%q isn't a board or invite URL", s)
	}
	return base, code, nil
}

// Name is the local short name of a board: its URL's host.
func Name(base string) string {
	u, _ := url.Parse(base)
	return u.Host
}

// Discover fetches the board's discovery document.
func Discover(ctx context.Context, base string) (discovery.Document, error) {
	var doc discovery.Document
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", base+discovery.Path, nil)
	if err != nil {
		return doc, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return doc, fmt.Errorf("can't reach %s: %w", base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return doc, fmt.Errorf("%s doesn't look like a token-rack-city board (%s from %s)", base, resp.Status, discovery.Path)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&doc); err != nil || doc.GRPCTarget == "" {
		return doc, fmt.Errorf("%s sent a bad discovery document", base)
	}
	return doc, nil
}

// Client is a connection to one board's gRPC API.
type Client struct {
	cc          *grpc.ClientConn
	Instance    trcv1.InstanceServiceClient
	Member      trcv1.MemberServiceClient
	Invite      trcv1.InviteServiceClient
	Usage       trcv1.UsageServiceClient
	KeyTransfer trcv1.KeyTransferServiceClient
}

// Dial connects to target. Calls are signed with key; a nil key sends
// unsigned calls, which only some methods accept.
func Dial(target string, useTLS bool, key ed25519.PrivateKey) (*Client, error) {
	creds := insecure.NewCredentials()
	if useTLS {
		creds = credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	}
	opts := append(callsig.DialOptions(func(string) ed25519.PrivateKey { return key }),
		grpc.WithTransportCredentials(creds),
		grpc.WithUserAgent(buildinfo.UserAgent()))
	cc, err := grpc.NewClient(target, opts...)
	if err != nil {
		return nil, err
	}
	return &Client{
		cc:          cc,
		Instance:    trcv1.NewInstanceServiceClient(cc),
		Member:      trcv1.NewMemberServiceClient(cc),
		Invite:      trcv1.NewInviteServiceClient(cc),
		Usage:       trcv1.NewUsageServiceClient(cc),
		KeyTransfer: trcv1.NewKeyTransferServiceClient(cc),
	}, nil
}

// Close closes the connection.
func (c *Client) Close() error { return c.cc.Close() }
