package service

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/alireza0/s-ui/database"
	"github.com/alireza0/s-ui/database/model"
	"github.com/alireza0/s-ui/internal/testnginx"
	"github.com/alireza0/s-ui/nginx"
)

// sniService gives a service on a fake nginx and a fresh database, and
// stops nginx when the test ends. Its listen port is one the host has free:
// the fake never binds, but Start is preceded by the panel's probe, and the
// default 443 is taken on many a development host.
func sniService(t *testing.T) (*SniService, string) {
	t.Helper()
	dir := testnginx.Install(t, testnginx.Foreground)
	settingTestDB(t)
	s := NewSniServiceWithManager(nginx.NewManager())
	if err := s.SetSniSettings(true, testnginx.FreeListenPort(t), "", false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Shutdown)
	return s, dir
}

func addRoute(t *testing.T, route model.SniRoute) model.SniRoute {
	t.Helper()
	route.Id = 0
	if err := database.GetDB().Create(&route).Error; err != nil {
		t.Fatal(err)
	}
	return route
}

// addInboundOnPort stores an enabled inbound listening on port.
func addInboundOnPort(t *testing.T, tag string, port int) {
	t.Helper()
	inbound := model.Inbound{
		Type: "vless", Tag: tag, Enable: true,
		Options: json.RawMessage(fmt.Sprintf(`{"listen_port":%d}`, port)),
		Addrs:   json.RawMessage(`[]`), OutJson: json.RawMessage(`{}`),
	}
	if err := database.GetDB().Create(&inbound).Error; err != nil {
		t.Fatal(err)
	}
}

func TestSniRenderSkipsDisabledAndInvalidRows(t *testing.T) {
	s, _ := sniService(t)
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})
	addRoute(t, model.SniRoute{Enable: true, ServerName: "chat.bing.com", Target: "127.0.0.1:35005"})
	off := addRoute(t, model.SniRoute{Enable: true, ServerName: "off.bing.com", Target: "127.0.0.1:35006"})
	if err := database.GetDB().Model(&model.SniRoute{}).Where("`id` = ?", off.Id).Update("enable", false).Error; err != nil {
		t.Fatal(err)
	}
	bad := addRoute(t, model.SniRoute{Enable: true, ServerName: "bad name", Target: "127.0.0.1:35007"})

	conf, warnings, err := s.Render()
	if err != nil {
		t.Fatal(err)
	}
	listenPort, err := s.GetSniListenPort()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		fmt.Sprintf("listen %d;", listenPort),
		"default          127.0.0.1:0;",
		"chat.bing.com    127.0.0.1:35005;",
		"www.bing.com    127.0.0.1:35004;",
		"proxy_protocol off;",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("config lacks %q:\n%s", want, conf)
		}
	}
	for _, unwanted := range []string{"off.bing.com", "bad name"} {
		if strings.Contains(conf, unwanted) {
			t.Errorf("config renders %q:\n%s", unwanted, conf)
		}
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], fmt.Sprintf("#%d", bad.Id)) {
		t.Errorf("warnings = %v, want one about route #%d", warnings, bad.Id)
	}

	routes, err := s.Routes()
	if err != nil || len(routes) != 4 {
		t.Fatalf("Routes = %d rows, %v; want all 4", len(routes), err)
	}
	if routes[0].ServerName != "bad name" {
		t.Errorf("Routes is not ordered by name: %v", routes)
	}
}

func TestSniRenderFollowsSettings(t *testing.T) {
	s, _ := sniService(t)
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})
	if err := s.SetSniSettings(true, 8443, "10.0.0.2:9443", true); err != nil {
		t.Fatal(err)
	}
	conf, _, err := s.Render()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"listen 8443;", "default          10.0.0.2:9443;", "proxy_protocol on;"} {
		if !strings.Contains(conf, want) {
			t.Errorf("config lacks %q:\n%s", want, conf)
		}
	}
	settings, err := s.Settings()
	want := SniSettings{Enabled: true, ListenPort: 8443, DefaultTarget: "10.0.0.2:9443", ProxyProtocol: true}
	if err != nil || settings != want {
		t.Errorf("Settings = %+v, %v; want %+v", settings, err, want)
	}
}

// Bootstrap on a fresh install renders exactly this: no routes, the sentinel
// default, and nothing to warn about.
func TestSniRenderEmptyTable(t *testing.T) {
	s, _ := sniService(t)
	conf, warnings, err := s.Render()
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %v, want none", warnings)
	}
	if !strings.Contains(conf, "default          127.0.0.1:0;") {
		t.Errorf("config lacks the sentinel default:\n%s", conf)
	}
	if strings.Contains(conf, "bing.com") {
		t.Errorf("config renders a route on an empty table:\n%s", conf)
	}
}

