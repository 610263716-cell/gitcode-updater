<#
.SYNOPSIS
  通用 GitCode Windows 桌面程序一键打包、自检与发版脚本（免梯子国内直链）。
.EXAMPLE
  .\publish_gitcode_release.ps1 `
    -Repo "ShadowI/my-app-releases" `
    -Tag "v1.0.0" `
    -ExePath ".\build\windows-amd64\MyApp.exe" `
    -ZipName "my-app-v1.0.0-windows-amd64.zip" `
    -ReleaseTitle "我的工具 v1.0.0" `
    -Notes "### 更新日志`n- 初始版本发布" `
    -TokenFile "D:\path\to\gitcode_token.txt"
#>
param(
  [Parameter(Mandatory = $true)] [string]$Repo,
  [Parameter(Mandatory = $true)] [string]$Tag,
  [Parameter(Mandatory = $true)] [string]$ExePath,
  [Parameter(Mandatory = $true)] [string]$ZipName,
  [string]$ReleaseTitle = "",
  [string]$Notes = "",
  [string]$OutDir = ".\dist",
  [string]$TokenFile = "",
  [string]$TargetCommitish = "main",
  [switch]$SkipVerifySelf
)

$ErrorActionPreference = "Stop"

# 1. Read GitCode token from env or file (never hardcode tokens in repo)
$token = $env:GITCODE_TOKEN
if (-not $token -and $TokenFile) {
  $token = (Get-Content $TokenFile -Raw).Trim()
}
if (-not $token) {
  throw "请通过环境变量 GITCODE_TOKEN 或 -TokenFile 提供 GitCode 访问令牌"
}

$resolvedExe = (Resolve-Path $ExePath).Path
$exeEntryName = [System.IO.Path]::GetFileName($resolvedExe)
$expectedVer = $Tag.TrimStart("v", "V")
if (-not $ReleaseTitle) { $ReleaseTitle = "$($exeEntryName -replace '\.exe$','') $Tag" }

New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
$resolvedOutDir = (Resolve-Path $OutDir).Path

# 2. Pre-flight --verify-self smoke test (quotes handle spaces in path!)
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

# 3. Package zip with FileShare.ReadWrite (avoids Windows Defender lock right after build)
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

# 4. Create (or reuse) GitCode Release
$bodyText = if ($Notes) { "$Notes`n`nSHA256 ($ZipName): ``$sha256``" } else { "SHA256 ($ZipName): ``$sha256``" }
$payload = @{
  tag_name         = $Tag
  name             = $ReleaseTitle
  target_commitish = $TargetCommitish
  prerelease       = $false
  body             = $bodyText
}
$jsonBytes = [System.Text.Encoding]::UTF8.GetBytes(($payload | ConvertTo-Json -Depth 5))
$headers = @{ Authorization = "Bearer $token"; Accept = "application/json" }

try {
  $rel = Invoke-RestMethod -Method Post -Uri "https://api.gitcode.com/api/v5/repos/$Repo/releases" -Headers $headers -ContentType "application/json; charset=utf-8" -Body $jsonBytes
  Write-Output "CREATED_RELEASE: $($rel.tag_name)"
} catch {
  Write-Output "RELEASE_EXISTS_CHECK: $($_.Exception.Message)"
  $rel = Invoke-RestMethod -Method Get -Uri "https://api.gitcode.com/api/v5/repos/$Repo/releases/tags/$Tag" -Headers $headers
  Write-Output "USING_EXISTING_RELEASE: $($rel.tag_name)"
}

# 5. Upload zip asset (NOTE: only upload .zip, never upload .txt attachments to GitCode Releases)
$upMeta = Invoke-RestMethod -Method Get -Uri "https://api.gitcode.com/api/v5/repos/$Repo/releases/$Tag/upload_url?file_name=$([uri]::EscapeDataString($ZipName))" -Headers $headers
if (-not $upMeta.url) { throw "GitCode 未返回有效上传地址" }

$putHeaders = @{}
if ($upMeta.headers) {
  $upMeta.headers.PSObject.Properties | ForEach-Object { $putHeaders[$_.Name] = [string]$_.Value }
}
Invoke-RestMethod -Method Put -Uri $upMeta.url -Headers $putHeaders -Body $zipBytes | Out-Null
Write-Output "UPLOADED_ASSET: $ZipName ($($zipBytes.Length) bytes)"

# 6. Verify anonymous public download URL returns HTTP 200
$publicUrl = "https://gitcode.com/$Repo/releases/download/$Tag/$ZipName"
$req = [System.Net.HttpWebRequest]::Create($publicUrl)
$req.Method = "HEAD"
$req.AllowAutoRedirect = $true
$resp = $req.GetResponse()
$code = [int]$resp.StatusCode
$len = $resp.ContentLength
$resp.Close()
Write-Output "PUBLIC_VERIFY: HTTP $code ContentLength=$len URL=$publicUrl"
