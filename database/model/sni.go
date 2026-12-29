package model

import "time"

// SniRoute is one line of the SNI map: the server name a TLS handshake
// asks for, and the host:port nginx's stream block forwards it to. The
// panel renders the table into nginx.conf and reloads nginx (service/sni.go).
//
// Enable has no column default on purpose: gorm writes the default over a
// zero value on Create, so a default:true would turn a route saved disabled
// back on (see database/backup_test.go, TestBackupKeepsDisabledInboundsDisabled).
type SniRoute struct {
	Id         uint      `json:"id" gorm:"primaryKey;autoIncrement"`
	Enable     bool      `json:"enable" gorm:"index"`
	ServerName string    `json:"serverName" gorm:"size:255;uniqueIndex"` // the SNI, lower-case
	Target     string    `json:"target" gorm:"size:255"`                 // host:port; an empty host means 127.0.0.1
	Remark     string    `json:"remark" gorm:"size:255"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

func (SniRoute) TableName() string { return "sui_sni_routes" }
