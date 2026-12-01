# LVM fixtures

The outputs `service/lvm.go` is tested on. All are **captured**, none written by hand (2026-12-01): a volume group on a
loop device in a container, one 200 MiB ext4 volume `data` in a group of 796 MiB.

- `real_healthy_*`: room left in the group. Debian 12, lvm2 2.03.16.
- `real_halfway_*`: after `lvextend -l +100%FREE`, before `resize2fs`: the group is full, the filesystem still covers 200 MiB.
- `real_extended_*`: after `resize2fs`.
- `real_debian13_*`: the healthy state on Debian 13, lvm2 2.03.31, which adds `"log": []` beside the report.
- `real_none_*`: lvm2 installed and no volume group, from a real box (Ubuntu 22.04 on a software RAID).

Commands: `vgs --reportformat json --units b --nosuffix -o vg_name,vg_size,vg_free,vg_attr`,
`lvs --reportformat json --units b --nosuffix -o lv_name,vg_name,lv_dm_path,lv_size,lv_attr,lv_layout,lv_role`, `dumpe2fs -h`.
Ubuntu 22.04 (lvm2 2.03.11) and 24.04 (2.03.16) gave the same JSON as Debian 12.

**Not captured**: a thin, snapshot, mirrored or cached volume, and a partial or exported group. The kernel of the capture
had no snapshot or thin target; the layouts, roles and attributes the tests use for them are from lvs(8) and vgs(8).
