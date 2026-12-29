package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/s-ui/database"
	"github.com/alireza0/s-ui/database/model"
	"github.com/alireza0/s-ui/internal/testnginx"
	"github.com/alireza0/s-ui/nginx"
	"github.com/alireza0/s-ui/service"

	"github.com/gin-gonic/gin"
)

// waitUntil polls cond for two seconds and returns whether it held.
func waitUntil(cond func() bool) bool {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

// nginxSaid reports whether line is among the last lines nginx printed.
func nginxSaid(a *ApiService, line string) bool {
	st, err := a.SniService.Status()
	if err != nil {
		return false
	}
	for _, l := range st.LastOutput {
		if l == line {
			return true
		}
	}
	return false
}

// sniApi gives an ApiService whose SNI service runs a fake nginx, on a
// fresh database, plus the fake's directory (testnginx.Reject/Accept). The
// other services are zero values: the SNI handlers never reach them. The
// listen port is one the host has free: Start is preceded by the panel's
// probe, and the default 443 is taken on many a development host.
func sniApi(t *testing.T) (*ApiService, string) {
	t.Helper()
	dir := testnginx.Install(t, testnginx.Foreground)
	if err := database.InitDB(filepath.Join(t.TempDir(), "test.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if db := database.GetDB(); db != nil {
			if sqlDB, err := db.DB(); err == nil {
				_ = sqlDB.Close()
			}
		}
	})
	svc := service.NewSniServiceWithManager(nginx.NewManager())
	if err := svc.SetSniSettings(true, testnginx.FreeListenPort(t), "", false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Shutdown)
	return &ApiService{SniService: *svc}, dir
}

// sniCall runs one SNI handler as the router would and decodes the reply.
func sniCall(t *testing.T, a *ApiService, method, path string, form url.Values) Msg {
	t.Helper()
	var body string
	if form != nil {
		body = form.Encode()
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	switch method + " " + path {
	case "GET /sni/routes":
		a.GetSniRoutes(c)
	case "GET /sni/settings":
		a.GetSniSettings(c)
	case "GET /sni/status":
		a.GetSniStatus(c)
	case "GET /sni/config":
		a.GetSniConfig(c)
	case "POST /sni/save":
		a.SaveSniRoute(c, "admin")
	case "POST /sni/settings":
		a.SaveSniSettings(c, "admin")
	case "POST /sni/reload":
		a.ReloadSni(c, "admin")
	case "POST /sni/restart":
		a.RestartSni(c, "admin")
	default:
		t.Fatalf("no handler for %s %s", method, path)
	}
	var m Msg
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("decoding %q: %v", w.Body.String(), err)
	}
	return m
}

// replyObj returns the reply's object as the map the handlers send.
func replyObj(t *testing.T, m Msg) map[string]any {
	t.Helper()
	o, ok := m.Obj.(map[string]any)
	if !ok {
		t.Fatalf("reply obj is %T, want an object: %+v", m.Obj, m)
	}
	return o
}

