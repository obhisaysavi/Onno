package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/drive"
	"github.com/onno-drive/onno/internal/store"
)

func runSearch(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rawURL := fs.String("url", "", "hub URL (defaults to ONNO_URL or saved config)")
	rawToken := fs.String("token", "", "bearer token (defaults to ONNO_TOKEN or saved config)")
	configPath := fs.String("config", "", "path to client config file (defaults to ~/.onno/client.json)")
	pathPrefix := fs.String("path", "", "optional folder path prefix")
	limit := fs.Int("limit", 50, "maximum results to return (1-100)")
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() < 1 {
		_, _ = fmt.Fprintln(stderr, "Usage: onno search [flags] <query>")
		return 2
	}

	client, err := newCLIClientWithConfig(*rawURL, *rawToken, *configPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno search: %v\n", err)
		return 1
	}

	query := strings.Join(fs.Args(), " ")
	q := url.Values{}
	q.Set("q", query)
	if *pathPrefix != "" {
		q.Set("path", *pathPrefix)
	}
	q.Set("limit", strconv.Itoa(*limit))

	var res drive.SearchResult
	if err := client.doJSON(http.MethodGet, "/api/v1/search?"+q.Encode(), nil, &res); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno search: %v\n", err)
		return 1
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return 0
	}

	for _, item := range res.Results {
		if item.Snippet != "" {
			_, _ = fmt.Fprintf(stdout, "%s  (r%d)  %s\n", item.PathNFC, item.Revision, item.Snippet)
		} else {
			_, _ = fmt.Fprintf(stdout, "%s  (r%d)\n", item.PathNFC, item.Revision)
		}
	}
	return 0
}

func runHistory(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("history", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rawURL := fs.String("url", "", "hub URL (defaults to ONNO_URL or saved config)")
	rawToken := fs.String("token", "", "bearer token (defaults to ONNO_TOKEN or saved config)")
	configPath := fs.String("config", "", "path to client config file (defaults to ~/.onno/client.json)")
	entryID := fs.String("entry-id", "", "optional entry_id (for trashed entries)")
	limit := fs.Int("limit", 50, "maximum revisions to return")
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() < 1 && *entryID == "" {
		_, _ = fmt.Fprintln(stderr, "Usage: onno history [flags] <remote-path>")
		return 2
	}

	client, err := newCLIClientWithConfig(*rawURL, *rawToken, *configPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno history: %v\n", err)
		return 1
	}

	q := url.Values{}
	if fs.NArg() >= 1 {
		q.Set("path", fs.Arg(0))
	}
	if *entryID != "" {
		q.Set("entry_id", *entryID)
	}
	q.Set("limit", strconv.Itoa(*limit))

	var res drive.HistoryResult
	if err := client.doJSON(http.MethodGet, "/api/v1/files/history?"+q.Encode(), nil, &res); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno history: %v\n", err)
		return 1
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return 0
	}

	for _, r := range res.Revisions {
		_, _ = fmt.Fprintf(stdout, "r%-4d  %10d  %s  %-12s  %s\n",
			r.Revision, r.Size, r.CreatedAt.UTC().Format(time.RFC3339), r.AuthorName, r.SHA256[:12])
	}
	return 0
}

func runRestoreFile(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("restore-file", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rawURL := fs.String("url", "", "hub URL (defaults to ONNO_URL or saved config)")
	rawToken := fs.String("token", "", "bearer token (defaults to ONNO_TOKEN or saved config)")
	configPath := fs.String("config", "", "path to client config file (defaults to ~/.onno/client.json)")
	entryID := fs.String("entry-id", "", "optional entry_id (for trashed entries)")
	expectedRev := fs.Int("expected-revision", -1, "expected current revision for live file restore")
	targetPath := fs.String("target-path", "", "optional destination path when restoring from trash")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() < 1 && *entryID == "" {
		_, _ = fmt.Fprintln(stderr, "Usage: onno restore-file [flags] <remote-path> [target-revision]")
		return 2
	}

	client, err := newCLIClientWithConfig(*rawURL, *rawToken, *configPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno restore-file: %v\n", err)
		return 1
	}

	req := drive.RestoreFileRequest{
		EntryID:    *entryID,
		TargetPath: *targetPath,
	}
	if fs.NArg() >= 1 {
		req.Path = fs.Arg(0)
	}
	if fs.NArg() >= 2 {
		n, err := strconv.Atoi(fs.Arg(1))
		if err != nil || n < 1 {
			_, _ = fmt.Fprintf(stderr, "onno restore-file: invalid target_revision %q\n", fs.Arg(1))
			return 2
		}
		req.TargetRevision = n
	}
	if *expectedRev >= 0 {
		v := *expectedRev
		req.ExpectedRevision = &v
	}

	var meta drive.EntryMeta
	if err := client.doJSON(http.MethodPost, "/api/v1/files/restore", req, &meta); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno restore-file: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "restored %s (rev %d)\n", meta.PathNFC, meta.Revision)
	return 0
}

