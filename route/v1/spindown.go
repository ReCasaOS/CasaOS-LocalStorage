package v1

import (
	"errors"
	"net/http"

	"github.com/ReCasaOS/CasaOS-Common/model"
	"github.com/ReCasaOS/CasaOS-Common/utils/common_err"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service"
	"github.com/labstack/echo/v4"
)

// GetSpindown is the sleep of the hard disks: what was set, each hard disk with the time that applies to it and how it is now.
func GetSpindown(ctx echo.Context) error {
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: service.SpindownStatus()})
}

// PutSpindown keeps it: {"enabled": true, "minutes": 60, "disks": {"ata-WDC_WD40EFZZ_X": 30, "ata-OTHER": 0}} (0: that disk never sleeps).
func PutSpindown(ctx echo.Context) error {
	var request service.SpindownConfig
	if err := ctx.Bind(&request); err != nil {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: err.Error(), Data: err.Error()})
	}
	state, err := service.SetSpindown(request)
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, service.ErrSpindownMinutes), errors.Is(err, service.ErrSpindownDisk):
			status = http.StatusBadRequest
		case errors.Is(err, service.ErrNoHDParm):
			status = http.StatusConflict
		}
		return ctx.JSON(status, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error(), Data: err.Error()})
	}
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: state})
}
