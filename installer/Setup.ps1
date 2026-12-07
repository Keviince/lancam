param(
    [switch]$Uninstall,
    [switch]$Portable,
    [switch]$NoLaunch,
    [switch]$Elevated,
    [ValidatePattern('^S-(\d+-)+\d+$')]
    [string]$PublisherSid
)

$ErrorActionPreference = 'Stop'
trap {
    $message = $_.Exception.Message
    [Console]::Error.WriteLine($message)
    if ($Elevated) {
        try {
            Add-Type -AssemblyName System.Windows.Forms
            [void][System.Windows.Forms.MessageBox]::Show($message, 'LanCam Setup', 'OK', 'Error')
        } catch {
            [Console]::Error.WriteLine($_.Exception.Message)
        }
    }
    exit 1
}
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($identity)
$isAdmin = $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
$programFiles64 = $env:ProgramW6432
if (!$programFiles64) { $programFiles64 = $env:ProgramFiles }
$appFolder = Join-Path $programFiles64 $(if ($Portable) { 'LanCam Portable Camera' } else { 'LanCam' })
$binary = Join-Path $(if ($Portable) { $PSScriptRoot } else { $appFolder }) 'LanCam.exe'
$mediaSource = Join-Path $appFolder 'LanCamCamera4.dll'
$bundledSource = Join-Path $PSScriptRoot 'LanCamCamera4.dll'
$programs = [Environment]::GetFolderPath('Programs')
$launchShortcut = Join-Path $programs 'LanCam.lnk'
$removeShortcut = Join-Path $programs 'Uninstall LanCam.lnk'
$classGroup = if ($Portable) { '4F' } else { '4E' }
$classPaths = 1..8 | ForEach-Object { 'SOFTWARE\Classes\CLSID\{6F48DB59-113A-453F-9C6B-8C681B3C' + $classGroup + $_.ToString('X2') + '}' }
$registrationKey = if ($Portable) { 'SOFTWARE\LanCamPortable' } else { 'SOFTWARE\LanCam' }
$uninstallKey = 'SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\LanCam'
$rulePrefix = if ($Portable) { 'LanCam.Portable.Local' } else { 'LanCam.Local' }
$tcpRule = "$rulePrefix.TCP"
$udpRule = "$rulePrefix.UDP"
$installedFiles = @('LanCamCamera4.dll', 'LanCamDesktop.dll', 'Setup.ps1', 'Uninstall.cmd', 'README.md', 'ThirdPartyNotices.txt', 'LanCam.exe')
$bundledUninstaller = Test-Path -LiteralPath (Join-Path $PSScriptRoot 'Uninstall.exe') -PathType Leaf
$uninstaller = Join-Path $appFolder 'Uninstall.exe'

function Test-PortableCameraFile {
    return (Test-Path -LiteralPath $mediaSource -PathType Leaf) -and
        (Get-FileHash -LiteralPath $bundledSource).Hash -eq (Get-FileHash -LiteralPath $mediaSource).Hash
}

function Test-PortableRegistration {
    $registry = [Microsoft.Win32.RegistryKey]::OpenBaseKey([Microsoft.Win32.RegistryHive]::LocalMachine, [Microsoft.Win32.RegistryView]::Registry64)
    try {
        $state = $registry.OpenSubKey($registrationKey)
        if (!$state) { return $false }
        try {
            if ($state.GetValue('AppPath') -ne $binary -or $state.GetValue('PublisherSid') -ne $identity.User.Value) {
                return $false
            }
        } finally { $state.Dispose() }
        foreach ($path in $classPaths) {
            $registered = $registry.OpenSubKey($path + '\InprocServer32')
            if (!$registered) { return $false }
            try {
                if ($registered.GetValue('') -ne $mediaSource -or $registered.GetValue('ThreadingModel') -ne 'Both') {
                    return $false
                }
            } finally { $registered.Dispose() }
        }
        return Test-PortableCameraFile
    } finally { $registry.Dispose() }
}

