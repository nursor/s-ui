package api

import (
	"net/http"

	"github.com/alireza0/s-ui/middleware"
	"github.com/alireza0/s-ui/service"
	"github.com/alireza0/s-ui/util/common"

	"github.com/gin-gonic/gin"
)

type APIHandler struct {
	ApiService
	apiv2 *APIv2Handler
}

func NewAPIHandler(g *gin.RouterGroup, a2 *APIv2Handler) {
	a := &APIHandler{
		apiv2: a2,
		ApiService: ApiService{
			FrpService: *service.NewFrpService(),
			SniService: *service.NewSniService(),
		},
	}
	a.initRouter(g)
}

func (a *APIHandler) initRouter(g *gin.RouterGroup) {
	g.Use(func(c *gin.Context) {
		// Nothing but POST login and GET logout goes without a session. The
		// route parameters are what the handlers dispatch on; the suffix
		// test on the path that stood here also waved through every action
		// name that merely ended in "login" or "logout".
		if c.Param("postAction") != "login" && c.Param("getAction") != "logout" {
			checkLogin(c)
		}
	})

	// FRP专用路由组（必须在通用路由之前）
	frp := g.Group("/frp")
	{
		// GET 路由
		frp.GET("/servers", a.ApiService.GetFrpServers)
		frp.GET("/server", a.ApiService.GetFrpServer)
		frp.GET("/status", a.ApiService.GetFrpServerStatus)
		frp.GET("/logs", a.ApiService.GetFrpLogs)

		// POST 路由
		frp.POST("/save", func(c *gin.Context) {
			a.ApiService.SaveFrpServer(c, GetLoginUser(c))
		})
		frp.POST("/start", func(c *gin.Context) {
			a.ApiService.StartFrpServer(c, GetLoginUser(c))
		})
		frp.POST("/stop", func(c *gin.Context) {
			a.ApiService.StopFrpServer(c, GetLoginUser(c))
		})
		frp.POST("/restart", func(c *gin.Context) {
			a.ApiService.RestartFrpServer(c, GetLoginUser(c))
		})
	}

	// SNI 路由组（专用路由，同样必须在通用路由之前）
	sni := g.Group("/sni")
	{
		// GET 路由
		sni.GET("/routes", a.ApiService.GetSniRoutes)
		sni.GET("/settings", a.ApiService.GetSniSettings)
		sni.GET("/status", a.ApiService.GetSniStatus)
		sni.GET("/config", a.ApiService.GetSniConfig)

		// POST 路由
		sni.POST("/save", func(c *gin.Context) {
			a.ApiService.SaveSniRoute(c, GetLoginUser(c))
		})
		sni.POST("/settings", func(c *gin.Context) {
			a.ApiService.SaveSniSettings(c, GetLoginUser(c))
		})
		sni.POST("/reload", func(c *gin.Context) {
			a.ApiService.ReloadSni(c, GetLoginUser(c))
		})
		sni.POST("/restart", func(c *gin.Context) {
			a.ApiService.RestartSni(c, GetLoginUser(c))
		})
	}

	// 通用路由
	g.POST("/:postAction", a.postHandler)
	g.GET("/:getAction", a.getHandler)
}

func (a *APIHandler) postHandler(c *gin.Context) {
	loginUser := GetLoginUser(c)
	action := c.Param("postAction")

	switch action {
	case "login":
		a.ApiService.Login(c)
	case "changePass":
		a.ApiService.ChangePass(c)
	case "save":
		a.ApiService.Save(c, loginUser)
	case "restartApp":
		a.ApiService.RestartApp(c)
	case "restartSb":
		a.ApiService.RestartSb(c)
	case "maintenance":
		a.ApiService.SetMaintenance(c)
	case "resetTraffic":
		a.ApiService.ResetTraffic(c)
	case "linkConvert":
		a.ApiService.LinkConvert(c)
	case "subConvert":
		a.ApiService.SubConvert(c)
	case "importdb":
		a.ApiService.ImportDb(c)
		// The import swapped the database under the token API's cached list;
		// the restart that would refresh it only comes a few seconds later.
		a.apiv2.ReloadTokens()
	case "addToken":
		a.ApiService.AddToken(c)
		a.apiv2.ReloadTokens()
	case "deleteToken":
		a.ApiService.DeleteToken(c)
		a.apiv2.ReloadTokens()
	// FRP相关（下划线格式，保持向后兼容）
	case "save_frp_server":
		a.ApiService.SaveFrpServer(c, loginUser)
	case "start_frp":
		a.ApiService.StartFrpServer(c, loginUser)
	case "stop_frp":
		a.ApiService.StopFrpServer(c, loginUser)
	case "restart_frp":
		a.ApiService.RestartFrpServer(c, loginUser)
	case "save_frp_proxy":
		a.ApiService.SaveFrpProxy(c, loginUser)
	case "download_frp":
		a.ApiService.DownloadFrp(c, loginUser)
	case "delChanges":
		a.ApiService.DelChanges(c)
	case "closeSessions":
		a.ApiService.CloseSessions(c)
	case "update":
		a.ApiService.Upgrade(c)
	case "getCertPing":
		a.ApiService.GetCertPing(c)
	default:
		jsonMsg(c, "failed", common.NewError("unknown action: ", action))
	}
}

func (a *APIHandler) getHandler(c *gin.Context) {
	action := c.Param("getAction")

	switch action {
	case "logout":
		a.ApiService.Logout(c)
	case "load":
		a.ApiService.LoadData(c)
	case "inbounds", "outbounds", "endpoints", "services", "tls", "clients", "config", "rules", "dnsservers", "dnsrules":
		err := a.ApiService.LoadPartialData(c, []string{action})
		if err != nil {
			jsonMsg(c, action, err)
		}
		return
	case "users":
		a.ApiService.GetUsers(c)
	case "settings":
		a.ApiService.GetSettings(c)
	case "stats":
		a.ApiService.GetStats(c)
	case "status":
		a.ApiService.GetStatus(c)
	case "onlines":
		a.ApiService.GetOnlines(c)
	case "sessions":
		a.ApiService.GetSessions(c)
	case "logs":
		a.ApiService.GetLogs(c)
	case "changes":
		a.ApiService.CheckChanges(c)
	case "keypairs":
		a.ApiService.GetKeypairs(c)
	case "checkUpdate":
		a.ApiService.CheckUpdate(c)
	case "getdb":
		a.ApiService.GetDb(c)
	case "tokens":
		a.ApiService.GetTokens(c)
	// FRP相关（下划线格式，保持向后兼容）
	case "frp_servers":
		a.ApiService.GetFrpServers(c)
	case "frp_server":
		a.ApiService.GetFrpServer(c)
	case "frp_server_status":
		a.ApiService.GetFrpServerStatus(c)
	case "frp_status":
		a.ApiService.GetFrpServerStatus(c)
	case "frp_logs":
		a.ApiService.GetFrpLogs(c)
	case "singbox-config":
		a.ApiService.GetSingboxConfig(c)
	case "checkOutbound":
		// SameOrigin passes this because it is a GET, yet it is no read: the
		// server connects to the address given in the query. Unchecked, any
		// page the session cookie is sent from -- a sibling subdomain, another
		// port of this host -- could point that at loopback or the LAN.
		if !middleware.FromOwnPage(c) {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		a.ApiService.GetCheckOutbound(c)
	default:
		jsonMsg(c, "failed", common.NewError("unknown action: ", action))
	}
}
