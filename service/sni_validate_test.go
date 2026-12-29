package service

import (
	"strings"
	"testing"
)

func TestNormalizeTarget(t *testing.T) {
	ok := map[string]string{
		"127.0.0.1:35004":         "127.0.0.1:35004",
		" 127.0.0.1:35004 ":       "127.0.0.1:35004",
		":35004":                  "127.0.0.1:35004",
		"10.0.0.2:9443":           "10.0.0.2:9443",
		"[::1]:443":               "[::1]:443",
		"[fd00::2]:8443":          "[fd00::2]:8443",
		"127.0.0.1:0443":          "127.0.0.1:443",
		"127.0.0.1:+443":          "127.0.0.1:443",
		"[::ffff:127.0.0.1]:8443": "127.0.0.1:8443",
		"[0:0:0:0:0:0:0:1]:443":   "[::1]:443",
	}
	for in, want := range ok {
		got, err := normalizeTarget(in)
		if err != nil || got != want {
			t.Errorf("normalizeTarget(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := map[string]string{
		"":                    "empty",
		"35004":               "host:port",
		"127.0.0.1":           "host:port",
		"::1:443":             "host:port",
		"npm.example.com:443": "not an IP address",
		"[fe80::1%eth0]:443":  "not an IP address",
		"127.0.0.1:0":         "1-65535",
		"127.0.0.1:70000":     "1-65535",
		"127.0.0.1:https":     "1-65535",
	}
	for in, want := range bad {
		got, err := normalizeTarget(in)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("normalizeTarget(%q) = %q, %v; want an error mentioning %q", in, got, err, want)
		}
	}
}

func TestValidServerName(t *testing.T) {
	// The last one is 253 characters: the longest a name may be.
	for _, name := range []string{
		"www.bing.com",
		"a",
		"a-b.c9",
		"xn--bcher-kva.example",
		strings.TrimSuffix(strings.Repeat("a.", 127), "."),
	} {
		if err := validServerName(name); err != nil {
			t.Errorf("validServerName(%q): %v", name, err)
		}
	}
	bad := map[string]string{
		"":                              "empty",
		"*.bing.com":                    "may only contain",
		"www..bing.com":                 "empty or over-long",
		"www.bing.com.":                 "empty or over-long",
		"-a.bing.com":                   "hyphen",
		"a-.bing.com":                   "hyphen",
		"a_b.bing.com":                  "may only contain",
		"WWW.BING.COM":                  "may only contain",
		strings.Repeat("a", 64):         "over-long",
		"a." + strings.Repeat("b", 253): "253",
	}
	for name, want := range bad {
		if err := validServerName(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("validServerName(%q) = %v; want an error mentioning %q", name, err, want)
		}
	}
}

func TestLoopbackPort(t *testing.T) {
	if port, ok := loopbackPort("127.0.0.1:35004"); !ok || port != 35004 {
		t.Errorf("loopbackPort(127.0.0.1:35004) = %d, %v", port, ok)
	}
	if port, ok := loopbackPort("[::1]:443"); !ok || port != 443 {
		t.Errorf("loopbackPort([::1]:443) = %d, %v", port, ok)
	}
	// The bare ":port" spelling is loopback too, as in normalizeTarget.
	if port, ok := loopbackPort(":8443"); !ok || port != 8443 {
		t.Errorf("loopbackPort(:8443) = %d, %v; want 8443, true", port, ok)
	}
	for _, target := range []string{"10.0.0.2:9443", "[fd00::2]:8443", "garbage", "127.0.0.1:x"} {
		if _, ok := loopbackPort(target); ok {
			t.Errorf("loopbackPort(%q) took a target that is neither loopback nor parsable", target)
		}
	}
}

// The SNI settings are the SNI page's to write: the settings form must
// neither show nor accept them, and they have defaults before any save.
func TestSniSettingsDefaultsAndProtection(t *testing.T) {
	db := settingTestDB(t)
	s := &SettingService{}
	all, err := s.GetAllSetting()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"sniEnabled", "sniListenPort", "sniDefaultTarget", "sniProxyProtocol", "sniSeeded"} {
		if _, shown := (*all)[key]; shown {
			t.Errorf("GetAllSetting hands %s to the settings form", key)
		}
		if !protectedSettings[key] {
			t.Errorf("%s is not protected from the settings form", key)
		}
	}
	// Save skips protected keys silently (setting_protected_test.go), so a
	// post from the settings form is accepted -- and changes nothing.
	if err := s.Save(db, mustJSON(t, map[string]string{"sniListenPort": "8443"})); err != nil {
		t.Fatalf("Save refused a protected key instead of skipping it: %v", err)
	}
	if v, err := s.GetSniListenPort(); err != nil || v != 443 {
		t.Errorf("the settings form changed sniListenPort: GetSniListenPort = %d, %v; want 443", v, err)
	}
	if v, err := s.GetSniEnabled(); err != nil || !v {
		t.Errorf("GetSniEnabled = %v, %v; want true", v, err)
	}
	if v, err := s.GetSniDefaultTarget(); err != nil || v != "" {
		t.Errorf("GetSniDefaultTarget = %q, %v; want empty", v, err)
	}
	if v, err := s.GetSniProxyProtocol(); err != nil || v {
		t.Errorf("GetSniProxyProtocol = %v, %v; want false", v, err)
	}
	if seeded, err := s.getSniSeeded(); err != nil || seeded {
		t.Errorf("getSniSeeded = %v, %v; want false on a fresh database", seeded, err)
	}
}