if (!$Elevated) {
    if (!$Uninstall -and ([Runtime.InteropServices.RuntimeInformation]::OSArchitecture -ne 'X64' -or
        [Environment]::OSVersion.Version.Build -lt 22000)) {
        throw 'LanCam requires Windows 11 x64.'
    }
    if ($Portable -and !$Uninstall) {
        foreach ($file in @('LanCam.exe', 'LanCamCamera4.dll', 'LanCamDesktop.dll')) {
            if (!(Test-Path -LiteralPath (Join-Path $PSScriptRoot $file) -PathType Leaf)) {
                throw "Missing $file. Extract the entire LanCam Portable ZIP before continuing."
            }
        }
    }
    if ($Uninstall -or !$Portable -or !(Test-PortableRegistration)) {
        $verb = if ($isAdmin) { 'Open' } else { 'RunAs' }
        $arguments = '-NoProfile -ExecutionPolicy Bypass -File "{0}" -Elevated -PublisherSid {1}' -f $PSCommandPath, $identity.User.Value
        if ($Portable) { $arguments += ' -Portable' }
        if ($Uninstall) { $arguments += ' -Uninstall' }
        $child = Start-Process -FilePath (Join-Path $PSHOME 'powershell.exe') -ArgumentList $arguments -Verb $verb -WindowStyle Hidden -Wait -PassThru
        if ($child.ExitCode -ne 0) { throw "Setup failed (exit $($child.ExitCode)). Close LanCam and any app using its cameras, then retry." }
    }

    if ($Portable) {
        if (!$Uninstall -and !$NoLaunch) { Start-Process -FilePath $binary -WorkingDirectory $PSScriptRoot }
        exit 0
    }

    if ($Uninstall) {
        foreach ($shortcut in @($launchShortcut, $removeShortcut)) {
            if (Test-Path -LiteralPath $shortcut) { Remove-Item -LiteralPath $shortcut }
        }
    } else {
        $shell = New-Object -ComObject WScript.Shell
        $shortcut = $shell.CreateShortcut($launchShortcut)
        $shortcut.TargetPath = $binary
        $shortcut.WorkingDirectory = $appFolder
        $shortcut.WindowStyle = 1
        $shortcut.Save()
        $shortcut = $shell.CreateShortcut($removeShortcut)
        $shortcut.TargetPath = if (Test-Path -LiteralPath $uninstaller -PathType Leaf) { $uninstaller } else { Join-Path $appFolder 'Uninstall.cmd' }
        $shortcut.WorkingDirectory = $appFolder
        $shortcut.Save()
        if (!$NoLaunch) { Start-Process -FilePath $binary -WorkingDirectory $appFolder }
    }
    exit 0
}

if (!$isAdmin -or !$PublisherSid) { throw 'Administrator authorization is required to register the camera source.' }
if (Get-Process -Name LanCam -ErrorAction SilentlyContinue) { throw 'Exit LanCam before installing or removing it.' }
if ((Test-Path -LiteralPath $appFolder) -and (Get-Item -LiteralPath $appFolder -Force).Attributes.HasFlag([IO.FileAttributes]::ReparsePoint)) {
    throw 'The LanCam installation path is a reparse point.'
}

