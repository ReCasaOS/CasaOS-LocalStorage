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

// noLSBLK takes the box's own lsblk away from the handlers, and counts how often the kept tree is dropped.
func noLSBLK(t *testing.T) *int {
	t.Helper()
	forgotten := 0
	lsblk, forget := lvmLSBLK, lvmForgetLSBLK
	lvmLSBLK = func() []model1.LSBLKModel { return nil }
	lvmForgetLSBLK = func() { forgotten++ }
	t.Cleanup(func() { lvmLSBLK, lvmForgetLSBLK = lsblk, forget })
	return &forgotten
}

func lvmExtend(t *testing.T, body string) (int, map[string]interface{}) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/disks/lvm/extend", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	if err := PostLVMExtend(echo.New().NewContext(req, rec)); err != nil {
		t.Fatal(err)
	}
	var answer map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("%s: %v", rec.Body.String(), err)
	}
	return rec.Code, answer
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

// What does not name a device is 400, whatever it looks like, and nothing is read for it.
func TestPostLVMExtendOfWhatIsNoDevice(t *testing.T) {
	noLSBLK(t)
	for _, body := range []string{`{"path": "--help"}`, `{"path": "."}`, `{"path": "/mnt/nfs/x"}`, `{}`, `{"path": 3}`} {
		if code, answer := lvmExtend(t, body); code != http.StatusBadRequest {
			t.Errorf("%s: %d %v", body, code, answer)
		}
	}
}

// A device that is being formatted, removed or changed is not extended meanwhile: 409, with the word the dashboard knows.
func TestPostLVMExtendOfABusyDevice(t *testing.T) {
	forgotten := noLSBLK(t)
	diskMap["/dev/mapper/vg-data"] = "busying"
	t.Cleanup(func() { delete(diskMap, "/dev/mapper/vg-data") })
	code, answer := lvmExtend(t, `{"path": "/dev/mapper/vg-data"}`)
	if code != http.StatusConflict || answer["data"] != "busy" {
		t.Errorf("%d %v", code, answer)
	}
	// the mark of the other operation stays, and nothing was done that makes the kept lsblk tree old
	if _, ok := diskMap["/dev/mapper/vg-data"]; !ok || *forgotten != 0 {
		t.Errorf("mark gone or tree dropped (%d)", *forgotten)
	}
}

// An extension leaves no mark behind, and drops the kept lsblk tree.
func TestPostLVMExtendCleansUp(t *testing.T) {
	forgotten := noLSBLK(t)
	lvmExtend(t, `{"path": "/mnt/x"}`) // refused before the box reads anything, so the test does not depend on the LVM of where it runs
	if _, ok := diskMap["/mnt/x"]; ok || *forgotten != 1 {
		t.Errorf("mark left or tree kept (%d)", *forgotten)
	}
}
