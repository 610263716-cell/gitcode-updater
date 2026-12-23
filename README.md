# gitcode-updater · Go Windows 桌面端通用双源自动更新模板

一套经实战验证的**国内免梯子 + 海外高可用、双源自动回退、防变砖** Go Windows 桌面端自动更新与一键发版通用模板，零框架强绑定（原生兼容 **MyGo / Wails / Fyne / 纯 Go**）。

## 核心特性

1. **GitCode + GitHub 双源自动回退（`updater/`）**
   - 同时支持 **GitCode Releases（国内直链）** 与 **GitHub Releases（海外/非洲直链）**，也可按需只配单源（100% 向下兼容 v0.1.0）；
   - `SourceOrder: "auto"` 按 Windows 系统区域自动排优先级：**中文系统优先 GitCode → 失败回退 GitHub；海外/英文系统优先 GitHub → 失败回退 GitCode**（也可手动指定 `gitcode-first` / `github-first`）；
   - **API 与下载包双重回退**：检查接口失败会自动切备用源；下载 `.zip` 时若主源 CDN 中断/超时/校验失败，也会自动切另一镜像源续试同版本资产；
   - 新增 `CheckForUpdateSilent(ctx)` 启动期静默检查：纯离线网点返回 `state="offline"` 而非报错弹窗，绝不干扰本地离线使用；
   - 支持中/英文提示文案（`Language: "zh" | "en" | "auto"`）。
2. **全球化强韧网络层（`netutil/`）**
   - 自动读取 Windows 注册表 WinINET 系统代理（`ProxyEnable` / `ProxyServer` / `ProxyOverride`），解决 Go 默认 `http.Client` 在 Windows 上无视系统代理的问题；
   - 遇本机 DNS 解析异常（`no such host`）自动按区域顺序回退 **国内公共 DNS（`223.5.5.5` / `119.29.29.29`）+ 海外公共 DNS（`1.1.1.1` / `8.8.8.8`）**；
   - 自动退避重试；错误转译为友好中/英文文案，不向用户界面暴露原始仓库 URL。
3. **精准版本探测 + 6 重防变砖保护**
   - 请求 `/releases?per_page=10` 并按 semver 严格挑选最新正式 `v*` 标签，自动忽略 `draft`、`prerelease` 与 `assets-pack` 等非版本 Release；
   - 优先匹配含 `windows` 关键字的 `.zip` 附件，跳过源码包；
   - 下载体积上下限 + `Content-Length` 完整字节校验；
   - **SHA256 自动校验**：自动从 Release 正文解析 `SHA256 (<zipName>): <64HEX>`，流式下载边下边校验，不一致立即拒绝安装（无需额外上传 `.txt` 附件）；
   - 解压大小下限 + Windows PE `MZ` 魔数校验；
   - 替换前执行 `<new.exe> --verify-self=<marker>` 冒烟自检，替换前先重命名旧版为 `*.exe.old` 备份，失败自动秒级回滚；启动时 `CleanupOldExecutable()` 自动清理残余 `.old`。
4. **一键双源打包发版脚本（`scripts/publish_gitcode_release.ps1`）**
   - 自动跑 `--verify-self`（含空格路径安全转义）→ `.NET ZipArchive` + `FileShare.ReadWrite` 防 Defender 锁文件打包并计算 SHA256；
   - 支持单推 GitCode、单推 GitHub，或传 `-Repo` + `-GitHubRepo` **一次同步推送双平台**并自动匿名 `HEAD` HTTP 200 验链。

---

## 目录结构

```text
gitcode-updater/
├── go.mod
├── netutil/
│   ├── client.go          # 强韧 HTTP 客户端（系统代理 + 国内外 DNS 回退 + 中/英文友好报错）
│   ├── locale_windows.go  # Windows GetUserDefaultLocaleName 系统语言/区域检测
│   ├── locale_other.go
│   ├── proxy_windows.go   # 读取 Windows WinINET 注册表代理
│   ├── proxy_other.go
│   └── client_test.go
├── updater/
│   ├── updater.go         # 双源检查更新、静默离线检查、镜像回退下载、SHA256/PE/自检、原子替换回滚
│   └── updater_test.go
├── examples/
│   └── basic/main.go      # 最小双源接入示例
└── scripts/
    └── publish_gitcode_release.ps1
```

