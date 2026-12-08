package toolbus

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tooldock/tooldock/internal/protocol"
)

// ReservedCommands cannot be shadowed by exported pod commands.
var ReservedCommands = map[string]bool{
	"tool-shim": true,
	"toolrun":   true,
	"sh":        true,
	"bash":      true,
	"env":       true,
	"true":      true,
	"false":     true,
}

// LoadRegistryEntries reads all <socketDir>/registry/*.json files and returns them sorted by Pod name.
// Entries whose Unix socket no longer exists on disk are skipped.
func LoadRegistryEntries(socketDir string) ([]protocol.RegistryEntry, error) {
	regDir := filepath.Join(socketDir, "registry")
	files, err := os.ReadDir(regDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var entries []protocol.RegistryEntry
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(regDir, f.Name()))
		if err != nil {
			continue
		}
		var entry protocol.RegistryEntry
		if err := json.Unmarshal(data, &entry); err != nil {
			continue
		}
		if entry.Socket != "" {
			if _, err := os.Stat(entry.Socket); err != nil {
				continue
			}
		}
		entries = append(entries, entry)
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Pod < entries[j].Pod
	})
	return entries, nil
}

// BuildCatalog merges registry entries into a live Catalog and resolves command routes.
// Returns (catalog, commandToPodMap, warnings).
func BuildCatalog(entries []protocol.RegistryEntry, conflictPolicy string) (protocol.Catalog, map[string]string, []string) {
	if conflictPolicy == "" {
		conflictPolicy = "error"
	}
	cat := protocol.Catalog{
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		Pods:      entries,
	}
	routes := make(map[string]string)
	var warnings []string

	for _, entry := range entries {
		for _, exp := range entry.Exports {
			if ReservedCommands[exp.Name] {
				warnings = append(warnings, fmt.Sprintf("skip reserved command name %q from pod %q", exp.Name, entry.Pod))
				continue
			}
			if existingPod, exists := routes[exp.Name]; exists && existingPod != entry.Pod {
				warnings = append(warnings, fmt.Sprintf("command conflict %q between pod %q and %q (keeping %q)", exp.Name, existingPod, entry.Pod, existingPod))
				continue
			}
			routes[exp.Name] = entry.Pod
			cat.Tools = append(cat.Tools, protocol.CatalogExport{
				Name:    exp.Name,
				Pod:     entry.Pod,
				Summary: exp.Summary,
			})
		}
	}

	sort.Slice(cat.Tools, func(i, j int) bool {
		return cat.Tools[i].Name < cat.Tools[j].Name
	})
	return cat, routes, warnings
}

// SyncShimsDir ensures shimDir has the target shim binary, `toolrun` symlink,
// and symlinks for every active command in routes while removing stale symlinks.
func SyncShimsDir(shimDir, shimSourceBin string, routes map[string]string) error {
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		return err
	}

	targetShim := filepath.Join(shimDir, "tool-shim")
	if shimSourceBin != "" {
		if err := ensureFileCopy(shimSourceBin, targetShim, 0o755); err != nil {
			return fmt.Errorf("install tool-shim from %s: %w", shimSourceBin, err)
		}
	}

	desired := map[string]bool{
		"tool-shim": true,
		"toolrun":   true,
	}
	for cmd := range routes {
		desired[cmd] = true
	}

	// Ensure toolrun and command symlinks point to tool-shim.
	for name := range desired {
		if name == "tool-shim" {
			continue
		}
		linkPath := filepath.Join(shimDir, name)
		cur, err := os.Readlink(linkPath)
		if err == nil && cur == "tool-shim" {
			continue
		}
		_ = os.Remove(linkPath)
		if err := os.Symlink("tool-shim", linkPath); err != nil {
			return fmt.Errorf("symlink %s: %w", linkPath, err)
		}
	}

	// Clean up stale symlinks that point to tool-shim but are no longer exported.
	items, err := os.ReadDir(shimDir)
	if err != nil {
		return err
	}
	for _, item := range items {
		name := item.Name()
		if desired[name] || strings.HasPrefix(name, ".tmp-") {
			continue
		}
		full := filepath.Join(shimDir, name)
		if target, err := os.Readlink(full); err == nil && target == "tool-shim" {
			_ = os.Remove(full)
		}
	}
	return nil
}

func ensureFileCopy(src, dst string, perm os.FileMode) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}
	if dstInfo, err := os.Stat(dst); err == nil {
		if dstInfo.Size() == srcInfo.Size() && dstInfo.ModTime().Equal(srcInfo.ModTime()) {
			return nil
		}
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := AtomicWriteFile(dst, data, perm); err != nil {
		return err
	}
	_ = os.Chtimes(dst, srcInfo.ModTime(), srcInfo.ModTime())
	return nil
}
