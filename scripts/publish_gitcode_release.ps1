<#
.SYNOPSIS
  通用 Windows 桌面程序一键打包、自检与双源发版脚本（支持 GitCode 国内直链 + GitHub Releases 海外直链）。
.EXAMPLE
  # 仅发 GitCode（兼容旧用法）
  .\publish_gitcode_release.ps1 `
    -Repo "ShadowI/my-app-releases" `
    -Tag "v1.0.0" `
    -ExePath ".\build\windows-amd64\MyApp.exe" `
    -ZipName "my-app-v1.0.0-windows-amd64.zip" `
    -ReleaseTitle "我的工具 v1.0.0" `
    -Notes "### 更新日志`n- 初始版本发布" `
    -TokenFile "D:\path\to\gitcode_token.txt"

  # 同时发 GitCode + GitHub 双源（国内/海外自动回退）
  .\publish_gitcode_release.ps1 `
    -Repo "ShadowI/my-app-releases" `
    -GitHubRepo "YourOrg/my-app-releases" `
    -Tag "v1.0.0" `
    -ExePath ".\build\windows-amd64\MyApp.exe" `
    -ZipName "my-app-v1.0.0-windows-amd64.zip" `
    -TokenFile "D:\path\to\gitcode_token.txt" `
    -GitHubTokenFile "D:\path\to\github_token.txt"
#>
param(
  [string]$Repo = "",
  [string]$GitHubRepo = "",
  [Parameter(Mandatory = $true)] [string]$Tag,
  [Parameter(Mandatory = $true)] [string]$ExePath,
  [Parameter(Mandatory = $true)] [string]$ZipName,
  [string]$ReleaseTitle = "",
  [string]$Notes = "",
  [string]$OutDir = ".\dist",
  [string]$TokenFile = "",
  [string]$GitHubTokenFile = "",
  [string]$TargetCommitish = "main",
  [switch]$SkipVerifySelf
)

$ErrorActionPreference = "Stop"

if (-not $Repo -and -not $GitHubRepo) {
  throw "请至少指定 -Repo（GitCode 仓库）或 -GitHubRepo（GitHub 仓库）之一"
}

$gitcodeToken = ""
if ($Repo) {
  $gitcodeToken = $env:GITCODE_TOKEN
  if (-not $gitcodeToken -and $TokenFile) {
    $gitcodeToken = (Get-Content $TokenFile -Raw).Trim()
  }
  if (-not $gitcodeToken) {
    throw "已指定 -Repo，请通过环境变量 GITCODE_TOKEN 或 -TokenFile 提供 GitCode 访问令牌"
  }
}

$githubToken = ""
if ($GitHubRepo) {
  $githubToken = $env:GITHUB_TOKEN
  if (-not $githubToken -and $GitHubTokenFile) {
    $githubToken = (Get-Content $GitHubTokenFile -Raw).Trim()
  }
  if (-not $githubToken) {
    throw "已指定 -GitHubRepo，请通过环境变量 GITHUB_TOKEN 或 -GitHubTokenFile 提供 GitHub 访问令牌"
  }
}

$resolvedExe = (Resolve-Path $ExePath).Path
$exeEntryName = [System.IO.Path]::GetFileName($resolvedExe)
$expectedVer = $Tag.TrimStart("v", "V")
if (-not $ReleaseTitle) { $ReleaseTitle = "$($exeEntryName -replace '\.exe$','') $Tag" }

New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
$resolvedOutDir = (Resolve-Path $OutDir).Path

