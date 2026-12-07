@echo off
setlocal
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0Setup.ps1" -Portable
if errorlevel 1 (
    echo LanCam Portable could not start.
    pause
    exit /b 1
)
