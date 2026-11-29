@echo off
REM ============================================================
REM  Rotaeno Video Editer - build launcher
REM
REM  IMPORTANT: this .bat MUST stay pure ASCII.
REM  cmd.exe loses bytes when parsing a batch file under chcp 65001,
REM  so any non-ASCII char here would shred the set / go build / copy
REM  lines. The real build logic lives in build.ps1 (UTF-8 with BOM)
REM  which handles the Chinese output folder name correctly.
REM ============================================================

setlocal
cd /d "%~dp0"

where powershell.exe >nul 2>nul
if errorlevel 1 (
    echo [ERROR] powershell.exe not found, cannot run build.ps1
    exit /b 1
)

REM build.ps1 must start with an UTF-8 BOM, otherwise PowerShell 5.1
REM decodes it with the system ANSI code page and the Chinese paths
REM inside become garbage (or the script fails to parse at all).
powershell.exe -NoProfile -Command "try { $b = [System.IO.File]::ReadAllBytes('%~dp0build.ps1'); if ($b.Length -lt 3 -or $b[0] -ne 239 -or $b[1] -ne 187 -or $b[2] -ne 191) { exit 1 } } catch { exit 1 }"
if errorlevel 1 (
    echo [ERROR] build.ps1 must be saved as "UTF-8 with BOM".
    echo         Open it in an editor, choose "UTF-8 with BOM", save, then retry.
    exit /b 1
)

powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0build.ps1" %*
if errorlevel 1 (
    echo.
    echo [ERROR] build failed
    exit /b 1
)

exit /b 0