---

## 两种使用方式

### 方式 A：作为 Go 模块直接引入（推荐）

由于本仓库为私人仓库，在新项目中配置 `GOPRIVATE` 后即可直接 `go get`：

```powershell
$env:GOPRIVATE = "github.com/610263716-cell/*"
go get github.com/610263716-cell/gitcode-updater@v0.2.0
```

### 方式 B：直接拷贝模板代码到新项目

点击本仓库右上角 **Use this template** 或直接把 `netutil/`、`updater/` 和 `scripts/publish_gitcode_release.ps1` 复制到新项目的 `internal/` 下即可零依赖使用。

---

## 新项目 5 分钟接入代码

参见完整示例 [`examples/basic/main.go`](examples/basic/main.go)：

```go
package main

import (
    "github.com/610263716-cell/gitcode-updater/updater"
)

var appVersion = "0.2.0"

func main() {
    // 1. 必须在任何 GUI 初始化之前拦截 --verify-self=<marker>
    updater.HandleVerifySelf(appVersion, func() error {
        return nil
    })

    // 2. 清理上一次自更新残留的 *.exe.old
    updater.CleanupOldExecutable()

    // 3. 创建双源更新服务并绑定给前端
    //    (GetStatus / CheckForUpdate / CheckForUpdateSilent / InstallAndRelaunch / OpenReleasePage)
    upd := updater.New(updater.Config{
        CurrentVersion: appVersion,
        GitCodeRepo:    "YourOrg/your-app-releases", // 国内直链
        GitHubRepo:     "YourOrg/your-app-releases", // 海外直链
        SourceOrder:    updater.OrderAuto,           // 中文系统优先 GitCode，海外优先 GitHub
        Language:       "auto",                      // 自动切换中/英文提示
        UserAgent:      "your-app-updater",
        AssetKeyword:   "windows",
        MinExeBytes:    2 << 20,
        RelaunchFn:     nil,
    })
    _ = upd
}
```

## 一键双源发版（GitCode + GitHub）

```powershell
.\scripts\publish_gitcode_release.ps1 `
  -Repo "YourOrg/your-app-releases" `
  -GitHubRepo "YourOrg/your-app-releases" `
  -Tag "v0.2.0" `
  -ExePath ".\build\windows-amd64\YourApp.exe" `
  -ZipName "your-app-v0.2.0-windows-amd64.zip" `
  -ReleaseTitle "我的桌面工具 v0.2.0" `
  -Notes "### 更新内容`n- 支持 GitCode/GitHub 双源自动回退" `
  -TokenFile "D:\path\to\gitcode_token.txt" `
  -GitHubTokenFile "D:\path\to\github_token.txt"
```

仅传 `-Repo` 时行为与旧版 100% 兼容；仅传 `-GitHubRepo` 时仅发布 GitHub Releases。

## 实战避坑备忘录

- **只传 `.zip` 附件**：不要把 `.txt` 校验文件作为附件上传到 GitCode/GitHub Release，SHA256 直接写在 Release 正文里即可，客户端会自动解析并校验；
- **绝不硬编码 Token**：通过环境变量 `GITCODE_TOKEN` / `GITHUB_TOKEN` 或外部文件传入；
- **GUI 程序带空格路径自检**：PowerShell 中调用 GUI exe 须用 `Start-Process -Wait` 并给 `"--verify-self=..."` 加双引号（本脚本已内置处理）；
- **防 Defender 打包锁**：编译完 `.exe` 立刻 `Compress-Archive` 常被 Defender 锁文件失败，本脚本已使用 `.NET ZipArchive` + `FileShare.ReadWrite` 彻底规避。
