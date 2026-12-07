@echo off
setlocal
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0Setup.ps1" -Portable -Uninstall
if errorlevel 1 (
    echo The portable camera component could not be removed.
    pause
    exit /b 1
)
