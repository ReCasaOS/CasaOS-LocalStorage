package model

import "strings"

// SmartHealth values returned by SmartctlA.SmartHealth.
const (
	SmartHealthPassed      = "passed"
	SmartHealthFailed      = "failed"
	SmartHealthUnavailable = "unavailable"
)

// Health states of SmartctlA.HealthState, what GET /v1/disks/health answers for the core's alerts.
const (
	HealthOK         = "ok"
	HealthFailed     = "failed"
	HealthAsleep     = "asleep"     // in standby: not asked, not woken
	HealthNoSMART    = "no_smart"   // a virtual disk, a USB bridge that passes no SMART
	HealthUnreadable = "unreadable" // smartctl could not open the disk, or gave nothing
)

// smartctl exit status bits, see smartctl(8) EXIT STATUS.
const (
	smartctlExitCommandLine      = 1 << 0
	smartctlExitDeviceOpenFailed = 1 << 1
	smartctlExitDiskFailing      = 1 << 3
)

// What the registers of an eMMC say, see EMMCHealth.
const (
	EMMCPreEOLUrgent     = 3  // over 90% of the reserved blocks consumed
	EMMCLifeTimeExceeded = 11 // past the estimated life time
)

// EMMCHealth is the wear an eMMC reports, in the steps of the eMMC standard (JESD84-B51), 0 being
// not defined.
type EMMCHealth struct {
	PreEOL   int64 // reserved blocks: 1 normal, 2 warning (80% consumed), 3 urgent (90% consumed)
	LifeTime int64 // the worse of its two estimates: 1 is 0-10% used, 2 is 10-20%, ... 11 is past it
}

type SmartStatus struct {
	Passed bool `json:"passed"`
}

type SmartctlA struct {
	Smartctl struct {
		Version      []int    `json:"version"`
		SvnRevision  string   `json:"svn_revision"`
		PlatformInfo string   `json:"platform_info"`
		BuildInfo    string   `json:"build_info"`
		Argv         []string `json:"argv"`
		ExitStatus   int      `json:"exit_status"`
		Messages     []struct {
			String   string `json:"string"`
			Severity string `json:"severity"`
		} `json:"messages"`
	} `json:"smartctl"`
	Device struct {
		Name     string `json:"name"`
		InfoName string `json:"info_name"`
		Type     string `json:"type"`
		Protocol string `json:"protocol"`
	} `json:"device"`
	ModelName       string `json:"model_name"`
	SerialNumber    string `json:"serial_number"`
	FirmwareVersion string `json:"firmware_version"`
	UserCapacity    struct {
		Blocks int   `json:"blocks"`
		Bytes  int64 `json:"bytes"`
	} `json:"user_capacity"`
	SmartStatus  *SmartStatus `json:"smart_status"`
	AtaSmartData struct {
		OfflineDataCollection struct {
			Status struct {
				Value  int    `json:"value"`
				String string `json:"string"`
			} `json:"status"`
			CompletionSeconds int `json:"completion_seconds"`
		} `json:"offline_data_collection"`
		SelfTest struct {
			Status struct {
				Value  int    `json:"value"`
				String string `json:"string"`
				Passed bool   `json:"passed"`
			} `json:"status"`
			PollingMinutes struct {
				Short      int `json:"short"`
				Extended   int `json:"extended"`
				Conveyance int `json:"conveyance"`
			} `json:"polling_minutes"`
		} `json:"self_test"`
		Capabilities struct {
			Values                        []int `json:"values"`
			ExecOfflineImmediateSupported bool  `json:"exec_offline_immediate_supported"`
			OfflineIsAbortedUponNewCmd    bool  `json:"offline_is_aborted_upon_new_cmd"`
			OfflineSurfaceScanSupported   bool  `json:"offline_surface_scan_supported"`
			SelfTestsSupported            bool  `json:"self_tests_supported"`
			ConveyanceSelfTestSupported   bool  `json:"conveyance_self_test_supported"`
			SelectiveSelfTestSupported    bool  `json:"selective_self_test_supported"`
			AttributeAutosaveEnabled      bool  `json:"attribute_autosave_enabled"`
			ErrorLoggingSupported         bool  `json:"error_logging_supported"`
			GpLoggingSupported            bool  `json:"gp_logging_supported"`
		} `json:"capabilities"`
	} `json:"ata_smart_data"`
	PowerOnTime struct {
		Hours int `json:"hours"`
	} `json:"power_on_time"`
	PowerCycleCount int `json:"power_cycle_count"`
	RotationRate    *int `json:"rotation_rate"` // rpm, 0 for an SSD; nil when the disk does not say
	Temperature     struct {
		Current int `json:"current"`
	} `json:"temperature"`
	AtaSmartAttributes struct {
		Table []struct {
			ID  int `json:"id"`
			Raw struct {
				Value int64 `json:"value"`
			} `json:"raw"`
		} `json:"table"`
	} `json:"ata_smart_attributes"`
	NvmeSmartHealthInformationLog *struct {
		CriticalWarning         int64 `json:"critical_warning"` // a bit field, see the NVMe health log
		AvailableSpare          int64 `json:"available_spare"`
		AvailableSpareThreshold int64 `json:"available_spare_threshold"`
		PercentageUsed          int64 `json:"percentage_used"` // of the rated write life, may pass 100
		MediaErrors             int64 `json:"media_errors"`
	} `json:"nvme_smart_health_information_log"`
	EMMC *EMMCHealth `json:"-"` // read from the kernel, smartctl has no eMMC support; nil for another disk
}

