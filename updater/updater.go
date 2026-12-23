package updater

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/610263716-cell/gitcode-updater/netutil"
)

const (
	defaultGitCodeAPIBase = "https://api.gitcode.com/api/v5"
	defaultGitHubAPIBase  = "https://api.github.com"
	defaultMaxArchiveSize = 128 << 20 // 128 MiB
	defaultMaxExeSize     = 128 << 20 // 128 MiB
	defaultMinExeSize     = 1 << 20   // 1 MiB floor (prevents truncated stubs; override via Config.MinExeBytes)
)

const (
	SourceGitCode = "gitcode"
	SourceGitHub  = "github"

	OrderAuto         = "auto"
	OrderGitCodeFirst = "gitcode-first"
	OrderGitHubFirst  = "github-first"
)

// Config configures a reusable GitCode / GitHub dual-source desktop auto-updater.
type Config struct {
	// CurrentVersion is the running app semantic version, e.g. "0.1.5".
	CurrentVersion string
	// GitCodeRepo is the public GitCode releases repo in "owner/repo" format (optional if GitHubRepo is set).
	GitCodeRepo string
	// GitHubRepo is the public GitHub releases repo in "owner/repo" format (optional if GitCodeRepo is set).
	GitHubRepo string
	// SourceOrder controls dual-source priority: "auto" (default: Chinese OS -> GitCode first, others -> GitHub first),
	// "gitcode-first", or "github-first".
	SourceOrder string
	// Language controls user-facing status messages: "" / "zh" (default for backward compatibility), "en", or "auto".
	Language string
	// UserAgent is sent on HTTP requests (optional; defaults to "gitcode-desktop-updater").
	UserAgent string
	// AssetKeyword prioritizes zip assets whose lowercase name contains this keyword (defaults to "windows").
	AssetKeyword string
	// MinExeBytes rejects extracted executables smaller than this threshold (defaults to 1 MiB).
	MinExeBytes int64
	// MaxExeBytes rejects extracted executables/archives larger than this threshold (defaults to 128 MiB).
	MaxExeBytes int64
	// SkipVerifySelf disables running `<new.exe> --verify-self=<marker>` before replacing.
	SkipVerifySelf bool
	// AllowHTTPDownload allows non-HTTPS download URLs (for local unit tests only; keep false in production).
	AllowHTTPDownload bool
	// RelaunchFn restarts the app after replacement (e.g. mygo.App.Relaunch).
	// If nil, a built-in fallback spawns the replaced executable and calls os.Exit(0).
	RelaunchFn func()
	// HTTPClient allows injecting a custom client for tests; defaults to netutil.NewHTTPClient(0).
	HTTPClient *http.Client
	// APIBase overrides the GitCode API base URL (defaults to https://api.gitcode.com/api/v5).
	APIBase string
	// GitHubAPIBase overrides the GitHub API base URL (defaults to https://api.github.com).
	GitHubAPIBase string
	// IsChineseLocaleFn overrides OS locale detection for tests; defaults to netutil.IsChineseLocale.
	IsChineseLocaleFn func() bool
}

// Status is JSON-friendly and meant to be returned directly to desktop frontends (MyGo / Wails / WebView).
type Status struct {
	CurrentVersion string `json:"currentVersion"`
	RepoConfigured bool   `json:"repoConfigured"`
	State          string `json:"state"` // idle | checking | up-to-date | available | downloading | ready | offline | error
	LatestVersion  string `json:"latestVersion"`
	ReleaseNotes   string `json:"releaseNotes"`
	ReleaseURL     string `json:"releaseUrl"`
	DownloadURL    string `json:"downloadUrl"`
	AssetName      string `json:"assetName"`
	Source         string `json:"source,omitempty"`         // "gitcode" | "github"
	ExpectedSHA256 string `json:"expectedSha256,omitempty"` // parsed from release notes if present
	ProgressPct    int    `json:"progressPct"`
	Message        string `json:"message"`
}

