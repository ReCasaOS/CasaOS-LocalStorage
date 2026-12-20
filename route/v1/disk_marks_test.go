package v1

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/utils/common_err"
	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	model1 "github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/config"
	"github.com/labstack/echo/v4"
)

// marks is the disks marked busy now.
func marks() []string {
	holdDisksLock.Lock()
	defer holdDisksLock.Unlock()
	return slices.Sorted(maps.Keys(diskMap))
}

// waitingStubDisk knows no disk, and keeps the request that asks for one waiting until the test lets it go on.
type waitingStubDisk struct {
	stubDisk
	entered chan<- string
	goOn    <-chan struct{}
}

func (s waitingStubDisk) look() {
	select {
	case <-s.goOn:
	case s.entered <- "entered":
		<-s.goOn
	}
}

func (s waitingStubDisk) GetDiskInfo(string) model1.LSBLKModel { s.look(); return model1.LSBLKModel{} }
func (s waitingStubDisk) LSBLK(bool) []model1.LSBLKModel       { s.look(); return nil }
func (s waitingStubDisk) RemoveLSBLKCache()                    {}

// Two requests for one disk at the same instant: one goes on to look at the disk, the other is told that it is busy.
func TestOfTwoRequestsForOneDiskOnlyOneGoesOn(t *testing.T) {
	logger.LogInitConsoleOnly()
	saved := config.AppInfo.DBPath
	config.AppInfo.DBPath = t.TempDir() // no SnapRAID here
	t.Cleanup(func() { config.AppInfo.DBPath = saved })

	for name, c := range map[string]struct {
		handler echo.HandlerFunc
		body    string
	}{
		"add a storage":    {PostAddStorage, `{"path": "/dev/sdb", "name": "Data", "format": true}`},
		"format a storage": {PutFormatStorage, `{"path": "/dev/sdb"}`},
		"remove a storage": {DeleteStorage, `{"path": "/dev/sdb", "volume": "/media/Data"}`},
		"remove a disk":    {DeleteDisksUmount, `{"path": "/dev/sdb"}`},
		"make an array":    {PostRAIDArray, `{"name": "Data", "confirm": "Data", "level": "raid1", "disks": ["/dev/sdb", "/dev/sdc"]}`},
	} {
		t.Run(name, func(t *testing.T) {
			events, goOn, start := make(chan string), make(chan struct{}), make(chan struct{})
			useStubDisk(t, waitingStubDisk{entered: events, goOn: goOn})
			var requests sync.WaitGroup
			letGo := sync.OnceFunc(func() { close(goOn); requests.Wait() })
			t.Cleanup(letGo) // before the stub is taken away

			for range 2 {
				requests.Go(func() {
					request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(c.body))
					request.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
					rec := httptest.NewRecorder()
					<-start
					if err := c.handler(echo.New().NewContext(request, rec)); err != nil {
						t.Error(err)
					}
					select {
					case <-goOn:
					case events <- rec.Body.String():
					}
				})
			}
			close(start)

			entered, answers := 0, []string{}
			for range 2 {
				select {
				case event := <-events:
					if event == "entered" {
						entered++
					} else {
						answers = append(answers, event)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("a request neither went on nor answered")
				}
			}
			if entered != 1 || len(answers) != 1 || !strings.Contains(answers[0], common_err.GetMsg(common_err.DISK_BUSYING)) {
				t.Errorf("%d requests went on, the answers are %q; want one of each, the answer busy", entered, answers)
			}
			letGo()
			if left := marks(); len(left) != 0 {
				t.Errorf("disks still marked: %v", left)
			}
		})
	}
}

// Formatting lets its disk go early when it fails, then once more as it returns: by then the mark may be another request's.
func TestLettingADiskGoTwiceLeavesTheMarkOfTheNextRequest(t *testing.T) {
	first, _ := holdDisks("/dev/sdb")
	first()
	second, ok := holdDisks("/dev/sdb")
	if !ok {
		t.Fatal("the disk was not let go")
	}
	t.Cleanup(second)
	first()
	if !slices.Contains(marks(), "/dev/sdb") {
		t.Error("the mark of the second request was taken away")
	}
}
