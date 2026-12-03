package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The outputs captured on OpenZFS 2.1, 2.2 and 2.3 (testdata/zfs/openzfs-*, see the README there): the parsers read all three the same.
var openZFSVersions = []string{"2.1", "2.2", "2.3"}

func openZFS(t *testing.T, version, name string) string {
	t.Helper()
	return zfsFixture(t, filepath.Join("openzfs-"+version, name+".txt"))
}

func openZFSStatus(t *testing.T, version, name string) ZFSPool {
	t.Helper()
	zfsReset(t)
	pool := ZFSPool{Name: "p", DataErrors: -1}
	parseZpoolStatus(openZFS(t, version, name), &pool)
	return pool
}

func vdevNames(vdevs []ZFSVdev) string {
	names := []string{}
	for _, v := range vdevs {
		names = append(names, v.Name+":"+v.Kind)
	}
	return strings.Join(names, " ")
}

func TestOpenZFSLists(t *testing.T) {
	for _, v := range openZFSVersions {
		t.Run(v, func(t *testing.T) {
			if got := parseZpoolList(openZFS(t, v, "zpool_list_none")); got == nil || len(got) != 0 {
				t.Fatalf("no pool: %+v", got)
			}
			if got := parseZfsList(openZFS(t, v, "zfs_list_none")); got == nil || len(got) != 0 {
				t.Fatalf("no dataset: %+v", got)
			}
			pools := parseZpoolList(openZFS(t, v, "zpool_list_two"))
			if len(pools) != 2 || pools[0].Name != "mir" || pools[1].Name != "tank" || pools[1].Size != 2952790016 || pools[1].Health != "ONLINE" || pools[1].Capacity != 0 {
				t.Fatalf("%+v", pools)
			}
			degraded := parseZpoolList(openZFS(t, v, "zpool_list_degraded"))
			if len(degraded) != 2 || degraded[1].Health != "DEGRADED" || degraded[1].Allocated == 0 {
				t.Fatalf("%+v", degraded)
			}
			if got := parseZfsList(openZFS(t, v, "zfs_list_root_only")); len(got) != 1 || got[0].Name != "tank" || !got[0].Mounted {
				t.Fatalf("%+v", got)
			}
			ds := parseZfsList(openZFS(t, v, "zfs_list_datasets"))
			if len(ds) != 5 {
				t.Fatalf("%+v", ds)
			}
			data, secret, vol := ds[2], ds[3], ds[4]
			if data.Name != "tank/data" || data.Pool != "tank" || data.Used < 500<<20 || data.UsedBySnapshots == 0 || data.Mountpoint != "/tank/data" || !data.Mounted {
				t.Fatalf("%+v", data)
			}
			if secret.KeyStatus != "unavailable" || secret.Mounted || secret.Quota != 200<<20 {
				t.Fatalf("a locked dataset: %+v", secret)
			}
			if vol.Type != "volume" || vol.Mountpoint != "" || vol.Mounted || vol.Quota != 0 || vol.KeyStatus != "" {
				t.Fatalf("a volume has '-' for what it does not have: %+v", vol)
			}
			snaps := parseZfsSnapshots(openZFS(t, v, "zfs_list_snapshots"))
			if len(snaps) != 2 || snaps[0].Name != "two" || snaps[1].Name != "one" || snaps[1].Written < 500<<20 || snaps[0].Created < snaps[1].Created {
				t.Fatalf("newest first: %+v", snaps)
			}
		})
	}
}

func TestOpenZFSHealthyMirror(t *testing.T) {
	for _, v := range openZFSVersions {
		t.Run(v, func(t *testing.T) {
			p := openZFSStatus(t, v, "zpool_status_healthy_mirror")
			if !p.Known || p.State != "ONLINE" || p.DataErrors != 0 || p.Scan.Kind != "none" || vdevNames(p.Vdevs) != "mirror-0:mirror" || len(p.Vdevs[0].Children) != 2 {
				t.Fatalf("%+v", p)
			}
			if d := p.Vdevs[0].Children[1]; d.Name != "/vd/m2" || d.State != "ONLINE" || d.Read != 0 || d.Cksum != 0 {
				t.Fatalf("%+v", d)
			}
		})
	}
}

