# ZFS fixtures

The outputs of `zpool` and `zfs` the parsers in `service/zfs.go` are tested on.

- `openzfs-2.1/`, `openzfs-2.2/`, `openzfs-2.3/`: **captured on real kernels**, 2026-12-03, in virtual machines (Ubuntu 22.04 with
  OpenZFS 2.1.5, Ubuntu 24.04 with 2.2.2, Debian 13 with 2.3.9; `version.txt` in each), with the commands LocalStorage runs. The pools
  are made on sparse files (`/vd/...`), not disks, so no row has a disk name: a raidz `tank` and a mirror `mir`; no pool, one, two;
  datasets with a volume and a locked encrypted dataset; snapshots; a scrub running, paused, canceled and done; logs, cache and a
  spare; a disk taken offline; a resilver running and done; a mirror whose disk is gone. `objset_*.txt` are the kstat counters of the
  datasets of `mir`: OpenZFS 2.1 to 2.3 have no `<pool>/io` kstat.
- `real_*`: **captured by a user on a real box** (se3, ReCasaOS/CasaOS discussion 66, 2026-11-09: OpenZFS 2.4.1, Ubuntu 26.04):
  `zpool list -H -p`, `zfs list -H -p` and the text of `zpool status -p -P` of a healthy mirror whose pool does not have all
  features enabled. In the pasted `zpool status` the indentation of the tree was lost by the forum, so `real_zpool_status_features.txt`
  has the words and numbers as pasted with the tab and two-space indentation `zpool` prints put back.
- The other files are **written from the OpenZFS documentation and man pages**: their tests check exact values (a disk by its id,
  an estimate, two data errors) the captures above do not have. `kstat_io.txt` is the `<pool>/io` of OpenZFS before 2.1.
