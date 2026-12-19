package v2

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/external"
	"github.com/ReCasaOS/CasaOS-Common/utils/common_err"
	"github.com/ReCasaOS/CasaOS-Common/utils/jwt"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/config"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service"
	storage "github.com/ReCasaOS/CasaOS-LocalStorage/service/v2"
	"github.com/labstack/echo/v4"
)

// The pinned Common release does not yet expose its role lookup helper.
// Resolve the current role through the existing authenticated user-service API.
var mergeRoleClient = &http.Client{
	Timeout:       2 * time.Second,
	Transport:     &http.Transport{},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func mergeSettingsOwner(ctx echo.Context) bool {
	claims, ok := ctx.Get("user").(*jwt.Claims)
	if !ok || claims == nil || claims.ID <= 0 {
		return false
	}
	runtimePath := config.CommonInfo.RuntimePath
	address, err := os.ReadFile(filepath.Join(runtimePath, external.UserServiceAddressFilename))
	if err != nil {
		return false
	}
	endpoint, err := url.JoinPath(strings.TrimSpace(string(address)), "/v1/users/role", strconv.Itoa(claims.ID))
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx.Request().Context(), http.MethodGet, endpoint, nil)
	if err != nil || req.URL.Scheme != "http" || req.URL.User != nil {
		return false
	}
	ip := net.ParseIP(req.URL.Hostname())
	// Older service discovery files may use localhost. Resolve this literal
	// directly to loopback before sending the internal secret.
	if strings.EqualFold(req.URL.Hostname(), "localhost") {
		ip = net.IPv4(127, 0, 0, 1)
		req.URL.Host = net.JoinHostPort(ip.String(), req.URL.Port())
	}
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	authorization := external.InternalAuthorization(runtimePath)
	if authorization == "" {
		return false
	}
	req.Header.Set("Authorization", authorization)
	resp, err := mergeRoleClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var role struct {
		Success int    `json:"success"`
		Data    string `json:"data"`
	}
	return resp.StatusCode == http.StatusOK &&
		json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&role) == nil &&
		role.Success == common_err.SUCCESS && role.Data == "admin"
}

func (s *LocalStorage) GetMergeSettings(ctx echo.Context, id int) error {
	if !mergeSettingsOwner(ctx) {
		return echo.ErrForbidden
	}
	result, err := service.MyService.LocalStorage().GetMergeSettings(id)
	if err != nil {
		return mergeSettingsError(ctx, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s *LocalStorage) SetMergeSettings(ctx echo.Context, id int) error {
	if !mergeSettingsOwner(ctx) {
		return echo.ErrForbidden
	}
	var request struct {
		MinFreeSpaceBytes *int64 `json:"min_free_space_bytes"`
	}
	decoder := json.NewDecoder(ctx.Request().Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || request.MinFreeSpaceBytes == nil {
		return echo.ErrBadRequest
	}
	if err := decoder.Decode(new(interface{})); err != io.EOF {
		return echo.ErrBadRequest
	}
	result, err := service.MyService.LocalStorage().SetMergeSettings(id, *request.MinFreeSpaceBytes)
	if err != nil {
		return mergeSettingsError(ctx, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func mergeSettingsError(ctx echo.Context, err error) error {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, storage.ErrInvalidMinFreeSpace):
		status = http.StatusBadRequest
	case errors.Is(err, storage.ErrMergeSettingsNotFound):
		status = http.StatusNotFound
	case errors.Is(err, storage.ErrMergeSettingsUnavailable):
		status = http.StatusServiceUnavailable
	}
	return ctx.JSON(status, map[string]string{"message": err.Error()})
}