func TestSniHandlersSaveReloadAndRefuse(t *testing.T) {
	a, _ := sniApi(t)

	m := sniCall(t, a, "GET", "/sni/routes", nil)
	if !m.Success || len(m.Obj.([]any)) != 0 {
		t.Fatalf("routes on a fresh database = %+v", m)
	}

	m = sniCall(t, a, "POST", "/sni/save", url.Values{
		"action": {"new"},
		"data":   {`{"enable":true,"serverName":"test.bing.com","target":"127.0.0.1:35009"}`},
	})
	if o := replyObj(t, m); !m.Success || o["applied"] != true || m.Msg != "" {
		t.Fatalf("save new = %+v", m)
	}

	// The fake prints "started" only once its signal traps are in place; the
	// reload below signals it, and a SIGHUP that lands earlier kills it.
	if !waitUntil(func() bool { return nginxSaid(a, "started") }) {
		t.Fatal("the fake nginx never reported its traps installed")
	}

	m = sniCall(t, a, "POST", "/sni/reload", url.Values{})
	if o := replyObj(t, m); !m.Success || o["applied"] != true {
		t.Fatalf("reload = %+v", m)
	}

	// A refusal is a reply with the reason in msg, not a transport error.
	m = sniCall(t, a, "POST", "/sni/save", url.Values{"action": {"del"}, "data": {`{"id":999}`}})
	if m.Success || !strings.Contains(m.Msg, "not found") {
		t.Errorf("delete a missing route = %+v", m)
	}
	m = sniCall(t, a, "POST", "/sni/settings", url.Values{"enabled": {"yes"}, "listenPort": {"8443"}})
	if m.Success || !strings.Contains(m.Msg, "enabled") {
		t.Errorf("settings with enabled=yes = %+v", m)
	}

	m = sniCall(t, a, "POST", "/sni/settings", url.Values{
		"enabled": {"true"}, "listenPort": {"8443"}, "defaultTarget": {""}, "proxyProtocol": {"true"},
	})
	if o := replyObj(t, m); !m.Success || o["applied"] != true {
		t.Fatalf("save settings = %+v", m)
	}
	m = sniCall(t, a, "GET", "/sni/status", nil)
	if o := replyObj(t, m); !m.Success || o["available"] != true || o["running"] != true || o["enabled"] != true || o["listenPort"] != float64(8443) {
		t.Errorf("status = %+v", m)
	}
	m = sniCall(t, a, "GET", "/sni/config", nil)
	conf, _ := replyObj(t, m)["config"].(string)
	for _, want := range []string{"listen 8443;", "test.bing.com", "proxy_protocol on;"} {
		if !strings.Contains(conf, want) {
			t.Errorf("config lacks %q:\n%s", want, conf)
		}
	}
	m = sniCall(t, a, "POST", "/sni/restart", url.Values{})
	if o := replyObj(t, m); !m.Success || o["applied"] != true {
		t.Fatalf("restart = %+v", m)
	}

	// Reload and restart are operator actions: they are logged too; the
	// refused calls above are not.
	var rows []model.Changes
	if err := database.GetDB().Where("`key` = ?", "sni").Order("`id`").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, r := range rows {
		actions = append(actions, r.Action)
	}
	sort.Strings(actions)
	if got := strings.Join(actions, ","); got != "new,reload,restart,settings" {
		t.Errorf("audit actions = %s", got)
	}
}

// A nginx refusal after a committed write is success with nginx's message in
// the object -- not "保存失败" for a row that was saved (spec §10). The page
// shows nginxError itself; msg stays empty so HttpUtils adds nothing.
func TestSniHandlersReportANginxRefusalWithoutFailingTheSave(t *testing.T) {
	a, dir := sniApi(t)
	testnginx.Reject(t, dir)

	m := sniCall(t, a, "POST", "/sni/save", url.Values{
		"action": {"new"},
		"data":   {`{"enable":true,"serverName":"test.bing.com","target":"127.0.0.1:35009"}`},
	})
	o := replyObj(t, m)
	nginxErr, _ := o["nginxError"].(string)
	if !m.Success || m.Msg != "" || o["applied"] != false || !strings.Contains(nginxErr, "nginx -t") {
		t.Errorf("save with nginx refusing = %+v", m)
	}
	m = sniCall(t, a, "POST", "/sni/settings", url.Values{
		"enabled": {"true"}, "listenPort": {"8443"}, "defaultTarget": {""}, "proxyProtocol": {"false"},
	})
	o = replyObj(t, m)
	nginxErr, _ = o["nginxError"].(string)
	if !m.Success || m.Msg != "" || o["applied"] != false || !strings.Contains(nginxErr, "nginx -t") {
		t.Errorf("settings with nginx refusing = %+v", m)
	}
	if routes, err := a.SniService.Routes(); err != nil || len(routes) != 1 {
		t.Errorf("routes = %v, %v", routes, err)
	}
}

// The group is wired on the real router, ahead of the generic /:getAction
// and /:postAction that would otherwise take "sni" for an action name. The
// panel's own service answers there, with no nginx around: reads still work.
func TestSniGroupIsWiredOnThePanelRouter(t *testing.T) {
	srv := httptest.NewServer(loginEngine(t))
	defer srv.Close()
	// The group relies on inheriting checkLogin from g.Use above it; a refactor
	// that moved it ahead of that line would expose restart unauthenticated.
	if status, body, _ := panelRequest(t, srv, http.MethodPost, "sni/restart", nil, ""); status != http.StatusUnauthorized {
		t.Errorf("POST /api/sni/restart without a session = %d %s", status, body)
	}
	cookie := login(t, srv, "admin", "admin")

	status, body, _ := panelRequest(t, srv, http.MethodGet, "sni/routes", nil, cookie)
	if status != http.StatusOK || !strings.Contains(body, `"success":true`) || !strings.Contains(body, `"obj":[]`) {
		t.Errorf("GET /api/sni/routes = %d %s", status, body)
	}
	status, body, _ = panelRequest(t, srv, http.MethodGet, "sni/status", nil, cookie)
	if status != http.StatusOK || !strings.Contains(body, `"success":true`) || !strings.Contains(body, `"listenPort":443`) {
		t.Errorf("GET /api/sni/status = %d %s", status, body)
	}
}
