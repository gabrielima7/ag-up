package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gabrielima7/ag-up/internal/config"
	"github.com/gabrielima7/ag-up/internal/manifest"
	"github.com/gabrielima7/ag-up/pkg/xdg"
)

func TestUpdateAllChaosRace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	// manifest.Load() will create a new empty manifest if it doesn't exist
	m, err := manifest.Load()
	if err != nil && err.Error() != "updater: async.Map failed: context canceled" {
		t.Fatalf("failed to load manifest: %v", err)
	}

	// Spin up a dummy HTTP server for checker
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/manifest.json" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"version": "1.2.3", "url": "http://%s/agy.tar.gz", "sha512": ""}`+"\n", r.Host)
			return
		}
		if r.URL.Path == "/agy.tar.gz" {
			// Delay slightly to ensure context cancellation occurs during the download phase
			time.Sleep(50 * time.Millisecond)
			_, _ = w.Write([]byte("fake tarball data"))
			return
		}
	}))
	defer ts.Close()

	specs := []config.AppSpec{
		{
			ID:               "agy",
			Name:             "Google Antigravity CLI",
			BinaryName:       "agy",
			ManifestURL:      ts.URL + "/manifest.json",
			TarballInnerName: "antigravity",
			IsGUI:            false,
		},
		{
			ID:               "agy2",
			Name:             "Google Antigravity CLI 2",
			BinaryName:       "agy2",
			ManifestURL:      ts.URL + "/manifest.json",
			TarballInnerName: "antigravity",
			IsGUI:            false,
		},
		{
			ID:               "agy3",
			Name:             "Google Antigravity CLI 3",
			BinaryName:       "agy3",
			ManifestURL:      ts.URL + "/manifest.json",
			TarballInnerName: "antigravity",
			IsGUI:            false,
		},
	}

	ctx, cancel := context.WithCancel(context.Background())

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()

	results, err := UpdateAll(ctx, specs, m, 1)

	wg.Wait()

	if err != nil && err.Error() != "updater: async.Map failed: context canceled" {
		t.Fatalf("UpdateAll returned error: %v", err)
	}

	for _, res := range results {
		if res.IsOk() {
			t.Log("Warning: test completed too quickly and succeeded instead of cancelling.")
		}
	}
}

