Unicode true
!include "MUI2.nsh"
!include "x64.nsh"
!include "LogicLib.nsh"

Name "LanCam"
OutFile "${SETUP_EXE}"
InstallDir "$PROGRAMFILES64\LanCam"
RequestExecutionLevel user
SetCompressor /SOLID lzma

!define MUI_ABORTWARNING
!define MUI_FINISHPAGE_RUN "$INSTDIR\LanCam.exe"
!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "SimpChinese"

Function .onInit
    StrCpy $INSTDIR "$PROGRAMFILES64\LanCam"
FunctionEnd

Function un.onInit
    StrCpy $INSTDIR "$PROGRAMFILES64\LanCam"
FunctionEnd

!macro RunLanCamSetup folder flags
    ${DisableX64FSRedirection}
    StrCpy $0 1
    ClearErrors
    ExecWait '"$WINDIR\System32\WindowsPowerShell\v1.0\powershell.exe" -NoProfile -ExecutionPolicy Bypass -File "${folder}\Setup.ps1" ${flags}' $0
    ${EnableX64FSRedirection}
    ${If} ${Errors}
    ${OrIf} $0 != 0
        SetErrorLevel 1
        Abort
    ${EndIf}
!macroend

Section "Install"
    InitPluginsDir
    SetOutPath "$PLUGINSDIR"
    File "${PAYLOAD}\LanCam.exe"
    File "${PAYLOAD}\LanCamCamera4.dll"
    File "${PAYLOAD}\LanCamDesktop.dll"
    File "${PAYLOAD}\Setup.ps1"
    File "${PAYLOAD}\Uninstall.cmd"
    File "${PAYLOAD}\README.md"
    File "${PAYLOAD}\ThirdPartyNotices.txt"
    WriteUninstaller "$PLUGINSDIR\Uninstall.exe"
    !insertmacro RunLanCamSetup "$PLUGINSDIR" "-NoLaunch"
SectionEnd

Section "Uninstall"
    !insertmacro RunLanCamSetup "$INSTDIR" "-Uninstall"
SectionEnd