$machine = [Microsoft.Win32.RegistryKey]::OpenBaseKey([Microsoft.Win32.RegistryHive]::LocalMachine, [Microsoft.Win32.RegistryView]::Registry64)
try {
    if ($Uninstall) {
        if ($Portable -and (Test-Path -LiteralPath $mediaSource)) { Remove-Item -LiteralPath $mediaSource -Force }
        foreach ($path in $classPaths) { $machine.DeleteSubKeyTree($path, $false) }
        $machine.DeleteSubKeyTree($registrationKey, $false)
        foreach ($rule in @($tcpRule, $udpRule)) {
            Get-NetFirewallRule -Name $rule -ErrorAction SilentlyContinue | Remove-NetFirewallRule
        }
        if (!$Portable) {
            foreach ($file in ($installedFiles + @('Uninstall.exe', 'LanCamCamera.dll', 'LanCamCamera2.dll', 'LanCamCamera3.dll'))) {
                $path = Join-Path $appFolder $file
                if (Test-Path -LiteralPath $path) { Remove-Item -LiteralPath $path -Force }
            }
            $machine.DeleteSubKeyTree($uninstallKey, $false)
        }
        if ((Test-Path -LiteralPath $appFolder) -and !(Get-ChildItem -LiteralPath $appFolder -Force)) {
            Remove-Item -LiteralPath $appFolder
        }
    } else {
        if ($Portable) {
            New-Item -ItemType Directory -Path $appFolder -Force | Out-Null
            if (!(Test-PortableCameraFile)) { Copy-Item -LiteralPath $bundledSource -Destination $mediaSource -Force }
            $state = $machine.OpenSubKey($registrationKey, $true)
            if ($state) {
                try { $state.DeleteValue('AppPath', $false) }
                finally { $state.Dispose() }
            }
        } else {
            if ($bundledUninstaller) { $installedFiles += 'Uninstall.exe' }
            foreach ($file in $installedFiles) {
                if (!(Test-Path -LiteralPath (Join-Path $PSScriptRoot $file) -PathType Leaf)) {
                    throw "Missing $file from the LanCam installer payload."
                }
            }
            New-Item -ItemType Directory -Path $appFolder -Force | Out-Null
            foreach ($file in $installedFiles) {
                Copy-Item -LiteralPath (Join-Path $PSScriptRoot $file) -Destination $appFolder -Force
            }
        }
        foreach ($path in $classPaths) {
            $subkey = $machine.CreateSubKey($path + '\InprocServer32')
            try {
                $subkey.SetValue('', $mediaSource, [Microsoft.Win32.RegistryValueKind]::String)
                $subkey.SetValue('ThreadingModel', 'Both', [Microsoft.Win32.RegistryValueKind]::String)
            } finally { $subkey.Dispose() }
        }
        foreach ($rule in @($tcpRule, $udpRule)) {
            Get-NetFirewallRule -Name $rule -ErrorAction SilentlyContinue | Remove-NetFirewallRule
        }
        $firewall = @{
            Direction = 'Inbound'
            Action = 'Allow'
            Profile = @('Private', 'Domain')
            Program = $binary
            RemoteAddress = 'LocalSubnet'
        }
        $name = if ($Portable) { 'LanCam Portable' } else { 'LanCam' }
        New-NetFirewallRule @firewall -Name $tcpRule -DisplayName "$name local web" -Protocol TCP -LocalPort 8080,8443 | Out-Null
        New-NetFirewallRule @firewall -Name $udpRule -DisplayName "$name local video" -Protocol UDP -LocalPort 8444 | Out-Null
        $config = $machine.CreateSubKey($registrationKey)
        try {
            $config.SetValue('PublisherSid', $PublisherSid)
            if ($Portable) { $config.SetValue('AppPath', $binary) }
        } finally { $config.Dispose() }
        if (!$Portable -and $bundledUninstaller) {
            $entry = $machine.CreateSubKey($uninstallKey)
            try {
                $entry.SetValue('DisplayName', 'LanCam')
                $entry.SetValue('InstallLocation', $appFolder)
                $entry.SetValue('DisplayIcon', ('"{0}",0' -f $binary))
                $entry.SetValue('UninstallString', ('"{0}"' -f $uninstaller))
                $entry.SetValue('QuietUninstallString', ('"{0}" /S' -f $uninstaller))
                $entry.SetValue('NoModify', 1)
                $entry.SetValue('NoRepair', 1)
            } finally { $entry.Dispose() }
        }
    }
} finally {
    $machine.Dispose()
}