type releaseSource struct {
	kind       string
	repo       string
	apiBase    string
	accept     string
	releaseURL string
}

// Service manages version checking, dual-source fallback downloading, SHA256 + PE + self-test verification,
// atomic backup/rollback replacement, and relaunching on Windows.
type Service struct {
	mu                   sync.Mutex
	cfg                  Config
	lang                 string
	httpClient           *http.Client
	status               Status
	fallbackDownloadURLs []string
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

// New creates a new reusable dual-source (GitCode + GitHub) updater service.
func New(cfg Config) *Service {
	cfg.CurrentVersion = strings.TrimSpace(cfg.CurrentVersion)
	cfg.GitCodeRepo = strings.TrimSpace(cfg.GitCodeRepo)
	cfg.GitHubRepo = strings.TrimSpace(cfg.GitHubRepo)
	cfg.SourceOrder = strings.ToLower(strings.TrimSpace(cfg.SourceOrder))
	if cfg.SourceOrder == "" {
		cfg.SourceOrder = OrderAuto
	}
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
	if cfg.GitHubAPIBase == "" {
		cfg.GitHubAPIBase = defaultGitHubAPIBase
	}
	if cfg.IsChineseLocaleFn == nil {
		cfg.IsChineseLocaleFn = netutil.IsChineseLocale
	}
	client := cfg.HTTPClient
	if client == nil {
		client = netutil.NewHTTPClient(0)
	}

	lang := resolveLanguage(cfg.Language, cfg.IsChineseLocaleFn)
	configured := cfg.GitCodeRepo != "" || cfg.GitHubRepo != ""

	s := &Service{
		cfg:        cfg,
		lang:       lang,
		httpClient: client,
		status: Status{
			CurrentVersion: cfg.CurrentVersion,
			RepoConfigured: configured,
			State:          "idle",
		},
	}
	if configured {
		s.status.Message = s.tr("自动更新已就绪", "Auto-update ready")
	} else {
		s.status.Message = s.tr("未配置更新仓库", "Update repository not configured")
	}
	return s
}

func resolveLanguage(cfgLang string, isZhFn func() bool) string {
	switch strings.ToLower(strings.TrimSpace(cfgLang)) {
	case "en", "english":
		return "en"
	case "auto":
		if isZhFn != nil && isZhFn() {
			return "zh"
		}
		return "en"
	default:
		return "zh"
	}
}

func (s *Service) tr(zh, en string) string {
	if s.lang == "en" {
		return en
	}
	return zh
}

func (s *Service) orderedSources() []releaseSource {
	var gc, gh *releaseSource
	if s.cfg.GitCodeRepo != "" {
		gc = &releaseSource{
			kind:       SourceGitCode,
			repo:       s.cfg.GitCodeRepo,
			apiBase:    strings.TrimRight(s.cfg.APIBase, "/"),
			accept:     "application/json",
			releaseURL: fmt.Sprintf("https://gitcode.com/%s/releases", s.cfg.GitCodeRepo),
		}
	}
	if s.cfg.GitHubRepo != "" {
		gh = &releaseSource{
			kind:       SourceGitHub,
			repo:       s.cfg.GitHubRepo,
			apiBase:    strings.TrimRight(s.cfg.GitHubAPIBase, "/"),
			accept:     "application/vnd.github+json",
			releaseURL: fmt.Sprintf("https://github.com/%s/releases", s.cfg.GitHubRepo),
		}
	}

	preferGitHub := false
	switch s.cfg.SourceOrder {
	case OrderGitHubFirst:
		preferGitHub = true
	case OrderGitCodeFirst:
		preferGitHub = false
	default: // OrderAuto
		preferGitHub = !s.cfg.IsChineseLocaleFn()
	}

	var out []releaseSource
	if preferGitHub {
		if gh != nil {
			out = append(out, *gh)
		}
		if gc != nil {
			out = append(out, *gc)
		}
	} else {
		if gc != nil {
			out = append(out, *gc)
		}
		if gh != nil {
			out = append(out, *gh)
		}
	}
	return out
}

// GetStatus returns the latest updater status snapshot.
func (s *Service) GetStatus() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// CheckForUpdate queries configured release sources in priority order (falling back automatically
// when the primary source is unreachable or returns no valid release), filters for valid v* semver
// releases (ignoring drafts, prereleases, and non-version releases such as "assets-pack"), and
// compares against CurrentVersion.
func (s *Service) CheckForUpdate(ctx context.Context) Status {
	return s.checkForUpdate(ctx, false)
}

// CheckForUpdateSilent is meant for automatic background checks at app startup.
// It uses a tighter per-source timeout and transitions to state="offline" (instead of "error")
// when no update source can be reached, so offline desktop environments are never disrupted.
func (s *Service) CheckForUpdateSilent(ctx context.Context) Status {
	return s.checkForUpdate(ctx, true)
}

func (s *Service) checkForUpdate(ctx context.Context, silent bool) Status {
	sources := s.orderedSources()
	if len(sources) == 0 {
		return s.failStatus(errors.New(s.tr("未配置发布仓库", "No release repository configured")))
	}
	s.setProgress("checking", 0, s.tr("正在检查新版本…", "Checking for updates..."))

	perSourceTimeout := 15 * time.Second
	attempts := 2
	if silent {
		perSourceTimeout = 6 * time.Second
		attempts = 1
	} else if len(sources) == 1 {
		perSourceTimeout = 20 * time.Second
		attempts = 3
	}

	var (
		matchedSrc releaseSource
		bestRel    releaseItem
		bestVer    string
		lastErr    error
	)

	for _, src := range sources {
		rel, ver, err := s.fetchLatestRelease(ctx, src, perSourceTimeout, attempts)
		if err != nil {
			lastErr = err
			continue
		}
		matchedSrc = src
		bestRel = rel
		bestVer = ver
		break
	}

	if bestVer == "" {
		if silent {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.status.State = "offline"
			s.status.ProgressPct = 0
			s.status.Message = s.tr("当前离线或无法连接更新源，已跳过检查", "Offline or update server unreachable; skipped")
			return s.status
		}
		if lastErr == nil {
			lastErr = errors.New(s.tr("暂未找到正式发布版本", "No stable release found"))
		}
		return s.failStatus(lastErr)
	}

	latest := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(bestRel.TagName), "v"), "V")
	current := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s.cfg.CurrentVersion), "v"), "V")
	assetName, downloadURL := pickZipAsset(bestRel.Assets, s.cfg.AssetKeyword)
	expectedSHA := extractSHA256FromBody(bestRel.Body, assetName)
	fallbacks := s.buildFallbackDownloadURLs(sources, matchedSrc.kind, strings.TrimSpace(bestRel.TagName), assetName, downloadURL)

	releasePage := matchedSrc.releaseURL
	if strings.HasPrefix(strings.TrimSpace(bestRel.HTMLURL), "https://") {
		releasePage = strings.TrimSpace(bestRel.HTMLURL)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.LatestVersion = latest
	s.status.ReleaseNotes = strings.TrimSpace(bestRel.Body)
	s.status.ReleaseURL = releasePage
	s.status.AssetName = assetName
	s.status.DownloadURL = downloadURL
	s.status.Source = matchedSrc.kind
	s.status.ExpectedSHA256 = expectedSHA
	s.fallbackDownloadURLs = fallbacks

	if compareSemver(latest, current) > 0 {
		s.status.State = "available"
		if downloadURL != "" {
			s.status.Message = s.tr(
				fmt.Sprintf("发现新版本 v%s，点击即可下载并自动重启", latest),
				fmt.Sprintf("Update v%s available. Click to download and restart", latest),
			)
		} else {
			s.status.Message = s.tr(
				fmt.Sprintf("发现新版本 v%s，请前往下载页获取安装包", latest),
				fmt.Sprintf("Update v%s available. Please open the download page", latest),
			)
		}
	} else {
		s.status.State = "up-to-date"
		s.status.Message = s.tr(
			fmt.Sprintf("当前 v%s 已是最新版本", current),
			fmt.Sprintf("v%s is already up to date", current),
		)
	}
	return s.status
}

