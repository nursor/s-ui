package nginx

import (
	"os"
	"strings"
	"testing"
)

func goldenRoutes() []Route {
	return []Route{
		{ServerName: "www.bing.com", Target: "127.0.0.1:35004"},
		{ServerName: "chat.bing.com", Target: "127.0.0.1:35005"},
	}
}

// The file is nginx's input and the operator's reading material, so its
// exact shape is the contract: the golden is what ships in /app/nginx.conf.
func TestRenderGolden(t *testing.T) {
	got, err := Render(ConfData{ListenPort: 443, DefaultTarget: "127.0.0.1:0", Routes: goldenRoutes()})
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/sni.conf.golden")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimRight(got, "\n") != strings.TrimRight(string(want), "\n") {
		t.Errorf("rendered config differs from testdata/sni.conf.golden:\n--- got ---\n%s--- want ---\n%s", got, want)
	}
}

// Everything the settings form can change shows up in the file.
func TestRenderVariants(t *testing.T) {
	got, err := Render(ConfData{
		ListenPort:    8443,
		DefaultTarget: "127.0.0.1:9443",
		ProxyProtocol: true,
		Routes:        goldenRoutes(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"listen 8443;",
		"default          127.0.0.1:9443;",
		"proxy_protocol on;",
		"www.bing.com    127.0.0.1:35004;",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered config lacks %q:\n%s", want, got)
		}
	}

	empty, err := Render(ConfData{ListenPort: 443, DefaultTarget: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(empty, "bing.com") {
		t.Errorf("an empty route table still rendered routes:\n%s", empty)
	}

	if !strings.Contains(empty, "        default          127.0.0.1:0;\n    }\n") {
		t.Errorf("an empty route table did not collapse the map block:\n%s", empty)
	}
}
