package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

func decodeStagedUpdate(data []byte, stage *stagedAppUpdate) error {
	return json.Unmarshal(data, stage)
}

func scheduleAppInstall() error {
	_, archive, err := readStagedAppUpdate()
	if err != nil {
		return err
	}
	dir, err := updateCacheDir()
	if err != nil {
		return err
	}
	stage, err := os.MkdirTemp(dir, "install-*")
	if err != nil {
		return err
	}
	if err := extractUpdateFile(archive, "Stillwind.exe", filepath.Join(stage, "Stillwind.exe"), false); err != nil {
		return err
	}
	if err := extractUpdateFile(archive, "mihomo.exe", filepath.Join(stage, "mihomo.exe"), false); err != nil {
		return err
	}
	app, err := os.Executable()
	if err != nil {
		return err
	}
	app, err = filepath.Abs(app)
	if err != nil {
		return err
	}
	// The helper has fixed filenames and verifies both directories before moving files.
	const helper = `param([int]$ParentPid,[string]$Stage,[string]$Destination,[string]$AppName)
$ErrorActionPreference = 'Stop'
$Stage = (Resolve-Path -LiteralPath $Stage).Path
$Destination = (Resolve-Path -LiteralPath $Destination).Path
if ([IO.Path]::GetFileName($AppName) -ne $AppName -or -not $AppName.EndsWith('.exe')) { throw 'Invalid executable name' }
$process = Get-Process -Id $ParentPid -ErrorAction SilentlyContinue
if ($process) { $process.WaitForExit() }
$installed = @()
$backedUp = @()
try {
  foreach ($pair in @(@('Stillwind.exe',$AppName),@('mihomo.exe','mihomo.exe'))) {
    $source = Join-Path $Stage $pair[0]
    $target = Join-Path $Destination $pair[1]
    $backup = $target + '.previous'
    if (-not (Test-Path -LiteralPath $source -PathType Leaf)) { throw 'Missing staged executable' }
    if (Test-Path -LiteralPath $backup) { Remove-Item -LiteralPath $backup }
    if (Test-Path -LiteralPath $target) { Move-Item -LiteralPath $target -Destination $backup; $backedUp += $target }
    Move-Item -LiteralPath $source -Destination $target
    $installed += $target
  }
} catch {
  foreach ($target in $installed) { if (Test-Path -LiteralPath $target) { Remove-Item -LiteralPath $target } }
  foreach ($target in $backedUp) { Move-Item -LiteralPath ($target + '.previous') -Destination $target }
  $_ | Out-String | Set-Content -LiteralPath (Join-Path $Stage 'install-error.txt') -Encoding utf8
}
Start-Process -FilePath (Join-Path $Destination $AppName) -WorkingDirectory $Destination
`
	script := filepath.Join(stage, "install.ps1")
	if err := os.WriteFile(script, []byte(helper), 0600); err != nil {
		return err
	}
	shell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if _, err := os.Stat(shell); err != nil {
		return errors.New("无法找到 Windows PowerShell 更新助手")
	}
	cmd := exec.Command(shell, "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-ExecutionPolicy", "Bypass", "-File", script, "-ParentPid", strconv.Itoa(os.Getpid()), "-Stage", stage, "-Destination", filepath.Dir(app), "-AppName", filepath.Base(app))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}
