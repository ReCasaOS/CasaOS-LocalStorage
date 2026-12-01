package service

import (
	"sync"

	"github.com/ReCasaOS/CasaOS-Common/external"
	"github.com/ReCasaOS/CasaOS-LocalStorage/codegen/message_bus"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/config"
	v2 "github.com/ReCasaOS/CasaOS-LocalStorage/service/v2"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service/v2/wrapper"
	"github.com/patrickmn/go-cache"
	"gorm.io/gorm"
)

var Cache *cache.Cache

var MyService Services

type Services interface {
	Disk() DiskService
	USB() USBService
	LocalStorage() *v2.LocalStorageService
	Gateway() external.ManagementService
	Notify() NotifyServer
	NotifySystem() external.NotifyService
	Shares() external.ShareService
	MessageBus() *message_bus.ClientWithResponses
}

func NewService(db *gorm.DB) Services {
	notifySystem := external.NewNotifyService(config.CommonInfo.RuntimePath)
	sharesService := external.NewShareService(config.CommonInfo.RuntimePath)

	return &store{
		usb:          NewUSBService(),
		disk:         NewDiskService(db),
		localStorage: v2.NewLocalStorageService(db, wrapper.NewMountInfo()),
		notify:       NewNotifyService(),
		notifySystem: notifySystem,
		shares:       sharesService,
	}
}

type store struct {
	usb          USBService
	disk         DiskService
	localStorage *v2.LocalStorageService
	gatewayOnce  sync.Once
	gateway      external.ManagementService
	notify       NotifyServer
	notifySystem external.NotifyService
	shares       external.ShareService
}

func (c *store) NotifySystem() external.NotifyService {
	return c.notifySystem
}

// Gateway waits for the gateway on its first call, not when the services are
// built: `-init` mounts the disks before Docker starts and must not need a
// gateway that may come up later in the boot (CasaOS#226).
func (c *store) Gateway() external.ManagementService {
	c.gatewayOnce.Do(func() {
		gateway, err := external.NewManagementService(config.CommonInfo.RuntimePath)
		if err != nil {
			panic(err)
		}
		c.gateway = gateway
	})
	return c.gateway
}

func (c *store) USB() USBService {
	return c.usb
}

func (c *store) Disk() DiskService {
	return c.disk
}

func (c *store) LocalStorage() *v2.LocalStorageService {
	return c.localStorage
}

func (c *store) Notify() NotifyServer {
	return c.notify
}

func (c *store) Shares() external.ShareService {
	return c.shares
}

func (c *store) MessageBus() *message_bus.ClientWithResponses {
	client, _ := message_bus.NewClientWithResponses("", func(c *message_bus.Client) error {
		// error will never be returned, as we always want to return a client, even with wrong address,
		// in order to avoid panic.
		//
		// If we don't avoid panic, message bus becomes a hard dependency, which is not what we want.

		messageBusAddress, err := external.GetMessageBusAddress(config.CommonInfo.RuntimePath)
		if err != nil {
			c.Server = "message bus address not found"
			return nil
		}

		c.Server = messageBusAddress
		return nil
	}, message_bus.WithRequestEditorFn(external.InternalRequestEditor(config.CommonInfo.RuntimePath)))

	return client
}
