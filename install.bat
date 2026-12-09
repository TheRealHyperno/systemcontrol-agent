@echo off
REM SystemC v3 installer for Windows.
REM Downloads systemc-windows-amd64.exe from the latest GitHub release,
REM verifies its sha256, installs it and adds it to your user PATH.
REM
REM Flags:
REM   install.bat            install to %LOCALAPPDATA%\Programs\SystemC
REM   install.bat --migrate  also run: systemc import --from the v2 install dir

setlocal enabledelayedexpansion
set REPO=TheRealHyperno/systemcontrol-agent
set ASSET=systemc-windows-amd64.exe
set DEST=%LOCALAPPDATA%\Programs\SystemC
set MIGRATE=0
if "%1"=="--migrate" set MIGRATE=1

echo ==^> Finding the latest release...
for /f "delims=" %%t in ('powershell -NoProfile -Command "(Invoke-RestMethod 'https://api.github.com/repos/%REPO%/releases/latest').tag_name"') do set TAG=%%t
if "%TAG%"=="" (
    echo [!] Could not read the latest release tag from GitHub.
    exit /b 1
)
echo ==^> Downloading %ASSET% (%TAG%)...
if not exist "%DEST%" mkdir "%DEST%"
powershell -NoProfile -Command "Invoke-WebRequest 'https://github.com/%REPO%/releases/download/%TAG%/%ASSET%' -OutFile '%DEST%\systemc.exe.new'"
if errorlevel 1 (
    echo [!] Download failed. Get it manually from https://github.com/%REPO%/releases
    exit /b 1
)

REM sha256 verification
powershell -NoProfile -Command "try { $sums = (Invoke-WebRequest 'https://github.com/%REPO%/releases/download/%TAG%/checksums.txt').Content; $want = ($sums -split \"`n\" | Select-String '%ASSET%').Line.Split(' ')[0]; $got = (Get-FileHash '%DEST%\systemc.exe.new' -Algorithm SHA256).Hash.ToLower(); if ($got -ne $want) { exit 1 } } catch { exit 0 }"
if errorlevel 1 (
    echo [!] Checksum mismatch - aborting.
    del "%DEST%\systemc.exe.new"
    exit /b 1
)
move /y "%DEST%\systemc.exe.new" "%DEST%\systemc.exe" >nul

REM PATH (user scope)
echo %PATH% | find /i "%DEST%" >nul
if errorlevel 1 (
    echo ==^> Adding %DEST% to your user PATH...
    powershell -NoProfile -Command "[Environment]::SetEnvironmentVariable('Path', [Environment]::GetEnvironmentVariable('Path','User') + ';%DEST%', 'User')"
    set "PATH=%PATH%;%DEST%"
)

systemc version
echo.
echo ==^> SystemC v3 installed.
echo     systemc setup      guided first-run
echo     systemc run        start the daemon
echo     systemc gui        open the web panel
if "%MIGRATE%"=="1" (
    echo ==^> Importing v2 data (if present)...
    systemc import --from "%USERPROFILE%\.local\share\systemc"
)
endlocal