func TestSniValidateRoute(t *testing.T) {
	_, _ = sniService(t)
	db := database.GetDB()
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})
	existing := addRoute(t, model.SniRoute{Enable: true, ServerName: "www.microsoft.com", Target: "127.0.0.1:35001"})
	addInboundOnPort(t, "vl", 35004)

	cases := []struct {
		name    string
		route   model.SniRoute
		wantErr string
		warned  bool
	}{
		{"normalizes name and target", model.SniRoute{ServerName: " Chat.Bing.com ", Target: ":35005"}, "", true},
		{"a port with an enabled inbound is not warned about", model.SniRoute{ServerName: "in.bing.com", Target: "127.0.0.1:35004"}, "", false},
		{"editing a row is not a duplicate of itself", model.SniRoute{Id: existing.Id, ServerName: "www.microsoft.com", Target: "127.0.0.1:35001"}, "", true},
		{"editing a row into another row's name", model.SniRoute{Id: existing.Id, ServerName: "www.bing.com", Target: "127.0.0.1:35001"}, "already has a route", false},
		{"wildcard", model.SniRoute{ServerName: "*.bing.com", Target: "127.0.0.1:35004"}, "may only contain", false},
		{"empty name", model.SniRoute{ServerName: " ", Target: "127.0.0.1:35004"}, "empty", false},
		{"hostname target", model.SniRoute{ServerName: "a.bing.com", Target: "npm.example.com:443"}, "not an IP address", false},
		{"target without port", model.SniRoute{ServerName: "a.bing.com", Target: "127.0.0.1"}, "host:port", false},
		{"port out of range", model.SniRoute{ServerName: "a.bing.com", Target: "127.0.0.1:70000"}, "1-65535", false},
		{"duplicate name", model.SniRoute{ServerName: "www.bing.com", Target: "127.0.0.1:35005"}, "already has a route", false},
		{"loops back to the listen port", model.SniRoute{ServerName: "a.bing.com", Target: "[::1]:443"}, "listen port", false},
		{"remote target is never checked against inbounds", model.SniRoute{ServerName: "a.bing.com", Target: "10.0.0.2:9443"}, "", false},
	}
	for _, c := range cases {
		route := c.route
		warnings, err := validateRoute(db, &route, 443)
		if c.wantErr == "" && err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("%s: %v, want an error mentioning %q", c.name, err, c.wantErr)
			continue
		}
		if warned := len(warnings) > 0; warned != c.warned {
			t.Errorf("%s: warnings = %v, warned = %v", c.name, warnings, c.warned)
		}
	}

	normalized := model.SniRoute{ServerName: " Chat.Bing.com ", Target: ":35005"}
	if _, err := validateRoute(db, &normalized, 443); err != nil {
		t.Fatal(err)
	}
	if normalized.ServerName != "chat.bing.com" || normalized.Target != "127.0.0.1:35005" {
		t.Errorf("validateRoute did not normalize in place: %+v", normalized)
	}

	// A rejected route is left exactly as the caller passed it.
	untouched := model.SniRoute{ServerName: "Www.Bing.com", Target: "npm.example.com:443"}
	if _, err := validateRoute(db, &untouched, 443); err == nil {
		t.Fatal("validateRoute accepted a hostname target")
	}
	if untouched.ServerName != "Www.Bing.com" || untouched.Target != "npm.example.com:443" {
		t.Errorf("validateRoute changed the route although it failed: %+v", untouched)
	}
}

func TestInboundTagsOnPort(t *testing.T) {
	_, _ = sniService(t)
	db := database.GetDB()
	addInboundOnPort(t, "on-35004", 35004)
	addInboundOnPort(t, "on-35005", 35005)
	// The enable column defaults to true on Create; write the switch after.
	addInboundOnPort(t, "off-35004", 35004)
	if err := db.Model(&model.Inbound{}).Where("`tag` = ?", "off-35004").Update("enable", false).Error; err != nil {
		t.Fatal(err)
	}
	broken := model.Inbound{Type: "mixed", Tag: "unparsable", Enable: true, Options: json.RawMessage(`{`), Addrs: json.RawMessage(`[]`), OutJson: json.RawMessage(`{}`)}
	if err := db.Create(&broken).Error; err != nil {
		t.Fatal(err)
	}
	// A string port does not unmarshal into an int: skipped, not an error.
	strPort := model.Inbound{Type: "vless", Tag: "str-35004", Enable: true, Options: json.RawMessage(`{"listen_port":"35004"}`), Addrs: json.RawMessage(`[]`), OutJson: json.RawMessage(`{}`)}
	if err := db.Create(&strPort).Error; err != nil {
		t.Fatal(err)
	}

	tags, err := inboundTagsOnPort(db, 35004)
	if err != nil || len(tags) != 1 || tags[0] != "on-35004" {
		t.Errorf("inboundTagsOnPort(35004) = %v, %v; want [on-35004]", tags, err)
	}
	if !hasEnabledInboundOnPort(db, 35005) {
		t.Error("hasEnabledInboundOnPort(35005) = false")
	}
	if hasEnabledInboundOnPort(db, 443) {
		t.Error("hasEnabledInboundOnPort(443) = true; nothing listens there")
	}
}
