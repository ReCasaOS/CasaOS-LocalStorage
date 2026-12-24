package model

// UniqueLabel is the volume label of the drive when it has exactly one filesystem
// with a real one (lsblk LABEL), else "". Two labelled partitions say nothing
// about which one names the drive, so none does.
func (m LSBLKModel) UniqueLabel() string {
	labels := m.collectLabels(nil)
	if len(labels) == 1 {
		return labels[0]
	}
	return ""
}

func (m LSBLKModel) collectLabels(into []string) []string {
	if m.Label != "" {
		into = append(into, m.Label)
	}
	for _, c := range m.Children {
		into = c.collectLabels(into)
	}
	return into
}
