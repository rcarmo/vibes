package mcpadapter

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
)

const AdapterVersion = "v0.2.0-protocol"

// Server is the future bundled stdio MCP adapter. For this scaffolding pass it
// intentionally serves only capability/registry metadata and returns a clear
// not-implemented error for actual protocol serving.
type Server struct {
	Registry     Registry
	Env          Environment
	In           io.Reader
	Out          io.Writer
	Err          io.Writer
	Nonce        string
	SessionLabel string
}

// NewServer constructs a Vibes MCP adapter server with conservative dynamic
// discovery defaults. Future passes should inject app dependencies (DB,
// provider registry, workspace root, SSE UI bridge) through this struct rather
// than importing app packages into internal/mcpadapter.
func NewServer(in io.Reader, out io.Writer, errOut io.Writer) *Server {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		nonce = []byte("vibes-probe-unavailable")
	}
	label := os.Getenv("VIBES_MCP_SESSION_LABEL")
	if label == "" {
		label = "local"
	}
	return &Server{
		Registry:     NewRegistry(),
		Env:          DefaultEnvironment(),
		In:           in,
		Out:          out,
		Err:          errOut,
		Nonce:        hex.EncodeToString(nonce),
		SessionLabel: label,
	}
}

// Capabilities returns adapter metadata and the currently discoverable tools.
// This is deliberately JSON-serializable so both tests and the future MCP
// initialize/tools-list handlers can reuse it.
func (s *Server) Capabilities() map[string]interface{} {
	return map[string]interface{}{
		"name":              "vibes",
		"version":           AdapterVersion,
		"dynamic_discovery": true,
		"context_strategy":  "metadata-first, bounded slices, stable ids/hashes before content",
		"tools":             s.Registry.Discover(s.Env),
		"callable_tools":    []string{"vibes.adapter_capabilities", "vibes_probe"},
		"all_tools":         s.Registry.All(),
	}
}

// ServeStdio serves the maintained local MCP protocol boundary.
func (s *Server) ServeStdio(ctx context.Context) error {
	return s.HandleProtocol(ctx)
}
