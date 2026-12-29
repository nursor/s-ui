package app

import (
	"log"

	"github.com/alireza0/s-ui/config"
	"github.com/alireza0/s-ui/core"
	"github.com/alireza0/s-ui/cronjob"
	"github.com/alireza0/s-ui/database"
	"github.com/alireza0/s-ui/frp"
	"github.com/alireza0/s-ui/logger"
	"github.com/alireza0/s-ui/service"
	"github.com/alireza0/s-ui/sub"
	"github.com/alireza0/s-ui/web"

	"github.com/op/go-logging"
)

type APP struct {
	service.SettingService
	configService *service.ConfigService
	webServer     *web.Server
	subServer     *sub.Server
	cronJob       *cronjob.CronJob
	logger        *logging.Logger
	core          *core.Core
	frpService    *service.FrpService
	frpManager    *frp.FrpManager
	sniService    *service.SniService
}

func NewApp() *APP {
	return &APP{}
}

func (a *APP) Init() error {
	log.Printf("%v %v", config.GetName(), config.GetVersion())

	a.initLog()

	err := database.InitDB(config.GetDBPath())
	if err != nil {
		return err
	}

	// Init Setting
	a.SettingService.GetAllSetting()

	a.core = core.NewCore()

	a.cronJob = cronjob.NewCronJob()
	a.webServer = web.NewServer()
	a.subServer = sub.NewServer()

	a.configService = service.NewConfigService(a.core)

	// 初始化FRP服务和FRP管理器
	a.frpManager = frp.NewFrpManager()
	a.frpService = service.NewFrpService()

	logger.Info("FRP管理器已初始化")

	return nil
}

func (a *APP) Start() error {
	loc, err := a.SettingService.GetTimeLocation()
	if err != nil {
		return err
	}

	trafficAge, err := a.SettingService.GetTrafficAge()
	if err != nil {
		return err
	}

	statsBucketSeconds, err := a.SettingService.GetStatsBucketSeconds()
	if err != nil {
		return err
	}

	err = a.cronJob.Start(loc, trafficAge, statsBucketSeconds)
	if err != nil {
		return err
	}

	err = a.webServer.Start()
	if err != nil {
		return err
	}

	err = a.subServer.Start()
	if err != nil {
		return err
	}

	// StartCore does nothing while maintenance is on, so say why rather than
	// leave the operator looking at a panel that came up with no core.
	if maintenance, mErr := a.SettingService.GetMaintenance(); mErr == nil && maintenance {
		logger.Warning("maintenance mode is on: core not started, clients cannot connect")
	} else {
		err = a.configService.StartCore()
		if err != nil {
			logger.Error(err)
		}
	}

	// nginx 在核心之后起来：它转发的就是核心的入站。实例在每次 Start 新建，不放
	// Init：RestartApp 是 Stop 之后再 Start（app.go），不会重跑 Init，而上一个实例
	// 已被 Shutdown 关闭——复用它，nginx 就再也起不来，保存也只会答 "panel is stopping"。
	a.sniService = service.NewSniService()
	go a.sniService.Bootstrap()

	// 恢复重启前处于运行状态的 FRP 服务器（开机自启）。
	// 恢复过程可能涉及二进制下载，故异步执行，不阻塞应用启动。
	if a.frpService != nil {
		go a.frpService.RestoreRunningServers()
	}

	return nil
}

func (a *APP) Stop() {
	err := a.subServer.Stop()
	if err != nil {
		logger.Warning("stop Sub Server err:", err)
	}
	err = a.webServer.Stop()
	if err != nil {
		logger.Warning("stop Web Server err:", err)
	}
	// nginx 先于核心停止：它接进来的连接不该被转给一个正在退出的核心。放在两个
	// 服务器之后，是为了让在途的 /sni 请求先跑完。
	if a.sniService != nil {
		a.sniService.Shutdown()
	}
	// Not before the servers: each of them can wait 30s for a request that is
	// still in progress, and clients go on using the core meanwhile, so the
	// stats and depletion jobs must run until then. Not after the core either,
	// or the watchdog would start it again.
	a.cronJob.Stop()
	err = a.configService.StopCore()
	if err != nil {
		logger.Warning("stop Core err:", err)
	}

	// 关闭FRP管理器
	if a.frpManager != nil {
		logger.Info("正在关闭FRP管理器...")
		a.frpManager.Shutdown()
		logger.Info("FRP管理器已关闭")
	}
}

func (a *APP) initLog() {
	switch config.GetLogLevel() {
	case config.Debug:
		logger.InitLogger(logging.DEBUG)
	case config.Info:
		logger.InitLogger(logging.INFO)
	case config.Warn:
		logger.InitLogger(logging.WARNING)
	case config.Error:
		logger.InitLogger(logging.ERROR)
	default:
		log.Fatal("unknown log level:", config.GetLogLevel())
	}
}

// RestartApp stops everything and starts it again. Its error used to be
// dropped: a start that failed (a certificate the panel cannot load, say) left
// the process running with no web server, so the service looked up while the
// panel could not be reached, and nothing said why.
func (a *APP) RestartApp() error {
	a.Stop()
	return a.Start()
}

func (a *APP) GetCore() *core.Core {
	return a.core
}
