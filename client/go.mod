module github.com/aren55555/token-rack-city/client

go 1.26.0

require (
	github.com/aren55555/token-rack-city/protocol v0.0.0
	github.com/klauspost/compress v1.20.5
	golang.org/x/crypto v0.59.0
	golang.org/x/sys v0.50.0
	golang.org/x/term v0.48.0
)

// The workspace (go.work) resolves this too; the replace keeps "go mod tidy"
// and builds outside the workspace working.
replace github.com/aren55555/token-rack-city/protocol => ../protocol
