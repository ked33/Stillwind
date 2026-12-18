package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

type windowsToolOutput struct {
	bytes.Buffer
	overflow bool
}

func (output *windowsToolOutput) Write(data []byte) (int, error) {
	length := len(data)
	available := (1 << 20) - output.Len()
	if length > available {
		output.overflow = true
		data = data[:max(available, 0)]
	}
	_, err := output.Buffer.Write(data)
	return length, err
}

func windowsToolCommand(ctx context.Context, name string, arguments ...string) (*exec.Cmd, error) {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	command := exec.CommandContext(ctx, filepath.Join(dir, name), arguments...)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return command, nil
}

func runWindowsTool(ctx context.Context, name string, arguments []string, input string) (string, error) {
	command, err := windowsToolCommand(ctx, name, arguments...)
	if err != nil {
		return "", err
	}
	command.Stdin = strings.NewReader(input)
	var output windowsToolOutput
	command.Stdout, command.Stderr = &output, &output
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("Windows 命令执行失败，请检查管理员权限和输入参数")
	}
	if output.overflow {
		return "", errors.New("Windows 命令输出超过 1 MiB")
	}
	return strings.TrimSpace(output.String()), nil
}

func listUWPLoopback(ctx context.Context) (string, error) {
	status, err := runWindowsTool(ctx, "CheckNetIsolation.exe", []string{"LoopbackExempt", "-s"}, "")
	if err != nil {
		return "", err
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Classes\Local Settings\Software\Microsoft\Windows\CurrentVersion\AppContainer\Mappings`, registry.READ)
	if errors.Is(err, registry.ErrNotExist) {
		return status, nil
	}
	if err != nil {
		return "", err
	}
	defer key.Close()
	names, err := key.ReadSubKeyNames(-1)
	if err != nil {
		return "", err
	}
	var packages strings.Builder
	for _, sid := range names {
		if !validPackageSID(sid) {
			continue
		}
		entry, err := registry.OpenKey(key, sid, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		name, _, _ := entry.GetStringValue("DisplayName")
		if name == "" {
			name, _, _ = entry.GetStringValue("Moniker")
		}
		entry.Close()
		fmt.Fprintf(&packages, "%s\n%s\n", name, sid)
	}
	return status + "\n\nUWP packages\n" + packages.String(), nil
}

func changeUWPLoopback(ctx context.Context, sid string, enable bool) error {
	sid = strings.TrimSpace(sid)
	if !validPackageSID(sid) {
		return errors.New("请输入完整的 UWP 包 SID（S-1-15-2-…）")
	}
	action := "-d"
	if enable {
		action = "-a"
	}
	_, err := runWindowsTool(ctx, "CheckNetIsolation.exe", []string{"LoopbackExempt", action, "-p=" + sid}, "")
	return err
}

type windowsDNSRequest struct {
	Action         string
	InterfaceIndex int
	State          *dnsFamilyState  `json:",omitempty"`
	Leases         []dnsFamilyLease `json:",omitempty"`
}

const windowsDNSScript = `
$ErrorActionPreference = 'Stop'
try {
  $request = ConvertFrom-Json ([Console]::In.ReadToEnd())
  function Read-State($index, $family) {
    $item = Get-DnsClientServerAddress -InterfaceIndex $index -AddressFamily $family
    $adapter = Get-NetAdapter -IncludeHidden | Where-Object { $_.ifIndex -eq $index } | Select-Object -First 1
    if ($null -eq $adapter) { throw 'Unknown interface' }
    $service = 'Tcpip'
    if ($family -eq 'IPv6') { $service = 'Tcpip6' }
    $guid = '{' + $adapter.InterfaceGuid.ToString().Trim('{}') + '}'
    $key = 'Registry::HKEY_LOCAL_MACHINE\SYSTEM\CurrentControlSet\Services\' + $service + '\Parameters\Interfaces\' + $guid
    $property = Get-ItemProperty -LiteralPath $key -Name NameServer -ErrorAction SilentlyContinue
    $static = $null -ne $property -and -not [string]::IsNullOrWhiteSpace($property.NameServer)
    return @{ InterfaceIndex = [int]$index; InterfaceID = $guid; Family = $family; Static = $static; Servers = @($item.ServerAddresses | Where-Object { $_ }) }
  }
  function Write-State($state) {
    $item = Get-DnsClientServerAddress -InterfaceIndex $state.InterfaceIndex -AddressFamily $state.Family
    if ($state.Static) {
      Set-DnsClientServerAddress -InputObject $item -ServerAddresses @($state.Servers)
    } else {
      Set-DnsClientServerAddress -InputObject $item -ResetServerAddresses
    }
  }
  function Same-State($a, $b) {
    if ($a.InterfaceIndex -ne $b.InterfaceIndex -or $a.InterfaceID -ne $b.InterfaceID -or $a.Family -ne $b.Family -or $a.Static -ne $b.Static -or @($a.Servers).Count -ne @($b.Servers).Count) { return $false }
    for ($i = 0; $i -lt @($a.Servers).Count; $i++) {
      if (-not ([Net.IPAddress]::Parse($a.Servers[$i])).Equals([Net.IPAddress]::Parse($b.Servers[$i]))) { return $false }
    }
    return $true
  }
  switch ($request.Action) {
    'snapshot' {
      @{ IPv4 = (Read-State $request.InterfaceIndex 'IPv4'); IPv6 = (Read-State $request.InterfaceIndex 'IPv6') } | ConvertTo-Json -Depth 8 -Compress
    }
    'set' { Write-State $request.State }
    'restore' {
      foreach ($lease in $request.Leases) {
        $current = Read-State $lease.Applied.InterfaceIndex $lease.Applied.Family
        if (Same-State $current $lease.Applied) { Write-State $lease.Previous }
      }
    }
    default { throw 'Unknown operation' }
  }
} catch {
  [Console]::Error.WriteLine('Windows DNS operation failed')
  exit 1
}
`

func windowsDNSOperation(ctx context.Context, request windowsDNSRequest) (string, error) {
	data, err := json.Marshal(request)
	if err != nil {
		return "", err
	}
	return runWindowsTool(ctx, `WindowsPowerShell\v1.0\powershell.exe`, []string{"-NoProfile", "-NonInteractive", "-EncodedCommand", windowsEncodedCommand(windowsDNSScript)}, string(data))
}

func readWindowsDNS(ctx context.Context, index int) (dnsSnapshot, error) {
	text, err := windowsDNSOperation(ctx, windowsDNSRequest{Action: "snapshot", InterfaceIndex: index})
	if err != nil {
		return dnsSnapshot{}, err
	}
	var snapshot dnsSnapshot
	if err := json.Unmarshal([]byte(text), &snapshot); err != nil {
		return snapshot, errors.New("无法读取 Windows DNS 快照")
	}
	return snapshot, nil
}

func (lease *systemDNSLease) apply(ctx context.Context, index int, servers string) error {
	if index < 1 || index > 1<<31-1 {
		return errors.New("请输入有效的网卡接口索引")
	}
	desired, err := parseSystemDNSServers(servers)
	if err != nil {
		return err
	}
	lease.mu.Lock()
	defer lease.mu.Unlock()
	if len(lease.families) != 0 {
		return errors.New("系统 DNS 已由 Stillwind 管理，请先恢复")
	}
	snapshot, err := readWindowsDNS(ctx, index)
	if err != nil {
		return err
	}
	for _, previous := range []dnsFamilyState{snapshot.IPv4, snapshot.IPv6} {
		addresses := desired[previous.Family]
		if len(addresses) == 0 {
			continue
		}
		applied := dnsFamilyState{InterfaceIndex: index, InterfaceID: previous.InterfaceID, Family: previous.Family, Static: true, Servers: addresses}
		// Retain the intended state even after a command error; rollback only
		// touches it if the subsequent snapshot still matches this operation.
		lease.families = append(lease.families, dnsFamilyLease{Previous: previous, Applied: applied})
		if _, err := windowsDNSOperation(ctx, windowsDNSRequest{Action: "set", State: &applied}); err != nil {
			return errors.Join(err, lease.restoreLocked(ctx))
		}
		current, err := readWindowsDNS(ctx, index)
		if err != nil {
			return errors.Join(err, lease.restoreLocked(ctx))
		}
		actual := current.IPv4
		if previous.Family == "IPv6" {
			actual = current.IPv6
		}
		if !sameDNSState(actual, applied) {
			return errors.Join(errors.New("系统 DNS 未保留预期设置"), lease.restoreLocked(ctx))
		}
	}
	return nil
}

func (lease *systemDNSLease) restore(ctx context.Context) error {
	lease.mu.Lock()
	defer lease.mu.Unlock()
	return lease.restoreLocked(ctx)
}

func (lease *systemDNSLease) restoreLocked(ctx context.Context) error {
	if len(lease.families) == 0 {
		return nil
	}
	snapshot, err := readWindowsDNS(ctx, lease.families[0].Applied.InterfaceIndex)
	if err != nil {
		return err
	}
	var pending []dnsFamilyLease
	var failures []error
	for _, family := range lease.families {
		current := snapshot.IPv4
		if family.Applied.Family == "IPv6" {
			current = snapshot.IPv6
		}
		if !sameDNSState(current, family.Applied) {
			continue
		}
		if _, err := windowsDNSOperation(ctx, windowsDNSRequest{Action: "set", State: &family.Previous}); err != nil {
			pending = append(pending, family)
			failures = append(failures, err)
		}
	}
	lease.families = pending
	return errors.Join(failures...)
}

// A short NSGo quit deadline cannot wait for PowerShell startup. This helper
// receives the complete lease over stdin and checks ownership after the UI exits.
func (lease *systemDNSLease) restoreOnExit() error {
	lease.mu.Lock()
	defer lease.mu.Unlock()
	if len(lease.families) == 0 {
		return nil
	}
	data, err := json.Marshal(windowsDNSRequest{Action: "restore", Leases: lease.families})
	if err != nil {
		return err
	}
	command, err := windowsToolCommand(context.Background(), `WindowsPowerShell\v1.0\powershell.exe`, "-NoProfile", "-NonInteractive", "-EncodedCommand", windowsEncodedCommand(windowsDNSScript))
	if err != nil {
		return err
	}
	input, err := command.StdinPipe()
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		input.Close()
		return err
	}
	_, writeErr := input.Write(data)
	if err := errors.Join(writeErr, input.Close()); err != nil {
		command.Process.Kill()
		command.Wait()
		return err
	}
	lease.families = nil
	return command.Process.Release()
}
