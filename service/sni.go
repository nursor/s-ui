package service

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/alireza0/s-ui/database"
	"github.com/alireza0/s-ui/database/model"
	"github.com/alireza0/s-ui/nginx"

	"gorm.io/gorm"
)

// SniService keeps the SNI route table and the nginx process running it in
// step. Every write path ends in Apply (sni_apply.go): render the table,
// check the file with nginx -t, reload.
type SniService struct {
	SettingService
	manager *nginx.Manager
	state   *sniState
	// closed is set by Shutdown. RestartApp runs Stop and then Start in one
	// process, and the instance the old Start had must not bring nginx back
	// up after the new one took over. Guarded by state.applyMu.
	closed bool
}

// sniState is what every SniService shares. The panel runs two -- one for
// the API, one for the app's own start and stop -- and both must agree on
// whether the panel is stopping.
type sniState struct {
	applyMu       sync.Mutex // serializes Apply, Restart and Shutdown
	stopped       bool       // the panel is stopping: nothing may start nginx (guarded by applyMu, like closed)
	lastAppliedAt atomic.Int64
	// appliedPort is the listen port the running master was last applied
	// with; 0 when nothing is, or routing is off. A reload that changes the
	// port probes the new one first (applyLocked); the port unchanged is
	// nginx's own and is not probed. Stored only where lastAppliedAt is.
	appliedPort atomic.Int64
}

var (
	globalNginxManager *nginx.Manager
	globalSniState     = &sniState{}
)

func init() {
	globalNginxManager = nginx.NewManager()
}

// NewSniService returns the panel's service, on the global manager and state.
func NewSniService() *SniService {
	return newSniService(globalNginxManager, globalSniState)
}

// NewSniServiceWithManager returns a service on its own state, for tests.
func NewSniServiceWithManager(m *nginx.Manager) *SniService {
	return newSniService(m, &sniState{})
}

func newSniService(manager *nginx.Manager, state *sniState) *SniService {
	return &SniService{manager: manager, state: state}
}

func (s *SniService) Settings() (SniSettings, error) {
	settings := SniSettings{}
	var err error
	if settings.Enabled, err = s.GetSniEnabled(); err != nil {
		return settings, fmt.Errorf("reading sniEnabled: %w", err)
	}
	if settings.ListenPort, err = s.GetSniListenPort(); err != nil {
		return settings, fmt.Errorf("reading sniListenPort: %w", err)
	}
	if settings.DefaultTarget, err = s.GetSniDefaultTarget(); err != nil {
		return settings, fmt.Errorf("reading sniDefaultTarget: %w", err)
	}
	if settings.ProxyProtocol, err = s.GetSniProxyProtocol(); err != nil {
		return settings, fmt.Errorf("reading sniProxyProtocol: %w", err)
	}
	return settings, nil
}

// Routes is the whole table, lowest name first.
func (s *SniService) Routes() ([]model.SniRoute, error) {
	return listRoutes(false)
}

func listRoutes(enabledOnly bool) ([]model.SniRoute, error) {
	routes := make([]model.SniRoute, 0)
	query := database.GetDB().Model(&model.SniRoute{})
	if enabledOnly {
		query = query.Where("`enable` = ?", true)
	}
	err := query.Order("`server_name`").Find(&routes).Error
	return routes, err
}

// Render produces the config from the table as it is now. A row that only
// direct database editing could have left invalid is skipped with a
// warning, so one bad row never takes routing down.
func (s *SniService) Render() (string, []string, error) {
	routes, err := listRoutes(true)
	if err != nil {
		return "", nil, fmt.Errorf("reading routes: %w", err)
	}
	settings, err := s.Settings()
	if err != nil {
		return "", nil, err
	}
	data := nginx.ConfData{
		ListenPort:    settings.ListenPort,
		DefaultTarget: settings.DefaultTarget,
		ProxyProtocol: settings.ProxyProtocol,
	}
	if data.DefaultTarget == "" {
		// Nothing to send unmatched names to: port 0 is refused at connect
		// time, and nginx -t takes the address.
		data.DefaultTarget = "127.0.0.1:0"
	}
	var warnings []string
	for _, r := range routes {
		target, err := normalizeTarget(r.Target)
		if err == nil {
			err = validServerName(r.ServerName)
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("跳过无效路由 #%d (%s): %v", r.Id, r.ServerName, err))
			continue
		}
		data.Routes = append(data.Routes, nginx.Route{ServerName: r.ServerName, Target: target})
	}
	conf, err := nginx.Render(data)
	if err != nil {
		return conf, warnings, fmt.Errorf("rendering config: %w", err)
	}
	return conf, warnings, nil
}

// validateRoute normalizes route in place and enforces what may not enter
// the table at all; what is merely suspicious comes back as a warning.
func validateRoute(tx *gorm.DB, route *model.SniRoute, listenPort int) ([]string, error) {
	name := strings.ToLower(strings.TrimSpace(route.ServerName))
	if err := validServerName(name); err != nil {
		return nil, err
	}
	target, err := normalizeTarget(route.Target)
	if err != nil {
		return nil, err
	}
	warnings := []string{}
	if port, loop := loopbackPort(target); loop {
		if port == listenPort {
			return nil, fmt.Errorf("target %s points back at the listen port %d", target, listenPort)
		}
		if !hasEnabledInboundOnPort(tx, port) {
			warnings = append(warnings, fmt.Sprintf("目标 %s 没有对应启用的入站（若目标为其他服务可忽略）", target))
		}
	}
	var dup int64
	if err := tx.Model(&model.SniRoute{}).Where("`server_name` = ? AND `id` <> ?", name, route.Id).Count(&dup).Error; err != nil {
		return nil, err
	}
	if dup > 0 {
		return nil, fmt.Errorf("server name %s already has a route", name)
	}
	route.ServerName, route.Target = name, target
	return warnings, nil
}

// inboundTagsOnPort names the enabled inbounds listening on port, by the
// listen_port in their options. One whose options do not parse is on no
// port as far as this can tell.
func inboundTagsOnPort(tx *gorm.DB, port int) ([]string, error) {
	var inbounds []model.Inbound
	if err := tx.Model(&model.Inbound{}).Where("`enable` = ?", true).Find(&inbounds).Error; err != nil {
		return nil, err
	}
	tags := make([]string, 0)
	for _, inbound := range inbounds {
		var options struct {
			ListenPort int `json:"listen_port"`
		}
		if json.Unmarshal(inbound.Options, &options) != nil {
			continue
		}
		if options.ListenPort == port {
			tags = append(tags, inbound.Tag)
		}
	}
	return tags, nil
}

func hasEnabledInboundOnPort(tx *gorm.DB, port int) bool {
	tags, err := inboundTagsOnPort(tx, port)
	return err == nil && len(tags) > 0
}
