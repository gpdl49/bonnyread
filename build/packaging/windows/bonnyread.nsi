; Headless Windows installer (13-deployment.md DEP-033, DEP-038). The service
; definition comes only from `bonnyread service install` (DEP-032).
; build.sh passes VERSION, BINARY, LICENSE, LICENSES and OUTFILE.
Unicode true
SetCompressor /SOLID lzma

!include "LogicLib.nsh"
!include "x64.nsh"

!define UNINSTALL_KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\bonnyread"

Name "Bonnyread"
OutFile "${OUTFILE}"
InstallDir "$PROGRAMFILES64\bonnyread"
RequestExecutionLevel admin
ShowInstDetails show
ShowUninstDetails show

; No directory page: the service binary belongs under Program Files, where only
; administrators can replace it.
Page instfiles
UninstPage uninstConfirm
UninstPage instfiles

Var DataDir
Var Existing

!macro Run command
  nsExec::ExecToLog '${command}'
  Pop $0
!macroend

!macro Fail message
  DetailPrint "${message}"
  MessageBox MB_ICONSTOP "${message}" /SD IDOK
  Abort "${message}"
!macroend

; A stopped service's process can hold its binary for a moment.
!macro ReleaseBinary
  StrCpy $1 0
  ${DoWhile} ${FileExists} "$INSTDIR\bonnyread.exe"
    Delete "$INSTDIR\bonnyread.exe"
    ${IfNot} ${FileExists} "$INSTDIR\bonnyread.exe"
      ${ExitDo}
    ${EndIf}
    IntOp $1 $1 + 1
    ${If} $1 >= 60
      !insertmacro Fail "$INSTDIR\bonnyread.exe is in use. Stop the bonnyread service and try again."
    ${EndIf}
    Sleep 500
  ${Loop}
!macroend

Function .onInit
  ${IfNot} ${RunningX64}
    MessageBox MB_ICONSTOP "Bonnyread needs 64-bit Windows." /SD IDOK
    Abort
  ${EndIf}
  SetRegView 64
FunctionEnd

Function un.onInit
  SetRegView 64
FunctionEnd

Section "Bonnyread"
  ReadEnvStr $DataDir ProgramData
  ${If} $DataDir == ""
    !insertmacro Fail "%ProgramData% is not set."
  ${EndIf}
  StrCpy $DataDir "$DataDir\bonnyread"

  !insertmacro Run '"$SYSDIR\sc.exe" query bonnyread'
  StrCpy $Existing $0
  ${If} $Existing == 0
    ; Upgrade: stop the service before replacing its binary.
    !insertmacro Run '"$SYSDIR\sc.exe" stop bonnyread'
    !insertmacro ReleaseBinary
  ${EndIf}

  SetOutPath "$INSTDIR"
  File "/oname=bonnyread.exe" "${BINARY}"
  File "/oname=LICENSE.txt" "${LICENSE}"
  RMDir /r "$INSTDIR\licenses"
  SetOutPath "$INSTDIR\licenses"
  File /r "${LICENSES}/*"
  SetOutPath "$INSTDIR"
  WriteUninstaller "$INSTDIR\uninstall.exe"

  WriteRegStr HKLM "${UNINSTALL_KEY}" "DisplayName" "Bonnyread"
  WriteRegStr HKLM "${UNINSTALL_KEY}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKLM "${UNINSTALL_KEY}" "Publisher" "Bonnyread"
  WriteRegStr HKLM "${UNINSTALL_KEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKLM "${UNINSTALL_KEY}" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegStr HKLM "${UNINSTALL_KEY}" "QuietUninstallString" '"$INSTDIR\uninstall.exe" /S'
  WriteRegDWORD HKLM "${UNINSTALL_KEY}" "NoModify" 1
  WriteRegDWORD HKLM "${UNINSTALL_KEY}" "NoRepair" 1

  ; %ProgramData% lets every local user read, and the data directory holds the
  ; database and the logged setup URL. Keep it to SYSTEM and Administrators;
  ; `service install` adds the service's virtual account.
  CreateDirectory "$DataDir"
  ${If} $Existing != 0
    ; Drop ownership and grants left by whoever created the directory.
    !insertmacro Run '"$SYSDIR\icacls.exe" "$DataDir" /setowner *S-1-5-32-544 /T /L /C /Q'
    !insertmacro Run '"$SYSDIR\icacls.exe" "$DataDir" /reset /T /L /C /Q'
  ${EndIf}
  !insertmacro Run '"$SYSDIR\icacls.exe" "$DataDir" /inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F /Q'
  ${If} $0 != 0
    !insertmacro Fail "Could not restrict access to $DataDir."
  ${EndIf}

  ${If} $Existing == 0
    ; `service install` refuses to overwrite, so register it again.
    !insertmacro Run '"$INSTDIR\bonnyread.exe" service uninstall'
  ${EndIf}
  ; Windows deletes a service only once every handle to it is closed.
  StrCpy $1 0
  ${Do}
    !insertmacro Run '"$INSTDIR\bonnyread.exe" service install --data "$DataDir" --env SETUP_URL_LOG=true'
    ${If} $0 == 0
      ${ExitDo}
    ${EndIf}
    IntOp $1 $1 + 1
    ${If} $1 >= 10
      !insertmacro Fail "Could not install the bonnyread service."
    ${EndIf}
    Sleep 1000
  ${Loop}
  !insertmacro Run '"$INSTDIR\bonnyread.exe" service start'
  ${If} $0 != 0
    DetailPrint "The service did not start; see $DataDir\logs\bonnyread.log."
  ${EndIf}
SectionEnd

Section "Uninstall"
  ; Fails when the service is already stopped.
  !insertmacro Run '"$INSTDIR\bonnyread.exe" service stop'
  !insertmacro Run '"$INSTDIR\bonnyread.exe" service uninstall'
  ${If} $0 != 0
    !insertmacro Run '"$SYSDIR\sc.exe" query bonnyread'
    ${If} $0 == 0
      !insertmacro Fail "Could not uninstall the bonnyread service."
    ${EndIf}
  ${EndIf}
  !insertmacro ReleaseBinary
  Delete "$INSTDIR\LICENSE.txt"
  RMDir /r "$INSTDIR\licenses"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"
  DeleteRegKey HKLM "${UNINSTALL_KEY}"
  ; %ProgramData%\bonnyread is kept (DEP-030).
SectionEnd
