package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type nativeCaptureTransport struct{ request *http.Request }

func (transport *nativeCaptureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.request = request
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok")), Header: make(http.Header)}, nil
}

func TestNativeSettingsValidation(t *testing.T) {
	for _, text := range []string{
		`null`, `{} {}`, `{"Unknown":true}`, `{"Appearance":"none"}`, `{"FontScale":4}`,
		`{"PrimaryColor":"#GGGGGG"}`, `{"Language":"../en"}`, `{"UserAgent":"bad\r\nInjected: x"}`,
		`{"RequestProxyURL":"http://127.0.0.1:7890","RequestDirect":true}`,
		`{"RequestProxyURL":"file:///tmp"}`, `{"DownloadMirror":"http://mirror.example/"}`,
		`{"DownloadMirror":"https://user:pass@mirror.example/"}`, `{"DownloadMirror":"https://mirror.example/?token=x"}`,
	} {
		if _, err := parseNativeSettings(text); err == nil {
			t.Errorf("accepted invalid settings: %s", text)
		}
	}
	settings, err := parseNativeSettings(`{"Appearance":"dark","PrimaryColor":"#2288ff","Language":"EN","RequestProxyURL":"socks5h://127.0.0.1:7890","DownloadMirror":"https://mirror.example"}`)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Language != "en" || settings.DownloadMirror != "https://mirror.example/" {
		t.Fatalf("unexpected settings: %#v", settings)
	}
}

func TestNativeHTTPSettingsPreserveRequestAndPrivateTargets(t *testing.T) {
	settings := nativeSettings{UserAgent: "Test/1", DownloadMirror: "https://mirror.example/"}
	capture := &nativeCaptureTransport{}
	transport := &nativeHTTPTransport{config: func() nativeSettings { return settings }, base: capture}
	request, _ := http.NewRequest(http.MethodGet, "https://github.com/owner/repo/releases/download/v1/file.zip", nil)
	if _, err := transport.RoundTrip(request); err != nil {
		t.Fatal(err)
	}
	if capture.request.URL.Host != "mirror.example" || capture.request.Header.Get("User-Agent") != "Test/1" {
		t.Fatal("global request defaults were not applied")
	}
	if request.URL.Host != "github.com" || request.Header.Get("User-Agent") != "" {
		t.Fatal("modified caller's request")
	}
	request.Header.Set("Authorization", "Bearer test")
	request.Header.Set("User-Agent", "Explicit/2")
	if _, err := transport.RoundTrip(request); err != nil {
		t.Fatal(err)
	}
	if capture.request.URL.Host != "github.com" || capture.request.Header.Get("User-Agent") != "Explicit/2" {
		t.Fatal("changed private target or explicit user agent")
	}
	for _, source := range []string{"https://subscriptions.example/config?token=test", "https://github.com/owner/repo/releases/download/v1/file.zip?token=test", "https://api.github.com/repos/owner/repo/releases/latest"} {
		if nativeMirrorURL(settings.DownloadMirror, source) != source {
			t.Fatal("mirrored a subscription, private URL or metadata request")
		}
	}
}
