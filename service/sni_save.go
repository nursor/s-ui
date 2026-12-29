package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alireza0/s-ui/database"
	"github.com/alireza0/s-ui/database/model"
	"github.com/alireza0/s-ui/logger"

	"gorm.io/gorm"
)

// SaveRoute is the page's write path: new, edit or del, in one transaction
// with its audit row, then Apply. The row is validated inside the transaction:
// an error rolls everything back, a warning rides out with the result.
//
// The error is for the write only. Once the row is committed a nginx
// problem is reported in NginxError with a nil error -- the save happened,
// and the page shows the nginx message next to the row it saved.
func (s *SniService) SaveRoute(actor, action string, data json.RawMessage) (ApplyResult, error) {
	listenPort, err := s.GetSniListenPort()
	if err != nil {
		return ApplyResult{}, err
	}
	warnings := []string{}
	err = database.GetDB().Transaction(func(tx *gorm.DB) error {
		switch action {
		case "new", "edit":
			var route model.SniRoute
			if err := json.Unmarshal(data, &route); err != nil {
				return fmt.Errorf("route data: %w", err)
			}
			if action == "new" {
				// A client that sends an id means "edit"; a new row gets
				// its own, and its own timestamps.
				route.Id = 0
				route.CreatedAt, route.UpdatedAt = time.Time{}, time.Time{}
			} else if route.Id == 0 {
				return errors.New("route has no id")
			}
			var err error
			if warnings, err = validateRoute(tx, &route, listenPort); err != nil {
				return err
			}
			if action == "new" {
				err = tx.Create(&route).Error
			} else {
				var cur model.SniRoute
				if err = tx.Where("`id` = ?", route.Id).First(&cur).Error; err != nil {
					if database.IsNotFound(err) {
						return fmt.Errorf("route not found: #%d", route.Id)
					}
					return err
				}
				cur.Enable, cur.ServerName, cur.Target, cur.Remark = route.Enable, route.ServerName, route.Target, route.Remark
				err = tx.Save(&cur).Error
			}
			if err != nil {
				return err
			}
		case "del":
			var payload struct {
				Id uint `json:"id"`
			}
			if err := json.Unmarshal(data, &payload); err != nil {
				return fmt.Errorf("route data: %w", err)
			}
			var stored model.SniRoute
			if err := tx.Where("`id` = ?", payload.Id).First(&stored).Error; err != nil {
				if database.IsNotFound(err) {
					return fmt.Errorf("route not found: #%d", payload.Id)
				}
				return err
			}
			if err := tx.Delete(&model.SniRoute{}, payload.Id).Error; err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown action: %s", action)
		}
		// The audit row is part of the transaction: a change without its
		// trail is worse than no change.
		return recordChanges(tx, model.Changes{DateTime: time.Now().Unix(), Actor: actor, Key: "sni", Action: action, Obj: data})
	})
	if err != nil {
		return ApplyResult{}, err
	}
	result, err := s.Apply()
	if err != nil && result.NginxError == "" {
		result.NginxError = err.Error()
	}
	result.Warnings = append(warnings, result.Warnings...)
	return result, nil
}

// SaveSettings stores the listen settings and applies them. The operator is
// warned, not stopped, when the listen port is one the core's inbounds
// already use: nginx would fail to bind, and the status card says so. As in
// SaveRoute, the error is for the write; nginx's answer is in NginxError.
//
// Unlike SaveRoute the audit row is not in a transaction with the write --
// the settings are stored first, one key at a time -- so a row that cannot
// be inserted is logged, with the actor, and the apply goes on: the stored
// settings are what nginx has to run now, whatever became of the trail.
func (s *SniService) SaveSettings(actor string, settings SniSettings) (ApplyResult, error) {
	// validateRoute refuses a loopback target on the listen port; moving the
	// port onto such a target must be refused too, or nginx dials itself.
	if routes, err := listRoutes(true); err == nil {
		for _, r := range routes {
			if port, loop := loopbackPort(r.Target); loop && port == settings.ListenPort {
				return ApplyResult{}, fmt.Errorf("listen port %d is the target of route %s; change the route first", settings.ListenPort, r.ServerName)
			}
		}
	}
	if err := s.SetSniSettings(settings.Enabled, settings.ListenPort, settings.DefaultTarget, settings.ProxyProtocol); err != nil {
		return ApplyResult{}, err
	}
	warnings := []string{}
	if settings.Enabled {
		if tags, err := inboundTagsOnPort(database.GetDB(), settings.ListenPort); err == nil && len(tags) > 0 {
			warnings = append(warnings, fmt.Sprintf("端口 %d 已被入站 %s 使用", settings.ListenPort, strings.Join(tags, ", ")))
		}
	}
	obj, _ := json.Marshal(settings) // a plain struct: cannot fail
	if err := recordChanges(database.GetDB(), model.Changes{DateTime: time.Now().Unix(), Actor: actor, Key: "sni", Action: "settings", Obj: obj}); err != nil {
		// The settings are stored already. Returning here would answer "not
		// saved" while the page re-reads and shows the new port, and nginx
		// kept the old one.
		logger.Warningf("sni: settings saved by %s without an audit row: %v", actor, err)
	}
	result, err := s.Apply()
	if err != nil && result.NginxError == "" {
		result.NginxError = err.Error()
	}
	result.Warnings = append(warnings, result.Warnings...)
	return result, nil
}

// RecordChange writes an audit row for an action that changed no table: a
// reload or restart from the page.
func (s *SniService) RecordChange(actor, action string, obj any) error {
	if obj == nil {
		obj = map[string]any{}
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	return recordChanges(database.GetDB(), model.Changes{DateTime: time.Now().Unix(), Actor: actor, Key: "sni", Action: action, Obj: data})
}
