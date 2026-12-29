package service

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/s-ui/database"
	"github.com/alireza0/s-ui/database/model"
	"github.com/alireza0/s-ui/internal/testnginx"
)

// changes lists the SNI audit rows in the order they were written.
func changes(t *testing.T) []model.Changes {
	t.Helper()
	var rows []model.Changes
	if err := database.GetDB().Where("`key` = ?", "sni").Order("`id`").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestSniSaveRoute(t *testing.T) {
	s, _ := sniService(t)
	addInboundOnPort(t, "vl", 35004)

	// new ignores the id and timestamps the client sent.
	result, err := s.SaveRoute("admin", "new", mustJSON(t, model.SniRoute{Id: 42, Enable: true, ServerName: "Www.Bing.com", Target: ":35004", Remark: "r", CreatedAt: time.Unix(1, 0)}))
	if err != nil || !result.Applied || len(result.Warnings) != 0 {
		t.Fatalf("SaveRoute new = %+v, %v", result, err)
	}
	routes, _ := s.Routes()
	if len(routes) != 1 || routes[0].Id == 42 || routes[0].ServerName != "www.bing.com" || routes[0].Target != "127.0.0.1:35004" || routes[0].Remark != "r" {
		t.Fatalf("stored %v", routes)
	}
	if routes[0].CreatedAt.Unix() < time.Now().Add(-time.Minute).Unix() {
		t.Errorf("the client's CreatedAt was kept: %v", routes[0].CreatedAt)
	}
	saved := routes[0]

	if !waitUntil(func() bool { return nginxSaid(s, "started") }) {
		t.Fatal("the fake nginx never reported its traps installed")
	}

	// A route saved disabled stays disabled and is not rendered; a target
	// without an inbound is a warning, not a refusal.
	result, err = s.SaveRoute("admin", "new", mustJSON(t, model.SniRoute{Enable: false, ServerName: "off.bing.com", Target: "127.0.0.1:35006"}))
	if err != nil || !result.Applied || len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "没有对应启用的入站") {
		t.Fatalf("SaveRoute new, disabled = %+v, %v", result, err)
	}
	if conf := readConf(t, s.manager.ConfPath()); !strings.Contains(conf, "www.bing.com") || strings.Contains(conf, "off.bing.com") {
		t.Errorf("the config on disk is not the table:\n%s", conf)
	}

	// edit keeps CreatedAt and the row's identity.
	result, err = s.SaveRoute("admin", "edit", mustJSON(t, model.SniRoute{Id: saved.Id, Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35005", Remark: "edited"}))
	if err != nil || !result.Applied {
		t.Fatalf("SaveRoute edit = %+v, %v", result, err)
	}
	var after model.SniRoute
	if err := database.GetDB().First(&after, saved.Id).Error; err != nil {
		t.Fatal(err)
	}
	if after.Target != "127.0.0.1:35005" || after.Remark != "edited" || !after.CreatedAt.Equal(saved.CreatedAt) {
		t.Errorf("edit = %+v; want CreatedAt %v kept", after, saved.CreatedAt)
	}

	// Hard refusals write nothing -- not the table, not the log.
	listenPort, err := s.GetSniListenPort()
	if err != nil {
		t.Fatal(err)
	}
	before := changes(t)
	for name, c := range map[string]struct {
		action string
		data   any
		want   string
	}{
		"edit into the listen port": {"edit", model.SniRoute{Id: saved.Id, Enable: true, ServerName: "www.bing.com", Target: fmt.Sprintf("127.0.0.1:%d", listenPort)}, "listen port"},
		"duplicate name":            {"new", model.SniRoute{Enable: true, ServerName: "WWW.BING.COM", Target: "127.0.0.1:35005"}, "already has a route"},
		"missing id":                {"edit", model.SniRoute{Enable: true, ServerName: "a.bing.com", Target: "127.0.0.1:35005"}, "no id"},
		"missing row":               {"edit", model.SniRoute{Id: 999, Enable: true, ServerName: "a.bing.com", Target: "127.0.0.1:35005"}, "not found"},
		"wildcard":                  {"new", model.SniRoute{Enable: true, ServerName: "*.bing.com", Target: "127.0.0.1:35005"}, "may only contain"},
		"delete missing row":        {"del", map[string]any{"id": 999}, "not found"},
		"unknown action":            {"apply", map[string]any{}, "unknown action"},
	} {
		result, err := s.SaveRoute("admin", c.action, mustJSON(t, c.data))
		if err == nil || !strings.Contains(err.Error(), c.want) || result.Applied {
			t.Errorf("%s: SaveRoute = %+v, %v; want an error mentioning %q", name, result, err, c.want)
		}
	}
	if got := changes(t); len(got) != len(before) {
		t.Errorf("a refused save wrote an audit row: %d before, %d after", len(before), len(got))
	}
	var count int64
	if err := database.GetDB().Model(&model.SniRoute{}).Count(&count).Error; err != nil || count != 2 {
		t.Errorf("a refused save changed the table: %d rows (%v)", count, err)
	}

	// del removes the row and reloads.
	result, err = s.SaveRoute("admin", "del", mustJSON(t, map[string]uint{"id": saved.Id}))
	if err != nil || !result.Applied {
		t.Fatalf("SaveRoute del = %+v, %v", result, err)
	}
	if conf := readConf(t, s.manager.ConfPath()); strings.Contains(conf, "www.bing.com") {
		t.Errorf("the deleted route is still in the config:\n%s", conf)
	}

	rows := changes(t)
	var actions []string
	for _, r := range rows {
		actions = append(actions, r.Action)
		if r.Actor != "admin" || r.Key != "sni" {
			t.Errorf("audit row %+v has the wrong actor or key", r)
		}
	}
	sort.Strings(actions)
	if got := strings.Join(actions, ","); got != "del,edit,new,new" {
		t.Errorf("audit actions = %s", got)
	}
}

func TestSniSaveSettingsWarnsAboutInboundOnThePort(t *testing.T) {
	s, _ := sniService(t)
	addInboundOnPort(t, "vl", 8443)

	result, err := s.SaveSettings("admin", SniSettings{Enabled: true, ListenPort: 8443, ProxyProtocol: true})
	if err != nil || !result.Applied || len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "8443") || !strings.Contains(result.Warnings[0], "vl") {
		t.Fatalf("SaveSettings = %+v, %v", result, err)
	}
	if st, _ := s.Status(); st.ListenPort != 8443 || !st.Enabled {
		t.Errorf("Status = %+v", st)
	}
	if conf := readConf(t, s.manager.ConfPath()); !strings.Contains(conf, "listen 8443;") || !strings.Contains(conf, "proxy_protocol on;") {
		t.Errorf("the config on disk lacks the settings:\n%s", conf)
	}
	if rows := changes(t); len(rows) != 1 || rows[0].Action != "settings" || rows[0].Actor != "admin" {
		t.Errorf("audit rows = %+v", rows)
	}

	// A refused port changes nothing and logs nothing.
	if _, err := s.SaveSettings("admin", SniSettings{Enabled: true, ListenPort: 2095}); err == nil || !strings.Contains(err.Error(), "panel's own port") {
		t.Errorf("the panel's port was accepted: %v", err)
	}
	if st, _ := s.Status(); st.ListenPort != 8443 {
		t.Errorf("a refused save changed the port: %+v", st)
	}
	if got := changes(t); len(got) != 1 {
		t.Errorf("a refused save wrote an audit row: %+v", got)
	}
}

// nginx refusing the config is not a failed save: the row (or the setting)
// stays, the error is nil, and nginx's message travels in NginxError for the
// page to show.
func TestSniSaveKeepsTheWriteWhenNginxRejectsTheConfig(t *testing.T) {
	s, dir := sniService(t)
	testnginx.Reject(t, dir)

	result, err := s.SaveRoute("admin", "new", mustJSON(t, model.SniRoute{Enable: true, ServerName: "test.bing.com", Target: "127.0.0.1:35009"}))
	if err != nil || result.Applied || !strings.Contains(result.NginxError, "nginx -t") {
		t.Errorf("SaveRoute with nginx refusing = %+v, %v", result, err)
	}
	result, err = s.SaveSettings("admin", SniSettings{Enabled: true, ListenPort: 8443})
	if err != nil || result.Applied || !strings.Contains(result.NginxError, "nginx -t") {
		t.Errorf("SaveSettings with nginx refusing = %+v, %v", result, err)
	}
	routes, err := s.Routes()
	if err != nil || len(routes) != 1 || routes[0].ServerName != "test.bing.com" {
		t.Fatalf("the row was not kept: %v, %v", routes, err)
	}
	if port, err := s.GetSniListenPort(); err != nil || port != 8443 {
		t.Errorf("the setting was not kept: listen port = %d, %v", port, err)
	}
	if rows := changes(t); len(rows) != 2 {
		t.Errorf("audit rows = %+v", rows)
	}
	if s.manager.Running() {
		t.Error("nginx was started although -t failed")
	}

	// Once nginx accepts again, the same row applies.
	testnginx.Accept(t, dir)
	saved := routes[0]
	saved.Target = "127.0.0.1:35010"
	result, err = s.SaveRoute("admin", "edit", mustJSON(t, saved))
	if err != nil || !result.Applied || result.NginxError != "" {
		t.Errorf("SaveRoute after nginx accepts again = %+v, %v", result, err)
	}
}

func TestSniRecordChange(t *testing.T) {
	s, _ := sniService(t)
	if err := s.RecordChange("admin", "reload", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordChange("admin", "restart", ApplyResult{Applied: true, Warnings: []string{}}); err != nil {
		t.Fatal(err)
	}
	rows := changes(t)
	if len(rows) != 2 {
		t.Fatalf("audit rows = %+v", rows)
	}
	if string(rows[0].Obj) != "{}" || !strings.Contains(string(rows[1].Obj), `"applied":true`) {
		t.Errorf("audit objects = %s, %s", rows[0].Obj, rows[1].Obj)
	}
}

// The audit row is part of the write: when it cannot be inserted the row is
// not kept either.
func TestSniSaveRollsBackWhenTheAuditRowCannotBeWritten(t *testing.T) {
	s, _ := sniService(t)
	if err := database.GetDB().Migrator().DropTable(&model.Changes{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveRoute("admin", "new", mustJSON(t, model.SniRoute{Enable: true, ServerName: "test.bing.com", Target: "127.0.0.1:35009"})); err == nil {
		t.Fatal("SaveRoute succeeded although the audit row could not be written")
	}
	var count int64
	if err := database.GetDB().Model(&model.SniRoute{}).Count(&count).Error; err != nil || count != 0 {
		t.Errorf("the route was kept without its audit row: %d rows (%v)", count, err)
	}
}

// SaveSettings is not SaveRoute: the settings are stored before the audit
// row is written, and nginx must be brought in line with them whatever
// happened to the row. Returning there would answer "not saved" while the
// settings are stored and nginx still runs the old port, under a page that
// re-reads and shows the new one.
func TestSniSaveSettingsAppliesAlthoughTheAuditRowCannotBeWritten(t *testing.T) {
	s, _ := sniService(t)
	if err := database.GetDB().Migrator().DropTable(&model.Changes{}); err != nil {
		t.Fatal(err)
	}

	result, err := s.SaveSettings("admin", SniSettings{Enabled: true, ListenPort: 8443})
	if err != nil || !result.Applied {
		t.Fatalf("SaveSettings without the audit table = %+v, %v; want applied", result, err)
	}
	if conf := readConf(t, s.manager.ConfPath()); !strings.Contains(conf, "listen 8443;") {
		t.Errorf("the new port is not in effect:\n%s", conf)
	}
	if st, _ := s.Status(); st.ListenPort != 8443 || !st.Running {
		t.Errorf("Status = %+v; want the new port and nginx running", st)
	}
}

// After Shutdown, Apply refuses with "panel is stopping" and no nginx
// complaint; the committed save must still say why nothing was applied.
func TestSniSaveAfterShutdownKeepsTheRowAndReportsWhy(t *testing.T) {
	s, _ := sniService(t)
	s.Shutdown()
	result, err := s.SaveRoute("admin", "new", mustJSON(t, model.SniRoute{Enable: true, ServerName: "test.bing.com", Target: "127.0.0.1:35009"}))
	if err != nil || result.Applied || result.NginxError != "panel is stopping" {
		t.Errorf("SaveRoute after Shutdown = %+v, %v", result, err)
	}
	if routes, err := s.Routes(); err != nil || len(routes) != 1 {
		t.Errorf("the row was not kept: %v, %v", routes, err)
	}
}

// Moving the listen port onto a loopback target of an enabled route would
// make nginx dial itself; the route is named so the operator knows what to
// move first. A disabled route is not rendered and does not count.
func TestSniSaveSettingsRefusesAPortARoutePointsAt(t *testing.T) {
	s, _ := sniService(t)
	before, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	addRoute(t, model.SniRoute{Enable: true, ServerName: "a.bing.com", Target: "127.0.0.1:8443"})
	addRoute(t, model.SniRoute{Enable: false, ServerName: "off.bing.com", Target: "127.0.0.1:9443"})

	_, err = s.SaveSettings("admin", SniSettings{Enabled: true, ListenPort: 8443})
	if err == nil || !strings.Contains(err.Error(), "a.bing.com") || !strings.Contains(err.Error(), "8443") {
		t.Errorf("the port a route points at was accepted: %v", err)
	}
	if st, _ := s.Status(); st.ListenPort != before.ListenPort {
		t.Errorf("a refused save changed the port: %+v", st)
	}
	if rows := changes(t); len(rows) != 0 {
		t.Errorf("a refused save wrote an audit row: %+v", rows)
	}
	if result, err := s.SaveSettings("admin", SniSettings{Enabled: true, ListenPort: 9443}); err != nil || !result.Applied {
		t.Errorf("a port only a disabled route points at was refused: %+v, %v", result, err)
	}
}
