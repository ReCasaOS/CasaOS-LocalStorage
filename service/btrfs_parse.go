package service

import (
	"bufio"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Reading what btrfs-progs prints, from 5.10 (Debian 11) to 6.x: pure functions, the commands are run elsewhere. A line they do not know is passed over.

type btrfsDevice struct {
	DevID   int
	Path    string // empty for a missing device
	Size    int64
	Missing bool
}

type btrfsFS struct {
	UUID    string
	Label   string
	Devices []btrfsDevice // by devid
	Missing int
	Used    int64 // FS bytes used: what is kept, before its copies
}

// btrfsProgress is a scrub, a replace or a balance as its status command tells it. Percent is -1 when the tool does not say.
type btrfsProgress struct {
	Action        string // scrub, replace, balance; empty when none ever ran
	Status        string // running, finished, aborted, or empty
	Percent       float64
	Errors        int64 // errors found (a scrub's are corrected unless Uncorrectable says so)
	Uncorrectable int64
	Running       bool
}

var (
	btrfsLabelLine  = regexp.MustCompile(`^Label:\s+(?:'(.*)'|none)\s+uuid:\s+(\S+)`)
	btrfsTotalLine  = regexp.MustCompile(`^\s*Total devices\s+(\d+)(?:\s+FS bytes used\s+(\d+))?`)
	btrfsDevidLine  = regexp.MustCompile(`^\s*devid\s+(\d+)\s+size\s+(\d+)\s+used\s+\d+\s+path\s*(.*)$`)
	btrfsStatsLine  = regexp.MustCompile(`^\[(?:devid:(\d+)|([^\]]+))\]\.\w+\s+(\d+)`)
	btrfsDfLine     = regexp.MustCompile(`^(Data|Metadata|System|Data\+Metadata),\s*([A-Za-z0-9]+):`)
	btrfsPercent    = regexp.MustCompile(`\(\s*([\d.]+)%\)`)
	btrfsReplacePct = regexp.MustCompile(`^\s*([\d.]+)% done`)
	btrfsBalanceLft = regexp.MustCompile(`([\d.]+)% left`)
	btrfsKeyValue   = regexp.MustCompile(`^\s*([A-Za-z ]+):\s+(.*)$`)
)

// parseBtrfsShow reads `btrfs filesystem show --raw`, one entry per filesystem. A missing device is listed by 6.x as "path MISSING" and left out by 5.10: both
// come out as a device with Missing and no path, the devids missing from the list being the free ones up to "Total devices".
func parseBtrfsShow(out string) []btrfsFS {
	var all []btrfsFS
	var cur *btrfsFS
	total := 0
	flush := func() {
		if cur == nil {
			return
		}
		seen := map[int]bool{}
		for _, d := range cur.Devices {
			seen[d.DevID] = true
		}
		for id := 1; len(cur.Devices) < total; id++ {
			if !seen[id] {
				cur.Devices = append(cur.Devices, btrfsDevice{DevID: id, Missing: true})
			}
		}
		sort.Slice(cur.Devices, func(i, j int) bool { return cur.Devices[i].DevID < cur.Devices[j].DevID })
		cur.Missing = 0
		for _, d := range cur.Devices {
			if d.Missing {
				cur.Missing++
			}
		}
		all = append(all, *cur)
		cur, total = nil, 0
	}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if m := btrfsLabelLine.FindStringSubmatch(line); m != nil {
			flush()
			cur = &btrfsFS{Label: m[1], UUID: m[2]}
			continue
		}
		if cur == nil {
			continue
		}
		if m := btrfsTotalLine.FindStringSubmatch(line); m != nil {
			total, _ = strconv.Atoi(m[1])
			cur.Used, _ = strconv.ParseInt(m[2], 10, 64)
			continue
		}
		if m := btrfsDevidLine.FindStringSubmatch(line); m != nil {
			id, _ := strconv.Atoi(m[1])
			size, _ := strconv.ParseInt(m[2], 10, 64)
			path := strings.TrimSpace(m[3])
			d := btrfsDevice{DevID: id, Size: size, Path: path}
			if path == "" || path == "MISSING" || strings.Contains(path, "<missing") {
				d = btrfsDevice{DevID: id, Missing: true}
			}
			cur.Devices = append(cur.Devices, d)
		}
	}
	flush()
	return all
}