func (s *Service) fetchLatestRelease(ctx context.Context, src releaseSource, timeout time.Duration, attempts int) (releaseItem, string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	apiURL := fmt.Sprintf("%s/repos/%s/releases?per_page=10", src.apiBase, src.repo)
	resp, err := s.doWithRetry(reqCtx, http.MethodGet, apiURL, src.accept, attempts)
	if err != nil {
		return releaseItem{}, "", fmt.Errorf("%s%s", s.tr("检查更新失败：", "Update check failed: "), netutil.FriendlyNetErrorLang(err, s.lang))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return releaseItem{}, "", fmt.Errorf(s.tr("发布接口返回 %s", "Release API returned %s"), resp.Status)
	}

	var releases []releaseItem
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return releaseItem{}, "", fmt.Errorf(s.tr("解析版本信息失败：%w", "Failed to parse release metadata: %w"), err)
	}

	var bestRel releaseItem
	bestVer := ""
	for _, item := range releases {
		tag := strings.TrimSpace(item.TagName)
		if item.Draft || item.Prerelease || !strings.HasPrefix(strings.ToLower(tag), "v") {
			continue
		}
		ver := strings.TrimPrefix(strings.TrimPrefix(tag, "v"), "V")
		if bestVer == "" || compareSemver(ver, bestVer) > 0 {
			bestVer = ver
			bestRel = item
		}
	}
	if bestVer == "" {
		return releaseItem{}, "", errors.New(s.tr("暂未找到正式发布版本", "No stable release found"))
	}
	return bestRel, bestVer, nil
}

