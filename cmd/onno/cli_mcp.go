package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/onno-drive/onno/internal/mcp"
)

func runMCP(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)

	rawURL := fs.String("url", "", "hub URL (defaults to ONNO_URL or config file)")
	rawToken := fs.String("token", "", "bearer token (defaults to ONNO_TOKEN or config file)")
	tlsPin := fs.String("pin", "", "optional hub TLS public-key SHA-256 fingerprint (defaults to ONNO_TLS_PIN or config file)")
	configPath := fs.String("config", "", "optional path to 0600 JSON credentials config (defaults to ONNO_CONFIG or ~/.onno/mcp.json)")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := mcp.RunStdio(ctx, mcp.StdioConfig{
		HubURL:     *rawURL,
		Token:      *rawToken,
		TLSPin:     *tlsPin,
		ConfigPath: *configPath,
	}, stdin, stdout, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno mcp: %v\n", err)
		return 1
	}
	return 0
}
