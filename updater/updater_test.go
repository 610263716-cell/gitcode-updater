package updater

import (
	"archive/zip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckForUpdateSkipsNonSemverAssetsPack(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		releases := []gitcodeRelease{
			{
				TagName:    "assets-pack",
				Prerelease: false,
				Assets:     []gitcodeAsset{{Name: "imgpack-all.zip", BrowserDownloadURL: "https://example.com/imgpack.zip"}},
			},
			{
				TagName:    "v0.2.0",
				Prerelease: false,
				Body:       "new features",
				Assets: []gitcodeAsset{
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
	if st.State != "available" || st.LatestVersion != "0.2.0" || st.AssetName != "my-app-v0.2.0-windows-amd64.zip" {
		t.Fatalf("unexpected status: %+v", st)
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
