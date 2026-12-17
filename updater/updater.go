package updater

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/610263716-cell/gitcode-updater/netutil"
)

const (
	defaultGitCodeAPIBase = "https://api.gitcode.com/api/v5"
	defaultMaxArchiveSize = 128 << 20 // 128 MiB
	defaultMaxExeSize     = 128 << 20 // 128 MiB
	defaultMinExeSize     = 1 << 20   // 1 MiB floor (prevents truncated stubs; override via Config.MinExeBytes)
)

// Config configures a reusable GitCode Releases desktop auto-updater.
type Config struct {
	// CurrentVersion is the running app semantic version, e.g. "0.1.5".
	CurrentVersion string
	// GitCodeRepo is the public GitCode releases repo in "owner/repo" format.
	GitCodeRepo string
	// UserAgent is sent on HTTP requests (optional; defaults to "gitcode-desktop-updater").
	UserAgent string
	// AssetKeyword prioritizes zip assets whose lowercase name contains this keyword (defaults to "windows").
	AssetKeyword string
	// MinExeBytes rejects extracted executables smaller than this threshold (defaults to 1 MiB).
	MinExeBytes int64
	// MaxExeBytes rejects extracted executables/archives larger than this threshold (defaults to 128 MiB).
	MaxExeBytes int64
	// VerifySelfFlag controls whether the updater runs `<new.exe> --verify-self=<marker>` before replacing.
	// Defaults to true when SkipVerifySelf is false.
	SkipVerifySelf bool
	// RelaunchFn restarts the app after replacement (e.g. mygo.App.Relaunch).
	// If nil, a built-in fallback spawns the replaced executable and calls os.Exit(0).
	RelaunchFn func()
	// HTTPClient allows injecting a custom client for tests; defaults to netutil.NewHTTPClient(0).
	HTTPClient *http.Client
	// APIBase overrides the GitCode API base URL (defaults to https://api.gitcode.com/api/v5).
	APIBase string
}

// Status is JSON-friendly and meant to be returned directly to desktop frontends (MyGo / Wails / WebView).
type Status struct {
	CurrentVersion string `json:"currentVersion"`
	RepoConfigured bool   `json:"repoConfigured"`
	State          string `json:"state"` // idle | checking | up-to-date | available | downloading | ready | error
	LatestVersion  string `json:"latestVersion"`
	ReleaseNotes   string `json:"releaseNotes"`
	ReleaseURL     string `json:"releaseUrl"`
	DownloadURL    string `json:"downloadUrl"`
	AssetName      string `json:"assetName"`
	ProgressPct    int    `json:"progressPct"`
	Message        string `json:"message"`
}

// Service manages version checking, resilient downloading, pre-flight self-verification,
// atomic backup/rollback replacement, and relaunching on Windows.
type Service struct {
	mu          sync.Mutex
	cfg         Config
	httpClient  *http.Client
	status      Status
}

// CleanupOldExecutable removes the leftover `*.old` binary renamed during the previous self-update.
// Call once near the beginning of main().
func CleanupOldExecutable() {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return
	}
	_ = os.Remove(exe + ".old")
}

// HandleVerifySelf intercepts `--verify-self=<markerPath>` at the very top of main().
// Pass an optional smokeCheck callback (e.g. loading embedded frontend/data); if it succeeds,
// this writes "OK <version>" to markerPath and exits with code 0.
func HandleVerifySelf(version string, smokeCheck func() error) {
	if len(os.Args) < 2 || !strings.HasPrefix(os.Args[1], "--verify-self=") {
		return
	}
	markerPath := strings.TrimPrefix(os.Args[1], "--verify-self=")
	if smokeCheck != nil {
		if err := smokeCheck(); err != nil {
			os.Exit(2)
		}
	}
	if err := os.WriteFile(markerPath, []byte("OK "+strings.TrimPrefix(strings.TrimSpace(version), "v")), 0o644); err != nil {
		os.Exit(4)
	}
	os.Exit(0)
}

