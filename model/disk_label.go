package model

// UniqueLabel is the volume label of the drive when it has exactly one filesystem
// with a real one (lsblk LABEL), else "". Two labelled partitions say nothing
// about which one names the drive, so none does.
func (m LSBLKModel) UniqueLabel() string {
	labels := m.collectLabels(map[string]string{})
	if len(labels) != 1 {
		return ""
	}
	for _, label := range labels {
		return label
	}
	return ""
}

// collectLabels keys each labelled node by its device path: a logical volume that
// spans two partitions shows under both in the lsblk tree, and is one filesystem.
func (m LSBLKModel) collectLabels(into map[string]string) map[string]string {
	if m.Label != "" {
		key := m.Path
		if key == "" {
			key = m.Name
		}
		into[key] = m.Label
	}
	for _, c := range m.Children {
		into = c.collectLabels(into)
	}
	return into
}
