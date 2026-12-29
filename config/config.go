package config

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

//go:embed version
var version string

//go:embed name
var name string

type LogLevel string

const (
	Debug LogLevel = "debug"
	Info  LogLevel = "info"
	Warn  LogLevel = "warn"
	Error LogLevel = "error"
)

func GetVersion() string {
	return strings.TrimSpace(version)
}

func GetName() string {
	return strings.TrimSpace(name)
}

func GetLogLevel() LogLevel {
	if IsDebug() {
		return Debug
	}
	logLevel := os.Getenv("SUI_LOG_LEVEL")
	if logLevel == "" {
		return Info
	}
	return LogLevel(logLevel)
}

func IsDebug() bool {
	return os.Getenv("SUI_DEBUG") == "true"
}

func GetDBFolderPath() string {
	dbFolderPath := os.Getenv("SUI_DB_FOLDER")
	if dbFolderPath == "" {
		dir, err := filepath.Abs(filepath.Dir(os.Args[0]))
		if err != nil {
			// Cross-platform fallback path
			if runtime.GOOS == "windows" {
				return "C:\\Program Files\\s-ui\\db"
			}
			return "/usr/local/s-ui/db"
		}
		dbFolderPath = filepath.Join(dir, "db")
	}
	return dbFolderPath
}

func GetDBPath() string {
	return fmt.Sprintf("%s/%s.db", GetDBFolderPath(), GetName())
}

// GetDBDir returns the database directory path
func GetDBDir() string {
	return GetDBFolderPath()
}

// GetFrpBinDir returns the FRP binary directory
func GetFrpBinDir() string {
	dir := os.Getenv("SUI_FRP_BIN_DIR")
	if dir == "" {
		dir = filepath.Join(GetDBFolderPath(), "frp", "bin")
	}
	return dir
}

// GetFrpConfigDir returns the FRP configuration directory
func GetFrpConfigDir() string {
	dir := os.Getenv("SUI_FRP_CONFIG_DIR")
	if dir == "" {
		dir = filepath.Join(GetDBFolderPath(), "frp", "config")
	}
	return dir
}

// GetFrpLogDir returns the FRP log directory
func GetFrpLogDir() string {
	dir := os.Getenv("SUI_FRP_LOG_DIR")
	if dir == "" {
		dir = filepath.Join(GetDBFolderPath(), "frp", "logs")
	}
	return dir
}

// GetFrpMirror returns an optional mirror prefix used to accelerate FRP binary
// downloads from GitHub (useful in regions with poor GitHub connectivity).
// When set (e.g. "https://ghfast.top"), release assets are fetched through
// "<mirror>/<github-url>". When empty, downloads go direct to GitHub.
func GetFrpMirror() string {
	return os.Getenv("SUI_FRP_MIRROR")
}

// GetNginxConfPath is the stream config the panel renders and nginx's main
// config includes. The Docker image uses the default; a host install points
// it at a file its distribution does not include by default (NGINX_INSTALL.md).
func GetNginxConfPath() string {
	p := os.Getenv("SUI_NGINX_CONF")
	if p == "" {
		p = "/app/nginx.conf"
	}
	return p
}