func TestOpenZFSScrubs(t *testing.T) {
	for _, v := range openZFSVersions {
		t.Run(v, func(t *testing.T) {
			s := openZFSStatus(t, v, "zpool_status_scrub_running").Scan
			// "no estimated completion time" (2.1, 2.3 here) or "00:00:40 to go" (2.2 here)
			if s.Kind != "scrub" || s.State != "running" || s.Percent <= 0 || s.Percent >= 100 || (s.Remaining != -1 && s.Remaining <= 0) || s.Started == 0 {
				t.Fatalf("running: %+v", s)
			}
			if s := openZFSStatus(t, v, "zpool_status_scrub_paused").Scan; s.Kind != "scrub" || s.State != "paused" {
				t.Fatalf("paused: %+v", s)
			}
			if s := openZFSStatus(t, v, "zpool_status_scrub_canceled").Scan; s.Kind != "scrub" || s.State != "canceled" || s.Ended == 0 {
				t.Fatalf("canceled: %+v", s)
			}
			if s := openZFSStatus(t, v, "zpool_status_scrub_done").Scan; s.Kind != "scrub" || s.State != "finished" || s.Repaired != "0B" || s.Errors != 0 || s.Ended == 0 || s.Duration < 0 {
				t.Fatalf("finished: %+v", s)
			}
		})
	}
}

func TestOpenZFSGroupsDegradedResilver(t *testing.T) {
	for _, v := range openZFSVersions {
		t.Run(v, func(t *testing.T) {
			p := openZFSStatus(t, v, "zpool_status_groups")
			if vdevNames(p.Vdevs) != "raidz1-0:raidz logs:group cache:group spares:group" || p.Vdevs[1].Children[0].Name != "/vd/l1" {
				t.Fatalf("%v", vdevNames(p.Vdevs))
			}
			if spare := p.Vdevs[3].Children[0]; spare.Name != "/vd/s1" || spare.State != "AVAIL" || spare.Read != -1 {
				t.Fatalf("a spare has no counters: %+v", spare)
			}

			p = openZFSStatus(t, v, "zpool_status_degraded_raidz")
			if p.State != "DEGRADED" || p.Vdevs[0].State != "DEGRADED" || p.Vdevs[0].Children[1].State != "OFFLINE" || p.Status == "" || p.Action == "" {
				t.Fatalf("%+v", p)
			}

			p = openZFSStatus(t, v, "zpool_status_resilver_running")
			if p.Scan.Kind != "resilver" || p.Scan.State != "running" || p.Scan.Percent <= 0 || p.Scan.Remaining != -1 {
				t.Fatalf("%+v", p.Scan)
			}
			replacing := p.Vdevs[0].Children[1]
			if replacing.Name != "replacing-1" || replacing.State != "DEGRADED" || len(replacing.Children) != 2 || replacing.Children[1].Note != "(resilvering)" {
				t.Fatalf("the old and the new disk under the replacing vdev: %+v", replacing)
			}

			if s := openZFSStatus(t, v, "zpool_status_resilver_done").Scan; s.Kind != "resilver" || s.State != "finished" || s.Ended == 0 {
				t.Fatalf("%+v", s)
			}

			p = openZFSStatus(t, v, "zpool_status_mirror_unavail")
			gone := p.Vdevs[0].Children[1]
			if p.State != "DEGRADED" || !strings.HasSuffix(p.See, "ZFS-8000-2Q") || gone.State != "UNAVAIL" || gone.Note != "was /vd/m2" || gone.Disk != "" {
				t.Fatalf("a disk that is gone: %+v / %+v", p, gone)
			}
		})
	}
}

// OpenZFS 2.1 to 2.3 have no <pool>/io kstat: the counters are those of each dataset, objset-0x<id>.
func TestOpenZFSIOFromDatasets(t *testing.T) {
	for _, v := range openZFSVersions {
		t.Run(v, func(t *testing.T) {
			zfsReset(t)
			proc := t.TempDir()
			dir := filepath.Join(proc, "mir")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			for file, fixture := range map[string]string{"objset-0x36": "objset_root", "objset-0x84": "objset_data", "state": "version"} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(openZFS(t, v, fixture)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			zfsNow = func() time.Time { return time.UnixMilli(1762309808123) }
			got := ZFSIO(proc)
			if len(got) != 1 || got[0].Pool != "mir" || got[0].At != 1762309808123 || got[0].ReadBytes != 209715200 || got[0].WriteBytes != 209715200 || got[0].WriteOps != 200 || got[0].ReadOps == 0 {
				t.Fatalf("the datasets of a pool summed: %+v", got)
			}
		})
	}
}
