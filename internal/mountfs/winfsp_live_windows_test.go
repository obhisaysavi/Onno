//go:build windows

package mountfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

type winProcessMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

var (
	winPsapiDLL             = syscall.NewLazyDLL("psapi.dll")
	winGetProcessMemoryInfo = winPsapiDLL.NewProc("GetProcessMemoryInfo")
)

func winProcessRSSBytes() (workingSet, peakWorkingSet uint64, err error) {
	h, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0, 0, err
	}
	var pmc winProcessMemoryCounters
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	r1, _, callErr := winGetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB))
	if r1 == 0 {
		return 0, 0, callErr
	}
	return uint64(pmc.WorkingSetSize), uint64(pmc.PeakWorkingSetSize), nil
}

func findFreeDriveLetter(t *testing.T) string {
	t.Helper()
	for ch := byte('O'); ch <= byte('Z'); ch++ {
		letter := fmt.Sprintf("%c:", ch)
		if _, err := os.Stat(letter + `\`); os.IsNotExist(err) {
			return letter
		}
	}
	t.Fatal("no free Windows drive letter available in O:..Z:")
	return ""
}

func runPS(t *testing.T, script string) (string, error) {
	t.Helper()
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func sha256File(t *testing.T, p string) (string, int64) {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatalf("open %s: %v", p, err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		t.Fatalf("hash %s: %v", p, err)
	}
	return hex.EncodeToString(h.Sum(nil)), n
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// TestWinFspLiveDriveLetterOperations proves the REAL Windows WinFsp kernel mount through an
// actual Windows drive letter (e.g. O:\) using PowerShell, Explorer-style robocopy, an editor
// atomic-save + in-place edit workflow, and offline/reconnect — never bypassing the OS VFS.
func TestWinFspLiveDriveLetterOperations(t *testing.T) {
	probe := defaultOSDriver().Probe()
	if !probe.Available {
		t.Skipf("WinFsp not installed on host: %s", probe.Detail)
	}

	hub := newTestMountHub(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	peer, _ := hub.connectDevice("winfsp-peer", nil)
	var offline atomic.Bool
	eng, _ := hub.connectDevice("winfsp-mount", &offline)

	// Seed files on hub via independent peer before mounting.
	uploadHelper(t, peer, "/offline/cached.txt", []byte("v1-online-cached\n"), nil)
	uploadHelper(t, peer, "/offline/uncached.txt", []byte("v1-never-read-uncached\n"), nil)

	driveLetter := findFreeDriveLetter(t)
	root := driveLetter + `\`
	stateDir := t.TempDir()

	mounted, err := Mount(ctx, Options{
		Engine:        eng,
		Mountpoint:    driveLetter,
		StateDir:      stateDir,
		FlushInterval: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Mount(%s): %v", driveLetter, err)
	}
	defer func() {
		if err := mounted.Unmount(); err != nil {
			t.Errorf("Unmount(%s): %v", driveLetter, err)
		}
	}()

	t.Logf("Mounted real WinFsp drive at %s (%s)", driveLetter, mounted.Drive.Status().Driver.Detail)

	// 1. PowerShell real drive-letter operations: mkdir, write, read, rename, delete.
	if out, err := runPS(t, fmt.Sprintf(`New-Item -ItemType Directory -Path '%s\ps-dir' -Force | Out-Null; Set-Content -Path '%s\ps-dir\hello.txt' -Value 'hello-from-powershell' -NoNewline`, driveLetter, driveLetter)); err != nil {
		t.Fatalf("PowerShell mkdir+write failed: %v\n%s", err, out)
	}
	gotPS, err := runPS(t, fmt.Sprintf(`Get-Content -Raw -Path '%s\ps-dir\hello.txt'`, driveLetter))
	if err != nil || gotPS != "hello-from-powershell" {
		t.Fatalf("PowerShell read mismatch: err=%v got=%q", err, gotPS)
	}
	if out, err := runPS(t, fmt.Sprintf(`Rename-Item -Path '%s\ps-dir\hello.txt' -NewName 'renamed.txt'`, driveLetter)); err != nil {
		t.Fatalf("PowerShell rename failed: %v\n%s", err, out)
	}
	// Verify through independent peer on hub (proving OS drive-letter op persisted to hub).
	rc, _, err := peer.ReadFile(ctx, "/ps-dir/renamed.txt", 0)
	if err != nil {
		t.Fatalf("hub missing /ps-dir/renamed.txt after PowerShell rename: %v", err)
	}
	hubBytes, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(hubBytes) != "hello-from-powershell" {
		t.Fatalf("hub content mismatch: got %q", string(hubBytes))
	}
	if out, err := runPS(t, fmt.Sprintf(`Remove-Item -Path '%s\ps-dir\renamed.txt'`, driveLetter)); err != nil {
		t.Fatalf("PowerShell delete failed: %v\n%s", err, out)
	}
	if _, err := peer.Client().GetMeta(ctx, "/ps-dir/renamed.txt", ""); err == nil {
		t.Fatalf("expected /ps-dir/renamed.txt to be deleted on hub after PowerShell Remove-Item")
	}

	// 2. Explorer-style copy (robocopy multi-file tree IN to drive letter and OUT to disposable folder).
	srcTree := filepath.Join(t.TempDir(), "src-tree")
	dstTree := filepath.Join(t.TempDir(), "dst-tree")
	if err := os.MkdirAll(filepath.Join(srcTree, "nested"), 0o750); err != nil {
		t.Fatalf("mkdir srcTree: %v", err)
	}
	fileA := bytes.Repeat([]byte("explorer-copy-payload-A-"), 4096) // ~96 KiB
	fileB := bytes.Repeat([]byte("explorer-copy-payload-B-"), 8192) // ~192 KiB
	if err := os.WriteFile(filepath.Join(srcTree, "a.bin"), fileA, 0o644); err != nil {
		t.Fatalf("write a.bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcTree, "nested", "b.bin"), fileB, 0o644); err != nil {
		t.Fatalf("write b.bin: %v", err)
	}

	// robocopy exit codes 0..7 indicate success.
	rcIn := exec.Command("robocopy", srcTree, filepath.Join(root, "explorer-copy"), "/E", "/NFL", "/NDL", "/NJH", "/NJS")
	if out, err := rcIn.CombinedOutput(); err != nil {
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() >= 8 {
			t.Fatalf("robocopy IN to %s failed: %v\n%s", root, err, string(out))
		}
	}
	rcOut := exec.Command("robocopy", filepath.Join(root, "explorer-copy"), dstTree, "/E", "/NFL", "/NDL", "/NJH", "/NJS")
	if out, err := rcOut.CombinedOutput(); err != nil {
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() >= 8 {
			t.Fatalf("robocopy OUT from %s failed: %v\n%s", root, err, string(out))
		}
	}
	gotA, _ := os.ReadFile(filepath.Join(dstTree, "a.bin"))
	gotB, _ := os.ReadFile(filepath.Join(dstTree, "nested", "b.bin"))
	if !bytes.Equal(gotA, fileA) || !bytes.Equal(gotB, fileB) {
		t.Fatalf("Explorer-style robocopy round-trip content mismatch")
	}

	// 2b. Real Windows Explorer Shell.Application CopyHere (literal Explorer copy COM engine) IN & OUT.
	shellSrc := filepath.Join(t.TempDir(), "shell-src")
	shellDst := filepath.Join(t.TempDir(), "shell-dst")
	if err := os.MkdirAll(shellSrc, 0o750); err != nil {
		t.Fatalf("mkdir shellSrc: %v", err)
	}
	if err := os.MkdirAll(shellDst, 0o750); err != nil {
		t.Fatalf("mkdir shellDst: %v", err)
	}
	shellPayload := bytes.Repeat([]byte("windows-explorer-shell-copy-"), 1024)
	if err := os.WriteFile(filepath.Join(shellSrc, "explorer.txt"), shellPayload, 0o644); err != nil {
		t.Fatalf("write explorer.txt: %v", err)
	}
	shellMountDir := filepath.Join(root, "shell-copy")
	if err := os.MkdirAll(shellMountDir, 0o750); err != nil {
		t.Fatalf("mkdir shell-copy on %s: %v", root, err)
	}
	shellScript := fmt.Sprintf(`
$sh = New-Object -ComObject Shell.Application
$dst = $sh.NameSpace('%s')
$dst.CopyHere('%s', 0x14)
$deadline = (Get-Date).AddSeconds(15)
while (-not (Test-Path '%s\explorer.txt') -and (Get-Date) -lt $deadline) { Start-Sleep -Milliseconds 100 }
$out = $sh.NameSpace('%s')
$out.CopyHere('%s\explorer.txt', 0x14)
$deadline = (Get-Date).AddSeconds(15)
while (-not (Test-Path '%s\explorer.txt') -and (Get-Date) -lt $deadline) { Start-Sleep -Milliseconds 100 }
`, shellMountDir, filepath.Join(shellSrc, "explorer.txt"), shellMountDir, shellDst, shellMountDir, shellDst)
	if out, err := runPS(t, shellScript); err != nil {
		t.Fatalf("Windows Explorer Shell.Application CopyHere failed: %v\n%s", err, out)
	}
	gotShell, err := os.ReadFile(filepath.Join(shellDst, "explorer.txt"))
	if err != nil || !bytes.Equal(gotShell, shellPayload) {
		t.Fatalf("Windows Explorer Shell.Application CopyHere round-trip mismatch: err=%v len=%d want=%d", err, len(gotShell), len(shellPayload))
	}

	// 3. Real editor workflows on drive letter:
	//    (a) Real vim.exe editing O:\editor\notes.md (if installed),
	//    (b) In-place open/truncate/write (Notepad-style), (c) atomic temp-file + Move-Item -Force (VS Code-style).
	editorDir := filepath.Join(root, "editor")
	if err := os.MkdirAll(editorDir, 0o750); err != nil {
		t.Fatalf("mkdir editor: %v", err)
	}
	docPath := filepath.Join(editorDir, "notes.md")
	if err := os.WriteFile(docPath, []byte("# Initial\nLine 1\n"), 0o644); err != nil {
		t.Fatalf("editor initial write: %v", err)
	}
	if vimPath := `C:\Program Files\Git\usr\bin\vim.exe`; fileExists(vimPath) {
		vimCmd := exec.Command(vimPath, "-u", "NONE", "-n", "-es", "-c", `1s/Initial/Edited-By-Real-Vim/`, "-c", "wq", docPath)
		if out, err := vimCmd.CombinedOutput(); err != nil {
			t.Fatalf("real vim.exe edit on %s failed: %v\n%s", docPath, err, string(out))
		}
		gotVim, err := os.ReadFile(docPath)
		if err != nil || !strings.Contains(string(gotVim), "# Edited-By-Real-Vim") {
			t.Fatalf("real vim.exe edit did not persist on %s: err=%v got=%q", docPath, err, string(gotVim))
		}
		t.Logf("Verified real vim.exe edit on %s", docPath)
	}
	// In-place editor save (O_RDWR | O_TRUNC).
	f, err := os.OpenFile(docPath, os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatalf("editor open O_RDWR|O_TRUNC: %v", err)
	}
	if _, err := f.WriteString("# Edited In Place\nLine 1 updated\n"); err != nil {
		_ = f.Close()
		t.Fatalf("editor write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("editor close: %v", err)
	}
	// Atomic temp-file + Move-Item -Force overwrite (VS Code / JetBrains style).
	if out, err := runPS(t, fmt.Sprintf(`Set-Content -Path '%s\editor\notes.md.tmp' -Value '# Atomic Editor Save' -NoNewline; Move-Item -Force -Path '%s\editor\notes.md.tmp' -Destination '%s\editor\notes.md'`, driveLetter, driveLetter, driveLetter)); err != nil {
		t.Fatalf("atomic editor save failed: %v\n%s", err, out)
	}
	gotDoc, err := os.ReadFile(docPath)
	if err != nil || string(gotDoc) != "# Atomic Editor Save" {
		t.Fatalf("editor readback mismatch: err=%v got=%q", err, string(gotDoc))
	}

	// 4. Offline & Reconnect through the mounted drive letter!
	// First read cached.txt while online so it enters the LRU cache; do NOT read uncached.txt.
	gotCachedOnline, err := runPS(t, fmt.Sprintf(`Get-Content -Raw -Path '%s\offline\cached.txt'`, driveLetter))
	if err != nil || strings.TrimSpace(gotCachedOnline) != "v1-online-cached" {
		t.Fatalf("online cached.txt read failed: err=%v got=%q", err, gotCachedOnline)
	}

	// Go offline!
	offline.Store(true)

	// (a) Uncached read while offline MUST fail with an OS I/O error.
	if out, err := runPS(t, fmt.Sprintf(`Get-Content -Raw -Path '%s\offline\uncached.txt' -ErrorAction Stop`, driveLetter)); err == nil {
		t.Fatalf("expected offline uncached read to fail with OS error, but succeeded: %q", out)
	}

	// (b) Cached read while offline MUST succeed.
	gotCachedOff, err := runPS(t, fmt.Sprintf(`Get-Content -Raw -Path '%s\offline\cached.txt' -ErrorAction Stop`, driveLetter))
	if err != nil || strings.TrimSpace(gotCachedOff) != "v1-online-cached" {
		t.Fatalf("offline cached.txt read failed: err=%v got=%q", err, gotCachedOff)
	}

	// (c) Offline write to cached file AND brand-new file through drive letter MUST succeed (queued).
	if out, err := runPS(t, fmt.Sprintf(`Set-Content -Path '%s\offline\cached.txt' -Value 'v2-offline-edit' -NoNewline; Set-Content -Path '%s\offline\new-offline.txt' -Value 'created-offline' -NoNewline`, driveLetter, driveLetter)); err != nil {
		t.Fatalf("offline drive-letter writes failed: %v\n%s", err, out)
	}
	if pending := mounted.Drive.Status().PendingWritebacks; pending < 2 {
		t.Fatalf("expected >=2 pending writebacks while offline, got %d", pending)
	}

	// (d) Reconnect: background flush loop syncs queued writes back to hub!
	offline.Store(false)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if mounted.Drive.Status().PendingWritebacks == 0 {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if pending := mounted.Drive.Status().PendingWritebacks; pending != 0 {
		t.Fatalf("expected 0 pending writebacks after reconnect, got %d", pending)
	}

	// Verify both offline edits landed on hub via independent peer!
	for remotePath, want := range map[string]string{
		"/offline/cached.txt":      "v2-offline-edit",
		"/offline/new-offline.txt": "created-offline",
	} {
		rc, _, err := peer.ReadFile(ctx, remotePath, 0)
		if err != nil {
			t.Fatalf("peer missing %s after reconnect: %v", remotePath, err)
		}
		raw, _ := io.ReadAll(rc)
		_ = rc.Close()
		if string(raw) != want {
			t.Fatalf("hub %s mismatch after reconnect: got %q, want %q", remotePath, string(raw), want)
		}
	}
}

// TestWinFspLive10GBStreamingThroughDriveLetter proves a real 10 GiB (10,737,418,240 bytes) file
// written to and read back through the REAL Windows WinFsp mounted drive letter with exact SHA-256
// verification and O(1) memory streaming. Gated by ONNO_RUN_WINFSP_10GB=1.
func TestWinFspLive10GBStreamingThroughDriveLetter(t *testing.T) {
	if os.Getenv("ONNO_RUN_WINFSP_10GB") != "1" {
		t.Skip("set ONNO_RUN_WINFSP_10GB=1 to run the real 10 GiB WinFsp drive-letter streaming test")
	}
	probe := defaultOSDriver().Probe()
	if !probe.Available {
		t.Skipf("WinFsp not installed on host: %s", probe.Detail)
	}

	hub := newTestMountHub(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	eng, _ := hub.connectDevice("winfsp-10gb", nil)
	driveLetter := findFreeDriveLetter(t)
	stateDir := t.TempDir()

	mounted, err := Mount(ctx, Options{
		Engine:     eng,
		Mountpoint: driveLetter,
		StateDir:   stateDir,
	})
	if err != nil {
		t.Fatalf("Mount(%s): %v", driveLetter, err)
	}
	defer func() { _ = mounted.Unmount() }()

	const totalSize int64 = 10 * 1024 * 1024 * 1024 // 10 GiB = 10,737,418,240 bytes
	const bufSize = 4 * 1024 * 1024                 // 4 MiB chunks
	const maxAllowedOSRSSBytes uint64 = 256 * 1024 * 1024
	mountedPath := filepath.Join(driveLetter+`\`, "big-10gb.bin")

	// Sample OS process RSS (WorkingSetSize & PeakWorkingSetSize via psapi.dll GetProcessMemoryInfo)
	// continuously throughout the 10 GiB write+upload and readback.
	var sampledMaxWorkingSet atomic.Uint64
	rssStop := make(chan struct{})
	rssDone := make(chan struct{})
	go func() {
		defer close(rssDone)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			if ws, _, err := winProcessRSSBytes(); err == nil {
				for {
					prev := sampledMaxWorkingSet.Load()
					if ws <= prev || sampledMaxWorkingSet.CompareAndSwap(prev, ws) {
						break
					}
				}
			}
			select {
			case <-rssStop:
				return
			case <-ticker.C:
			}
		}
	}()
	defer func() {
		select {
		case <-rssStop:
		default:
			close(rssStop)
		}
		<-rssDone
	}()

	// 1. Stream 10 GiB directly to the mounted drive letter (O:\big-10gb.bin).
	startWrite := time.Now()
	wf, err := os.Create(mountedPath)
	if err != nil {
		t.Fatalf("os.Create(%s): %v", mountedPath, err)
	}
	writeHash := sha256.New()
	chunk := make([]byte, bufSize)
	var written int64
	for idx := int64(0); written < totalSize; idx++ {
		// Deterministic unique pattern per 4 MiB chunk (no dedup shortcut).
		chunk[0] = byte(idx)
		chunk[1] = byte(idx >> 8)
		chunk[2] = byte(idx >> 16)
		chunk[3] = byte(idx >> 24)
		chunk[bufSize-1] = byte(idx ^ 0xA5)
		n, werr := wf.Write(chunk)
		if werr != nil {
			_ = wf.Close()
			t.Fatalf("write at offset %d: %v", written, werr)
		}
		_, _ = writeHash.Write(chunk[:n])
		written += int64(n)
	}
	if err := wf.Sync(); err != nil {
		_ = wf.Close()
		t.Fatalf("sync 10 GiB file on %s: %v", driveLetter, err)
	}
	if err := wf.Close(); err != nil {
		t.Fatalf("close 10 GiB file on %s (triggers hub chunked upload): %v", driveLetter, err)
	}
	writeDur := time.Since(startWrite)
	wantSHA := hex.EncodeToString(writeHash.Sum(nil))
	t.Logf("10 GiB write+upload via %s completed in %s (sha256=%s)", driveLetter, writeDur.Round(time.Millisecond), wantSHA)

	// Verify hub metadata shows exact 10 GiB size & SHA-256.
	meta, err := eng.Client().GetMeta(ctx, "/big-10gb.bin", "")
	if err != nil {
		t.Fatalf("hub GetMeta /big-10gb.bin: %v", err)
	}
	if meta.Size != totalSize || !strings.EqualFold(meta.SHA256, wantSHA) {
		t.Fatalf("hub 10 GiB meta mismatch: size=%d (want %d) sha=%s (want %s)", meta.Size, totalSize, meta.SHA256, wantSHA)
	}

	// 2. Stream ALL 10 GiB back through the mounted drive letter (O:\big-10gb.bin) and verify SHA-256.
	startRead := time.Now()
	gotSHA, gotBytes := sha256File(t, mountedPath)
	readDur := time.Since(startRead)
	if gotBytes != totalSize || gotSHA != wantSHA {
		t.Fatalf("10 GiB readback via %s mismatch: bytes=%d sha=%s want=%s", driveLetter, gotBytes, gotSHA, wantSHA)
	}

	close(rssStop)
	<-rssDone

	wsBytes, peakWSBytes, err := winProcessRSSBytes()
	if err != nil || peakWSBytes == 0 {
		t.Fatalf("GetProcessMemoryInfo failed: ws=%d peak=%d err=%v", wsBytes, peakWSBytes, err)
	}
	sampledPeakWS := sampledMaxWorkingSet.Load()

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	t.Logf("10 GiB readback via %s completed in %s (OS PeakWorkingSetSize=%.2f MiB, SampledPeakWorkingSet=%.2f MiB, CurrentWorkingSet=%.2f MiB, HeapAlloc=%.2f MiB)",
		driveLetter,
		readDur.Round(time.Millisecond),
		float64(peakWSBytes)/(1024*1024),
		float64(sampledPeakWS)/(1024*1024),
		float64(wsBytes)/(1024*1024),
		float64(ms.HeapAlloc)/(1024*1024))

	if peakWSBytes > maxAllowedOSRSSBytes {
		t.Fatalf("OS PeakWorkingSetSize %.2f MiB exceeded 256 MiB spec ceiling (%.2f MiB)",
			float64(peakWSBytes)/(1024*1024), float64(maxAllowedOSRSSBytes)/(1024*1024))
	}
}
