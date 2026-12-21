package v1

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	model1 "github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/config"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service"
	"github.com/labstack/echo/v4"
)

// removeStubDisk unmounts and forgets, and records it.
type removeStubDisk struct{ eraseStubDisk }

func (s removeStubDisk) UmountPointAndRemoveDir(m model1.LSBLKModel) error {
	*s.did = append(*s.did, "unmount "+m.Path)
	return nil
}

func (s removeStubDisk) DeleteMountPointFromDB(_, mountPoint string) error {
	*s.did = append(*s.did, "forget "+mountPoint)
	return nil
}

type recordedShares struct{ did *[]string }

func (s recordedShares) DeleteShare(id string) error {
	*s.did = append(*s.did, "unshare "+id)
	return nil
}

type recordedNotify chan string

func (n recordedNotify) SendNotify(name string, _ map[string]interface{}) error {
	n <- name
	return nil
}

// Removing one storage leaves the other storages of its disk mounted and shared.
func TestRemovingAStorageLeavesTheOtherOnesOfItsDisk(t *testing.T) {
	logger.LogInitConsoleOnly()
	saved := config.AppInfo.DBPath
	config.AppInfo.DBPath = t.TempDir() // no SnapRAID
	t.Cleanup(func() { config.AppInfo.DBPath = saved })
	disk := wholeDisk("/dev/sdf", "", part("/dev/sdf1", "ext4", "/media/A"), part("/dev/sdf2", "btrfs", "/media/B"))
	info := map[string]model1.LSBLKModel{"/dev/sdf": disk, "/dev/sdf1": disk.Children[0], "/dev/sdf2": disk.Children[1]}
	remove := func(body string) (int, []string) {
		did := []string{}
		notified := make(recordedNotify, 1)
		service.MyService = stubServices{disk: removeStubDisk{eraseStubDisk{info: info, did: &did}}, shares: recordedShares{&did}, notify: notified}
		t.Cleanup(func() { service.MyService = nil })
		request := httptest.NewRequest(http.MethodDelete, "/v1/storage", strings.NewReader(body))
		request.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		if err := DeleteStorage(echo.New().NewContext(request, rec)); err != nil {
			t.Fatal(err)
		}
		if rec.Code == http.StatusOK {
			<-notified // the notice is sent aside: wait for it before the services are put back
		}
		return rec.Code, did
	}

	code, did := remove(`{"path":"/dev/sdf2","volume":"/media/B"}`)
	if want := []string{"unmount /dev/sdf2", "unshare /media/B", "forget /media/B"}; code != http.StatusOK || !slices.Equal(did, want) {
		t.Errorf("%d, did %v; want %v", code, did, want)
	}
	for name, body := range map[string]string{
		"its disk, which holds another storage": `{"path":"/dev/sdf","volume":"/media/B"}`,
		"a list older than the box":             `{"path":"/dev/sdf1","volume":"/media/B"}`,
	} {
		if code, did := remove(body); code != http.StatusConflict || len(did) != 0 {
			t.Errorf("%s: %d, did %v; want it refused, nothing done", name, code, did)
		}
	}
}
