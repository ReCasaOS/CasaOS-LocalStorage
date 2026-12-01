package v1

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	model1 "github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/labstack/echo/v4"
)

func noLSBLK(t *testing.T) {
	t.Helper()
	saved := lvmLSBLK
	lvmLSBLK = func() []model1.LSBLKModel { return nil }
	t.Cleanup(func() { lvmLSBLK = saved })
}

// Where the tests run there is no volume group to read (no LVM, or no right to read it): the answer is a quiet 200 with an empty list, not an error.
func TestGetLVMWithoutLVM(t *testing.T) {
	noLSBLK(t)
	code, answer := zfsCall(t, GetLVM, "/v1/disks/lvm")
	data, _ := answer["data"].(map[string]interface{})
	if volumes, ok := data["volumes"].([]interface{}); code != http.StatusOK || !ok || len(volumes) != 0 {
		t.Fatalf("%d %v", code, answer)
	}
}

// A path that is no logical volume is never extended, whatever it looks like.
func TestPostLVMExtendOfWhatIsNoVolume(t *testing.T) {
	noLSBLK(t)
	for _, body := range []string{`{"path": "/dev/null"}`, `{"path": "--help"}`, `{}`, `{"path": 3}`} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/disks/lvm/extend", strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		if err := PostLVMExtend(echo.New().NewContext(req, rec)); err != nil {
			t.Fatal(err)
		}
		var answer map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code < 400 {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
}
