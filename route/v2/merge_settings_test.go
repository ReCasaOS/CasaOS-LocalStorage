package v2

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/ReCasaOS/CasaOS-Common/external"
	"github.com/ReCasaOS/CasaOS-Common/utils/jwt"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/config"
	"github.com/labstack/echo/v4"
)

func TestMergeSettingsOwner(t *testing.T) {
	runtime := t.TempDir()
	previous := config.CommonInfo.RuntimePath
	config.CommonInfo.RuntimePath = runtime
	t.Cleanup(func() { config.CommonInfo.RuntimePath = previous })
	if err := os.WriteFile(filepath.Join(runtime, external.InternalSecretFilename), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	role := "admin"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/users/role/7" || r.Header.Get("Authorization") == "" {
			t.Errorf("unexpected role request %s", r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprintf(w, `{"success":200,"data":%q}`, role)
	}))
	defer server.Close()
	if err := os.WriteFile(filepath.Join(runtime, external.UserServiceAddressFilename), []byte(server.URL), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/", nil), httptest.NewRecorder())
	ctx.Request().Header.Set("user_id", "7")
	if mergeSettingsOwner(ctx) {
		t.Fatal("spoofed header authorized")
	}
	ctx.Set("user", &jwt.Claims{ID: 7})
	if !mergeSettingsOwner(ctx) {
		t.Fatal("verified administrator rejected")
	}
	role = "user"
	if mergeSettingsOwner(ctx) {
		t.Fatal("ordinary account authorized")
	}
}