# 1. Pre-flight --verify-self smoke test (quotes handle spaces in path!)
if (-not $SkipVerifySelf) {
  $marker = Join-Path $resolvedOutDir "_verify_$Tag.tmp"
  if (Test-Path $marker) { Remove-Item $marker -Force }
  $proc = Start-Process -FilePath $resolvedExe -ArgumentList "`"--verify-self=$marker`"" -Wait -PassThru
  if ($proc.ExitCode -ne 0) {
    throw "新版程序 --verify-self 退出码异常: $($proc.ExitCode)"
  }
  if (-not (Test-Path $marker)) {
    throw "新版程序未写出自检标记文件，请确认 main() 顶部已接入 HandleVerifySelf"
  }
  $verifyOut = (Get-Content $marker -Raw).Trim()
  Remove-Item $marker -Force
  Write-Output "VERIFY_SELF: $verifyOut"
  if ($verifyOut -ne "OK $expectedVer") {
    throw "自检版本不匹配（期望 'OK $expectedVer'，实际 '$verifyOut'）"
  }
}

# 2. Package zip with FileShare.ReadWrite (avoids Windows Defender lock right after build)
Add-Type -AssemblyName System.IO.Compression, System.IO.Compression.FileSystem
$zipPath = Join-Path $resolvedOutDir $ZipName
if (Test-Path $zipPath) { Remove-Item $zipPath -Force }

$zipFs = [System.IO.File]::Open($zipPath, [System.IO.FileMode]::Create)
$archive = New-Object System.IO.Compression.ZipArchive($zipFs, [System.IO.Compression.ZipArchiveMode]::Create)
$entry = $archive.CreateEntry($exeEntryName, [System.IO.Compression.CompressionLevel]::Optimal)
$entryStream = $entry.Open()
$inFs = [System.IO.File]::Open($resolvedExe, [System.IO.FileMode]::Open, [System.IO.FileAccess]::Read, [System.IO.FileShare]::ReadWrite)
$inFs.CopyTo($entryStream)
$inFs.Dispose()
$entryStream.Dispose()
$archive.Dispose()
$zipFs.Dispose()

$sha256 = (Get-FileHash $zipPath -Algorithm SHA256).Hash
$zipBytes = [System.IO.File]::ReadAllBytes($zipPath)
Write-Output "ZIP_READY: $zipPath ($([Math]::Round($zipBytes.Length / 1MB, 2)) MB) SHA256=$sha256"

$bodyText = if ($Notes) { "$Notes`n`nSHA256 ($ZipName): ``$sha256``" } else { "SHA256 ($ZipName): ``$sha256``" }

function Test-PublicDownloadUrl([string]$Label, [string]$Url) {
  $req = [System.Net.HttpWebRequest]::Create($Url)
  $req.Method = "HEAD"
  $req.AllowAutoRedirect = $true
  $req.UserAgent = "dual-release-publisher"
  $resp = $req.GetResponse()
  $code = [int]$resp.StatusCode
  $len = $resp.ContentLength
  $resp.Close()
  Write-Output "PUBLIC_VERIFY [$Label]: HTTP $code ContentLength=$len URL=$Url"
}

# 3. Publish to GitCode Releases (if configured)
if ($Repo) {
  $gcPayload = @{
    tag_name         = $Tag
    name             = $ReleaseTitle
    target_commitish = $TargetCommitish
    prerelease       = $false
    body             = $bodyText
  }
  $gcJsonBytes = [System.Text.Encoding]::UTF8.GetBytes(($gcPayload | ConvertTo-Json -Depth 5))
  $gcHeaders = @{ Authorization = "Bearer $gitcodeToken"; Accept = "application/json" }

  try {
    $rel = Invoke-RestMethod -Method Post -Uri "https://api.gitcode.com/api/v5/repos/$Repo/releases" -Headers $gcHeaders -ContentType "application/json; charset=utf-8" -Body $gcJsonBytes
    Write-Output "GITCODE_CREATED_RELEASE: $($rel.tag_name)"
  } catch {
    Write-Output "GITCODE_RELEASE_EXISTS_CHECK: $($_.Exception.Message)"
    $rel = Invoke-RestMethod -Method Get -Uri "https://api.gitcode.com/api/v5/repos/$Repo/releases/tags/$Tag" -Headers $gcHeaders
    Write-Output "GITCODE_USING_EXISTING_RELEASE: $($rel.tag_name)"
  }

  # NOTE: only upload .zip, never upload .txt attachments to GitCode Releases
  $upMeta = Invoke-RestMethod -Method Get -Uri "https://api.gitcode.com/api/v5/repos/$Repo/releases/$Tag/upload_url?file_name=$([uri]::EscapeDataString($ZipName))" -Headers $gcHeaders
  if (-not $upMeta.url) { throw "GitCode 未返回有效上传地址" }

  $putHeaders = @{}
  if ($upMeta.headers) {
    $upMeta.headers.PSObject.Properties | ForEach-Object { $putHeaders[$_.Name] = [string]$_.Value }
  }
  Invoke-RestMethod -Method Put -Uri $upMeta.url -Headers $putHeaders -Body $zipBytes | Out-Null
  Write-Output "GITCODE_UPLOADED_ASSET: $ZipName ($($zipBytes.Length) bytes)"

  Test-PublicDownloadUrl "GitCode" "https://gitcode.com/$Repo/releases/download/$Tag/$ZipName"
}

# 4. Publish to GitHub Releases (if configured)
if ($GitHubRepo) {
  $ghHeaders = @{
    Authorization          = "Bearer $githubToken"
    Accept                 = "application/vnd.github+json"
    "X-GitHub-Api-Version" = "2022-11-28"
    "User-Agent"           = "dual-release-publisher"
  }
  $ghPayload = @{
    tag_name         = $Tag
    name             = $ReleaseTitle
    target_commitish = $TargetCommitish
    draft            = $false
    prerelease       = $false
    body             = $bodyText
  }
  $ghJsonBytes = [System.Text.Encoding]::UTF8.GetBytes(($ghPayload | ConvertTo-Json -Depth 5))

  try {
    $ghRel = Invoke-RestMethod -Method Post -Uri "https://api.github.com/repos/$GitHubRepo/releases" -Headers $ghHeaders -ContentType "application/json; charset=utf-8" -Body $ghJsonBytes
    Write-Output "GITHUB_CREATED_RELEASE: $($ghRel.tag_name) (id=$($ghRel.id))"
  } catch {
    Write-Output "GITHUB_RELEASE_EXISTS_CHECK: $($_.Exception.Message)"
    $ghRel = Invoke-RestMethod -Method Get -Uri "https://api.github.com/repos/$GitHubRepo/releases/tags/$Tag" -Headers $ghHeaders
    Write-Output "GITHUB_USING_EXISTING_RELEASE: $($ghRel.tag_name) (id=$($ghRel.id))"
    # Replace existing asset with the same filename if re-uploading
    if ($ghRel.assets) {
      foreach ($existing in $ghRel.assets) {
        if ($existing.name -eq $ZipName) {
          Invoke-RestMethod -Method Delete -Uri "https://api.github.com/repos/$GitHubRepo/releases/assets/$($existing.id)" -Headers $ghHeaders | Out-Null
          Write-Output "GITHUB_DELETED_OLD_ASSET: $ZipName (id=$($existing.id))"
        }
      }
    }
  }

  $uploadUri = "https://uploads.github.com/repos/$GitHubRepo/releases/$($ghRel.id)/assets?name=$([uri]::EscapeDataString($ZipName))"
  Invoke-RestMethod -Method Post -Uri $uploadUri -Headers $ghHeaders -ContentType "application/zip" -Body $zipBytes | Out-Null
  Write-Output "GITHUB_UPLOADED_ASSET: $ZipName ($($zipBytes.Length) bytes)"

  Test-PublicDownloadUrl "GitHub" "https://github.com/$GitHubRepo/releases/download/$Tag/$ZipName"
}
