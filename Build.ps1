param([string]$MsvcRoot, [string]$SdkInclude, [string]$SdkLib, [string]$WebView2Sdk = '.build/webview2-sdk', [string]$MakeNsis)

$ErrorActionPreference = 'Stop'
Push-Location -LiteralPath $PSScriptRoot
try {
    $compiler = 'cl.exe'
    if ($MsvcRoot) {
        if (!$SdkInclude -or !$SdkLib) { throw 'Pass -SdkInclude and -SdkLib with -MsvcRoot.' }
        $MsvcRoot = (Resolve-Path -LiteralPath $MsvcRoot).Path
        $SdkInclude = (Resolve-Path -LiteralPath $SdkInclude).Path
        $SdkLib = (Resolve-Path -LiteralPath $SdkLib).Path
        $compiler = Join-Path $MsvcRoot 'bin/Hostx64/x64/cl.exe'
        $env:INCLUDE = "$MsvcRoot/include;$SdkInclude/ucrt;$SdkInclude/shared;$SdkInclude/um;$SdkInclude/winrt"
        $env:LIB = "$MsvcRoot/lib/x64;$SdkLib/ucrt/x64;$SdkLib/um/x64"
    } elseif ($env:VSCMD_ARG_TGT_ARCH -ne 'x64') {
        throw 'Run this script in an x64 Native Tools command prompt with Windows SDK 10.0.22000 or newer.'
    }
    if ($MakeNsis) {
        $MakeNsis = (Resolve-Path -LiteralPath $MakeNsis).Path
    } else {
        $nsis = Get-Command makensis.exe -ErrorAction SilentlyContinue
        if (!$nsis) { throw 'Install NSIS or pass -MakeNsis with the path to makensis.exe.' }
        $MakeNsis = $nsis.Source
    }
    $releaseDirs = @{
        installed = '.build/windows/installed'
        portable = '.build/windows/portable'
    }
    New-Item -ItemType Directory -Force -Path 'dist', '.build/obj/installed', '.build/obj/portable', $releaseDirs.installed, $releaseDirs.portable | Out-Null
    $nativeArgs = @(
        '/nologo', '/std:c++20', '/EHsc', '/O2', '/W4', '/MT', '/utf-8', '/DNOMINMAX', '/DWIN32_LEAN_AND_MEAN', '/D_WIN32_WINNT=0x0A00', '/LD',
        'native/source.cpp', 'native/bridge.cpp'
    )
    $nativeLibraries = @(
        '/EXPORT:DllGetClassObject,PRIVATE', '/EXPORT:DllCanUnloadNow,PRIVATE',
        'mfplat.lib', 'mf.lib', 'mfuuid.lib', 'mfsensorgroup.lib', 'ole32.lib', 'oleaut32.lib', 'advapi32.lib', 'ksuser.lib'
    )
    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    foreach ($flavor in @('installed', 'portable')) {
        $releaseDir = $releaseDirs[$flavor]
        $flavorFlags = @()
        if ($flavor -eq 'portable') { $flavorFlags += '/DLANCAM_PORTABLE' }
        & $compiler @nativeArgs @flavorFlags "/Fo.build/obj/$flavor/" "/Fe:$releaseDir/LanCamCamera4.dll" '/link' "/implib:.build/obj/$flavor/LanCamCamera.lib" @nativeLibraries
        if ($LASTEXITCODE -ne 0) { throw "Native $flavor build failed ($LASTEXITCODE)." }
        go build -mod=readonly -trimpath -ldflags "-s -w -H windowsgui -X main.distribution=$flavor" -o "$releaseDir/LanCam.exe" .
        if ($LASTEXITCODE -ne 0) { throw "Go $flavor build failed ($LASTEXITCODE)." }
    }
    $WebView2Sdk = (Resolve-Path -LiteralPath $WebView2Sdk).Path
    $webViewInclude = Join-Path $WebView2Sdk 'build/native/include'
    $webViewLoader = Join-Path $WebView2Sdk 'build/native/x64/WebView2LoaderStatic.lib'
    $desktopArgs = @(
        '/nologo', '/std:c++20', '/EHsc', '/O2', '/W4', '/MT', '/utf-8', '/DUNICODE', '/D_UNICODE',
        '/DNOMINMAX', '/DWIN32_LEAN_AND_MEAN', '/D_WIN32_WINNT=0x0A00', '/LD', "/I$webViewInclude",
        '/Fo.build/obj/', "/Fe:$($releaseDirs.installed)/LanCamDesktop.dll", 'native/desktop.cpp', '/link',
        '/implib:.build/obj/LanCamDesktop.lib', $webViewLoader, 'user32.lib', 'gdi32.lib', 'ole32.lib',
        'oleaut32.lib', 'version.lib', 'shlwapi.lib', 'advapi32.lib'
    )
    & $compiler @desktopArgs
    if ($LASTEXITCODE -ne 0) { throw "Desktop build failed ($LASTEXITCODE)." }

    $notices = [Collections.Generic.List[string]]::new()
    $goRoot = go env GOROOT
    $notices.Add("Go runtime" + [Environment]::NewLine + (Get-Content -Raw -LiteralPath (Join-Path $goRoot 'LICENSE')))
    $modules = go list -mod=readonly -deps -f '{{if .Module}}{{.Module.Path}}|{{.Module.Dir}}{{end}}' .
    if ($LASTEXITCODE -ne 0) { throw 'Could not enumerate third-party modules.' }
    foreach ($entry in ($modules | Where-Object { $_ -and !$_.StartsWith('lancam|') } | Sort-Object -Unique)) {
        $name, $dir = $entry -split '\|', 2
        $licenses = Get-ChildItem -LiteralPath $dir -File | Where-Object { $_.Name -match '^(LICENSE|COPYING|NOTICE)(\.|$)' }
        foreach ($license in $licenses) {
            $notices.Add("$name / $($license.Name)" + [Environment]::NewLine + (Get-Content -Raw -LiteralPath $license.FullName))
        }
    }
    foreach ($license in @('LICENSE.txt', 'NOTICE.txt')) {
        $notices.Add("Microsoft WebView2 SDK / $license" + [Environment]::NewLine + (Get-Content -Raw -LiteralPath (Join-Path $WebView2Sdk $license)))
    }
    $noticesFile = Join-Path $releaseDirs.installed 'ThirdPartyNotices.txt'
    $notices -join ([Environment]::NewLine * 2) | Set-Content -Encoding UTF8 -LiteralPath $noticesFile
    Copy-Item -LiteralPath 'installer/Uninstall.cmd', 'installer/Setup.ps1', 'README.md' -Destination $releaseDirs.installed
    Copy-Item -LiteralPath "$($releaseDirs.installed)/LanCamDesktop.dll", $noticesFile, 'installer/Setup.ps1', 'installer/Start LanCam.cmd', 'installer/Remove Virtual Camera.cmd', 'README.md' -Destination $releaseDirs.portable

    $payload = (Resolve-Path -LiteralPath $releaseDirs.installed).Path
    $setup = Join-Path (Resolve-Path -LiteralPath 'dist').Path 'LanCam-Windows-x64-Setup.exe'
    & $MakeNsis '/V2' "/DPAYLOAD=$payload" "/DSETUP_EXE=$setup" 'installer/LanCam.nsi'
    if ($LASTEXITCODE -ne 0) { throw "Installer build failed ($LASTEXITCODE)." }
    Write-Host $setup

    $files = @('LanCam.exe', 'LanCamCamera4.dll', 'LanCamDesktop.dll', 'Start LanCam.cmd', 'Remove Virtual Camera.cmd', 'Setup.ps1', 'README.md', 'ThirdPartyNotices.txt')
    $portableZip = 'dist/LanCam-Windows-x64-Portable.zip'
    Compress-Archive -LiteralPath ($files | ForEach-Object { Join-Path $releaseDirs.portable $_ }) -DestinationPath $portableZip -Force
    Write-Host (Resolve-Path -LiteralPath $portableZip).Path
} finally {
    Pop-Location
}
