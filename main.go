//go:generate bash -c "mkdir -p codegen && go run github.com/deepmap/oapi-codegen/cmd/oapi-codegen@v1.12.4 -generate types,server,spec -package codegen api/local_storage/openapi.yaml > codegen/local_storage_api.go"
//go:generate bash -c "mkdir -p codegen/message_bus && go run github.com/deepmap/oapi-codegen/cmd/oapi-codegen@v1.12.4 -generate types,client -package message_bus https://raw.githubusercontent.com/ReCasaOS/CasaOS-MessageBus/v0.4.19/api/message_bus/openapi.yaml > codegen/message_bus/api.go"

package main

import (
	"context"
	_ "embed"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/model"
	"github.com/ReCasaOS/CasaOS-Common/utils/appdata"
	util_http "github.com/ReCasaOS/CasaOS-Common/utils/http"
	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	"github.com/ReCasaOS/CasaOS-LocalStorage/codegen/message_bus"
	"github.com/ReCasaOS/CasaOS-LocalStorage/common"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/cache"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/config"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/sqlite"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/utils/merge"
	"github.com/ReCasaOS/CasaOS-LocalStorage/route"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service"
	servicev2 "github.com/ReCasaOS/CasaOS-LocalStorage/service/v2"
	"github.com/coreos/go-systemd/daemon"
	"github.com/robfig/cron/v3"
	"github.com/samber/lo"
	"go.uber.org/zap"
)

const localhost = "127.0.0.1"

var (
	commit = "private build"
	date   = "private build"

	//go:embed api/local_storage/openapi.yaml
	_docYAML string

	//go:embed build/sysroot/etc/casaos/local-storage.conf.sample
	_confSample string
)

func init() {

	configFlag := flag.String("c", "", "config address")
	dbFlag := flag.String("db", "", "db path")

	versionFlag := flag.Bool("v", false, "version")
	initFlag := flag.Bool("init", false, "init local-storage config")
	appDataCheckFlag := flag.Bool("check-appdata", false, "verify the AppData mount before starting Docker")

	flag.Parse()

	if *versionFlag {
		fmt.Printf("v%s\n", common.Version)
		os.Exit(0)
	}

	if *appDataCheckFlag {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		lease, err := appdata.CheckReady(ctx)
		cancel()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		lease.Close()
		os.Exit(0)
	}

	println("git commit:", commit)
	println("build date:", date)

	config.InitSetup(*configFlag, _confSample)

	logger.LogInit(config.AppInfo.LogPath, config.AppInfo.LogSaveName, config.AppInfo.LogFileExt)

	if len(*dbFlag) == 0 {
		*dbFlag = config.AppInfo.DBPath
	}

	sqliteDB := sqlite.GetGlobalDB(*dbFlag)

	service.MyService = service.NewService(sqliteDB)
	service.Cache = cache.Init()
	if initFlag != nil && *initFlag {
		// what is listed here keeps Docker from starting (the drop-in of
		// docker.service): an app started without its disk writes beside it
		notRestored := service.MyService.Disk().CheckSerialDiskMount()
		// mount the merges before docker.service starts, so that containers
		// with restart policies see a ready /DATA on their first start
		if strings.ToLower(config.ServerInfo.EnableMergerFS) == "true" && merge.IsMergerFSInstalled() {
			if servicev2.WaitForMerges(
				service.MyService.LocalStorage().CheckMergeMount,
				service.MyService.LocalStorage().AreAllMergesMounted,
				12,
				5*time.Second,
			) {
				logger.Info("all merges are mounted, containers can start safely")
			} else {
				logger.Error("not all merges are mounted yet, docker may start before /DATA is ready")
				notRestored = append(notRestored, service.MyService.LocalStorage().UnmountedMergesWithTheirDisks()...)
			}
		}
		if len(notRestored) > 0 {
			logger.Error("the storage is not all back: Docker is not started", zap.Strings("not restored", notRestored))
			os.Exit(1)
		}
		if err := service.MyService.LocalStorage().RestoreManagedAppData(context.Background()); err != nil {
			logger.Error("managed AppData could not be restored", zap.Error(err))
			os.Exit(1)
		}
		os.Exit(0)
		return
	}
	if strings.ToLower(config.ServerInfo.EnableMergerFS) == "true" {
		if !merge.IsMergerFSInstalled() {
			config.ServerInfo.EnableMergerFS = "false"
			logger.Info("mergerfs is disabled")
		}
	}

	if strings.ToLower(config.ServerInfo.EnableMergerFS) == "true" {
		if !service.MyService.Disk().EnsureDefaultMergePoint() {
			config.ServerInfo.EnableMergerFS = "false"
			logger.Info("mergerfs is disabled")
		}
	}

	servicev2.InitializeDataLayout(
		strings.EqualFold(strings.TrimSpace(config.ServerInfo.EnableMergerFS), "true"),
		service.MyService.LocalStorage().CheckMergeMount,
		ensureDefaultDirectories,
	)

	checkToken2_11()
	//service.MyService.Disk().EnsureDefaultMergePoint()
}

