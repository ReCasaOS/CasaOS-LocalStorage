package route

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ReCasaOS/CasaOS-Common/external"
	"github.com/ReCasaOS/CasaOS-Common/utils/jwt"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/config"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/sqlite"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service/model"
	storage "github.com/ReCasaOS/CasaOS-LocalStorage/service/v2"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service/v2/wrapper"
)

type mergeSettingsTestServices struct {
	service.Services
	local *storage.LocalStorageService
}

func (s mergeSettingsTestServices) LocalStorage() *storage.LocalStorageService { return s.local }

// The access token bare (as the dashboard sends it) or as `Bearer <token>`; another scheme, or
// the scheme alone, is no token. v1: header or ?token=, the raw header decides. Past the token, a
// path that is no route answers 404: what is checked here is the token alone.
func TestTheAccessTokenIsTakenBareOrAsBearer(t *testing.T) {
	runtime := t.TempDir()
	previous := config.CommonInfo.RuntimePath
	config.CommonInfo.RuntimePath = runtime
	t.Cleanup(func() { config.CommonInfo.RuntimePath = previous })
	if err := os.WriteFile(filepath.Join(runtime, external.InternalSecretFilename), []byte("s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	privateKey, publicKey, err := jwt.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	jwks, err := jwt.GenerateJwksJSON(publicKey)
	if err != nil {
		t.Fatal(err)
	}
	userService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/users/role/") {
			if r.Header.Get("Authorization") != external.InternalAuthorization(runtime) {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/v1/users/role/1" {
				_, _ = w.Write([]byte(`{"success":200,"data":"admin"}`))
			} else {
				_, _ = w.Write([]byte(`{"success":200,"data":"user"}`))
			}
			return
		}
		jwt.JWKSHandler(jwks).ServeHTTP(w, r)
	}))
	defer userService.Close()
	if err := os.WriteFile(filepath.Join(runtime, external.UserServiceAddressFilename), []byte(userService.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	token, err := jwt.GetAccessToken("admin", privateKey, 1)
	if err != nil {
		t.Fatal(err)
	}

	v1, v2 := InitV1Router(), InitV2Router()
	for _, c := range []struct {
		name, authorization, query string
		v2                         bool
		passes                     bool
	}{
		{"v1 bare", token, "", false, true},
		{"v1 Bearer", "Bearer " + token, "", false, true},
		{"v1 bearer", "bearer " + token, "", false, true},
		{"v1 Basic", "Basic " + token, "", false, false},
		{"v1 the scheme alone", "Bearer", "", false, false},
		{"v1 ?token= without a header", "", token, false, true},
		{"v1 the scheme alone and ?token=: the header decides", "Bearer", token, false, false},
		{"v2 bare", token, "", true, true},
		{"v2 Bearer", "Bearer " + token, "", true, true},
		{"v2 Basic", "Basic " + token, "", true, false},
		{"v2 the scheme alone", "Bearer", "", true, false},
	} {
		target, router := "/v1/disks/nothing-here", v1
		if c.v2 {
			target, router = "/v2/local_storage/nothing-here", v2
		}
		if c.query != "" {
			target += "?token=" + c.query
		}
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.RemoteAddr = "203.0.113.5:40000"
		if c.authorization != "" {
			request.Header.Set("Authorization", c.authorization)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		if passed := recorder.Code != http.StatusUnauthorized; passed != c.passes {
			t.Errorf("%s: %d, passes %v, want %v", c.name, recorder.Code, passed, c.passes)
		}
	}

	// Exercise the real v2 middleware, OpenAPI validation and role lookup.
	ordinary, err := jwt.GetAccessToken("ordinary", privateKey, 2)
	if err != nil {
		t.Fatal(err)
	}
	db := sqlite.GetDBByFile(filepath.Join(t.TempDir(), "storage.db"))
	previousService := service.MyService
	service.MyService = mergeSettingsTestServices{local: storage.NewLocalStorageService(db, wrapper.NewMountInfo())}
	t.Cleanup(func() { service.MyService = previousService })
	if err := db.Create(&model.Merge{FSType: "fuse.mergerfs", MountPoint: "/media/Pool"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, method, auth, path, body string
		want                           int
	}{
		{"anonymous", "GET", "", "/1/settings", "", 401},
		{"ordinary read", "GET", ordinary, "/1/settings", "", 403},
		{"ordinary write", "PUT", ordinary, "/1/settings", `{"min_free_space_bytes":1048576}`, 403},
		{"owner read", "GET", token, "/1/settings", "", 200},
		{"owner unknown", "GET", token, "/999/settings", "", 404},
		{"owner invalid pool", "GET", token, "/0/settings", "", 400},
		{"owner unavailable", "PUT", token, "/1/settings", `{"min_free_space_bytes":1048576}`, 503},
		{"owner negative", "PUT", token, "/1/settings", `{"min_free_space_bytes":-1}`, 400},
		{"owner fractional", "PUT", token, "/1/settings", `{"min_free_space_bytes":1.5}`, 400},
		{"owner injected option", "PUT", token, "/1/settings", `{"min_free_space_bytes":1,"options":"moveonenospc=false"}`, 400},
		{"owner invalid unit", "PUT", token, "/1/settings", `{"min_free_space_bytes":"50G"}`, 400},
		{"owner null", "PUT", token, "/1/settings", `{"min_free_space_bytes":null}`, 400},
		{"owner overflow", "PUT", token, "/1/settings", `{"min_free_space_bytes":9007199254740992}`, 400},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, "/v2/local_storage/merge"+c.path, strings.NewReader(c.body))
			req.RemoteAddr = "203.0.113.5:40000"
			req.Header.Set("Authorization", c.auth)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("user_id", "1")
			recorder := httptest.NewRecorder()
			v2.ServeHTTP(recorder, req)
			if recorder.Code != c.want {
				t.Fatalf("status %d, want %d: %s", recorder.Code, c.want, recorder.Body.String())
			}
		})
	}
}