func TestSetSniSettingsValidation(t *testing.T) {
	settingTestDB(t)
	s := &SettingService{}
	// The panel's and the subscription server's ports are whatever the
	// settings say, not the defaults.
	webPort, err := s.GetPort()
	if err != nil {
		t.Fatal(err)
	}
	subPort, err := s.GetSubPort()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		settings SniSettings
		want     string
	}{
		{"port zero", SniSettings{Enabled: true, ListenPort: 0}, "1-65535"},
		{"port too high", SniSettings{Enabled: true, ListenPort: 65536}, "1-65535"},
		{"the panel's port", SniSettings{Enabled: true, ListenPort: webPort}, "panel's own port"},
		{"the subscription port", SniSettings{Enabled: true, ListenPort: subPort}, "subscription server's port"},
		{"default target is a name", SniSettings{Enabled: true, ListenPort: 8443, DefaultTarget: "npm.example.com:443"}, "not an IP address"},
		{"default target lacks a port", SniSettings{Enabled: true, ListenPort: 8443, DefaultTarget: "127.0.0.1"}, "host:port"},
		{"default target is the listen port", SniSettings{Enabled: true, ListenPort: 8443, DefaultTarget: "127.0.0.1:8443"}, "listen port"},
		{"default target is the listen port, written bare", SniSettings{Enabled: true, ListenPort: 8443, DefaultTarget: ":8443"}, "listen port"},
	}
	for _, c := range cases {
		err := s.SetSniSettings(c.settings.Enabled, c.settings.ListenPort, c.settings.DefaultTarget, c.settings.ProxyProtocol)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: SetSniSettings = %v; want an error mentioning %q", c.name, err, c.want)
		}
	}
	// Refused writes leave the stored values alone.
	if v, err := s.GetSniListenPort(); err != nil || v != 443 {
		t.Errorf("a refused save changed the listen port to %d (%v)", v, err)
	}

	if err := s.SetSniSettings(false, 8443, "[::1]:9443", true); err != nil {
		t.Fatalf("SetSniSettings: %v", err)
	}
	if v, err := s.GetSniEnabled(); err != nil || v {
		t.Errorf("GetSniEnabled = %v, %v; want false", v, err)
	}
	if v, err := s.GetSniListenPort(); err != nil || v != 8443 {
		t.Errorf("GetSniListenPort = %d, %v; want 8443", v, err)
	}
	if v, err := s.GetSniDefaultTarget(); err != nil || v != "[::1]:9443" {
		t.Errorf("GetSniDefaultTarget = %q, %v; want [::1]:9443", v, err)
	}
	if v, err := s.GetSniProxyProtocol(); err != nil || !v {
		t.Errorf("GetSniProxyProtocol = %v, %v; want true", v, err)
	}
	// What is stored is the normalized spelling, so the table stays comparable.
	if err := s.SetSniSettings(true, 8443, " 127.0.0.1:9443 ", false); err != nil {
		t.Fatalf("SetSniSettings: %v", err)
	}
	if v, err := s.GetSniDefaultTarget(); err != nil || v != "127.0.0.1:9443" {
		t.Errorf("GetSniDefaultTarget = %q, %v; want the normalized 127.0.0.1:9443", v, err)
	}
	// An empty default target means "reject unmatched names" and is fine.
	if err := s.SetSniSettings(true, 443, "", false); err != nil {
		t.Errorf("an empty default target was refused: %v", err)
	}
}

// The port guards fail closed. A listen port equal to the panel's or the
// subscription server's passes nginx -t -- EADDRINUSE is the one bind error
// it tolerates -- and the master would die at every start instead of the
// operator getting this message. By now the panel is serving, so those rows
// exist; a read that fails is a real fault and is returned, not skipped.
func TestSetSniSettingsFailsClosedWhenAPortCannotBeRead(t *testing.T) {
	settingTestDB(t)
	s := &SniService{}
	before, err := s.Settings()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, key string }{
		{"panel", "webPort"},
		{"subscription", "subPort"},
	} {
		original, err := s.getString(c.key)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.setString(c.key, "not-a-port"); err != nil {
			t.Fatal(err)
		}
		want := "reading the " + c.name + " port"
		if err := s.SetSniSettings(true, 443, "10.0.0.2:9443", true); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("with %s unreadable: SetSniSettings = %v; want an error mentioning %q", c.key, err, want)
		}
		if after, err := s.Settings(); err != nil || after != before {
			t.Errorf("with %s unreadable: a refused save changed the settings: %+v -> %+v (%v)", c.key, before, after, err)
		}
		if err := s.setString(c.key, original); err != nil {
			t.Fatal(err)
		}
	}
}
