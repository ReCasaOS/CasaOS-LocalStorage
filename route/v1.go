package route

import (
	"crypto/ecdsa"
	"net/http"
	"strconv"

	"github.com/ReCasaOS/CasaOS-Common/external"
	"github.com/ReCasaOS/CasaOS-Common/utils/jwt"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/config"
	v1 "github.com/ReCasaOS/CasaOS-LocalStorage/route/v1"
	echojwt "github.com/labstack/echo-jwt/v4"
	"github.com/labstack/echo/v4"
	echo_middleware "github.com/labstack/echo/v4/middleware"
)

func InitV1Router() http.Handler {
	// check if environment variable is set
	e := echo.New()
	e.Use((echo_middleware.CORSWithConfig(echo_middleware.CORSConfig{
		AllowOrigins:     []string{"*"},
		AllowMethods:     []string{echo.POST, echo.GET, echo.OPTIONS, echo.PUT, echo.DELETE},
		AllowHeaders:     []string{echo.HeaderAuthorization, echo.HeaderContentLength, echo.HeaderXCSRFToken, echo.HeaderContentType, echo.HeaderAccessControlAllowOrigin, echo.HeaderAccessControlAllowHeaders, echo.HeaderAccessControlAllowMethods, echo.HeaderConnection, echo.HeaderOrigin, echo.HeaderXRequestedWith},
		ExposeHeaders:    []string{echo.HeaderContentLength, echo.HeaderAccessControlAllowOrigin, echo.HeaderAccessControlAllowHeaders},
		MaxAge:           172800,
		AllowCredentials: true,
	})))

	e.Use(echo_middleware.Gzip())
	e.Use(echo_middleware.Recover())
	e.Use(echo_middleware.LoggerWithConfig(echo_middleware.LoggerConfig{Format: accessLogFormat}))

	v1Group := e.Group("/v1")

	v1Group.Use(echojwt.WithConfig(echojwt.Config{
		Skipper: func(c echo.Context) bool {
			return external.IsInternalRequest(c.RealIP(), c.Request().Header.Get(echo.HeaderAuthorization), config.CommonInfo.RuntimePath)
		},
		ParseTokenFunc: func(c echo.Context, token string) (interface{}, error) {
			valid, claims, err := jwt.Validate(token, func() (*ecdsa.PublicKey, error) { return external.GetPublicKey(config.CommonInfo.RuntimePath) })
			if err != nil || !valid {
				return nil, echo.ErrUnauthorized
			}

			c.Request().Header.Set("user_id", strconv.Itoa(claims.ID))

			return claims, nil
		},
		TokenLookupFuncs: []echo_middleware.ValuesExtractor{
			func(c echo.Context) ([]string, error) {
				// header or query: the raw header decides; the token in it bare or `Bearer <token>`
				if len(c.Request().Header.Get(echo.HeaderAuthorization)) > 0 {
					return []string{jwt.TokenFromAuthorization(c.Request().Header.Get(echo.HeaderAuthorization))}, nil
				}
				return []string{c.QueryParam("token")}, nil
			},
		},
	}))
	{
		v1DisksGroup := v1Group.Group("/disks")
		v1DisksGroup.Use()
		{

			v1DisksGroup.GET("", v1.GetDiskList)
			v1DisksGroup.GET("/usb", v1.GetDisksUSBList)
			v1DisksGroup.DELETE("/usb", v1.DeleteDiskUSB)
			v1DisksGroup.DELETE("", v1.DeleteDisksUmount)
			v1DisksGroup.GET("/size", v1.GetDiskSize)
			v1DisksGroup.GET("/health", v1.GetDisksHealth)
			v1DisksGroup.GET("/raid", v1.GetRAIDArrays)
			v1DisksGroup.POST("/raid", v1.PostRAIDArray)
			v1DisksGroup.POST("/raid/:name/disks", v1.PostRAIDDisk)
			v1DisksGroup.POST("/raid/:name/level", v1.PostRAIDLevel)
			v1DisksGroup.POST("/raid/:name/filesystem", v1.PostRAIDFilesystem)
			v1DisksGroup.DELETE("/raid/:name/disks/:member", v1.DeleteRAIDDisk)
			v1DisksGroup.DELETE("/raid/:name", v1.DeleteRAIDArray)
			v1DisksGroup.POST("/raid/:name/check", v1.PostRAIDCheck)
			v1DisksGroup.DELETE("/raid/:name/check", v1.DeleteRAIDCheck)
			v1DisksGroup.POST("/raid/:name/resync", v1.PostRAIDResync)
			v1DisksGroup.PUT("/raid/:name/schedule", v1.PutRAIDSchedule)
			v1DisksGroup.GET("/snapraid", v1.GetSnapRAID)
			v1DisksGroup.PUT("/snapraid", v1.PutSnapRAID)
			v1DisksGroup.DELETE("/snapraid", v1.DeleteSnapRAID)
			v1DisksGroup.DELETE("/snapraid/job", v1.DeleteSnapRAIDJob)
			v1DisksGroup.POST("/snapraid/:action", v1.PostSnapRAIDAction)
			v1DisksGroup.GET("/spindown", v1.GetSpindown)
			v1DisksGroup.PUT("/spindown", v1.PutSpindown)
			v1DisksGroup.GET("/zfs", v1.GetZFS)
			v1DisksGroup.GET("/zfs/snapshots", v1.GetZFSSnapshots)
			v1DisksGroup.GET("/zfs/io", v1.GetZFSIO)
			v1DisksGroup.GET("/lvm", v1.GetLVM)
			v1DisksGroup.POST("/lvm/extend", v1.PostLVMExtend)
			v1DisksGroup.GET("/unreadable", v1.GetUnreadableMounts)
		}

		v1StorageGroup := v1Group.Group("/storage")
		v1StorageGroup.Use()
		{
			v1StorageGroup.POST("", v1.PostAddStorage)

			v1StorageGroup.PUT("", v1.PutFormatStorage)
			v1StorageGroup.PUT("/rename", v1.PutRenameStorage)
			v1StorageGroup.PUT("/reserved", v1.PutExt4Reserved)

			v1StorageGroup.DELETE("", v1.DeleteStorage)
			v1StorageGroup.GET("", v1.GetStorageList)
		}
		v1USBGroup := v1Group.Group("/usb")
		v1USBGroup.Use()
		{
			v1USBGroup.PUT("/usb-auto-mount", v1.PutSystemUSBAutoMount) ///sys/usb/:status
			v1USBGroup.GET("/usb-auto-mount", v1.GetSystemUSBAutoMount) ///sys/usb/status
		}
	}

	return e
}
