package service

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/alireza0/s-ui/database"
	"github.com/alireza0/s-ui/database/model"
	"github.com/alireza0/s-ui/logger"
	"github.com/alireza0/s-ui/nginx"
)

// ApplyResult is what one apply did, for the page: whether nginx ended up
// running the table as it is now, what was suspicious about it, and what
// nginx said if it refused.
type ApplyResult struct {
	Applied    bool     `json:"applied"`
	Warnings   []string `json:"warnings"`
	NginxError string   `json:"nginxError"`
}

// SniStatus is the page's status card: the process, plus the settings that
// decide whether it should be running at all.
type SniStatus struct {
	nginx.Status
	Enabled       bool  `json:"enabled"`
	ListenPort    int   `json:"listenPort"`
	LastAppliedAt int64 `json:"lastAppliedAt"` // unix seconds, 0 never
}

// Apply brings nginx in line with the table: render, write, nginx -t, then
// reload the running master or start one. Nothing changes in the running
// nginx unless the new file passed nginx -t; a file nginx refuses is put
// back before the error is returned.
func (s *SniService) Apply() (ApplyResult, error) {
	s.state.applyMu.Lock()
	defer s.state.applyMu.Unlock()
	return s.applyLocked()
}

func (s *SniService) applyLocked() (ApplyResult, error) {
	result := ApplyResult{Warnings: []string{}}
	if s.state.stopped {
		return result, errors.New("panel is stopping")
	}
	conf, warnings, err := s.Render()
	result.Warnings = append([]string{}, warnings...)
	if err != nil {
		result.NginxError = err.Error()
		return result, err
	}
	settings, err := s.Settings()
	if err != nil {
		result.NginxError = err.Error()
		return result, err
	}
	if ok, reason := s.manager.Available(); !ok {
		result.NginxError = reason
		return result, fmt.Errorf("%w: %s", nginx.ErrUnavailable, reason)
	}
	if !settings.Enabled {
		// Routing is off: whatever is running must not keep the port.
		if err := s.manager.Stop(); err != nil {
			result.NginxError = err.Error()
			return result, err
		}
		s.state.lastAppliedAt.Store(time.Now().Unix())
		result.Applied = true
		return result, nil
	}

	path := s.manager.ConfPath()
	previous, hadPrevious := readConfFile(path)
	if err := writeFileAtomic(path, conf); err != nil {
		result.NginxError = err.Error()
		return result, err
	}
	if err := s.manager.Test(); err != nil {
		// nginx -t reads the file on disk: put back what it last accepted.
		if restoreErr := restoreConf(path, previous, hadPrevious); restoreErr != nil {
			err = fmt.Errorf("%w (and restoring the previous config failed: %v)", err, restoreErr)
		}
		result.NginxError = err.Error()
		return result, err
	}

	if s.manager.Running() {
		err = s.manager.Reload()
		if errors.Is(err, nginx.ErrNotRunning) {
			// The master died between the check and the signal. Stop waits
			// for its exit to be recorded, then Start is clean.
			if err = s.manager.Stop(); err == nil {
				err = s.manager.Start()
			}
		}
	} else {
		err = s.manager.Start()
	}
	if err != nil {
		result.NginxError = err.Error()
		return result, err
	}
	s.state.lastAppliedAt.Store(time.Now().Unix())
	result.Applied = true
	return result, nil
}

// Restart replaces the nginx process -- for when a reload is not enough, or
// the master crashed and the card shows its exit. The configuration is
// applied afresh, so a restart also picks up a row fixed since.
func (s *SniService) Restart() (ApplyResult, error) {
	s.state.applyMu.Lock()
	defer s.state.applyMu.Unlock()
	if s.state.stopped {
		return ApplyResult{Warnings: []string{}}, errors.New("panel is stopping")
	}
	// Stop answers nil when nothing runs. Unavailable is reported by
	// applyLocked, with the reason.
	_ = s.manager.Stop()
	return s.applyLocked()
}

func (s *SniService) Status() (SniStatus, error) {
	settings, err := s.Settings()
	if err != nil {
		return SniStatus{}, err
	}
	return SniStatus{
		Status:        s.manager.Status(),
		Enabled:       settings.Enabled,
		ListenPort:    settings.ListenPort,
		LastAppliedAt: s.state.lastAppliedAt.Load(),
	}, nil
}

// Bootstrap is the app's start hook: bring the table in from the static
// config once, then apply. It logs instead of returning -- nothing upstream
// would act on it, and the page shows the outcome.
func (s *SniService) Bootstrap() {
	s.state.applyMu.Lock()
	if s.closed {
		// Shutdown ran on this instance after Start was queued.
		s.state.applyMu.Unlock()
		return
	}
	s.state.stopped = false
	s.state.applyMu.Unlock()

	if err := s.seed(); err != nil {
		logger.Warning("sni: seeding routes: ", err)
	}
	result, err := s.Apply()
	for _, w := range result.Warnings {
		logger.Warning("sni: ", w)
	}
	if err != nil {
		logger.Warning("sni: configuration not applied: ", err)
	}
}

// seedRoutes are the routes the static nginx.conf shipped with, for an
// installation that upgrades to the panel-managed config.
var seedRoutes = []model.SniRoute{
	{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004", Remark: "migrated from static nginx.conf"},
	{Enable: true, ServerName: "chat.bing.com", Target: "127.0.0.1:35005", Remark: "migrated from static nginx.conf"},
	{Enable: true, ServerName: "www.microsoft.com", Target: "127.0.0.1:35001", Remark: "migrated from static nginx.conf"},
}

// seed copies seedRoutes into the table once per installation. A name that
// already has a route is left alone: the operator may have edited it.
func (s *SniService) seed() error {
	seeded, err := s.getSniSeeded()
	if err != nil {
		return err
	}
	if seeded {
		return nil
	}
	db := database.GetDB()
	for _, route := range seedRoutes {
		var count int64
		if err := db.Model(&model.SniRoute{}).Where("`server_name` = ?", route.ServerName).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			continue
		}
		if err := db.Create(&route).Error; err != nil {
			return err
		}
	}
	return s.markSniSeeded()
}

// Shutdown is the app's stop hook. It marks the state stopped first, so an
// apply queued behind the lock -- a save the operator clicked as the panel
// went down -- is refused instead of starting nginx again.
func (s *SniService) Shutdown() {
	s.state.applyMu.Lock()
	defer s.state.applyMu.Unlock()
	s.state.stopped = true
	s.closed = true
	if err := s.manager.Stop(); err != nil && !errors.Is(err, nginx.ErrUnavailable) {
		logger.Warning("sni: stopping nginx: ", err)
	}
}

// writeFileAtomic writes content to path through a sibling temp file and a
// rename, so a reload never reads a half-written config.
func writeFileAtomic(path, content string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// readConfFile returns the file nginx last accepted, for a rollback. A missing
// file is not an error: there was nothing to restore. (The test file has its
// own readConf(t, path); Go has no overloading, so the names differ.)
func readConfFile(path string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return string(b), true
}

func restoreConf(path, content string, existed bool) error {
	if !existed {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return writeFileAtomic(path, content)
}
