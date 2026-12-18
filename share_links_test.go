package main

import (
	"encoding/base64"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func shareBase64(value string) string { return base64.RawURLEncoding.EncodeToString([]byte(value)) }

func TestShareLinksProtocolsAndTransport(t *testing.T) {
	rows := []struct{ link, kind string }{
		{"ss://" + shareBase64("aes-128-gcm:p@ss/word") + "@example.com:443#中文", "ss"},
		{"ss://" + shareBase64("aes-128-gcm:pw@example.com:443") + "#legacy", "ss"},
		{"ssr://" + shareBase64("example.com:443:auth_sha1_v4:aes-256-cfb:tls1.2_ticket_auth:"+shareBase64("pw")+"/?remarks="+shareBase64("SSR")), "ssr"},
		{"vmess://" + shareBase64(`{"v":"2","ps":"VMess","add":"example.com","port":"443","id":"12345678-1234-1234-1234-123456789abc","aid":0,"net":"ws","type":"none","path":"/socket","host":"cdn.example.com","tls":"tls"}`), "vmess"},
		{"vless://12345678-1234-1234-1234-123456789abc@example.com:443?security=reality&pbk=public-key&sid=abcd&type=ws&path=%2Fsocket&host=cdn.example.com", "vless"},
		{"trojan://pw@example.com:443?type=grpc&serviceName=test&sni=example.com", "trojan"},
		{"hysteria2://pw@example.com?obfs=salamander&obfs-password=obfs&sni=example.com&insecure=0", "hysteria2"},
		{"tuic://12345678-1234-1234-1234-123456789abc:pw@example.com?congestion_control=bbr&udp_relay_mode=native&alpn=h3", "tuic"},
	}
	for _, row := range rows {
		t.Run(row.kind, func(t *testing.T) {
			data, err := convertShareLinks(row.link)
			if err != nil {
				t.Fatal(err)
			}
			var config struct {
				Proxies []map[string]any `yaml:"proxies"`
				Groups  []map[string]any `yaml:"proxy-groups"`
				Rules   []string         `yaml:"rules"`
			}
			if err := yaml.Unmarshal(data, &config); err != nil {
				t.Fatal(err)
			}
			if len(config.Proxies) != 1 || config.Proxies[0]["type"] != row.kind || len(config.Groups) != 1 || len(config.Rules) != 1 {
				t.Fatalf("incomplete conversion: %s", data)
			}
			if row.kind == "vless" && (config.Proxies[0]["reality-opts"] == nil || config.Proxies[0]["ws-opts"] == nil) {
				t.Fatal("lost transport or reality options")
			}
		})
	}
}

func TestShareLinksAllOrNothingAndCredentialRedaction(t *testing.T) {
	valid := "trojan://private-password@example.com:443#same"
	for _, bad := range []string{"unsupported://private-password@example.com:443", "trojan://private-password@example.com:443?unknown=secret", "vless://user@example.com:0", "vmess://bad-data"} {
		if data, err := convertShareLinks(valid + "\n" + bad); err == nil || data != nil || strings.Contains(err.Error(), "private-password") || strings.Contains(err.Error(), "secret") {
			t.Fatalf("partial or unsafe conversion: %q, %v", data, err)
		}
	}
	data, err := convertShareLinks(shareBase64(valid + "\n" + valid))
	if err != nil || !strings.Contains(string(data), "same (2)") {
		t.Fatalf("name collision/base64 handling: %s, %v", data, err)
	}
}
