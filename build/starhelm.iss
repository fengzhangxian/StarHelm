#ifndef AppVersion
  #define AppVersion "0.1.0"
#endif

#ifndef AppArch
  #define AppArch "amd64"
#endif

#ifndef SourceDir
  #define SourceDir "..\dist"
#endif

#ifndef OutputDir
  #define OutputDir "..\dist"
#endif

#ifndef OutputBaseFilename
  #define OutputBaseFilename "StarHelm-v" + AppVersion + "-windows-" + AppArch + "-setup"
#endif

#ifndef AppVersionNumeric
  #define AppVersionNumeric AppVersion
#endif

[Setup]
AppId={{4A8E2B61-9F14-4C32-A7D1-6E93F0B5C28A}
AppName=星舵 StarHelm
AppVersion={#AppVersion}
AppVerName=星舵 StarHelm {#AppVersion}
VersionInfoVersion={#AppVersionNumeric}.0
VersionInfoProductVersion={#AppVersionNumeric}.0
AppPublisher=StarHelm
AppPublisherURL=https://github.com/fengzhangxian/StarHelm
AppSupportURL=https://github.com/fengzhangxian/StarHelm/issues
AppUpdatesURL=https://github.com/fengzhangxian/StarHelm/releases
DefaultDirName={localappdata}\Programs\StarHelm
DefaultGroupName=星舵 StarHelm
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
PrivilegesRequiredOverridesAllowed=dialog
UsedUserAreasWarning=no
#if AppArch == "arm64"
ArchitecturesAllowed=arm64
ArchitecturesInstallIn64BitMode=arm64
#else
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
#endif
OutputDir={#OutputDir}
OutputBaseFilename={#OutputBaseFilename}
SetupIconFile=StarHelm.ico
UninstallDisplayIcon={app}\StarHelm.exe
UninstallDisplayName=星舵 StarHelm
Compression=lzma2/max
SolidCompression=yes
WizardStyle=modern
CloseApplications=no
CloseApplicationsFilter=*.starhelm_never_match
RestartApplications=no
RestartIfNeededByRun=no
AlwaysRestart=no

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"

[Tasks]
Name: "desktopicon"; Description: "Create a desktop shortcut (创建桌面快捷方式)"; GroupDescription: "Additional tasks:"; Flags: checkedonce

[Files]
Source: "{#SourceDir}\StarHelm.exe"; DestDir: "{app}"; Flags: ignoreversion; BeforeInstall: PrepareStarHelmReplace

[Icons]
Name: "{userprograms}\星舵 StarHelm"; Filename: "{app}\StarHelm.exe"; WorkingDir: "{app}"; IconFilename: "{app}\StarHelm.exe"
Name: "{userdesktop}\星舵 StarHelm"; Filename: "{app}\StarHelm.exe"; WorkingDir: "{app}"; IconFilename: "{app}\StarHelm.exe"; Tasks: desktopicon

[Run]
Filename: "{app}\StarHelm.exe"; Description: "Launch 星舵 StarHelm (立即启动星舵)"; Flags: nowait postinstall skipifsilent
Filename: "{app}\StarHelm.exe"; Flags: nowait skipifnotsilent; Check: ShouldLaunchAfterSilent

[UninstallDelete]
Type: files; Name: "{app}\StarHelm.exe.old*"

[Code]
procedure CleanupOldBackups(const Dir: String);
var
  FindRec: TFindRec;
begin
  if FindFirst(Dir + '\StarHelm.exe.old*', FindRec) then
  begin
    try
      repeat
        if (FindRec.Attributes and FILE_ATTRIBUTE_DIRECTORY) = 0 then
          DeleteFile(Dir + '\' + FindRec.Name);
      until not FindNext(FindRec);
    finally
      FindClose(FindRec);
    end;
  end;
end;

procedure StopRunningStarHelm;
var
  ResultCode: Integer;
begin
  Exec(ExpandConstant('{sys}\taskkill.exe'), '/F /IM StarHelm.exe', '', SW_HIDE, ewWaitUntilTerminated, ResultCode);
  Sleep(450);
end;

function ShouldLaunchAfterSilent: Boolean;
var
  I: Integer;
  Arg: String;
begin
  Result := False;
  for I := 1 to ParamCount do
  begin
    Arg := UpperCase(ParamStr(I));
    if (Arg = '/AUTOUPDATE') or (Arg = '/RESTARTAPPLICATIONS') then
    begin
      Result := True;
      Exit;
    end;
  end;
end;

procedure PrepareStarHelmReplace;
var
  AppDir, ExePath, BackupPath: String;
  Attempt: Integer;
begin
  AppDir := ExpandConstant('{app}');
  ExePath := AppDir + '\StarHelm.exe';
  CleanupOldBackups(AppDir);
  if ShouldLaunchAfterSilent then
    Sleep(700);
  StopRunningStarHelm;
  if FileExists(ExePath) then
  begin
    for Attempt := 1 to 5 do
    begin
      if DeleteFile(ExePath) then
        Break;
      BackupPath := ExePath + '.old.' + GetDateTimeString('yyyymmddhhnnss', '', '') + '.' + IntToStr(Attempt);
      if RenameFile(ExePath, BackupPath) then
        Break;
      Sleep(200);
    end;
  end;
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
begin
  if CurUninstallStep = usUninstall then
  begin
    StopRunningStarHelm;
    RegDeleteValue(HKEY_CURRENT_USER, 'Software\Microsoft\Windows\CurrentVersion\Run', 'StarHelm');
  end;
end;
