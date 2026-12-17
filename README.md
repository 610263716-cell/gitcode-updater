# gitcode-updater · Go Windows 桌面端通用自动更新模板

一套经实战验证的**国内免梯子、高韧性、防变砖** Go Windows 桌面端自动更新与 GitCode 一键发版通用模板，零框架强绑定（原生兼容 **MyGo / Wails / Fyne / 纯 Go**）。

## 核心特性

1. **Windows 强韧网络层（`netutil/`）**
   - 自动读取 Windows 注册表 WinINET 系统代理（`ProxyEnable` / `ProxyServer` / `ProxyOverride`），解决 Go 默认 `http.Client` 在 Windows 上无视系统代理的问题；
   - 遇本机 DNS 解析异常（`no such host`）自动回退国内公共 DNS（阿里云 `223.5.5.5` / 腾讯云 DNSPod `119.29.29.29`）；
   - 自动 3 次退避重试；错误转译为友好中文文案，不向用户界面暴露原始仓库 URL。
2. **GitCode Release 精准版本探测（`updater/`）**
   - 请求 `/releases?per_page=10` 并按 semver 严格挑选最新正式 `v*` 标签，自动忽略 `assets-pack` 等非版本 Release（规避 GitCode 忽略 `prerelease` 标记的问题）；
   - 优先匹配含 `windows` 关键字的 `.zip` 附件，跳过源码包。
3. **防变砖 5 重保护**
   - 下载体积上下限 + `Content-Length` 完整字节校验；
   - 解压大小下限 + Windows PE `MZ` 魔数校验；
   - 替换前执行 `<new.exe> --verify-self=<marker>` 冒烟自检，确认新版可正常启动且内嵌资源完好；
   - 替换前先将旧版重命名为 `*.exe.old` 备份，写入失败自动秒级回滚；
   - 启动时调用 `CleanupOldExecutable()` 自动清理残余 `.old` 文件。
4. **一键打包发版脚本（`scripts/publish_gitcode_release.ps1`）**
   - 自动跑 `--verify-self`（含空格路径安全转义）→ `.NET ZipArchive` + `FileShare.ReadWrite` 防 Windows Defender 锁文件打包 → GitCode API 创建 Release & `upload_url` PUT 上传 → 匿名公网 `HEAD` HTTP 200 验链。

---

## 目录结构

```text
gitcode-updater/
├── go.mod
├── netutil/
│   ├── client.go          # 强韧 HTTP 客户端（系统代理 + 国内 DNS 回退 + 友好报错）
│   ├── proxy_windows.go   # 读取 Windows WinINET 注册表代理
│   ├── proxy_other.go
│   └── client_test.go
├── updater/
│   ├── updater.go         # 通用检查更新、下载自检、原子替换回滚与重启服务
│   └── updater_test.go
├── examples/
│   └── basic/main.go      # 最小接入示例
└── scripts/
    └── publish_gitcode_release.ps1
```

---

## 两种使用方式

### 方式 A：作为 Go 模块直接引入（推荐）

由于本仓库为私人仓库，在新项目中配置 `GOPRIVATE` 后即可直接 `go get`：

```powershell
$env:GOPRIVATE = "github.com/610263716-cell/*"
go get github.com/610263716-cell/gitcode-updater@v0.1.0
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
    // "github.com/egoist/mygo"
)

var appVersion = "0.1.0"

func main() {
    // 1. 必须在任何 GUI 初始化之前拦截 --verify-self=<marker>
    updater.HandleVerifySelf(appVersion, func() error {
        // 可选：校验内嵌静态资源或离线数据能否正常加载
        return nil
    })

    // 2. 清理上一次自更新残留的 *.exe.old
    updater.CleanupOldExecutable()

    // 3. 创建更新服务并绑定给前端（GetStatus / CheckForUpdate / InstallAndRelaunch / OpenReleasePage）
    upd := updater.New(updater.Config{
        CurrentVersion: appVersion,
        GitCodeRepo:    "YourOrg/your-app-releases",
        UserAgent:      "your-app-updater",
        AssetKeyword:   "windows",
        MinExeBytes:    2 << 20,
        RelaunchFn:     nil, // MyGo 项目传 mygo.App.Relaunch；留空则自动重启并退出
    })
    _ = upd
}
```

## 一键发版到 GitCode

```powershell
.\scripts\publish_gitcode_release.ps1 `
  -Repo "YourOrg/your-app-releases" `
  -Tag "v0.1.0" `
  -ExePath ".\build\windows-amd64\YourApp.exe" `
  -ZipName "your-app-v0.1.0-windows-amd64.zip" `
  -ReleaseTitle "我的桌面工具 v0.1.0" `
  -Notes "### 更新内容`n- 首次发布" `
  -TokenFile "D:\path\to\gitcode_token.txt"
```

## 实战避坑备忘录

- **只传 `.zip` 附件**：不要把 `.txt` 校验文件作为附件上传到 GitCode Release，SHA256 直接写在 Release 正文里即可；
- **绝不硬编码 Token**：通过环境变量 `GITCODE_TOKEN` 或外部文件传入；
- **GUI 程序带空格路径自检**：PowerShell 中调用 GUI exe 须用 `Start-Process -Wait` 并给 `"--verify-self=..."` 加双引号（本脚本已内置处理）；
- **防 Defender 打包锁**：编译完 `.exe` 立刻 `Compress-Archive` 常被 Defender 锁文件失败，本脚本已使用 `.NET ZipArchive` + `FileShare.ReadWrite` 彻底规避。