func TestExtractAndInstallZipSlipAndHardening(t *testing.T) {
	tempHome := t.TempDir()
	t.Setenv("HOME", tempHome)
	t.Setenv("USERPROFILE", tempHome)

	// Create test tar.gz
	tarPath := filepath.Join(tempHome, "test_package.tar.gz")
	f, err := os.Create(tarPath)
	if err != nil {
		t.Fatalf("create tar: %v", err)
	}

	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)

	// 1. Regular binary "antigravity" with SUID bit (04755)
	binContent := []byte("#!/bin/sh\necho test\n")
	binHdr := &tar.Header{
		Name:     "antigravity",
		Mode:     04755,
		Size:     int64(len(binContent)),
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(binHdr); err != nil {
		t.Fatalf("write bin header: %v", err)
	}
	if _, err := tw.Write(binContent); err != nil {
		t.Fatalf("write bin content: %v", err)
	}

	// 2. Malicious Zip Slip entry with relative traversal
	slipContent := []byte("pwned")
	slipHdr := &tar.Header{
		Name:     "../evil_slip.txt",
		Mode:     0644,
		Size:     int64(len(slipContent)),
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(slipHdr); err != nil {
		t.Fatalf("write slip header: %v", err)
	}
	if _, err := tw.Write(slipContent); err != nil {
		t.Fatalf("write slip content: %v", err)
	}

	// 3. Subdirectory and safe file
	subContent := []byte("hello safe file")
	subHdr := &tar.Header{
		Name:     "sub/file.txt",
		Mode:     0644,
		Size:     int64(len(subContent)),
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(subHdr); err != nil {
		t.Fatalf("write sub header: %v", err)
	}
	if _, err := tw.Write(subContent); err != nil {
		t.Fatalf("write sub content: %v", err)
	}

	// 4. Safe symlink
	safeSymHdr := &tar.Header{
		Name:     "sub/safelink",
		Linkname: "file.txt",
		Typeflag: tar.TypeSymlink,
	}
	if err := tw.WriteHeader(safeSymHdr); err != nil {
		t.Fatalf("write safe symlink header: %v", err)
	}

	// 5. Escaping symlink
	badSymHdr := &tar.Header{
		Name:     "sub/escapelink",
		Linkname: "../../outside.txt",
		Typeflag: tar.TypeSymlink,
	}
	if err := tw.WriteHeader(badSymHdr); err != nil {
		t.Fatalf("write bad symlink header: %v", err)
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	_ = f.Close()

	spec := config.AppSpec{
		ID:               "test-app",
		Name:             "Test Application",
		BinaryName:       "test-app",
		TarballInnerName: "antigravity",
		IsGUI:            false,
	}

	ctx := context.Background()
	binPath, err := extractAndInstall(ctx, tarPath, spec)
	if err != nil {
		t.Fatalf("extractAndInstall failed: %v", err)
	}

	if binPath == "" {
		t.Fatalf("expected binary path, got empty string")
	}

	// Check SUID bit is masked on extracted binary
	fi, err := os.Stat(binPath)
	if err != nil {
		t.Fatalf("stat installed binary: %v", err)
	}
	if fi.Mode()&os.ModeSetuid != 0 {
		t.Errorf("expected SUID bit to be masked, got mode: %v", fi.Mode())
	}

	// Check that evil_slip was NOT created outside dataDir
	dataDir, err := xdg.DataDir(spec.ID)
	if err != nil {
		t.Fatalf("get data dir: %v", err)
	}
	escapedPath := filepath.Join(filepath.Dir(dataDir), "evil_slip.txt")
	if _, err := os.Stat(escapedPath); !os.IsNotExist(err) {
		t.Errorf("security failure: Zip Slip file was extracted to %q", escapedPath)
	}

	// Check that escaping symlink was not created outside or pointing outside
	badSymPath := filepath.Join(dataDir, "sub", "escapelink")
	if _, err := os.Lstat(badSymPath); err == nil {
		t.Errorf("security failure: escaping symlink %q was created", badSymPath)
	}
}

func TestHardLimitReader(t *testing.T) {
	t.Run("under_limit", func(t *testing.T) {
		data := []byte("hello world under limit")
		r := &hardLimitReader{r: bytes.NewReader(data), limit: 100}
		buf := make([]byte, 10)
		var total int
		for {
			n, err := r.Read(buf)
			total += n
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		}
		if total != len(data) {
			t.Errorf("expected %d bytes, read %d", len(data), total)
		}
	})

	t.Run("exact_limit", func(t *testing.T) {
		data := make([]byte, 64)
		for i := range data {
			data[i] = byte(i)
		}
		r := &hardLimitReader{r: bytes.NewReader(data), limit: 64}
		buf := make([]byte, 16)
		var total int
		for {
			n, err := r.Read(buf)
			total += n
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("unexpected error reading exact limit: %v", err)
			}
		}
		if total != 64 {
			t.Errorf("expected 64 bytes, read %d", total)
		}

		// Subsequent read should cleanly return 0, io.EOF without false error
		n, err := r.Read(buf)
		if n != 0 || err != io.EOF {
			t.Errorf("expected (0, EOF), got (%d, %v)", n, err)
		}
	})

	t.Run("exceeds_limit", func(t *testing.T) {
		data := make([]byte, 128)
		r := &hardLimitReader{r: bytes.NewReader(data), limit: 50}
		buf := make([]byte, 32)
		var readErr error
		for {
			_, err := r.Read(buf)
			if err != nil {
				readErr = err
				break
			}
		}
		if readErr == nil {
			t.Fatalf("expected error when reading beyond limit, got nil")
		}
		if !strings.Contains(readErr.Error(), "hard limit exceeded") {
			t.Errorf("expected 'hard limit exceeded' error, got %v", readErr)
		}

		// Subsequent read should also fail immediately without further reading
		n, err := r.Read(buf)
		if n != 0 || err == nil || !strings.Contains(err.Error(), "hard limit exceeded") {
			t.Errorf("expected reentrant error on subsequent read, got n=%d err=%v", n, err)
		}
	})

	t.Run("empty_reader", func(t *testing.T) {
		r := &hardLimitReader{r: bytes.NewReader(nil), limit: 10}
		buf := make([]byte, 10)
		n, err := r.Read(buf)
		if n != 0 || err != io.EOF {
			t.Errorf("expected (0, EOF) on empty reader, got (%d, %v)", n, err)
		}
	})
}

func TestDecompressionBombProtection(t *testing.T) {
	// Verify that hardLimitReader prevents unbounded decompression in an io.Copy buffer pipeline
	oversizedData := bytes.Repeat([]byte("A"), 1024*1024) // 1MB payload
	smallLimit := int64(256 * 1024)                       // 256KB limit
	r := &hardLimitReader{r: bytes.NewReader(oversizedData), limit: smallLimit}

	var out bytes.Buffer
	buf := make([]byte, 32*1024)
	_, err := io.CopyBuffer(&out, r, buf)
	if err == nil {
		t.Fatalf("expected error from io.CopyBuffer on bomb data, got nil")
	}
	if !strings.Contains(err.Error(), "hard limit exceeded") {
		t.Errorf("expected hard limit exceeded, got: %v", err)
	}
}

func TestVerifySHA512(t *testing.T) {
	content := []byte("fake tarball bytes")
	f := filepath.Join(t.TempDir(), "pkg.tar.gz")
	if err := os.WriteFile(f, content, 0600); err != nil {
		t.Fatalf("write test file: %v", err)
	}
	sum := sha512.Sum512(content)
	correct := hex.EncodeToString(sum[:])
	divergentSum := sha512.Sum512([]byte("other bytes"))

	cases := []struct {
		name     string
		expected string
		wantErr  bool
	}{
		{"correct", correct, false},
		{"correct_uppercase", strings.ToUpper(correct), false},
		{"missing", "", true},
		{"short_sha256_length", hex.EncodeToString(sum[:32]), true},
		{"non_hex", strings.Repeat("z", 128), true},
		{"odd_length", correct[:127], true},
		{"divergent", hex.EncodeToString(divergentSum[:]), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := verifySHA512(f, tc.expected)
			if tc.wantErr && err == nil {
				t.Errorf("verifySHA512(%q) = nil, want error", tc.expected)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("verifySHA512(correct) = %v, want nil", err)
			}
		})
	}
}

func TestSHA512Required(t *testing.T) {
	// Only the CLI downloads via a manifest that provides a checksum;
	// IDE/Hub releases are scraped from HTML and carry none.
	if !sha512Required(config.CLIApp) {
		t.Errorf("sha512Required(CLIApp) = false, want true")
	}
	if sha512Required(config.IDEApp) {
		t.Errorf("sha512Required(IDEApp) = true, want false")
	}
	if sha512Required(config.HubApp) {
		t.Errorf("sha512Required(HubApp) = true, want false")
	}
}

// makeCLITarball builds an in-memory .tar.gz containing a single executable
// named "antigravity" with the given content.
func makeCLITarball(t *testing.T, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{
		Name:     "antigravity",
		Mode:     0755,
		Size:     int64(len(content)),
		Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatalf("write tar header: %v", err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatalf("write tar content: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

func TestUpdateCLISHA512Required(t *testing.T) {
	binContent := []byte("#!/bin/sh\necho agy-test\n")
	tarball := makeCLITarball(t, binContent)
	sum := sha512.Sum512(tarball)
	correct := hex.EncodeToString(sum[:])
	otherSum := sha512.Sum512([]byte("other tarball"))
	divergent := hex.EncodeToString(otherSum[:])

	cases := []struct {
		name    string
		sha512  string
		wantErr bool
	}{
		{"valid_sha512_installs", correct, false},
		{"missing_sha512_aborts", "", true},
		{"invalid_sha512_aborts", "not-a-checksum", true},
		{"divergent_sha512_aborts", divergent, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)

			m, err := manifest.Load()
			if err != nil {
				t.Fatalf("load manifest: %v", err)
			}

			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/manifest.json":
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"version": "1.2.3", "url": "http://%s/agy.tar.gz", "sha512": %q}`+"\n", r.Host, tc.sha512)
				case "/agy.tar.gz":
					_, _ = w.Write(tarball)
				default:
					http.NotFound(w, r)
				}
			}))
			defer ts.Close()

			spec := config.AppSpec{
				ID:               "test-cli",
				Name:             "Test CLI",
				BinaryName:       "test-cli",
				ManifestURL:      ts.URL + "/manifest.json",
				TarballInnerName: "antigravity",
				IsGUI:            false,
			}

			binDir, err := xdg.BinDir()
			if err != nil {
				t.Fatalf("resolve bin dir: %v", err)
			}
			destPath := filepath.Join(binDir, spec.BinaryName)

			// Pre-seed the destination: a failed update must not touch it.
			sentinel := []byte("previous install - must survive aborted update\n")
			if err := os.MkdirAll(binDir, 0750); err != nil {
				t.Fatalf("mkdir bin dir: %v", err)
			}
			if err := os.WriteFile(destPath, sentinel, 0755); err != nil {
				t.Fatalf("seed destination: %v", err)
			}

			res := Update(context.Background(), spec, m, 1)
			if tc.wantErr {
				if res.IsOk() {
					t.Fatalf("Update succeeded with sha512 %q, want failure", tc.sha512)
				}
				got, err := os.ReadFile(destPath)
				if err != nil {
					t.Fatalf("read destination after aborted update: %v", err)
				}
				if !bytes.Equal(got, sentinel) {
					t.Errorf("aborted update modified %q: got %q, want sentinel untouched", destPath, got)
				}
				return
			}

			if res.IsErr() {
				t.Fatalf("Update with valid sha512 failed: %v", res.Error())
			}
			summary, _ := res.Unwrap()
			if !summary.SHA512Verified {
				t.Errorf("SHA512Verified = false, want true")
			}
			got, err := os.ReadFile(destPath)
			if err != nil {
				t.Fatalf("read installed binary: %v", err)
			}
			if !bytes.Equal(got, binContent) {
				t.Errorf("installed binary = %q, want %q", got, binContent)
			}
		})
	}
}