func (s *Service) buildFallbackDownloadURLs(sources []releaseSource, matchedKind, tag, assetName, primaryURL string) []string {
	if tag == "" || assetName == "" {
		return nil
	}
	escTag := url.PathEscape(tag)
	escAsset := url.PathEscape(assetName)
	var out []string
	for _, src := range sources {
		if src.kind == matchedKind {
			continue
		}
		var candidate string
		switch src.kind {
		case SourceGitHub:
			candidate = fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", src.repo, escTag, escAsset)
		case SourceGitCode:
			candidate = fmt.Sprintf("https://gitcode.com/%s/releases/download/%s/%s", src.repo, escTag, escAsset)
		}
		if candidate != "" && candidate != primaryURL {
			out = append(out, candidate)
		}
	}
	return out
}

// InstallAndRelaunch downloads the Windows zip release (with automatic mirror fallback if a secondary
// source is configured), verifies Content-Length + optional SHA256 + PE header, runs --verify-self
// smoke check, safely replaces the binary with rollback protection, and relaunches.
func (s *Service) InstallAndRelaunch(ctx context.Context) Status {
	s.mu.Lock()
	dlURL := s.status.DownloadURL
	fallbacks := append([]string(nil), s.fallbackDownloadURLs...)
	version := s.status.LatestVersion
	expectedSHA := s.status.ExpectedSHA256
	s.mu.Unlock()

	if dlURL == "" {
		return s.failStatus(errors.New(s.tr("当前没有待安装的更新包，请先检查更新", "No update package ready; please check for updates first")))
	}
	if runtime.GOOS != "windows" {
		return s.failStatus(errors.New(s.tr("当前自替换仅支持 Windows 平台", "Self-replacement is only supported on Windows")))
	}

	candidates := append([]string{dlURL}, fallbacks...)
	for _, u := range candidates {
		if !s.isAllowedDownloadURL(u) {
			return s.failStatus(errors.New(s.tr("仅允许 HTTPS 下载更新包", "Only HTTPS update downloads are allowed")))
		}
	}

	exePath, err := os.Executable()
	if err != nil {
		return s.failStatus(fmt.Errorf(s.tr("定位当前程序失败：%w", "Failed to locate current executable: %w"), err))
	}
	exeDir := filepath.Dir(exePath)

	s.setProgress("downloading", 0, s.tr(fmt.Sprintf("正在下载 v%s…", version), fmt.Sprintf("Downloading v%s...", version)))

	tmpZipPath, err := s.downloadWithFallback(ctx, candidates, exeDir, version, expectedSHA)
	if err != nil {
		return s.failStatus(err)
	}
	defer os.Remove(tmpZipPath)

	s.setProgress("downloading", 90, s.tr("正在解压并校验安装包完整性…", "Extracting and verifying package integrity..."))
	newExePath, err := extractExeFromZip(tmpZipPath, exeDir, s.cfg.MinExeBytes, s.cfg.MaxExeBytes)
	if err != nil {
		return s.failStatus(err)
	}
	defer os.Remove(newExePath)

	if !s.cfg.SkipVerifySelf {
		s.setProgress("downloading", 94, s.tr("正在对新版程序执行启动前自检…", "Running pre-flight self-check on new binary..."))
		if err := verifyExecutableSelfTest(ctx, newExePath); err != nil {
			return s.failStatus(fmt.Errorf(s.tr("新版程序启动前自检未通过（原版本未受影响）：%w", "New binary failed self-check (current version untouched): %w"), err))
		}
	}

	s.setProgress("downloading", 97, s.tr("自检通过，正在安全替换程序文件…", "Verification passed; replacing executable..."))
	oldExePath := exePath + ".old"
	_ = os.Remove(oldExePath)
	if err := os.Rename(exePath, oldExePath); err != nil {
		return s.failStatus(fmt.Errorf(s.tr("替换旧版本失败（原版本完好）：%w", "Failed to back up current version: %w"), err))
	}
	if err := os.Rename(newExePath, exePath); err != nil {
		_ = os.Rename(oldExePath, exePath)
		return s.failStatus(fmt.Errorf(s.tr("写入新版本失败（已自动回滚）：%w", "Failed to install new version (rolled back): %w"), err))
	}

	st := s.setProgress("ready", 100, s.tr(
		fmt.Sprintf("已更新至 v%s，正在重启应用…", version),
		fmt.Sprintf("Updated to v%s, restarting...", version),
	))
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

func (s *Service) isAllowedDownloadURL(u string) bool {
	if strings.HasPrefix(u, "https://") {
		return true
	}
	return s.cfg.AllowHTTPDownload && strings.HasPrefix(u, "http://")
}

func (s *Service) downloadWithFallback(ctx context.Context, urls []string, dstDir, version, expectedSHA string) (string, error) {
	var lastErr error
	for idx, rawURL := range urls {
		if idx > 0 {
			s.setProgress("downloading", 0, s.tr(
				fmt.Sprintf("主下载源异常，正在切换备用源下载 v%s…", version),
				fmt.Sprintf("Primary mirror failed, switching to fallback mirror for v%s...", version),
			))
		}
		path, err := s.downloadSingleArchive(ctx, rawURL, dstDir, version, expectedSHA)
		if err == nil {
			return path, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New(s.tr("下载更新包失败", "Failed to download update archive"))
	}
	return "", lastErr
}

func (s *Service) downloadSingleArchive(ctx context.Context, dlURL, dstDir, version, expectedSHA string) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	resp, err := s.doWithRetry(reqCtx, http.MethodGet, dlURL, "", 2)
	if err != nil {
		return "", fmt.Errorf("%s%s", s.tr("下载更新包失败：", "Download failed: "), netutil.FriendlyNetErrorLang(err, s.lang))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf(s.tr("下载更新包返回 %s", "Download returned %s"), resp.Status)
	}

	tmpZip, err := os.CreateTemp(dstDir, ".update-*.zip")
	if err != nil {
		return "", fmt.Errorf(s.tr("当前目录不可写，无法自动替换：%w", "Current directory is not writable: %w"), err)
	}
	tmpZipPath := tmpZip.Name()

	cleanup := func() {
		_ = tmpZip.Close()
		_ = os.Remove(tmpZipPath)
	}

	hasher := sha256.New()
	total := resp.ContentLength
	var downloaded int64
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			downloaded += int64(n)
			if downloaded > s.cfg.MaxExeBytes {
				cleanup()
				return "", errors.New(s.tr("更新包体积超过安全上限", "Update archive exceeds safety size limit"))
			}
			if _, wErr := tmpZip.Write(buf[:n]); wErr != nil {
				cleanup()
				return "", wErr
			}
			_, _ = hasher.Write(buf[:n])
			if total > 0 {
				pct := int(downloaded * 90 / total)
				s.setProgress("downloading", pct, s.tr(
					fmt.Sprintf("正在下载 v%s (%d%%)…", version, pct),
					fmt.Sprintf("Downloading v%s (%d%%)...", version, pct),
				))
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			cleanup()
			return "", fmt.Errorf(s.tr("下载中断：%w", "Download interrupted: %w"), readErr)
		}
	}
	if err := tmpZip.Close(); err != nil {
		_ = os.Remove(tmpZipPath)
		return "", err
	}
	if total > 0 && downloaded != total {
		_ = os.Remove(tmpZipPath)
		return "", fmt.Errorf(s.tr(
			"下载不完整（已下载 %d / 期望 %d 字节），已中止替换",
			"Incomplete download (%d / %d bytes), aborted",
		), downloaded, total)
	}

	if expectedSHA != "" {
		actualSHA := strings.ToUpper(hex.EncodeToString(hasher.Sum(nil)))
		if !strings.EqualFold(actualSHA, expectedSHA) {
			_ = os.Remove(tmpZipPath)
			return "", errors.New(s.tr("更新包 SHA256 校验不一致，已拒绝安装", "Archive SHA256 checksum mismatch, installation aborted"))
		}
	}
	return tmpZipPath, nil
}

