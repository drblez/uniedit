# Нативная упаковка MinGW/Qt; ключи берутся только из окружения текущего процесса.
$ErrorActionPreference = 'Stop'
$UnieditPackageRoot = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
& python (Join-Path $UnieditPackageRoot 'scripts/package.py') @args
exit $LASTEXITCODE
