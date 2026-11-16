; Версия и каталоги передаются проверенным Python builder; пользовательские
; данные и настройки не входят в список устанавливаемых/удаляемых файлов.
#ifndef AppVersion
  #error AppVersion is required
#endif
#ifndef NumericVersion
  #error NumericVersion is required
#endif
#ifndef InputDir
  #error InputDir is required
#endif
#ifndef OutputDir
  #error OutputDir is required
#endif

[Setup]
AppId={{07F5B697-6EF9-42CF-9279-1866EE87BD1E}
AppName=UniEdit
AppVersion={#AppVersion}
AppPublisher=UniEdit
AppPublisherURL=https://github.com/drblez/uniedit
AppSupportURL=https://github.com/drblez/uniedit/issues
VersionInfoVersion={#NumericVersion}
VersionInfoProductVersion={#NumericVersion}
VersionInfoProductTextVersion={#AppVersion}
DefaultDirName={localappdata}\Programs\UniEdit
DefaultGroupName=UniEdit
PrivilegesRequired=lowest
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
MinVersion=10.0.17763
DisableProgramGroupPage=yes
UninstallDisplayIcon={app}\uniedit.exe
SetupIconFile=..\..\native\ui\icons\uniedit.ico
OutputDir={#OutputDir}
OutputBaseFilename=UniEdit-{#AppVersion}-windows-amd64-setup
Compression=lzma2
CompressionThreads=2
SolidCompression=yes
WizardStyle=modern
SetupLogging=yes
CloseApplications=yes
RestartApplications=no

[Languages]
Name: "russian"; MessagesFile: "compiler:Languages\Russian.isl"
Name: "english"; MessagesFile: "compiler:Default.isl"

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; Flags: unchecked

[Files]
Source: "{#InputDir}\*"; DestDir: "{app}"; Flags: ignoreversion recursesubdirs createallsubdirs

[Icons]
Name: "{autoprograms}\UniEdit"; Filename: "{app}\uniedit.exe"; WorkingDir: "{app}"
Name: "{autodesktop}\UniEdit"; Filename: "{app}\uniedit.exe"; WorkingDir: "{app}"; Tasks: desktopicon

[Run]
Filename: "{app}\uniedit.exe"; Description: "{cm:LaunchProgram,UniEdit}"; Flags: nowait postinstall skipifsilent
