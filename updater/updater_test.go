package updater

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckForUpdateSkipsNonSemverAssetsPack(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		releases := []releaseItem{
			{
				TagName:    "assets-pack",
				Prerelease: false,
				Assets:     []releaseAsset{{Name: "imgpack-all.zip", BrowserDownloadURL: "https://example.com/imgpack.zip"}},
			},
			{
				TagName:    "v0.2.0",
				Prerelease: false,
				Body:       "new features",
				Assets: []releaseAsset{
					{Name: "source.zip", Type: "source", BrowserDownloadURL: "https://example.com/src.zip"},
					{Name: "my-app-v0.2.0-windows-amd64.zip", Type: "attach", BrowserDownloadURL: "https://example.com/app.zip"},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(releases)
	}))
	defer srv.Close()

	svc := New(Config{
		CurrentVersion: "0.1.5",
		GitCodeRepo:    "owner/repo",
		APIBase:        srv.URL,
		HTTPClient:     srv.Client(),
	})

	st := svc.CheckForUpdate(context.Background())
	if st.State != "available" || st.LatestVersion != "0.2.0" || st.AssetName != "my-app-v0.2.0-windows-amd64.zip" || st.Source != SourceGitCode {
		t.Fatalf("unexpected status: %+v", st)
	}
}

func TestDualSourceFallbackPrimaryFailsSecondarySucceeds(t *testing.T) {
	gcHits := 0
	gcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gcHits++
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer gcSrv.Close()

	ghHits := 0
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ghHits++
		releases := []releaseItem{
			{TagName: "v0.4.0", Draft: true},
			{
				TagName: "v0.3.0",
				HTMLURL: "https://github.com/org/repo/releases/tag/v0.3.0",
				Body:    "Release notes\nSHA256 (tool-v0.3.0-windows-amd64.zip): `0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef`",
				Assets: []releaseAsset{
					{Name: "tool-v0.3.0-windows-amd64.zip", BrowserDownloadURL: "https://github.com/org/repo/releases/download/v0.3.0/tool-v0.3.0-windows-amd64.zip"},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(releases)
	}))
	defer ghSrv.Close()

	svc := New(Config{
		CurrentVersion:    "0.2.0",
		GitCodeRepo:       "org/repo",
		GitHubRepo:        "org/repo",
		SourceOrder:       OrderAuto,
		Language:          "auto",
		APIBase:           gcSrv.URL,
		GitHubAPIBase:     ghSrv.URL,
		HTTPClient:        gcSrv.Client(),
		IsChineseLocaleFn: func() bool { return true }, // Chinese OS: try GitCode first, fallback to GitHub
	})

	st := svc.CheckForUpdate(context.Background())
	if gcHits == 0 || ghHits == 0 {
		t.Fatalf("expected both sources to be tried, gcHits=%d ghHits=%d", gcHits, ghHits)
	}
	if st.State != "available" || st.Source != SourceGitHub || st.LatestVersion != "0.3.0" {
		t.Fatalf("expected fallback to GitHub v0.3.0, got %+v", st)
	}
	if st.ExpectedSHA256 != "0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF" {
		t.Fatalf("unexpected parsed SHA256: %q", st.ExpectedSHA256)
	}
	if len(svc.fallbackDownloadURLs) != 1 || !strings.Contains(svc.fallbackDownloadURLs[0], "gitcode.com/org/repo/releases/download/v0.3.0/tool-v0.3.0-windows-amd64.zip") {
		t.Fatalf("unexpected fallback download URLs: %v", svc.fallbackDownloadURLs)
	}
}

func TestAutoOrderOverseasPrefersGitHub(t *testing.T) {
	gcHits := 0
	gcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gcHits++
		_ = json.NewEncoder(w).Encode([]releaseItem{{TagName: "v0.2.0"}})
	}))
	defer gcSrv.Close()

	ghHits := 0
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ghHits++
		_ = json.NewEncoder(w).Encode([]releaseItem{
			{
				TagName: "v0.2.0",
				Assets:  []releaseAsset{{Name: "app-windows.zip", BrowserDownloadURL: "https://github.com/org/repo/releases/download/v0.2.0/app-windows.zip"}},
			},
		})
	}))
	defer ghSrv.Close()

	svc := New(Config{
		CurrentVersion:    "0.1.0",
		GitCodeRepo:       "org/repo",
		GitHubRepo:        "org/repo",
		SourceOrder:       OrderAuto,
		Language:          "auto",
		APIBase:           gcSrv.URL,
		GitHubAPIBase:     ghSrv.URL,
		HTTPClient:        ghSrv.Client(),
		IsChineseLocaleFn: func() bool { return false }, // Overseas OS: try GitHub first
	})

	st := svc.CheckForUpdate(context.Background())
	if ghHits == 0 || gcHits != 0 {
		t.Fatalf("overseas OS should hit GitHub first without calling GitCode, ghHits=%d gcHits=%d", ghHits, gcHits)
	}
	if st.Source != SourceGitHub || !strings.Contains(st.Message, "Update v0.2.0 available") {
		t.Fatalf("expected English GitHub status, got %+v", st)
	}
}

func TestCheckForUpdateSilentReturnsOfflineOnFailure(t *testing.T) {
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer badSrv.Close()

	svc := New(Config{
		CurrentVersion: "0.1.0",
		GitHubRepo:     "org/repo",
		GitHubAPIBase:  badSrv.URL,
		Language:       "en",
		HTTPClient:     badSrv.Client(),
	})

	st := svc.CheckForUpdateSilent(context.Background())
	if st.State != "offline" {
		t.Fatalf("expected silent check to return offline state, got %+v", st)
	}
}

func TestDownloadWithFallbackAndSHA256Verification(t *testing.T) {
	payload := []byte("PK_TEST_ARCHIVE_CONTENT_FOR_SHA256")
	sum := sha256.Sum256(payload)
	validSHA := strings.ToUpper(hex.EncodeToString(sum[:]))

	badMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("CORRUPTED_DATA"))
	}))
	defer badMirror.Close()

	goodMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
		_, _ = w.Write(payload)
	}))
	defer goodMirror.Close()

	svc := New(Config{
		CurrentVersion:    "0.1.0",
		GitHubRepo:        "org/repo",
		AllowHTTPDownload: true,
		HTTPClient:        goodMirror.Client(),
	})

	dir := t.TempDir()
	path, err := svc.downloadWithFallback(context.Background(), []string{badMirror.URL, goodMirror.URL}, dir, "0.2.0", validSHA)
	if err != nil {
		t.Fatalf("expected fallback mirror to succeed after primary SHA256 mismatch, got err: %v", err)
	}
	defer os.Remove(path)

	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("downloaded content mismatch: err=%v got=%q", err, string(got))
	}

	// Reject when all mirrors fail SHA256
	if _, err := svc.downloadWithFallback(context.Background(), []string{badMirror.URL}, dir, "0.2.0", validSHA); err == nil {
		t.Fatalf("expected SHA256 mismatch error")
	}
}

func TestExtractExeRejectsCorruptOrUndersized(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "bad.zip")

	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("app.exe")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("NOT_MZ_STUB"))
	_ = zw.Close()
	_ = f.Close()

	if _, err := extractExeFromZip(zipPath, dir, 1<<20, 128<<20); err == nil {
		t.Fatalf("expected error for undersized/non-PE stub")
	}
}