// New creates a new reusable GitCode updater service.
func New(cfg Config) *Service {
	cfg.CurrentVersion = strings.TrimSpace(cfg.CurrentVersion)
	cfg.GitCodeRepo = strings.TrimSpace(cfg.GitCodeRepo)
	if cfg.UserAgent == "" {
		cfg.UserAgent = "gitcode-desktop-updater"
	}
	if cfg.AssetKeyword == "" {
		cfg.AssetKeyword = "windows"
	}
	if cfg.MinExeBytes <= 0 {
		cfg.MinExeBytes = defaultMinExeSize
	}
	if cfg.MaxExeBytes <= 0 {
		cfg.MaxExeBytes = defaultMaxExeSize
	}
	if cfg.APIBase == "" {
		cfg.APIBase = defaultGitCodeAPIBase
	}
	client := cfg.HTTPClient
	if client == nil {
		client = netutil.NewHTTPClient(0)
	}

	configured := cfg.GitCodeRepo != ""
	msg := "自动更新已就绪"
	if !configured {
		msg = "未配置更新仓库"
	}

	return &Service{
		cfg:        cfg,
		httpClient: client,
		status: Status{
			CurrentVersion: cfg.CurrentVersion,
			RepoConfigured: configured,
			State:          "idle",
			Message:        msg,
		},
	}
}

// GetStatus returns the latest updater status snapshot.
func (s *Service) GetStatus() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// CheckForUpdate queries GitCode Releases API (/releases?per_page=10), filters for valid v* semver releases
// (ignoring non-version asset releases such as "assets-pack"), and compares with CurrentVersion.
func (s *Service) CheckForUpdate(ctx context.Context) Status {
	if s.cfg.GitCodeRepo == "" {
		return s.failStatus(errors.New("未配置发布仓库"))
	}
	s.setProgress("checking", 0, "正在检查新版本…")

	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	apiURL := fmt.Sprintf("%s/repos/%s/releases?per_page=10", strings.TrimRight(s.cfg.APIBase, "/"), s.cfg.GitCodeRepo)
	resp, err := s.doWithRetry(reqCtx, http.MethodGet, apiURL, "application/json", 3)
	if err != nil {
		return s.failStatus(fmt.Errorf("检查更新失败：%s", netutil.FriendlyNetError(err)))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return s.failStatus(fmt.Errorf("发布接口返回 %s", resp.Status))
	}

	var releases []gitcodeRelease
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return s.failStatus(fmt.Errorf("解析版本信息失败：%w", err))
	}

	var bestRel gitcodeRelease
	bestVer := ""
	for _, item := range releases {
		tag := strings.TrimSpace(item.TagName)
		if item.Prerelease || !strings.HasPrefix(strings.ToLower(tag), "v") {
			continue
		}
		ver := strings.TrimPrefix(strings.TrimPrefix(tag, "v"), "V")
		if bestVer == "" || compareSemver(ver, bestVer) > 0 {
			bestVer = ver
			bestRel = item
		}
	}
	if bestVer == "" {
		return s.failStatus(errors.New("暂未找到正式发布版本"))
	}

	latest := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(bestRel.TagName), "v"), "V")
	current := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s.cfg.CurrentVersion), "v"), "V")
	assetName, downloadURL := pickZipAsset(bestRel.Assets, s.cfg.AssetKeyword)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.LatestVersion = latest
	s.status.ReleaseNotes = strings.TrimSpace(bestRel.Body)
	s.status.ReleaseURL = fmt.Sprintf("https://gitcode.com/%s/releases", s.cfg.GitCodeRepo)
	s.status.AssetName = assetName
	s.status.DownloadURL = downloadURL

	if compareSemver(latest, current) > 0 {
		s.status.State = "available"
		if downloadURL != "" {
			s.status.Message = fmt.Sprintf("发现新版本 v%s，点击即可下载并自动重启", latest)
		} else {
			s.status.Message = fmt.Sprintf("发现新版本 v%s，请前往下载页获取安装包", latest)
		}
	} else {
		s.status.State = "up-to-date"
		s.status.Message = fmt.Sprintf("当前 v%s 已是最新版本", current)
	}
	return s.status
}

