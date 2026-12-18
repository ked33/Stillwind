package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestControllerDiagnostics(t *testing.T) {
	const target = "https://example.com/check?a=1&b=2"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-secret" {
			t.Error("missing controller credentials")
		}
		switch {
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/proxies/Node%2FA/delay":
			if r.URL.Query().Get("url") != target || r.URL.Query().Get("timeout") != "3000" {
				t.Errorf("unexpected query %q", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"delay":41}`)
		case r.Method == http.MethodGet && r.URL.Path == "/connections":
			fmt.Fprint(w, `{"uploadTotal":2048,"downloadTotal":1024,"connections":[{"id":"id-1","metadata":{"destinationIP":"192.0.2.1"},"rule":"Match"}]}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/connections/id-1":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	api := controller{address: server.URL, secret: "test-secret"}
	ctx := context.Background()
	if got, err := api.proxyDelay(ctx, "Node/A", target); err != nil || got != "Node/A · 41 ms" {
		t.Fatalf("delay = %q, %v", got, err)
	}
	if got, err := api.connectionSummary(ctx, "", ""); err != nil || !strings.Contains(got, "活动连接 1") || !strings.Contains(got, "id-1 · 192.0.2.1 · Match") {
		t.Fatalf("summary = %q, %v", got, err)
	}
	if got, err := api.connectionSummary(ctx, "match", "download"); err != nil || !strings.Contains(got, "id-1") {
		t.Fatalf("filtered summary = %q, %v", got, err)
	}
	if got, err := api.connectionSummary(ctx, "missing", ""); err != nil || strings.Contains(got, "id-1") {
		t.Fatalf("unmatched summary = %q, %v", got, err)
	}
	if got, err := api.connectionDetails(ctx, "id-1"); err != nil || !strings.Contains(got, "192.0.2.1") {
		t.Fatalf("connection details = %q, %v", got, err)
	}
	if err := api.closeConnection(ctx, "id-1"); err != nil {
		t.Fatal(err)
	}
	if err := api.closeConnection(ctx, "../configs"); err == nil {
		t.Fatal("accepted an invalid connection ID")
	}
}

func TestControllerConnectionTrafficOrder(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"connections":[{"id":"upload-heavy","upload":200,"download":20},{"id":"download-heavy","upload":10,"download":300}]}`)
	}))
	defer server.Close()
	api := controller{address: server.URL}
	for _, test := range []struct{ order, first string }{
		{"upload", "upload-heavy"},
		{"download", "download-heavy"},
	} {
		t.Run(test.order, func(t *testing.T) {
			got, err := api.connectionSummary(context.Background(), "", test.order)
			if err != nil || !strings.Contains(got, "\n"+test.first+" ") || strings.Index(got, "\n"+test.first+" ") != strings.IndexByte(got, '\n') {
				t.Fatalf("summary = %q, %v", got, err)
			}
		})
	}
}

func TestControllerDisconnectsOnlyMatchingGroup(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/connections":
			fmt.Fprint(w, `{"connections":[{"id":"affected","chains":["Node","Group/A"]},{"id":"unrelated","chains":["Other"]}]}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/connections/affected":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && r.URL.Path == "/connections":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && r.URL.EscapedPath() == "/proxies/Group%2FA":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	api := controller{address: server.URL}
	ctx := context.Background()
	if err := api.closeGroupConnections(ctx, "Group/A"); err != nil {
		t.Fatal(err)
	}
	if err := api.resetProxySelection(ctx, "Group/A"); err != nil {
		t.Fatal(err)
	}
	if err := api.closeAllConnections(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestGroupDelaysRanksAvailableAndHidesFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/proxies/Group":
			fmt.Fprint(w, `{"all":["Slow","Offline","Fast"]}`)
		case "/proxies/Slow/delay", "/proxies/Fast/delay", "/proxies/Offline/delay":
			if r.URL.Query().Get("timeout") != "1500" {
				t.Errorf("unexpected timeout %q", r.URL.RawQuery)
			}
			switch r.URL.Path {
			case "/proxies/Slow/delay":
				fmt.Fprint(w, `{"delay":200}`)
			case "/proxies/Fast/delay":
				fmt.Fprint(w, `{"delay":20}`)
			default:
				w.WriteHeader(http.StatusGatewayTimeout)
			}
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	api := controller{address: server.URL}
	got, err := api.groupDelays(context.Background(), "Group", "", 1500, 2, true)
	want := "3/3 已测 · 2 可用\nFast · 20 ms\nSlow · 200 ms"
	if err != nil || got != want {
		t.Fatalf("group delays = %q, %v; want %q", got, err, want)
	}
}

func TestMonitorTransitions(t *testing.T) {
	var m connectionMonitor
	at := time.Unix(100, 0)
	one := controllerConnection{ID: "one", Rule: "DIRECT"}
	m.sample(controllerConnections{Connections: []controllerConnection{one}}, at)
	m.sample(controllerConnections{UploadTotal: 4096}, at.Add(2*time.Second))
	if !strings.Contains(m.rates(), "2.0 KiB/s") || len(m.closed) != 1 {
		t.Fatal(m.rates(), m.closed)
	}
	text, err := m.history().render("direct", "", "rule,id", true)
	if err != nil || !strings.Contains(text, "DIRECT · one") {
		t.Fatal(text, err)
	}
	m.sample(controllerConnections{}, at.Add(3*time.Second))
	if len(m.closed) > 0 || len(m.up) > 0 {
		t.Fatal("stale history after counter reset")
	}
	if got := filterCoreLogs("level=info ok\nlevel=warning SLOW\n[warn] other", "slow", "warn"); got != "level=warning SLOW" {
		t.Fatal(got)
	}
}
