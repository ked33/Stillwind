package main

import (
	"strings"
	"testing"
)

func TestTerminalProxyCommandsRejectShellInput(t *testing.T) {
	for _, address := range []string{"127.0.0.1:7890'; Remove-Item x", "example.com:7890", "127.0.0.1:0", "http://127.0.0.1:7890"} {
		if _, err := terminalProxyCommands(address, ""); err == nil {
			t.Errorf("accepted unsafe endpoint %s", address)
		}
	}
	commands, err := terminalProxyCommands("127.0.0.1:7890", "[::1]:7891")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(commands, "$env:http_proxy = 'http://127.0.0.1:7890'") || !strings.Contains(commands, "set \"all_proxy=socks5h://[::1]:7891\"") {
		t.Fatal(commands)
	}
}

func TestDNSOwnershipDoesNotRestoreUserChanges(t *testing.T) {
	owned := dnsFamilyState{InterfaceIndex: 7, Family: "IPv6", Static: true, Servers: []string{"2001:db8::1"}}
	canonical := dnsFamilyState{InterfaceIndex: 7, Family: "IPv6", Static: true, Servers: []string{"2001:0db8:0:0:0:0:0:1"}}
	if !sameDNSState(owned, canonical) {
		t.Fatal("equivalent addresses should retain ownership")
	}
	changed := canonical
	changed.Servers = []string{"2001:db8::2"}
	if sameDNSState(owned, changed) {
		t.Fatal("user DNS change must lose ownership")
	}
	changed = canonical
	changed.Static = false
	if sameDNSState(owned, changed) {
		t.Fatal("user DHCP change must lose ownership")
	}
	changed = canonical
	changed.InterfaceID = "another-adapter"
	if sameDNSState(owned, changed) {
		t.Fatal("reused interface index must lose ownership")
	}
	servers, err := parseSystemDNSServers("127.0.0.1, ::1 127.0.0.1")
	if err != nil || len(servers["IPv4"]) != 1 || len(servers["IPv6"]) != 1 {
		t.Fatalf("servers=%#v err=%v", servers, err)
	}
}

func TestUWPPackageSIDValidation(t *testing.T) {
	if !validPackageSID("S-1-15-2-1-2-3-4-5-6-7") {
		t.Fatal("valid package SID rejected")
	}
	for _, sid := range []string{"S-1-15-2", "S-1-15-2-1-2-3-4-5-6-7 & echo x", "S-1-15-2-1-2-3-4-5-6-4294967296"} {
		if validPackageSID(sid) {
			t.Errorf("invalid package SID accepted: %s", sid)
		}
	}
}
