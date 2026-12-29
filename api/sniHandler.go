package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/alireza0/s-ui/logger"
	"github.com/alireza0/s-ui/service"

	"github.com/gin-gonic/gin"
)

// GetSniRoutes 列出全部 SNI 路由
func (a *ApiService) GetSniRoutes(c *gin.Context) {
	routes, err := a.SniService.Routes()
	if err != nil {
		jsonMsg(c, "读取路由失败", err)
		return
	}
	jsonObj(c, routes, nil)
}

// GetSniSettings 返回监听设置
func (a *ApiService) GetSniSettings(c *gin.Context) {
	settings, err := a.SniService.Settings()
	if err != nil {
		jsonMsg(c, "读取设置失败", err)
		return
	}
	jsonObj(c, settings, nil)
}

// GetSniStatus 返回 nginx 进程状态与监听设置
func (a *ApiService) GetSniStatus(c *gin.Context) {
	status, err := a.SniService.Status()
	if err != nil {
		jsonMsg(c, "读取状态失败", err)
		return
	}
	jsonObj(c, status, nil)
}

// GetSniConfig 返回路由表当前渲染出的配置，供页面查看
func (a *ApiService) GetSniConfig(c *gin.Context) {
	conf, warnings, err := a.SniService.Render()
	if err != nil {
		jsonMsg(c, "渲染配置失败", err)
		return
	}
	jsonObj(c, map[string]any{"config": conf, "warnings": append([]string{}, warnings...)}, nil)
}

// SaveSniRoute 新增/编辑/删除一条路由，并热重载 nginx。
// err 只在写库/校验失败时出现；nginx 的拒绝在 result.NginxError 里，
// 回复仍是 success——行已经保存了。
func (a *ApiService) SaveSniRoute(c *gin.Context, loginUser string) {
	action := c.Request.FormValue("action")
	data := c.Request.FormValue("data")
	result, err := a.SniService.SaveRoute(loginUser, action, json.RawMessage(data))
	if err != nil {
		jsonMsg(c, "保存失败", err)
		return
	}
	logSniRefusal("route "+action, result)
	jsonObj(c, result, nil)
}

// SaveSniSettings 保存监听设置，并应用到 nginx
func (a *ApiService) SaveSniSettings(c *gin.Context, loginUser string) {
	enabled, err := strconv.ParseBool(c.Request.FormValue("enabled"))
	if err != nil {
		jsonMsg(c, "参数错误", fmt.Errorf("enabled: %w", err))
		return
	}
	listenPort, err := strconv.Atoi(c.Request.FormValue("listenPort"))
	if err != nil {
		jsonMsg(c, "参数错误", fmt.Errorf("listenPort: %w", err))
		return
	}
	proxyProtocol, err := strconv.ParseBool(c.Request.FormValue("proxyProtocol"))
	if err != nil {
		jsonMsg(c, "参数错误", fmt.Errorf("proxyProtocol: %w", err))
		return
	}
	settings := service.SniSettings{
		Enabled:       enabled,
		ListenPort:    listenPort,
		DefaultTarget: c.Request.FormValue("defaultTarget"),
		ProxyProtocol: proxyProtocol,
	}
	result, err := a.SniService.SaveSettings(loginUser, settings)
	if err != nil {
		jsonMsg(c, "保存设置失败", err)
		return
	}
	logSniRefusal("settings", result)
	jsonObj(c, result, nil)
}

// ReloadSni 让 nginx 重新读取配置（路由表被直接改过库时用）
func (a *ApiService) ReloadSni(c *gin.Context, loginUser string) {
	result, err := a.SniService.Apply()
	a.sniResult(c, loginUser, "reload", result, err)
}

// RestartSni 重启 nginx 进程（崩溃后恢复）
func (a *ApiService) RestartSni(c *gin.Context, loginUser string) {
	result, err := a.SniService.Restart()
	a.sniResult(c, loginUser, "restart", result, err)
}

// sniResult answers with an apply result. nginx refusing is not a transport
// error: the page gets the reason in msg and the rest in obj, so it can
// show the warnings it did get.
func (a *ApiService) sniResult(c *gin.Context, loginUser, action string, result service.ApplyResult, err error) {
	if err != nil {
		result.Applied = false
		if result.NginxError == "" {
			result.NginxError = err.Error()
		}
	}
	logSniRefusal(action, result)
	// A reload that failed is still an operator action worth a trail.
	if logErr := a.SniService.RecordChange(loginUser, action, result); logErr != nil {
		logger.Warning("sni: audit log: ", logErr)
	}
	c.JSON(http.StatusOK, Msg{Success: result.Applied, Msg: result.NginxError, Obj: result})
}

// logSniRefusal keeps a configuration nginx would not take in the panel log.
// The reply goes to the page and the audit row holds what was saved, not how
// nginx took it, so without this the refusal leaves no trace once the tab
// closes. nginx -t's output is not in the status card either: only a running
// process writes there.
func logSniRefusal(action string, result service.ApplyResult) {
	if !result.Applied {
		logger.Warning("sni: ", action, " not applied: ", result.NginxError)
	}
}