// InstallAndRelaunch downloads the Windows zip release, verifies integrity & PE header,
// runs --verify-self smoke check, safely replaces the binary with rollback protection, and relaunches.
func (s *Service) InstallAndRelaunch(ctx context.Context) Status {
	s.mu.Lock()
	dlURL := s.status.DownloadURL
	version := s.status.LatestVersion
	s.mu.Unlock()

	if dlURL == "" {
		return s.failStatus(errors.New("当前没有待安装的更新包，请先检查更新"))
	}
	if runtime.GOOS != "windows" {
		return s.failStatus(errors.New("当前自替换仅支持 Windows 平台"))
	}
	if !strings.HasPrefix(dlURL, "https://") {
		return s.failStatus(errors.New("仅允许 HTTPS 下载更新包"))
	}

	exePath, err := os.Executable()
	if err != nil {
		return s.failStatus(fmt.Errorf("定位当前程序失败：%w", err))
	}
	exeDir := filepath.Dir(exePath)

	s.setProgress("downloading", 0, fmt.Sprintf("正在下载 v%s…", version))

	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	resp, err := s.doWithRetry(reqCtx, http.MethodGet, dlURL, "", 3)
	if err != nil {
		return s.failStatus(fmt.Errorf("下载更新包失败：%s", netutil.FriendlyNetError(err)))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return s.failStatus(fmt.Errorf("下载更新包返回 %s", resp.Status))
	}

	tmpZip, err := os.CreateTemp(exeDir, ".update-*.zip")
	if err != nil {
		return s.failStatus(fmt.Errorf("当前目录不可写，无法自动替换：%w", err))
	}
	tmpZipPath := tmpZip.Name()
	defer os.Remove(tmpZipPath)

	total := resp.ContentLength
	var downloaded int64
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			downloaded += int64(n)
			if downloaded > s.cfg.MaxExeBytes {
				tmpZip.Close()
				return s.failStatus(errors.New("更新包体积超过安全上限"))
			}
			if _, wErr := tmpZip.Write(buf[:n]); wErr != nil {
				tmpZip.Close()
				return s.failStatus(wErr)
			}
			if total > 0 {
				pct := int(downloaded * 90 / total)
				s.setProgress("downloading", pct, fmt.Sprintf("正在下载 v%s (%d%%)…", version, pct))
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			tmpZip.Close()
			return s.failStatus(fmt.Errorf("下载中断：%w", readErr))
		}
	}
	if err := tmpZip.Close(); err != nil {
		return s.failStatus(err)
	}
	if total > 0 && downloaded != total {
		return s.failStatus(fmt.Errorf("下载不完整（已下载 %d / 期望 %d 字节），已中止替换", downloaded, total))
	}

	s.setProgress("downloading", 90, "正在解压并校验安装包完整性…")
	newExePath, err := extractExeFromZip(tmpZipPath, exeDir, s.cfg.MinExeBytes, s.cfg.MaxExeBytes)
	if err != nil {
		return s.failStatus(err)
	}
	defer os.Remove(newExePath)

	if !s.cfg.SkipVerifySelf {
		s.setProgress("downloading", 94, "正在对新版程序执行启动前自检…")
		if err := verifyExecutableSelfTest(ctx, newExePath); err != nil {
			return s.failStatus(fmt.Errorf("新版程序启动前自检未通过（原版本未受影响）：%w", err))
		}
	}

	s.setProgress("downloading", 97, "自检通过，正在安全替换程序文件…")
	oldExePath := exePath + ".old"
	_ = os.Remove(oldExePath)
	if err := os.Rename(exePath, oldExePath); err != nil {
		return s.failStatus(fmt.Errorf("替换旧版本失败（原版本完好）：%w", err))
	}
	if err := os.Rename(newExePath, exePath); err != nil {
		_ = os.Rename(oldExePath, exePath)
		return s.failStatus(fmt.Errorf("写入新版本失败（已自动回滚）：%w", err))
	}

	st := s.setProgress("ready", 100, fmt.Sprintf("已更新至 v%s，正在重启应用…", version))
	go func() {
		time.Sleep(400 * time.Millisecond)
		if s.cfg.RelaunchFn != nil {
			s.cfg.RelaunchFn()
			return
		}
		_ = exec.Command(exePath).Start()
		os.Exit(0)
	}()
	return st
}

// OpenReleasePage opens the GitCode Releases page in the default system browser as a manual fallback.
func (s *Service) OpenReleasePage() error {
	s.mu.Lock()
	target := s.status.ReleaseURL
	if target == "" && s.cfg.GitCodeRepo != "" {
		target = fmt.Sprintf("https://gitcode.com/%s/releases", s.cfg.GitCodeRepo)
	}
	s.mu.Unlock()
	if !strings.HasPrefix(target, "https://") {
		return errors.New("invalid release url")
	}
	if runtime.GOOS == "windows" {
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", target).Start()
	}
	return nil
}

