package v2

import (
	"net/http"
	"strconv"

	"github.com/ReCasaOS/CasaOS-Common/external"
	"github.com/ReCasaOS/CasaOS-Common/utils/jwt"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/config"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service"
	storage "github.com/ReCasaOS/CasaOS-LocalStorage/service/v2"
	"github.com/labstack/echo/v4"
)

func appDataOwner(ctx echo.Context) bool {
	// Use the verified access-token claims, never a caller-controlled user_id
	// header. Internal requests that skip JWT validation cannot use this API.
	claims, ok := ctx.Get("user").(*jwt.Claims)
	if !ok || claims == nil || claims.ID <= 0 {
		return false
	}
	role, gone, known := external.Account(config.CommonInfo.RuntimePath, strconv.Itoa(claims.ID))
	return known && !gone && role == "admin"
}

func (s *LocalStorage) GetAppData(ctx echo.Context) error {
	if !appDataOwner(ctx) {
		return echo.ErrForbidden
	}
	return ctx.JSON(http.StatusOK, service.MyService.LocalStorage().InspectAppData(ctx.Request().Context()))
}

func (s *LocalStorage) ValidateAppData(ctx echo.Context) error {
	if !appDataOwner(ctx) {
		return echo.ErrForbidden
	}
	var proposal storage.AppDataProposal
	if err := ctx.Bind(&proposal); err != nil {
		return echo.ErrBadRequest
	}
	return ctx.JSON(http.StatusOK, service.MyService.LocalStorage().PreviewAppData(ctx.Request().Context(), proposal))
}
