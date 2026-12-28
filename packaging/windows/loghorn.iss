; Inno Setup script for loghorn's Windows installer (Inno Setup 6.5 or newer,
; for the PNG wizard images).
;
; A per-user install with no administrator rights: the files go into
; %LOCALAPPDATA%\Programs\loghorn, which is added to the user's PATH, and a
; checkbox runs 'loghorn service install' so serve starts at login. An
; upgrade stops serve with the installed loghorn first, then starts it again
; if the service is installed. Uninstall runs 'loghorn service uninstall'
; (which stops serve), takes the folder off PATH, and deletes the data
; folder only if the user says yes.
;
; Build, from the repository root, after building loghorn.exe and fetching
; duckdb.dll into dist\:
;
;   iscc /DAppVersion=0.3.0 packaging\windows\loghorn.iss
;
; which writes dist\loghorn-setup-0.3.0.exe. /DDist=<folder> reads the two
; files from another folder, and /O<folder> writes the setup there.
;
; loghorn.ico, loghorn-setup.ico (setup.exe's icon, with an install badge)
; and wizard-*.png are made from internal\web\static\favicon.svg
; by make-icon.py.

#ifndef AppVersion
  #error Pass the version without its "v": iscc /DAppVersion=0.3.0 loghorn.iss
#endif
#if Copy(AppVersion, 1, 1) == "v"
  #error AppVersion takes the version without its "v" (0.3.0, not v0.3.0)
#endif
#ifndef Dist
  #define Dist AddBackslash(SourcePath) + "..\..\dist"
#endif
#define Repo AddBackslash(SourcePath) + "..\.."
; The file version takes numbers only: 0.3.0-rc.1 gives 0.3.0.
#define NumVersion Copy(AppVersion, 1, Pos("-", AppVersion + "-") - 1)

[Setup]
; Never change AppId: it is how an upgrade finds and replaces the install.
AppId={{DA133A29-6182-4C14-B4F8-F5FEA0977EE6}
AppName=loghorn
AppVersion={#AppVersion}
AppVerName=loghorn {#AppVersion}
AppPublisher=Jim Beveridge
AppPublisherURL=https://github.com/jimbeveridge/loghorn
AppSupportURL=https://github.com/jimbeveridge/loghorn/issues
AppUpdatesURL=https://github.com/jimbeveridge/loghorn/releases
VersionInfoVersion={#NumVersion}
; Per user, never elevated: {userpf} is %LOCALAPPDATA%\Programs.
PrivilegesRequired=lowest
DefaultDirName={userpf}\loghorn
DisableProgramGroupPage=yes
; loghorn.exe and duckdb.dll are amd64 builds, and the UCRT they use ships
; with Windows 10 and later.
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
MinVersion=10.0
; Tells running programs that the user's PATH changed.
ChangesEnvironment=yes
SetupIconFile=loghorn-setup.ico
UninstallDisplayIcon={app}\loghorn.ico
UninstallDisplayName=loghorn
WizardStyle=modern
; The corner image at each scale's size; Setup picks the closest.
WizardSmallImageFile=wizard-70.png,wizard-105.png,wizard-140.png
Compression=lzma2/max
SolidCompression=yes
OutputDir={#Dist}
OutputBaseFilename=loghorn-setup-{#AppVersion}

[Tasks]
Name: startatlogin; Description: "Start loghorn at login (runs 'loghorn service install')"

[InstallDelete]
; An upgrade replaces the docs: a page the new version dropped would mislead.
Type: files; Name: "{app}\docs\guide\*.md"

[Files]
; Neither file has a version resource: always replace them.
Source: "{#Dist}\loghorn.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#Dist}\duckdb.dll"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#Repo}\LICENSE"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#Repo}\THIRD_PARTY_NOTICES"; DestDir: "{app}"; Flags: ignoreversion
; The README links into docs\guide\, which describes this version. The rest
; of docs\ is for working on loghorn and is not installed.
Source: "{#Repo}\README.md"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#Repo}\docs\guide\*.md"; DestDir: "{app}\docs\guide"; Flags: ignoreversion
Source: "loghorn.ico"; DestDir: "{app}"; Flags: ignoreversion

[Code]
const
  EnvKey = 'Environment';

// PathHas reports whether the ;-separated Path holds Dir, ignoring case and
// a trailing backslash.
function PathHas(Path, Dir: string): Boolean;
var
  P, D: string;
begin
  P := ';' + Uppercase(Path) + ';';
  D := Uppercase(RemoveBackslashUnlessRoot(Dir));
  Result := (Pos(';' + D + ';', P) > 0) or (Pos(';' + D + '\;', P) > 0);
end;

// AddToPath appends Dir to the user's PATH (HKCU\Environment), unless it is
// there already. The value is read and written unexpanded, so the
// %VARIABLES% in it stay as they are.
procedure AddToPath(Dir: string);
var
  Path: string;
begin
  if not RegQueryStringValue(HKCU, EnvKey, 'Path', Path) then
    Path := '';
  if PathHas(Path, Dir) then
    exit;
  if (Path <> '') and (Path[Length(Path)] <> ';') then
    Path := Path + ';';
  if not RegWriteExpandStringValue(HKCU, EnvKey, 'Path', Path + Dir) then
    SuppressibleMsgBox('Setup could not add ' + Dir + ' to your PATH. ' +
      'Add it yourself to run loghorn from a terminal.', mbError, MB_OK, IDOK);
end;

// RemoveFromPath takes every entry naming Dir (ignoring case and a
// trailing backslash) out of the user's PATH and leaves the rest as it was.
// A program that started before the uninstall keeps the old PATH, which is
// harmless: Windows skips a folder that doesn't exist.
procedure RemoveFromPath(Dir: string);
var
  Path, Rest, Item, Kept, D: string;
  I: Integer;
begin
  if not RegQueryStringValue(HKCU, EnvKey, 'Path', Path) then
    exit;
  if not PathHas(Path, Dir) then
    exit;
  D := Uppercase(RemoveBackslashUnlessRoot(Dir));
  Rest := Path + ';';
  Kept := '';
  while Rest <> '' do
  begin
    I := Pos(';', Rest);
    Item := Copy(Rest, 1, I - 1);
    Delete(Rest, 1, I);
    if (Item <> '') and (Uppercase(RemoveBackslashUnlessRoot(Item)) <> D) then
    begin
      if Kept <> '' then
        Kept := Kept + ';';
      Kept := Kept + Item;
    end;
  end;
  if not RegWriteExpandStringValue(HKCU, EnvKey, 'Path', Kept) then
    SuppressibleMsgBox('Uninstall could not take ' + Dir + ' off your PATH. ' +
      'Remove it yourself.', mbError, MB_OK, IDOK);
end;

const
  RunKey = 'Software\Microsoft\Windows\CurrentVersion\Run';

// Loghorn runs {app}\loghorn.exe with Params, hidden, and returns its exit
// code, or -1 when it can't start.
function Loghorn(Params: string): Integer;
var
  Code: Integer;
begin
  if not Exec(ExpandConstant('{app}\loghorn.exe'), Params, '', SW_HIDE,
    ewWaitUntilTerminated, Code) then
    Code := -1;
  Result := Code;
end;

// ServiceInstalled reports whether 'loghorn service install' has added its
// login entry (the Run value it writes).
function ServiceInstalled(): Boolean;
begin
  Result := RegValueExists(HKCU, RunKey, 'loghorn');
end;

// PrepareToInstall runs before any file is replaced. On an upgrade the
// loghorn.exe already installed stops serve, cleanly (it drains OTLP and
// checkpoints the store), so its files are free; Restart Manager would only
// end it. A stop that fails stops the upgrade, with the files as they were.
function PrepareToInstall(var NeedsRestart: Boolean): String;
begin
  Result := '';
  if not FileExists(ExpandConstant('{app}\loghorn.exe')) then
    exit;
  if Loghorn('service stop') <> 0 then
    Result := 'Setup could not stop loghorn serve, which runs from the files ' +
      'it would replace. Run ''loghorn service stop'' in a terminal to see why, ' +
      'then run Setup again.';
end;

// StartServe starts serve after the files are in place: 'service install'
// when the box is ticked (which also updates the login entry), else 'service
// start' when the service was installed before, since PrepareToInstall
// stopped it.
procedure StartServe();
begin
  if WizardIsTaskSelected('startatlogin') then
  begin
    if Loghorn('service install') <> 0 then
      SuppressibleMsgBox('loghorn is installed, but ''loghorn service install'' ' +
        'failed, so serve won''t start at login. Run ''loghorn service install'' ' +
        'in a terminal to see why.', mbError, MB_OK, IDOK);
  end
  else if ServiceInstalled() then
  begin
    if Loghorn('service start') <> 0 then
      SuppressibleMsgBox('loghorn is upgraded, but ''loghorn service start'' ' +
        'failed, so serve isn''t running; your next login starts it. Run ' +
        '''loghorn service start'' in a terminal to see why.', mbError, MB_OK, IDOK);
  end;
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
  if CurStep = ssPostInstall then
  begin
    AddToPath(ExpandConstant('{app}'));
    StartServe();
  end;
end;

// StopForUninstall runs before the files are deleted: 'service uninstall'
// removes the login entry and stops serve; with no service, 'service stop'
// stops a serve started by hand, which would keep the files in use.
procedure StopForUninstall();
var
  Params: string;
begin
  if ServiceInstalled() then
    Params := 'service uninstall'
  else
    Params := 'service stop';
  if Loghorn(Params) <> 0 then
    SuppressibleMsgBox('''loghorn ' + Params + ''' failed, so serve may still be ' +
      'running and some of loghorn''s files may be left in ' +
      ExpandConstant('{app}') + '.', mbError, MB_OK, IDOK);
end;

// DeleteData offers to delete loghorn's data folder; the answer is no unless
// the user picks yes, and a silent uninstall keeps it. A data folder set with
// LOGHORN_DATA_DIR or serve -data is elsewhere and always kept.
procedure DeleteData();
var
  Dir: string;
begin
  Dir := ExpandConstant('{localappdata}\loghorn');
  if not DirExists(Dir) then
    exit;
  // No line may start with '#': the preprocessor reads it as a directive.
  if SuppressibleMsgBox('Also delete loghorn''s data folder?' + #13#10#13#10 + Dir + #13#10#13#10 +
    'It holds the logs and spans loghorn recorded, and serve''s ' +
    'log. Choose No to keep it for a later install.',
    mbConfirmation, MB_YESNO or MB_DEFBUTTON2, IDNO) <> IDYES then
    exit;
  if not DelTree(Dir, True, True, True) then
    SuppressibleMsgBox('Some of ' + Dir + ' could not be deleted. Delete it yourself.',
      mbError, MB_OK, IDOK);
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
begin
  if CurUninstallStep = usUninstall then
    StopForUninstall()
  else if CurUninstallStep = usPostUninstall then
  begin
    RemoveFromPath(ExpandConstant('{app}'));
    DeleteData();
  end;
end;