func runResolve(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("resolve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: onno resolve [flags] <remote-path>")
		fs.PrintDefaults()
	}
	rawURL := fs.String("url", "", "hub URL (defaults to ONNO_URL or saved config)")
	rawToken := fs.String("token", "", "bearer token (defaults to ONNO_TOKEN or saved config)")
	configPath := fs.String("config", "", "path to client config file (defaults to ~/.onno/client.json)")
	entryID := fs.String("entry-id", "", "optional entry_id to resolve directly")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() < 1 && *entryID == "" {
		_, _ = fmt.Fprintln(stderr, "Usage: onno resolve [flags] <remote-path>")
		return 2
	}

	client, err := newCLIClientWithConfig(*rawURL, *rawToken, *configPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno resolve: %v\n", err)
		return 1
	}

	id := strings.TrimSpace(*entryID)
	if id == "" {
		q := url.Values{}
		q.Set("path", fs.Arg(0))
		var meta drive.EntryMeta
		if err := client.doJSON(http.MethodGet, "/api/v1/files/meta?"+q.Encode(), nil, &meta); err != nil {
			_, _ = fmt.Fprintf(stderr, "onno resolve: %v\n", err)
			return 1
		}
		id = meta.EntryID
	}

	var resolved drive.EntryMeta
	if err := client.doJSON(http.MethodPost, fmt.Sprintf("/api/v1/conflicts/%s/resolve", url.PathEscape(id)), nil, &resolved); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno resolve: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "resolved conflict %s\n", resolved.PathNFC)
	return 0
}

func buildCLIBlobStore(dataDir, s3Endpoint, s3Bucket, s3Region, s3AccessKey, s3SecretKey string, s3PathStyle bool, settings store.HubSettings) (blobs.BlobStore, error) {
	if strings.TrimSpace(s3Endpoint) != "" {
		return blobs.NewS3Store(blobs.S3Config{
			Endpoint:        s3Endpoint,
			Region:          s3Region,
			Bucket:          s3Bucket,
			AccessKeyID:     s3AccessKey,
			SecretAccessKey: s3SecretKey,
			PathStyle:       s3PathStyle,
			CacheDir:        filepath.Join(dataDir, "s3-cache"),
			CacheMaxBytes:   settings.S3LRUCacheBytes,
			ReservePolicy: blobs.ReservePolicy{
				Percent:  settings.DiskReservePercent,
				MinBytes: settings.DiskReserveMinBytes,
				MaxBytes: settings.DiskReserveMaxBytes,
			},
		})
	}
	return blobs.NewLocalStore(dataDir, blobs.LocalOptions{
		ReservePolicy: blobs.ReservePolicy{
			Percent:  settings.DiskReservePercent,
			MinBytes: settings.DiskReserveMinBytes,
			MaxBytes: settings.DiskReserveMaxBytes,
		},
	})
}

func runBackup(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", defaultDataDir(), "hub data directory")
	s3Endpoint := fs.String("s3-endpoint", "", "optional S3-compatible endpoint URL")
	s3Bucket := fs.String("s3-bucket", "", "S3 bucket name")
	s3Region := fs.String("s3-region", "us-east-1", "S3 region")
	s3AccessKey := fs.String("s3-access-key", os.Getenv("ONNO_S3_ACCESS_KEY"), "S3 access key ID")
	s3SecretKey := fs.String("s3-secret-key", os.Getenv("ONNO_S3_SECRET_KEY"), "S3 secret access key")
	s3PathStyle := fs.Bool("s3-path-style", true, "use S3 path-style URLs")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		_, _ = fmt.Fprintln(stderr, "Usage: onno backup [flags] <dest-dir>")
		return 2
	}

	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(*dataDir, "onno.db"))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno backup: open store: %v\n", err)
		return 1
	}
	defer func() { _ = st.Close() }()

	settings := store.DefaultHubSettings()
	if meta, err := st.GetHubMeta(ctx); err == nil {
		settings = meta.Settings
	}
	bs, err := buildCLIBlobStore(*dataDir, *s3Endpoint, *s3Bucket, *s3Region, *s3AccessKey, *s3SecretKey, *s3PathStyle, settings)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno backup: blob store: %v\n", err)
		return 1
	}

	drv := drive.NewService(st, bs, auth.NewService(st, auth.Options{}), drive.Options{})
	defer drv.Close()

	manifest, err := drv.Backup(ctx, fs.Arg(0))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno backup: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "backup written to %s (%d chunks, instance %s)\n", fs.Arg(0), manifest.ChunkCount, manifest.InstanceID)
	return 0
}

func runRestore(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", defaultDataDir(), "target hub data directory")
	s3Endpoint := fs.String("s3-endpoint", "", "optional S3-compatible endpoint URL")
	s3Bucket := fs.String("s3-bucket", "", "S3 bucket name")
	s3Region := fs.String("s3-region", "us-east-1", "S3 region")
	s3AccessKey := fs.String("s3-access-key", os.Getenv("ONNO_S3_ACCESS_KEY"), "S3 access key ID")
	s3SecretKey := fs.String("s3-secret-key", os.Getenv("ONNO_S3_SECRET_KEY"), "S3 secret access key")
	s3PathStyle := fs.Bool("s3-path-style", true, "use S3 path-style URLs")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		_, _ = fmt.Fprintln(stderr, "Usage: onno restore [flags] <src-dir>")
		return 2
	}

	bs, err := buildCLIBlobStore(*dataDir, *s3Endpoint, *s3Bucket, *s3Region, *s3AccessKey, *s3SecretKey, *s3PathStyle, store.DefaultHubSettings())
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno restore: blob store: %v\n", err)
		return 1
	}

	res, err := drive.RestoreBackup(context.Background(), fs.Arg(0), *dataDir, bs)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno restore: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "restored %d chunks (%d revisions verified); rotated instance_id %s -> %s\n",
		res.RestoredChunks, res.VerifiedRevs, res.OldInstanceID, res.NewInstanceID)
	return 0
}
