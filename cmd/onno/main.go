// Package main is the single-binary entry point for Onno (hub, sync, mount, MCP, and CLI).
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/onno-drive/onno/web"
)

// Version is set at build time via -ldflags.
var Version = "0.1.0-dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printHelp(stdout)
		return 0
	}

	switch args[0] {
	case "-v", "--version", "version":
		_, _ = fmt.Fprintf(stdout, "onno %s\n", Version)
		return 0
	case "hub", "connect", "sync", "mount", "unmount", "mcp", "status", "ignored",
		"resolve", "ls", "get", "put", "mv", "rm", "search", "history", "restore-file",
		"backup", "restore", "admin", "upgrade", "uninstall":
		// Verify embedded web UI is wired into the binary.
		_ = web.DistFS
		_, _ = fmt.Fprintf(stderr, "onno %s: not yet implemented\n", args[0])
		return 2
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
		printHelp(stderr)
		return 1
	}
}

func printHelp(w io.Writer) {
	_, _ = fmt.Fprintln(w, `Onno — open-source, self-hosted shared drive for machines and AI agents.

Usage:
  onno <command> [flags]

Commands:
  hub           Run the Onno hub server
  connect       Connect this machine to a hub using a 10-minute code
  sync          Run the local folder sync daemon
  mount         Mount the drive on demand
  unmount       Unmount the virtual drive
  mcp           Run the local MCP stdio bridge
  status        Show sync and mount status
  ls, get, put  Scriptable file operations
  backup        Back up hub metadata and blobs
  restore       Restore hub from backup
  admin         Admin recovery commands
  version       Print Onno version`)
}
