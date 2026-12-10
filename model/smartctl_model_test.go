package model

import (
	"encoding/json"
	"strings"
	"testing"
)

const smartctlSATAPassed = `{"json_format_version":[1,0],"smartctl":{"version":[7,3],"svn_revision":"5338","platform_info":"x86_64-linux-6.1.0-18-amd64","build_info":"(local build)","argv":["smartctl","-a","-n","standby","/dev/sda","-j"],"exit_status":0},"device":{"name":"/dev/sda","info_name":"/dev/sda [SAT]","type":"sat","protocol":"ATA"},"model_family":"Western Digital Red","model_name":"WDC WD40EFRX-68N32N0","serial_number":"WD-WCC7K1234567","firmware_version":"82.00A82","user_capacity":{"blocks":7814037168,"bytes":4000787030016},"smart_status":{"passed":true},"power_on_time":{"hours":21345},"power_cycle_count":57,"temperature":{"current":34}}`

const smartctlSATAFailed = `{"json_format_version":[1,0],"smartctl":{"version":[7,3],"svn_revision":"5338","platform_info":"x86_64-linux-6.1.0-18-amd64","build_info":"(local build)","argv":["smartctl","-a","-n","standby","/dev/sdb","-j"],"exit_status":8},"device":{"name":"/dev/sdb","info_name":"/dev/sdb [SAT]","type":"sat","protocol":"ATA"},"model_name":"ST3000DM001-1CH166","serial_number":"Z1F3ABCD","firmware_version":"CC29","user_capacity":{"blocks":5860533168,"bytes":3000592982016},"smart_status":{"passed":false},"power_on_time":{"hours":48211},"power_cycle_count":122,"temperature":{"current":41}}`

// smartctl 7.x on a Proxmox/QEMU virtual disk: no smart_status object at all.
const smartctlQEMU = `{"json_format_version":[1,0],"smartctl":{"version":[7,3],"svn_revision":"5338","platform_info":"x86_64-linux-6.8.12-4-pve","build_info":"(local build)","argv":["smartctl","-a","-n","standby","/dev/sda","-j"],"exit_status":4,"messages":[{"string":"Device does not support SMART","severity":"warning"}]},"device":{"name":"/dev/sda","info_name":"/dev/sda","type":"scsi","protocol":"SCSI"},"vendor":"QEMU","product":"QEMU HARDDISK","model_name":"QEMU HARDDISK","revision":"2.5+","scsi_version":"SPC-3","user_capacity":{"blocks":25165824,"bytes":12884901888},"logical_block_size":512,"device_type":{"scsi_terminology":"Peripheral Device Type [PDT]","scsi_value":0,"name":"disk"},"local_time":{"time_t":1757145600,"asctime":"Sat Sep  6 10:00:00 2026 CEST"},"temperature":{"current":0}}`

const smartctlOpenFailed = `{"json_format_version":[1,0],"smartctl":{"version":[7,3],"svn_revision":"5338","platform_info":"x86_64-linux-6.1.0-18-amd64","build_info":"(local build)","argv":["smartctl","-a","-n","standby","/dev/sdc","-j"],"exit_status":2,"messages":[{"string":"Smartctl open device: /dev/sdc failed: No such device","severity":"error"}]}}`

const smartctlStandby = `{"json_format_version":[1,0],"smartctl":{"version":[7,3],"svn_revision":"5338","platform_info":"x86_64-linux-6.1.0-18-amd64","build_info":"(local build)","argv":["smartctl","-a","-n","standby","/dev/sdd","-j"],"exit_status":2,"messages":[{"string":"Device is in STANDBY mode, exit(2)","severity":"info"}]},"device":{"name":"/dev/sdd","info_name":"/dev/sdd [SAT]","type":"sat","protocol":"ATA"},"model_name":"WDC WD40EFRX-68N32N0","serial_number":"WD-WCC7K7654321","firmware_version":"82.00A82"}`