// OpenReleasePage opens the active source's Releases page in the default system browser as a manual fallback.
func (s *Service) OpenReleasePage() error {
	s.mu.Lock()
	target := s.status.ReleaseURL
	s.mu.Unlock()
	if target == "" {
		sources := s.orderedSources()
		if len(sources) > 0 {
			target = sources[0].releaseURL
		}
	}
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
		return fmt.Errorf("failed to execute new binary (%v)", err)
	}
	raw, err := os.ReadFile(markerPath)
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(raw)), "OK ") {
		return fmt.Errorf("unexpected self-check output: %q", strings.TrimSpace(string(raw)))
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

type releaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Type               string `json:"type"`
}

type releaseItem struct {
	TagName    string         `json:"tag_name"`
	Name       string         `json:"name"`
	Body       string         `json:"body"`
	Draft      bool           `json:"draft"`
	Prerelease bool           `json:"prerelease"`
	HTMLURL    string         `json:"html_url"`
	Assets     []releaseAsset `json:"assets"`
}

var (
	sha256NamedRe   = regexp.MustCompile(`(?i)sha256\s*\(([^)]+)\)\s*[:：]\s*` + "`?" + `([0-9a-f]{64})` + "`?")
	sha256GenericRe = regexp.MustCompile(`(?i)sha256\s*[:：]\s*` + "`?" + `([0-9a-f]{64})` + "`?")
)

func extractSHA256FromBody(body, assetName string) string {
	if body == "" {
		return ""
	}
	if assetName != "" {
		for _, m := range sha256NamedRe.FindAllStringSubmatch(body, -1) {
			if strings.EqualFold(strings.TrimSpace(m[1]), strings.TrimSpace(assetName)) {
				return strings.ToUpper(m[2])
			}
		}
	}
	if m := sha256NamedRe.FindStringSubmatch(body); len(m) == 3 && assetName == "" {
		return strings.ToUpper(m[2])
	}
	if m := sha256GenericRe.FindStringSubmatch(body); len(m) == 2 {
		return strings.ToUpper(m[1])
	}
	return ""
}

func pickZipAsset(assets []releaseAsset, keyword string) (string, string) {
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
