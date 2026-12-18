package v2

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ReCasaOS/CasaOS-Common/utils/appdata"
)

func TestStoredContainerBinds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "containers", strings.Repeat("a", 64))
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	raw := `{"Name":"/stopped-app","Config":{"Env":["PRIVATE=never-report"]},"MountPoints":{
		"/data":{"Type":"bind","Source":"/DATA","Destination":"/data","RW":true},
		"/private":{"Type":"bind","Source":"/media/ssd/apps/fixed","Destination":"/private","RW":false},
		"/media":{"Type":"bind","Source":"/DATA/Media","Destination":"/media","RW":true},
		"/named":{"Type":"volume","Source":"/var/lib/docker/volumes/example/_data","Destination":"/named","RW":true}
	}}`
	if err := os.WriteFile(filepath.Join(path, "config.v2.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	m := appdata.Mapping{Root: "/media/ssd/apps", MountPoint: "/media/ssd"}
	mounts := []appdata.Mount{{ID: 1, Point: "/", Root: "/", Device: "8:1"}, {ID: 2, Point: m.MountPoint, Root: "/", Device: "8:2"}}
	got, err := InspectStoredContainerBinds(dir, m, mounts)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Relation != appdata.Ancestor || got[0].ReadOnly ||
		got[1].Relation != appdata.Descendant || !got[1].ReadOnly || got[0].Container != "stopped-app" {
		t.Fatalf("unexpected references: %#v", got)
	}
}
