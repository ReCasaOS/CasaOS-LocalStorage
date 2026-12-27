package v1

import (
	"net/http"

	"github.com/ReCasaOS/CasaOS-Common/model"
	"github.com/ReCasaOS/CasaOS-Common/utils/common_err"
	model1 "github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service"
	"github.com/labstack/echo/v4"
)

// smartFresh is the fresh SMART read of a disk, virtualDisk what has none to read: vars for the tests.
var (
	smartFresh  = func(path string) model1.SmartctlA { return service.MyService.Disk().SmartFresh(path) }
	virtualDisk = service.VirtualDisk
)

// GetDisksHealth answers every disk's SMART read now, for the core's alerts (CasaOS#278): the
// temperature, the state (ok, failed, asleep, no_smart, unreadable), the counters that tell a disk
// wearing out, an NVMe disk's own health log and an eMMC's wear. A disk asleep is not woken.
//
// @Summary disks' SMART health, read now
// @Produce application/json
// @Tags disk
// @Security ApiKeyAuth
// @Success 200 {object} model.Result
// @Router /disks/health [get]
func GetDisksHealth(ctx echo.Context) error {
	var disks []model1.DiskHealth
	// lsblk asks SmartCTL too, for a disk whose read is no longer cached: all of it out of the disk sleep's sight
	service.SpindownQuiet(func() { disks = disksHealth(service.MyService.Disk().LSBLK(false)) })
	return ctx.JSON(http.StatusOK, model.Result{
		Success: common_err.SUCCESS,
		Message: common_err.GetMsg(common_err.SUCCESS),
		Data:    disks,
	})
}

func disksHealth(blocks []model1.LSBLKModel) []model1.DiskHealth {
	out := []model1.DiskHealth{}
	for _, b := range blocks {
		if b.Type != "disk" || virtualDisk(b.Path) { // lsblk calls zram a disk
			continue
		}
		m := smartFresh(b.Path)
		// USB bridges often tell the kernel the wrong way round: the disk's own word wins
		rotational := b.Rota
		if m.RotationRate != nil {
			rotational = *m.RotationRate > 0
		}
		serial := b.Serial
		if serial == "" {
			serial = m.SerialNumber
		}
		health := model1.DiskHealth{
			Name:          b.Name,
			Serial:        serial,
			Model:         b.Model,
			Rotational:    rotational,
			Temperature:   m.Temperature.Current,
			State:         m.HealthState(),
			Reallocated:   m.Attribute(5),
			Pending:       m.Attribute(197),
			Uncorrectable: m.Attribute(198),
			MediaErrors:   m.MediaErrors(),
		}
		if l := m.NvmeSmartHealthInformationLog; l != nil {
			health.CriticalWarning, health.PercentageUsed = &l.CriticalWarning, &l.PercentageUsed
			health.AvailableSpare, health.AvailableSpareThreshold = &l.AvailableSpare, &l.AvailableSpareThreshold
		}
		if e := m.EMMC; e != nil {
			health.EMMCPreEOL = &e.PreEOL
			if e.LifeTime != 0 {
				health.EMMCLifeTime = &e.LifeTime
			}
		}
		out = append(out, health)
	}
	return out
}