func checkToken2_11() {
	deviceTree, err := service.MyService.USB().GetDeviceTree()
	if err != nil {
		panic(err)
	}

	if service.MyService.USB().GetSysInfo().KernelArch == "aarch64" && strings.ToLower(config.ServerInfo.USBAutoMount) != "true" && strings.Contains(deviceTree, "Raspberry Pi") {
		service.MyService.USB().UpdateUSBAutoMount("False")
		service.MyService.USB().ExecUSBAutoMountShell("False")
	}
}

func ensureDefaultDirectories() {
	sysType := runtime.GOOS
	var root string
	if sysType == "linux" {
		root = "/DATA"
	}

	if sysType == "windows" {
		root = "C:\\CasaOS\\DATA"
	}

	if sysType == "darwin" {
		root = "./CasaOS/DATA"
	}

	if root == "" {
		return
	}
	if err := servicev2.EnsureDefaultDirectories(root); err != nil {
		logger.Error("ensureDefaultDirectories", zap.Error(err))
	}
}

func main() {

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go monitorUEvent(ctx)

	go sendStorageStats()

	crontab := cron.New(cron.WithSeconds())
	if _, err := crontab.AddFunc("@every 5s", sendStorageStats); err != nil {
		logger.Error("crontab add func error", zap.Error(err))
	}

	// keep restoring merges that could not come up at boot, e.g. because
	// their source disks were not mounted yet
	if strings.ToLower(config.ServerInfo.EnableMergerFS) == "true" {
		if _, err := crontab.AddFunc("@every 30s", service.MyService.LocalStorage().CheckMergeMount); err != nil {
			logger.Error("crontab add func error", zap.Error(err))
		}
	}

	// a disk merged after SnapRAID was set up has no parity: said at start, shown by the dashboard, never added behind the owner's back (CasaOS#329)
	if unprotected := service.SnapRAIDStatus().Unprotected; len(unprotected) > 0 {
		logger.Info("disks of the protected merged storage are not in SnapRAID: their files have no parity", zap.Strings("disks", unprotected))
	}

	// the nightly SnapRAID sync (and the Sunday scrub) when one is set up; each hour asks whether it is time
	if _, err := crontab.AddFunc("0 0 * * * *", func() { service.RunSnapRAIDSchedule(time.Now()) }); err != nil {
		logger.Error("crontab add func error", zap.Error(err))
	}
	// the monthly scrub of each Btrfs mirror, at its hour
	if _, err := crontab.AddFunc("0 0 * * * *", func() { service.RunBtrfsSchedule(time.Now()) }); err != nil {
		logger.Error("crontab add func error", zap.Error(err))
	}

	// a Btrfs mirror whole again that ran degraded, or has chunks of one copy, is resynced now
	go service.ResyncBtrfsMirrorsThatNeedIt()

	// the sleep of idle hard disks, when it is on: each minute looks at what each disk did (CasaOS#213)
	if _, err := crontab.AddFunc("@every 1m", func() { service.RunSpindown(time.Now()) }); err != nil {
		logger.Error("crontab add func error", zap.Error(err))
	}

	crontab.Start()
	defer crontab.Stop()

	listener, err := net.Listen("tcp", net.JoinHostPort(localhost, "0"))
	if err != nil {
		panic(err)
	}

	// register at gateway
	apiPaths := []string{
		"/v1/usb",
		"/v1/disks",
		"/v1/storage",
		route.V2APIPath,
		route.V2DocPath,
	}
	for _, apiPath := range apiPaths {
		err = service.MyService.Gateway().CreateRoute(&model.Route{
			Path:   apiPath,
			Target: "http://" + listener.Addr().String(),
		})

		if err != nil {
			panic(err)
		}
	}
	go RegMsg()
	go service.MyService.Disk().InitCheck()
	v1Router := route.InitV1Router()
	v2Router := route.InitV2Router()
	v2DocRouter := route.InitV2DocRouter(_docYAML)

	mux := &util_http.HandlerMultiplexer{
		HandlerMap: map[string]http.Handler{
			"v1":  v1Router,
			"v2":  v2Router,
			"doc": v2DocRouter,
		},
	}

	if supported, err := daemon.SdNotify(false, daemon.SdNotifyReady); err != nil {
		logger.Error("Failed to notify systemd that local storage service is ready", zap.Error(err))
	} else if supported {
		logger.Info("Notified systemd that local storage service is ready")
	} else {
		logger.Info("This process is not running as a systemd service.")
	}

	logger.Info("LocalStorage service is listening...", zap.Any("address", listener.Addr().String()))

	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	err = server.Serve(listener)
	if err != nil {
		panic(err)
	}
}
func RegMsg() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var events []message_bus.EventType
	events = append(events, message_bus.EventType{Name: common.ServiceName + ":merge_status", SourceID: common.ServiceName, PropertyTypeList: []message_bus.PropertyType{}})
	events = append(events, message_bus.EventType{Name: common.ServiceName + ":storage_status", SourceID: common.ServiceName, PropertyTypeList: []message_bus.PropertyType{}})
	events = append(events, message_bus.EventType{Name: common.ServiceName + ":snapraid", SourceID: common.ServiceName, PropertyTypeList: []message_bus.PropertyType{}})
	// register at message bus
	for i := 0; i < 10; i++ {
		response, err := service.MyService.MessageBus().RegisterEventTypesWithResponse(context.Background(), events)
		if err != nil {
			logger.Error("error when trying to register one or more event types - some event type will not be discoverable", zap.Error(err))
		}
		if response != nil && response.StatusCode() != http.StatusOK {
			logger.Error("error when trying to register one or more event types - some event type will not be discoverable", zap.String("status", response.Status()), zap.String("body", string(response.Body)))
		}
		// nil when the bus could not be reached at all -- which is what a service
		// starting a second before the bus sees, and what used to be a nil pointer
		// panic on the first start of every fresh install
		if response != nil && response.StatusCode() == http.StatusOK {
			break
		}
		time.Sleep(time.Second)
	}
	// register at message bus
	for devtype, eventTypesByAction := range common.EventTypes {
		response, err := service.MyService.MessageBus().RegisterEventTypesWithResponse(ctx, lo.Values(eventTypesByAction))
		if err != nil {
			logger.Error("error when trying to register one or more event types - some event type will not be discoverable", zap.Error(err), zap.String("devtype", devtype))
		}

		if response != nil && response.StatusCode() != http.StatusOK {
			logger.Error("error when trying to register one or more event types - some event type will not be discoverable", zap.String("status", response.Status()), zap.String("body", string(response.Body)), zap.String("devtype", devtype))
		}
	}

}
