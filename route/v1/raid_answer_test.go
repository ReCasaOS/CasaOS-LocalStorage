package v1

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ReCasaOS/CasaOS-LocalStorage/service"
	"github.com/labstack/echo/v4"
)

// A Btrfs mirror refused for lack of the kernel module is a refusal the person can act on, as a missing btrfs-progs is.
func TestAMissingBtrfsKernelAnswersConflict(t *testing.T) {
	for _, err := range []error{service.ErrNoBtrfsKernel, service.ErrNoBtrfsProgs} {
		rec := httptest.NewRecorder()
		ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/", nil), rec)
		_ = raidAnswer(ctx, err)
		if rec.Code != http.StatusConflict {
			t.Errorf("%v: status %d, want 409", err, rec.Code)
		}
	}
}
