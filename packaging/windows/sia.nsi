Unicode True
Name "SIA ${VERSION}"
OutFile "${OUT}"
InstallDir "$LOCALAPPDATA\SIA"
InstallDirRegKey HKCU "Software\SIA" "InstallDir"
RequestExecutionLevel user
SetCompressor /SOLID lzma
ShowInstDetails show
ShowUninstDetails show
Icon "${STAGE}/assets/sia.ico"
UninstallIcon "${STAGE}/assets/sia.ico"
VIProductVersion "${VERSION}.0"
VIAddVersionKey "ProductName" "SIA"
VIAddVersionKey "FileDescription" "SIA Windows Setup"
VIAddVersionKey "LegalCopyright" "Copyright (c) 2026 ZYL88669"
VIAddVersionKey "FileVersion" "${VERSION}"

Page directory
Page instfiles
UninstPage uninstConfirm
UninstPage instfiles

Function .onInit
    ReadEnvStr $0 "SIA_UPDATE_DIRECTORY"
    StrCmp $0 "" done
    IfFileExists "$0\sia.exe" 0 done
    StrCpy $INSTDIR $0
    done:
FunctionEnd

Section "SIA"
    IfFileExists "$INSTDIR\sia.exe" 0 copy_files
    ClearErrors
    ExecWait '"$INSTDIR\sia.exe" shutdown' $0
    IfErrors install_busy
    StrCmp $0 0 legacy_wait install_busy
    install_busy:
    MessageBox MB_OK|MB_ICONEXCLAMATION "请先从任务栏通知区域退出 SIA，再运行安装程序。"
    Abort
    legacy_wait:
    Sleep 750
    copy_files:
    SetOutPath "$INSTDIR"
    File "${STAGE}/sia.exe"
    SetOutPath "$INSTDIR\assets"
    File /r "${STAGE}/assets/*"
    SetOutPath "$INSTDIR"
    WriteUninstaller "$INSTDIR\Uninstall.exe"
    WriteRegStr HKCU "Software\SIA" "InstallDir" "$INSTDIR"
    WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\SIA" "DisplayName" "SIA"
    WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\SIA" "DisplayVersion" "${VERSION}"
    WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\SIA" "UninstallString" '"$INSTDIR\Uninstall.exe"'
    WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\SIA" "InstallLocation" "$INSTDIR"
    WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\SIA" "NoModify" 1
    WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\SIA" "NoRepair" 1
    CreateShortcut "$SMPROGRAMS\SIA.lnk" "$INSTDIR\sia.exe" "" "$INSTDIR\assets\sia.ico"
SectionEnd

Section "Uninstall"
    IfFileExists "$INSTDIR\sia.exe" 0 uninstall_files
    ClearErrors
    ExecWait '"$INSTDIR\sia.exe" shutdown' $0
    IfErrors uninstall_busy
    StrCmp $0 0 uninstall_wait uninstall_busy
    uninstall_busy:
    MessageBox MB_OK|MB_ICONEXCLAMATION "请先从任务栏通知区域退出 SIA，再卸载。"
    Abort
    uninstall_wait:
    Sleep 750
    uninstall_files:
    StrCpy $3 '"$INSTDIR\sia.exe" launch -background'
    ReadRegStr $0 HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "SIA"
    StrLen $1 $3
    StrCpy $2 $0 $1
    StrCmp $2 $3 0 uninstall_shortcut
    StrCpy $2 $0 1 $1
    StrCmp $2 "" uninstall_startup
    StrCmp $2 " " uninstall_startup uninstall_shortcut
    uninstall_startup:
    DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "SIA"
    uninstall_shortcut:
    Delete "$SMPROGRAMS\SIA.lnk"
    Delete "$INSTDIR\sia.exe"
    Delete "$INSTDIR\Uninstall.exe"
    Delete "$INSTDIR\assets\sia.ico"
    Delete "$INSTDIR\assets\mihomo.exe"
    Delete "$INSTDIR\assets\sing-box.exe"
    Delete "$INSTDIR\assets\libcronet.dll"
    Delete "$INSTDIR\assets\geo\cn-domains.srs"
    Delete "$INSTDIR\assets\geo\cn-domains.mrs"
    Delete "$INSTDIR\assets\geo\cn-ips.srs"
    Delete "$INSTDIR\assets\geo\cn-ips.mrs"
    RMDir "$INSTDIR\assets\geo"
    RMDir /r "$INSTDIR\assets\licenses"
    RMDir "$INSTDIR\assets"
    RMDir "$INSTDIR"
    DeleteRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\SIA"
    DeleteRegKey HKCU "Software\SIA"
SectionEnd