// HealthState tells apart what SmartHealth calls unavailable: a disk asleep, a disk with no SMART
// to read, and one that could not be read at all.
func (m SmartctlA) HealthState() string {
	switch {
	case m.SmartHealth() == SmartHealthFailed:
		return HealthFailed
	case m.EMMC != nil:
		return HealthOK
	case m.standby():
		return HealthAsleep
	case m.Smartctl.ExitStatus&smartctlExitDeviceOpenFailed != 0, m.Smartctl.Argv == nil:
		// no argv: smartctl gave no JSON at all (missing, timed out on a stuck bridge)
		return HealthUnreadable
	case m.SmartStatus == nil, m.Smartctl.ExitStatus&smartctlExitCommandLine != 0:
		return HealthNoSMART
	}
	return HealthOK
}

// standby: smartctl -n standby left a disk in STANDBY or SLEEP mode alone.
func (m SmartctlA) standby() bool {
	for _, msg := range m.Smartctl.Messages {
		if strings.Contains(msg.String, "STANDBY") || strings.Contains(msg.String, "SLEEP mode") {
			return true
		}
	}
	return false
}

// Attribute is the raw value of the ATA attribute id (5 reallocated, 197 pending, 198 offline
// uncorrectable), nil when the disk does not report it.
func (m SmartctlA) Attribute(id int) *int64 {
	for _, a := range m.AtaSmartAttributes.Table {
		if a.ID == id {
			v := a.Raw.Value
			return &v
		}
	}
	return nil
}

// MediaErrors is an NVMe disk's media and data integrity errors, nil for another disk.
func (m SmartctlA) MediaErrors() *int64 {
	if m.NvmeSmartHealthInformationLog == nil {
		return nil
	}
	v := m.NvmeSmartHealthInformationLog.MediaErrors
	return &v
}

// SmartHealth reduces a smartctl report to "passed", "failed" or "unavailable".
// Virtual disks (QEMU, Hyper-V) return no smart_status object at all, which
// must not be read as a failure. An eMMC has no SMART: it fails when its reserved
// blocks run out. Past its estimated life time it is worn, not failed, as an NVMe
// disk over 100% used.
func (m SmartctlA) SmartHealth() string {
	if m.EMMC != nil {
		if m.EMMC.PreEOL >= EMMCPreEOLUrgent {
			return SmartHealthFailed
		}
		return SmartHealthPassed
	}
	if (m.SmartStatus != nil && !m.SmartStatus.Passed) || m.Smartctl.ExitStatus&smartctlExitDiskFailing != 0 {
		return SmartHealthFailed
	}
	if m.SmartStatus == nil || m.Smartctl.ExitStatus&smartctlExitDeviceOpenFailed != 0 {
		return SmartHealthUnavailable
	}
	if m.standby() {
		return SmartHealthUnavailable
	}
	return SmartHealthPassed
}

// AggregateSmartHealth summarises several SmartHealth values: "failed" if any
// disk failed, "passed" if at least one passed, "unavailable" otherwise.
func AggregateSmartHealth(healths ...string) string {
	result := SmartHealthUnavailable
	for _, h := range healths {
		switch h {
		case SmartHealthFailed:
			return SmartHealthFailed
		case SmartHealthPassed:
			result = SmartHealthPassed
		}
	}
	return result
}