// parseBtrfsStats reads `btrfs device stats <mount>`: the five counters of each device, summed, by devid. A present device is printed by its path, a missing one
// as [devid:N].
func parseBtrfsStats(out string, devs []btrfsDevice) map[int]int64 {
	byPath := map[string]int{}
	for _, d := range devs {
		if d.Path != "" {
			byPath[d.Path] = d.DevID
		}
	}
	sums := map[int]int64{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		m := btrfsStatsLine.FindStringSubmatch(strings.TrimSpace(sc.Text()))
		if m == nil {
			continue
		}
		id := 0
		if m[1] != "" {
			id, _ = strconv.Atoi(m[1])
		} else if found, ok := byPath[m[2]]; ok {
			id = found
		} else {
			continue
		}
		n, _ := strconv.ParseInt(m[3], 10, 64)
		sums[id] += n
	}
	return sums
}

// parseBtrfsProfiles reads `btrfs filesystem df <mount>`: the profiles the data and the metadata are kept in (raid1, single, dup…), lower case, each once. The
// global reserve is always single and is no profile of either; System goes with the metadata.
func parseBtrfsProfiles(out string) (data, meta []string) {
	add := func(list []string, p string) []string {
		for _, have := range list {
			if have == p {
				return list
			}
		}
		return append(list, p)
	}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		m := btrfsDfLine.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		p := strings.ToLower(m[2])
		switch m[1] {
		case "Data":
			data = add(data, p)
		case "Metadata", "System":
			meta = add(meta, p)
		case "Data+Metadata":
			data, meta = add(data, p), add(meta, p)
		}
	}
	return data, meta
}

// parseScrubStatus reads `btrfs scrub status <mount>`. A scrub that runs has no "Status:" line in 6.x but a time left; 5.10 says "Status: running".
func parseScrubStatus(out string) btrfsProgress {
	p := btrfsProgress{Percent: -1}
	started, timeLeft := false, false
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		m := btrfsKeyValue.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		key, value := strings.TrimSpace(m[1]), strings.TrimSpace(m[2])
		switch key {
		case "Scrub started":
			started = true
		case "Status":
			p.Status = value
		case "Time left", "ETA":
			timeLeft = true
		case "Bytes scrubbed":
			if pm := btrfsPercent.FindStringSubmatch(value); pm != nil {
				p.Percent, _ = strconv.ParseFloat(pm[1], 64)
			}
		case "Error summary":
			if value != "no errors found" {
				for _, part := range strings.Fields(value) {
					if kv := strings.SplitN(part, "=", 2); len(kv) == 2 {
						n, _ := strconv.ParseInt(kv[1], 10, 64)
						p.Errors += n
					}
				}
			}
		case "Uncorrectable":
			p.Uncorrectable, _ = strconv.ParseInt(value, 10, 64)
		}
	}
	if p.Status == "running" || (p.Status == "" && timeLeft) {
		p.Status, p.Running = "running", true
	}
	if p.Running || started || p.Status != "" {
		p.Action = "scrub"
	}
	return p
}

// parseReplaceStatus reads `btrfs replace status -1 <mount>`.
func parseReplaceStatus(out string) btrfsProgress {
	p := btrfsProgress{Percent: -1}
	text := strings.TrimSpace(out)
	switch {
	case text == "" || strings.HasPrefix(text, "Never started"):
	case btrfsReplacePct.MatchString(text):
		m := btrfsReplacePct.FindStringSubmatch(text)
		p.Percent, _ = strconv.ParseFloat(m[1], 64)
		p.Action, p.Status, p.Running = "replace", "running", true
	case strings.Contains(text, "finished on"):
		p.Action, p.Status = "replace", "finished"
	case strings.Contains(text, "canceled") || strings.Contains(text, "cancelled"):
		p.Action, p.Status = "replace", "aborted"
	}
	return p
}

// parseBalanceStatus reads `btrfs balance status <mount>`; the percent is what is not left.
func parseBalanceStatus(out string) btrfsProgress {
	p := btrfsProgress{Percent: -1}
	if !strings.Contains(out, "is running") && !strings.Contains(out, "is paused") {
		return p
	}
	p.Action, p.Status, p.Running = "balance", "running", true
	if m := btrfsBalanceLft.FindStringSubmatch(out); m != nil {
		left, _ := strconv.ParseFloat(m[1], 64)
		p.Percent = 100 - left
	}
	return p
}
