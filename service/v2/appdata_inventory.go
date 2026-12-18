package v2

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ReCasaOS/CasaOS-Common/utils/appdata"
)

type AppDataReference struct {
	Container string           `json:"container"`
	Source    string           `json:"source"`
	Target    string           `json:"target"`
	ReadOnly  bool             `json:"read_only"`
	Relation  appdata.Relation `json:"relation"`
}

type persistedContainer struct {
	Name        string
	MountPoints map[string]struct {
		Source      string
		Destination string
		Type        string
		RW          bool
	}
}

// InspectStoredContainerBinds is deliberately read-only and does not start
// Docker through its socket. Docker's default stored definitions include
// stopped containers. This is diagnostic evidence, not proof of completeness:
// alternate data roots, changing engine metadata, pending Compose definitions
// and other consumers still require their own authoritative inventory.
func InspectStoredContainerBinds(root string, m appdata.Mapping, mounts []appdata.Mount) ([]AppDataReference, error) {
	entries, err := os.ReadDir(filepath.Join(root, "containers"))
	if err != nil {
		return nil, err
	}
	var result []AppDataReference
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if len(name) != 64 || strings.Trim(name, "0123456789abcdef") != "" {
			return result, errors.New("unrecognized stored container directory")
		}
		f, err := os.Open(filepath.Join(root, "containers", name, "config.v2.json"))
		if err != nil {
			return result, err
		}
		var definition persistedContainer
		decoder := json.NewDecoder(io.LimitReader(f, 4<<20))
		err = decoder.Decode(&definition)
		f.Close()
		if err != nil || definition.Name == "" || definition.MountPoints == nil {
			return result, fmt.Errorf("container %s configuration is incomplete", name[:12])
		}
		for _, mount := range definition.MountPoints {
			if mount.Type != "bind" {
				continue
			}
			if !filepath.IsAbs(mount.Source) {
				return result, errors.New("unresolved stored bind source")
			}
			source := filepath.Clean(mount.Source)
			r, err := appdata.ClassifyResolved(m, mounts, source)
			if err != nil {
				return result, err
			}
			if real, err := filepath.EvalSymlinks(source); err == nil {
				resolved, err := appdata.ClassifyResolved(m, mounts, real)
				if err != nil {
					return result, err
				}
				if resolved != appdata.Unrelated {
					r = resolved
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return result, err
			}
			systemAlias := "/var/lib/casaos/files/AppData"
			if source == systemAlias || strings.HasPrefix(source, systemAlias+"/") {
				r = appdata.Descendant
			}
			if r != appdata.Unrelated {
				result = append(result, AppDataReference{Container: strings.TrimPrefix(definition.Name, "/"), Source: source, Target: mount.Destination, ReadOnly: !mount.RW, Relation: r})
			}
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Container == result[j].Container {
			return result[i].Source < result[j].Source
		}
		return result[i].Container < result[j].Container
	})
	return result, nil
}
