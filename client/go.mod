module github.com/aren55555/token-rack-city/client

go 1.26.0

require (
	github.com/aren55555/token-rack-city/protocol v0.0.0
	github.com/klauspost/compress v1.20.5
	golang.org/x/crypto v0.59.0
	golang.org/x/sys v0.50.0
	golang.org/x/term v0.48.0
	google.golang.org/grpc v1.85.0
	google.golang.org/protobuf v1.36.12
)

require (
	golang.org/x/net v0.62.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20261118221215-c8830f628b3f // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261110000943-09e21b237f2c // indirect
)

// The workspace (go.work) resolves this too; the replace keeps "go mod tidy"
// and builds outside the workspace working.
replace github.com/aren55555/token-rack-city/protocol => ../protocol
