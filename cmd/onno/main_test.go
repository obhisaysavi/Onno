package main

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onno-drive/onno/web"
)

func TestCLIHelpAndVersion(t *testing.T) {
	t.Run("version flag", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := run([]string{"--version"}, &out, &errOut)
		if code != 0 {
			t.Fatalf("expected exit 0, got %d (stderr=%q)", code, errOut.String())
		}
		if !strings.HasPrefix(out.String(), "onno ") {
			t.Fatalf("expected version prefix 'onno ', got %q", out.String())
		}
	})

	t.Run("help flag", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := run([]string{"--help"}, &out, &errOut)
		if code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
		if !strings.Contains(out.String(), "Usage:") {
			t.Fatalf("expected usage text in help output, got %q", out.String())
		}
	})

	t.Run("unknown command returns non-zero", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := run([]string{"does-not-exist"}, &out, &errOut)
		if code == 0 {
			t.Fatalf("expected non-zero exit for unknown command")
		}
	})
}

func TestEmbeddedWebDistContainsIndexHTML(t *testing.T) {
	data, err := fs.ReadFile(web.DistFS, "dist/index.html")
	if err != nil {
		t.Fatalf("expected embedded dist/index.html: %v", err)
	}
	if !strings.Contains(string(data), "<div id=\"root\">") {
		t.Fatalf("embedded dist/index.html missing root mount point")
	}
}

func TestOpenAPIContractValidBase(t *testing.T) {
	specPath := filepath.Join("..", "..", "openapi.yaml")
	raw, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatalf("failed to read openapi.yaml: %v", err)
	}
	content := string(raw)
	required := []string{
		"openapi: 3.1.0",
		"title: Onno Hub HTTP API",
		"name: Apache-2.0",
		"/health:",
		"ErrorResponse:",
	}
	for _, needle := range required {
		if !strings.Contains(content, needle) {
			t.Errorf("openapi.yaml missing required section %q", needle)
		}
	}
}
