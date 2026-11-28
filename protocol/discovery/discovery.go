// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package discovery describes how a client finds an instance's gRPC API
// from its web URL: an invite URL names the web UI, and the web UI serves
// this document at Path.
package discovery

// Path is where an instance's web server serves the Document.
const Path = "/.well-known/token-rack-city"

// Document says how to reach the instance's gRPC API.
type Document struct {
	// GRPCTarget is host:port of the gRPC API.
	GRPCTarget string `json:"grpc_target"`
	// TLS says whether the gRPC API uses TLS.
	TLS bool `json:"tls"`
}
