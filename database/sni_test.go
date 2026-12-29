package database

import (
	"path/filepath"
	"testing"

	"github.com/alireza0/s-ui/database/model"
)

// Enable must not carry a column default. With one, gorm's Create replaces
// the zero value with the default and a route saved disabled comes back
// enabled -- the same trap the inbounds table had.
func TestCreateKeepsADisabledSniRouteDisabled(t *testing.T) {
	if err := InitDB(filepath.Join(t.TempDir(), "test.db")); err != nil {
		t.Fatal(err)
	}
	route := &model.SniRoute{Enable: false, ServerName: "off.bing.com", Target: "127.0.0.1:35004"}
	if err := db.Create(route).Error; err != nil {
		t.Fatal(err)
	}
	var stored model.SniRoute
	if err := db.First(&stored, route.Id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Enable {
		t.Error("a route created disabled came back enabled: Enable must not carry a gorm default")
	}
}