func TestSmartHealth(t *testing.T) {
	cases := []struct {
		name, raw, want string
	}{
		{"sata passed", smartctlSATAPassed, SmartHealthPassed},
		{"sata failed", smartctlSATAFailed, SmartHealthFailed},
		{"qemu virtual disk without smart_status", smartctlQEMU, SmartHealthUnavailable},
		{"empty struct (smartctl missing or no output)", "{}", SmartHealthUnavailable},
		{"device open failed", smartctlOpenFailed, SmartHealthUnavailable},
		{"standby", smartctlStandby, SmartHealthUnavailable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var m SmartctlA
			if err := json.Unmarshal([]byte(c.raw), &m); err != nil {
				t.Fatal(err)
			}
			if got := m.SmartHealth(); got != c.want {
				t.Fatalf("SmartHealth() = %q, want %q", got, c.want)
			}
		})
	}
	if got := (SmartctlA{}).SmartHealth(); got != SmartHealthUnavailable {
		t.Fatalf("zero value SmartHealth() = %q, want %q", got, SmartHealthUnavailable)
	}
}

func TestAggregateSmartHealth(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want string
	}{
		{"no disks", nil, SmartHealthUnavailable},
		{"only unavailable (VM)", []string{SmartHealthUnavailable}, SmartHealthUnavailable},
		{"passed and unavailable", []string{SmartHealthUnavailable, SmartHealthPassed}, SmartHealthPassed},
		{"one failed among passed", []string{SmartHealthPassed, SmartHealthFailed, SmartHealthPassed}, SmartHealthFailed},
		{"failed and unavailable", []string{SmartHealthUnavailable, SmartHealthFailed}, SmartHealthFailed},
	}
	for _, c := range cases {
		if got := AggregateSmartHealth(c.in...); got != c.want {
			t.Errorf("%s: AggregateSmartHealth(%v) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// Trimmed from real smartctl -j -a output (smartctl 7.0; the testdata of AnalogJ/scrutiny, MIT):
// an ATA hard disk, an NVMe drive with media errors, and a SAT report (the way USB bridges are
// read) that gives the attributes but no smart_status.
const smartctlATAAttributes = `{"json_format_version":[1,0],"smartctl":{"version":[7,0],"svn_revision":"4883","platform_info":"x86_64-linux-4.19.128-flatcar","build_info":"(local build)","argv":["smartctl","-j","-a","/dev/sdb"],"exit_status":0},"device":{"name":"/dev/sdb","info_name":"/dev/sdb [SAT]","type":"sat","protocol":"ATA"},"model_name":"WDC WD140EDFZ-11A0VA0","serial_number":"9RK1XXXX","rotation_rate":5400,"smart_status":{"passed":true},"temperature":{"current":32},"ata_smart_attributes":{"table":[{"id":5,"name":"Reallocated_Sector_Ct","value":100,"worst":100,"thresh":1,"when_failed":"","flags":{"value":51,"string":"PO--CK ","prefailure":true,"updated_online":true,"performance":false,"error_rate":false,"event_count":true,"auto_keep":true},"raw":{"value":0,"string":"0"}},{"id":9,"name":"Power_On_Hours","value":100,"worst":100,"thresh":0,"when_failed":"","flags":{"value":18,"string":"-O--C- ","prefailure":false,"updated_online":true,"performance":false,"error_rate":false,"event_count":true,"auto_keep":false},"raw":{"value":1730,"string":"1730"}},{"id":194,"name":"Temperature_Celsius","value":51,"worst":51,"thresh":0,"when_failed":"","flags":{"value":2,"string":"-O---- ","prefailure":false,"updated_online":true,"performance":false,"error_rate":false,"event_count":false,"auto_keep":false},"raw":{"value":163210330144,"string":"32 (Min/Max 24/38)"}},{"id":197,"name":"Current_Pending_Sector","value":100,"worst":100,"thresh":0,"when_failed":"","flags":{"value":34,"string":"-O---K ","prefailure":false,"updated_online":true,"performance":false,"error_rate":false,"event_count":false,"auto_keep":true},"raw":{"value":0,"string":"0"}},{"id":198,"name":"Offline_Uncorrectable","value":100,"worst":100,"thresh":0,"when_failed":"","flags":{"value":8,"string":"---R-- ","prefailure":false,"updated_online":false,"performance":false,"error_rate":true,"event_count":false,"auto_keep":false},"raw":{"value":0,"string":"0"}}]}}`
const smartctlNVMeMediaErrors = `{"json_format_version":[1,0],"smartctl":{"version":[7,0],"svn_revision":"4883","platform_info":"x86_64-linux-5.13.0-40-generic","build_info":"(local build)","argv":["smartctl","-x","-j","/dev/nvme0"],"exit_status":0},"device":{"name":"/dev/nvme0","info_name":"/dev/nvme0","type":"nvme","protocol":"NVMe"},"model_name":"Samsung SSD 970 EVO 500GB","serial_number":"S466NX0M776250H","smart_status":{"passed":true,"nvme":{"value":0}},"nvme_smart_health_information_log":{"critical_warning":0,"temperature":35,"available_spare":99,"available_spare_threshold":10,"percentage_used":3,"data_units_read":17176794,"data_units_written":65602088,"host_reads":118020838,"host_writes":874050000,"controller_busy_time":7601,"power_cycles":25,"power_on_hours":12798,"unsafe_shutdowns":10,"media_errors":7,"num_err_log_entries":62,"warning_temp_time":0,"critical_comp_time":0,"temperature_sensors":[35,39]},"temperature":{"current":35}}`
const smartctlUSBNoStatus = `{"json_format_version":[1,0],"smartctl":{"version":[7,0],"svn_revision":"4883","platform_info":"x86_64-linux-5.4.6-arch3-1","build_info":"(local build)","argv":["smartctl","-jA","/dev/sdc"],"exit_status":0},"device":{"name":"/dev/sdc","info_name":"/dev/sdc [SAT]","type":"sat","protocol":"ATA"},"temperature":{"current":29},"ata_smart_attributes":{"table":[{"id":5,"name":"Reallocated_Sector_Ct","value":100,"worst":100,"thresh":36,"when_failed":"","flags":{"value":51,"string":"PO--CK ","prefailure":true,"updated_online":true,"performance":false,"error_rate":false,"event_count":true,"auto_keep":true},"raw":{"value":0,"string":"0"}},{"id":197,"name":"Current_Pending_Sector","value":100,"worst":100,"thresh":0,"when_failed":"","flags":{"value":18,"string":"-O--C- ","prefailure":false,"updated_online":true,"performance":false,"error_rate":false,"event_count":true,"auto_keep":false},"raw":{"value":0,"string":"0"}},{"id":198,"name":"Offline_Uncorrectable","value":100,"worst":100,"thresh":0,"when_failed":"","flags":{"value":16,"string":"----C- ","prefailure":false,"updated_online":false,"performance":false,"error_rate":false,"event_count":true,"auto_keep":false},"raw":{"value":0,"string":"0"}}]}}`

// A real NVMe drive with a critical warning (SAMSUNG MZWLL3T2HAJQ, smartctl 7.3, serial redacted
// there), trimmed from testdata/nvme-null-SAMSUNG_MZWLL3T2HAJQ-00005-nvme0.json of
// prometheus-community/smartctl_exporter (Apache-2.0). smartctl itself says passed false and sets
// the failing exit bit as soon as critical_warning is not 0.
const smartctlNVMeCriticalWarning = `{"json_format_version":[1,0],"smartctl":{"version":[7,3],"platform_info":"REDACTED","build_info":"REDACTED","argv":["smartctl","--json","--info","--health","--attributes","--tolerance=verypermissive","--nocheck=standby","--format=brief","--log=error","/dev/nvme0"],"exit_status":8},"device":{"info_name":"/dev/nvme0","name":"/dev/nvme0","protocol":"NVMe","type":"nvme"},"model_name":"SAMSUNG MZWLL3T2HAJQ-00005","serial_number":"REDACTED","smart_status":{"nvme":{"media_read_only":false,"other":0,"persistent_memory_region_unreliable":false,"reliability_degraded":false,"spare_below_threshold":false,"temperature_above_or_below_threshold":false,"value":16,"volatile_memory_backup_failed":true},"passed":false},"temperature":{"current":40},"nvme_smart_health_information_log":{"available_spare":100,"available_spare_threshold":10,"controller_busy_time":93891,"critical_comp_time":0,"critical_warning":16,"data_units_read":146935678,"data_units_written":147556750,"host_reads":3927325763,"host_writes":2665106227,"media_errors":0,"num_err_log_entries":0,"percentage_used":0,"power_cycles":6,"power_on_hours":18376,"temperature":40,"temperature_sensors":[40,40,35],"unsafe_shutdowns":4,"warning_temp_time":0}}`

func TestAnNVMeDisksCriticalWarning(t *testing.T) {
	var m SmartctlA
	if err := json.Unmarshal([]byte(smartctlNVMeCriticalWarning), &m); err != nil {
		t.Fatal(err)
	}
	if got := m.HealthState(); got != HealthFailed {
		t.Errorf("HealthState() = %q, want %q", got, HealthFailed)
	}
	l := m.NvmeSmartHealthInformationLog
	if l == nil || l.CriticalWarning != 16 || l.AvailableSpare != 100 || l.AvailableSpareThreshold != 10 || l.PercentageUsed != 0 {
		t.Errorf("health log = %+v", l)
	}
}

func TestHealthStateTellsApartWhatSmartHealthCallsUnavailable(t *testing.T) {
	for raw, want := range map[string]string{
		smartctlSATAPassed: HealthOK,
		smartctlSATAFailed: HealthFailed,
		smartctlStandby:    HealthAsleep,
		strings.Replace(smartctlStandby, "STANDBY", "SLEEP", 1): HealthAsleep,
		smartctlOpenFailed:      HealthUnreadable,
		"{}":                    HealthUnreadable,
		smartctlQEMU:            HealthNoSMART,
		smartctlUSBNoStatus:     HealthNoSMART,
		smartctlATAAttributes:   HealthOK,
		smartctlNVMeMediaErrors: HealthOK,
	} {
		var m SmartctlA
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		if got := m.HealthState(); got != want {
			t.Errorf("HealthState() = %q, want %q for %.120s", got, want, raw)
		}
	}
}

func TestTheCountersOfADiskWearingOut(t *testing.T) {
	var ata, nvme, usb, passed SmartctlA
	for raw, m := range map[string]*SmartctlA{smartctlATAAttributes: &ata, smartctlNVMeMediaErrors: &nvme, smartctlUSBNoStatus: &usb, smartctlSATAPassed: &passed} {
		if err := json.Unmarshal([]byte(raw), m); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []int{5, 197, 198} {
		if v := ata.Attribute(id); v == nil || *v != 0 {
			t.Errorf("ATA attribute %d = %v, want 0", id, v)
		}
		if v := usb.Attribute(id); v == nil {
			t.Errorf("USB attribute %d missing", id)
		}
		if v := passed.Attribute(id); v != nil {
			t.Errorf("attribute %d of a report without the table = %d, want nil", id, *v)
		}
	}
	if v := ata.Attribute(9); v == nil || *v != 1730 {
		t.Errorf("power-on hours = %v", v)
	}
	if v := nvme.MediaErrors(); v == nil || *v != 7 {
		t.Errorf("NVMe media errors = %v, want 7", v)
	}
	if ata.MediaErrors() != nil || nvme.Attribute(5) != nil {
		t.Error("an ATA disk has no NVMe log, and an NVMe drive no ATA table")
	}
	if ata.RotationRate == nil || *ata.RotationRate != 5400 || nvme.RotationRate != nil || ata.Temperature.Current != 32 {
		t.Errorf("rotation %v / %v, temperature %d", ata.RotationRate, nvme.RotationRate, ata.Temperature.Current)
	}
}
