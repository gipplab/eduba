@echo off
rem Starts an Eduba node from a download, with ipfs.exe next to this file,
rem and opens its UI in the browser, unless EDUBA_BROWSER=0.
rem The node keeps its data in %EDUBA_PATH% (default %USERPROFILE%\.eduba).
rem After an error the window waits for a key, so that it can be read after a double click.
setlocal
set "IPFS_PATH=%USERPROFILE%\.eduba"
if defined EDUBA_PATH set "IPFS_PATH=%EDUBA_PATH%"
if not defined EDUBA_BROWSER set EDUBA_BROWSER=1
if not exist "%IPFS_PATH%\config" "%~dp0ipfs.exe" init --profile eduba || (pause & exit /b 1)
"%~dp0ipfs.exe" daemon %* || pause
