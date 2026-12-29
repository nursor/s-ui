// Package nginx renders the stream config that routes TLS traffic by SNI
// and supervises the nginx process running it. The panel owns one file --
// config.GetNginxConfPath() -- renders it from the route table (Render),
// checks it with nginx -t and tells the running master to reload (Manager).
// An image without nginx reports unavailable and the panel goes on without
// SNI routing.
package nginx

import (
	"bytes"
	_ "embed"
	"text/template"
)

//go:embed nginx.conf.tmpl
var confTmpl string

var parsedTmpl = template.Must(template.New("sni").Parse(confTmpl))

// Route is one line of the map: the server name and where it goes.
type Route struct {
	ServerName string
	Target     string
}

// ConfData is everything the template needs. Render performs no validation
// and no escaping -- nginx has no escape syntax for these positions -- so
// every field must already be validated: Routes lower-case names and
// host:port targets with IP literals, DefaultTarget non-empty (use the
// 127.0.0.1:0 sentinel to reject unmatched names), ListenPort a valid port.
type ConfData struct {
	ListenPort    int
	DefaultTarget string
	ProxyProtocol bool
	Routes        []Route
}

// Render produces the stream block nginx's main config includes.
func Render(d ConfData) (string, error) {
	var buf bytes.Buffer
	if err := parsedTmpl.Execute(&buf, d); err != nil {
		return "", err
	}
	return buf.String(), nil
}
