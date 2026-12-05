#Requires -Version 7.0
[CmdletBinding()]
param(
    [string]$Version = '0.1.0',
    [ValidateSet('amd64', 'arm64')]
    [string]$Arch = 'amd64',
    [string]$OutputDir = (Join-Path (Split-Path -Parent $PSScriptRoot) 'dist'),
    [string]$GoExe = '',
    [switch]$SkipInstaller
)

$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [Text.Encoding]::UTF8

if ([string]::IsNullOrWhiteSpace($GoExe)) {
    $cmd = Get-Command go -ErrorAction SilentlyContinue
    if ($cmd) { $GoExe = $cmd.Source }
    elseif (-not [string]::IsNullOrWhiteSpace($env:STARHELM_GO_EXE) -and (Test-Path $env:STARHELM_GO_EXE)) { $GoExe = $env:STARHELM_GO_EXE }
    else { throw 'Go toolchain not found in PATH (set $env:STARHELM_GO_EXE or add go to PATH)' }
}

$projectRoot = Split-Path -Parent $PSScriptRoot
$verClean = $Version.TrimStart('v', 'V')
$null = New-Item -ItemType Directory -Force -Path $OutputDir

$commit = 'dev'
try {
    $gitOut = git -C $projectRoot rev-parse --short HEAD 2>$null
    if ($LASTEXITCODE -eq 0 -and -not [string]::IsNullOrWhiteSpace($gitOut)) {
        $commit = $gitOut.Trim()
    }
} catch {}
$buildDate = (Get-Date).ToUniversalTime().ToString('yyyy-MM-dd')

$outExe = Join-Path $OutputDir 'StarHelm.exe'
$ldflags = "-H=windowsgui -s -w -X starhelm/internal/buildinfo.Version=$verClean -X starhelm/internal/buildinfo.Commit=$commit -X starhelm/internal/buildinfo.BuildDate=$buildDate"

Push-Location $projectRoot
try {
    $env:GOOS = 'windows'
    $env:GOARCH = $Arch
    $env:CGO_ENABLED = '0'
    $env:GOWORK = 'off'

    Write-Host "Building StarHelm v$verClean (windows/$Arch, commit $commit)..."
    & $GoExe build -buildvcs=false -ldflags $ldflags -o $outExe .
    if ($LASTEXITCODE -ne 0) { throw "Build failed with exit code $LASTEXITCODE" }
    Write-Host ("Built binary: {0} ({1:N2} MB)" -f $outExe, ((Get-Item $outExe).Length / 1MB))

    # 1. Portable ZIP (zero-install mode via StarHelm.portable marker)
    $stageDir = Join-Path $OutputDir "_portable_stage_windows_$Arch"
    if (Test-Path $stageDir) { Remove-Item $stageDir -Recurse -Force }
    $null = New-Item -ItemType Directory -Force -Path $stageDir
    Copy-Item $outExe (Join-Path $stageDir 'StarHelm.exe') -Force
    Set-Content -Path (Join-Path $stageDir 'StarHelm.portable') -Value "portable=true`n" -Encoding UTF8
    @"
星舵 StarHelm v$verClean 免安装便携版 (Windows $Arch)
======================================================
1. 直接双击 StarHelm.exe 即可运行，无需安装。
2. 目录中存在 StarHelm.portable 标记文件，所有数据库与工作区均保存在本目录的 data/ 下，不写入系统目录和开机自启注册表。
3. 如需自动更新，可在软件内「设置 → 关于与更新」一键检查并覆盖升级。
4. 开源仓库：https://github.com/fengzhangxian/StarHelm
"@ | Set-Content -Path (Join-Path $stageDir 'README_PORTABLE.txt') -Encoding UTF8

    $portableZip = Join-Path $OutputDir "StarHelm-v$verClean-windows-$Arch-portable.zip"
    if (Test-Path $portableZip) { Remove-Item $portableZip -Force }
    Compress-Archive -Path (Join-Path $stageDir '*') -DestinationPath $portableZip -CompressionLevel Optimal
    Remove-Item $stageDir -Recurse -Force
    Write-Host ("Built portable ZIP: {0} ({1:N2} MB)" -f $portableZip, ((Get-Item $portableZip).Length / 1MB))

    # 2. Inno Setup Installer EXE
    if (-not $SkipInstaller) {
        $iscc = Get-Command iscc -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Source
        if (-not $iscc) {
            foreach ($cand in @(
                'C:\Program Files (x86)\Inno Setup 6\ISCC.exe',
                'C:\Program Files\Inno Setup 6\ISCC.exe',
                "$env:LOCALAPPDATA\Programs\Inno Setup 6\ISCC.exe"
            )) {
                if (Test-Path $cand) { $iscc = $cand; break }
            }
        }
        $issFile = Join-Path $projectRoot 'build\starhelm.iss'
        if ($iscc -and (Test-Path $issFile)) {
            Write-Host "Building Inno Setup installer via $iscc ..."
            $verNumeric = ($verClean -replace '[^0-9.].*$', '')
            if ([string]::IsNullOrWhiteSpace($verNumeric)) { $verNumeric = '0.1.0' }
            & $iscc "/DAppVersion=$verClean" "/DAppVersionNumeric=$verNumeric" "/DAppArch=$Arch" "/DSourceDir=$OutputDir" "/DOutputDir=$OutputDir" $issFile
            if ($LASTEXITCODE -ne 0) { throw "ISCC failed with exit code $LASTEXITCODE" }
            $setupExe = Join-Path $OutputDir "StarHelm-v$verClean-windows-$Arch-setup.exe"
            Write-Host ("Built installer EXE: {0} ({1:N2} MB)" -f $setupExe, ((Get-Item $setupExe).Length / 1MB))
        } else {
            Write-Warning "Inno Setup (ISCC.exe) not found; skipped installer build."
        }
    }
} finally {
    Pop-Location
}
