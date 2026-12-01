package v1

import (
	"errors"
	"net/http"

	"github.com/ReCasaOS/CasaOS-Common/model"
	"github.com/ReCasaOS/CasaOS-Common/utils/common_err"
	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	model1 "github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service"
	"github.com/labstack/echo/v4"
	"go.uber.org/zap"
)

// lvmLSBLK is the lsblk tree, read now; a var for the tests.
var lvmLSBLK = func() []model1.LSBLKModel { return service.MyService.Disk().LSBLK(false) }

// lvmForgetLSBLK drops the kept lsblk tree, which an extension makes old; a var for the tests.
var lvmForgetLSBLK = func() { service.MyService.Disk().RemoveLSBLKCache() }

// GetLVM is the logical volumes and the room their groups have left. A box without LVM answers 200 with available false, so that the dashboard keeps quiet.
func GetLVM(ctx echo.Context) error {
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: service.LVMOverview(lvmLSBLK)})
}

// PostLVMExtend gives the logical volume in {"path": "/dev/mapper/..."} all the room its group has left and grows its filesystem; it can take minutes. It answers
// 400 for a path that is no logical volume of the box, and 409 with the reason as data (service.LVM*) for a volume the box does not extend.
func PostLVMExtend(ctx echo.Context) error {
	var request struct {
		Path string `json:"path"`
	}
	if err := ctx.Bind(&request); err != nil {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: common_err.GetMsg(common_err.INVALID_PARAMS)})
	}
	// the same mark as formatting, removing and the RAID changes: none of them starts on a device another one works on
	if _, ok := diskMap[request.Path]; ok {
		return ctx.JSON(http.StatusConflict, model.Result{Success: common_err.DISK_BUSYING, Message: common_err.GetMsg(common_err.DISK_BUSYING), Data: service.LVMBusy})
	}
	diskMap[request.Path] = "busying"
	defer delete(diskMap, request.Path)
	defer lvmForgetLSBLK()

	volume, err := service.ExtendLVMVolume(request.Path, lvmLSBLK)
	var refusal service.LVMRefusal
	switch {
	case err == nil:
		return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: volume})
	case errors.As(err, &refusal):
		return ctx.JSON(http.StatusConflict, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error(), Data: string(refusal)})
	case errors.Is(err, service.ErrLVMNoVolume):
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: err.Error(), Data: err.Error()})
	}
	logger.Error("error when extending a logical volume", zap.Error(err), zap.String("path", request.Path))
	return ctx.JSON(http.StatusInternalServerError, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error(), Data: err.Error()})
}
