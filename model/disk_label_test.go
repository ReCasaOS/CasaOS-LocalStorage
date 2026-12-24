package model

import "testing"

func TestUniqueLabel(t *testing.T) {
	n := 0
	part := func(label string) LSBLKModel {
		n++
		return LSBLKModel{Label: label, Path: "/dev/p" + string(rune('a'+n))}
	}
	lv := LSBLKModel{Label: "Data", Path: "/dev/mapper/vg-lv"}
	for _, c := range []struct {
		name string
		disk LSBLKModel
		want string
	}{
		{"one labelled partition", LSBLKModel{Children: []LSBLKModel{part("Backup")}}, "Backup"},
		{"one labelled, one without", LSBLKModel{Children: []LSBLKModel{part(""), part("Backup")}}, "Backup"},
		{"two labelled partitions", LSBLKModel{Children: []LSBLKModel{part("A"), part("B")}}, ""},
		{"no label", LSBLKModel{Children: []LSBLKModel{part("")}}, ""},
		{"filesystem on the whole disk", LSBLKModel{Label: "Whole"}, "Whole"},
		{"one logical volume under two partitions", LSBLKModel{Children: []LSBLKModel{{Children: []LSBLKModel{lv}}, {Children: []LSBLKModel{lv}}}}, "Data"},
		{"nested", LSBLKModel{Children: []LSBLKModel{{Children: []LSBLKModel{part("Deep")}}}}, "Deep"},
	} {
		if got := c.disk.UniqueLabel(); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
