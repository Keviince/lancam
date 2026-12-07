@echo off
setlocal
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0Setup.ps1" -Uninstall
if errorlevel 1 (
    echo LanCam removal did not finish.
    pause
    exit /b 1
)
