param(
  [string]$Scheme = "mindfs-open",
  [string]$DisplayName = "MindFS Open",
  [string]$InstallDir = (Join-Path $HOME "mindfs-open"),
  [switch]$Uninstall
)

$ErrorActionPreference = "Stop"

if ($Scheme -notmatch '^[a-zA-Z][a-zA-Z0-9+.-]*$') {
  throw "Invalid scheme name: $Scheme"
}

$regBase = "HKCU:\Software\Classes\$Scheme"

if ($Uninstall) {
  if (Test-Path $regBase) {
    Remove-Item -Path $regBase -Recurse -Force
    Write-Host "Removed registry key: $regBase"
  } else {
    Write-Host "Registry key not found: $regBase"
  }
  Write-Host "Script directory left intact (remove manually if desired): $InstallDir"
  exit 0
}

New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null

$vbsPath = Join-Path $InstallDir "launch.vbs"
$ps1Path = Join-Path $InstallDir "handler.ps1"

# VBScript GUI wrapper (window style 0 = hidden) avoids the console window flash
# that occurs when invoking powershell.exe directly from a URL protocol handler.
@'
Set shell = CreateObject("WScript.Shell")
Set fso = CreateObject("Scripting.FileSystemObject")
scriptDir = fso.GetParentFolderName(WScript.ScriptFullName)
ps1 = scriptDir & "\handler.ps1"

url = ""
If WScript.Arguments.Count > 0 Then
  url = WScript.Arguments(0)
End If

urlEscaped = Replace(url, """", """""")
cmd = "powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File """ & ps1 & """ """ & urlEscaped & """"
shell.Run cmd, 0, False
'@ | Set-Content -Path $vbsPath -Encoding ASCII

if (-not (Test-Path $ps1Path)) {
  @'
param(
  [Parameter(Position = 0)]
  [string]$RawUrl
)

if ([string]::IsNullOrWhiteSpace($RawUrl)) { exit 0 }

# Parse query parameters (e.g. ?project=...&file=...)
$query = ""
$qIndex = $RawUrl.IndexOf("?")
if ($qIndex -ge 0) {
  $query = $RawUrl.Substring($qIndex + 1)
  $hIndex = $query.IndexOf("#")
  if ($hIndex -ge 0) { $query = $query.Substring(0, $hIndex) }
}

$params = @{}
foreach ($pair in $query.Split("&")) {
  if (-not $pair) { continue }
  $kv = $pair.Split("=", 2)
  $k = [System.Uri]::UnescapeDataString($kv[0])
  $v = if ($kv.Count -gt 1) { [System.Uri]::UnescapeDataString($kv[1]) } else { "" }
  $params[$k] = $v
}

$projectPath = $params["project"]
$fileWithPos = $params["file"]

# Split full path and line/column (handles Windows drive letters like D:/...)
$filePath = $fileWithPos
$line = 1
$col = 1
if ($fileWithPos -match '^(.*):(\d+):(\d+)$') {
  $filePath = $Matches[1]
  $line = [int]$Matches[2]
  $col = [int]$Matches[3]
} elseif ($fileWithPos -match '^(.*):(\d+)$' -and $Matches[1] -notmatch '^[A-Za-z]$') {
  $filePath = $Matches[1]
  $line = [int]$Matches[2]
}

# Optional debug log:
# "$projectPath | $filePath | ${line}:${col}" | Out-File "$PSScriptRoot\last.log" -Encoding UTF8

# === Replace with your own open command ===
# Note: Start-Process -ArgumentList does NOT auto-quote arguments with spaces
# in Windows PowerShell 5.1, so wrap path arguments in escaped quotes (`"...`").
# Example:
# Start-Process -FilePath "code.cmd" -ArgumentList @("--goto", "`"${filePath}:${line}:${col}`"") -WindowStyle Hidden
if (-not [string]::IsNullOrWhiteSpace($filePath)) {
  Start-Process -FilePath "notepad.exe" -ArgumentList @("`"$filePath`"")
}
'@ | Set-Content -Path $ps1Path -Encoding UTF8
  Write-Host "Created handler script: $ps1Path"
} else {
  Write-Host "Kept existing handler script: $ps1Path"
}

New-Item -Path "$regBase\shell\open\command" -Force | Out-Null
New-Item -Path "$regBase\Application" -Force | Out-Null
Set-ItemProperty -Path $regBase -Name "(default)" -Value "URL:$DisplayName"
Set-ItemProperty -Path $regBase -Name "URL Protocol" -Value ""
Set-ItemProperty -Path "$regBase\Application" -Name "ApplicationName" -Value $DisplayName
Set-ItemProperty -Path "$regBase\shell\open\command" -Name "(default)" -Value "`"wscript.exe`" `"$vbsPath`" `"%1`""

Write-Host "Registered ${Scheme}:// -> $ps1Path"
Write-Host "MindFS template example: ${Scheme}://open?project={projectPath}&file={filePathWithLineCol}"