func (s *Service) doWithRetry(ctx context.Context, method, rawURL, accept string, attempts int) (*http.Response, error) {
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(i) * 700 * time.Millisecond):
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", s.cfg.UserAgent)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		resp, err := s.httpClient.Do(req)
		if err == nil {
			return resp, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func verifyExecutableSelfTest(ctx context.Context, exePath string) error {
	markerFile, err := os.CreateTemp(filepath.Dir(exePath), ".verify-*.ok")
	if err != nil {
		return err
	}
	markerPath := markerFile.Name()
	markerFile.Close()
	defer os.Remove(markerPath)

	testCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(testCtx, exePath, "--verify-self="+markerPath)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("无法运行新版程序 (%v)", err)
	}
	raw, err := os.ReadFile(markerPath)
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(raw)), "OK ") {
		return fmt.Errorf("自检结果校验失败: %q", strings.TrimSpace(string(raw)))
	}
	return nil
}

func extractExeFromZip(zipPath, dstDir string, minBytes, maxBytes int64) (string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", fmt.Errorf("解压更新包失败：%w", err)
	}
	defer zr.Close()

	var target *zip.File
	for _, f := range zr.File {
		if !f.FileInfo().IsDir() && strings.HasSuffix(strings.ToLower(f.Name), ".exe") {
			target = f
			break
		}
	}
	if target == nil {
		return "", errors.New("更新压缩包内未找到 .exe 程序文件")
	}

	rc, err := target.Open()
	if err != nil {
		return "", err
	}
	defer rc.Close()

	out, err := os.CreateTemp(dstDir, ".update-new-*.exe")
	if err != nil {
		return "", err
	}
	outPath := out.Name()

	written, copyErr := io.Copy(out, io.LimitReader(rc, maxBytes+1))
	closeZipErr := rc.Close()
	closeOutErr := out.Close()
	if copyErr != nil || closeZipErr != nil || closeOutErr != nil {
		os.Remove(outPath)
		return "", errors.New("解压校验失败（压缩包可能已损坏）")
	}
	if written < minBytes || written > maxBytes {
		os.Remove(outPath)
		return "", fmt.Errorf("解压出的可执行文件体积异常（%d 字节），已拒绝替换", written)
	}

	hdr := make([]byte, 2)
	f, err := os.Open(outPath)
	if err != nil {
		os.Remove(outPath)
		return "", err
	}
	_, _ = io.ReadFull(f, hdr)
	f.Close()
	if hdr[0] != 'M' || hdr[1] != 'Z' {
		os.Remove(outPath)
		return "", errors.New("校验失败：更新包内并非有效的 Windows 可执行文件")
	}
	return outPath, nil
}

type gitcodeAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Type               string `json:"type"`
}

type gitcodeRelease struct {
	TagName    string         `json:"tag_name"`
	Name       string         `json:"name"`
	Body       string         `json:"body"`
	Prerelease bool           `json:"prerelease"`
	Assets     []gitcodeAsset `json:"assets"`
}

func pickZipAsset(assets []gitcodeAsset, keyword string) (string, string) {
	kw := strings.ToLower(strings.TrimSpace(keyword))
	if kw != "" {
		for _, a := range assets {
			if strings.EqualFold(a.Type, "source") {
				continue
			}
			low := strings.ToLower(a.Name)
			if strings.HasSuffix(low, ".zip") && strings.Contains(low, kw) {
				return a.Name, a.BrowserDownloadURL
			}
		}
	}
	for _, a := range assets {
		if strings.EqualFold(a.Type, "source") {
			continue
		}
		if strings.HasSuffix(strings.ToLower(a.Name), ".zip") {
			return a.Name, a.BrowserDownloadURL
		}
	}
	return "", ""
}

func compareSemver(a, b string) int {
	pa := parseSemverParts(a)
	pb := parseSemverParts(b)
	for i := 0; i < 3; i++ {
		if pa[i] > pb[i] {
			return 1
		}
		if pa[i] < pb[i] {
			return -1
		}
	}
	return 0
}

func parseSemverParts(v string) [3]int {
	v = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(v), "v"), "V")
	if idx := strings.IndexAny(v, "-+"); idx >= 0 {
		v = v[:idx]
	}
	var out [3]int
	parts := strings.Split(v, ".")
	for i := 0; i < len(parts) && i < 3; i++ {
		n, _ := strconv.Atoi(parts[i])
		out[i] = n
	}
	return out
}

func (s *Service) setProgress(state string, pct int, msg string) Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.State = state
	s.status.ProgressPct = pct
	s.status.Message = msg
	return s.status
}

func (s *Service) failStatus(err error) Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.State = "error"
	s.status.Message = err.Error()
	return s.status
}
