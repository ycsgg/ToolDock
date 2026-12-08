package toolbus

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tooldock/tooldock/internal/protocol"
)

// IsSocketAlive checks whether a Unix domain socket is actively accepting connections.
func IsSocketAlive(socketPath string) bool {
	if socketPath == "" {
		return false
	}
	conn, err := net.DialTimeout("unix", socketPath, 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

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

// LoadLazyManifest reads <socketDir>/lazy.json if present and its broker socket still exists.
func LoadLazyManifest(socketDir string) (*protocol.LazyManifest, error) {
	path := filepath.Join(socketDir, "lazy.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var m protocol.LazyManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if m.BrokerSocket != "" {
		if _, err := os.Stat(m.BrokerSocket); err != nil {
			return nil, nil
		}
	}
	return &m, nil
}

// BuildCatalog merges registry entries (without lazy manifest) into a Catalog and route map.
func BuildCatalog(entries []protocol.RegistryEntry, conflictPolicy string) (protocol.Catalog, map[string]string, []string) {
	return BuildCatalogWithLazy(entries, nil, conflictPolicy)
}

// BuildCatalogWithLazy merges active running registry entries with optional lazy pods from tool-broker.
// Active running pods take precedence; inactive lazy pods remain in routes so their shims stay active.
func BuildCatalogWithLazy(entries []protocol.RegistryEntry, lazy *protocol.LazyManifest, conflictPolicy string) (protocol.Catalog, map[string]string, []string) {
	if conflictPolicy == "" {
		conflictPolicy = "error"
	}
	pods := make([]protocol.RegistryEntry, 0, len(entries))
	runningPods := make(map[string]bool, len(entries))
	for _, e := range entries {
		if e.Status == "" {
			e.Status = "running"
		}
		runningPods[e.Pod] = true
		pods = append(pods, e)
	}

	cat := protocol.Catalog{
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	routes := make(map[string]string)
	var warnings []string

	for _, entry := range pods {
		routePod := entry.Pod
		if entry.BasePod != "" {
			routePod = entry.BasePod
		}
		for _, exp := range entry.Exports {
			if ReservedCommands[exp.Name] {
				warnings = append(warnings, fmt.Sprintf("skip reserved command name %q from pod %q", exp.Name, entry.Pod))
				continue
			}
			if existingPod, exists := routes[exp.Name]; exists && existingPod != routePod {
				warnings = append(warnings, fmt.Sprintf("command conflict %q between pod %q and %q (keeping %q)", exp.Name, existingPod, routePod, existingPod))
				continue
			}
			if _, exists := routes[exp.Name]; exists {
				continue
			}
			routes[exp.Name] = routePod
			cat.Tools = append(cat.Tools, protocol.CatalogExport{
				Name:    exp.Name,
				Pod:     routePod,
				Summary: exp.Summary,
			})
		}
	}

	if lazy != nil {
		for _, lp := range lazy.Pods {
			if lp.Sharing != "exclusive" && runningPods[lp.Pod] {
				continue
			}
			if lp.Sharing != "exclusive" {
				pods = append(pods, protocol.RegistryEntry{
					Pod:      lp.Pod,
					Sharing:  lp.Sharing,
					Status:   "lazy",
					Platform: lp.Platform,
					Socket:   lazy.BrokerSocket,
					Exports:  lp.Exports,
				})
			} else if !runningPods[lp.Pod] {
				// Always keep base exclusive pod visible as lazy template so any new client can discover & wake its own instance.
				pods = append(pods, protocol.RegistryEntry{
					Pod:      lp.Pod,
					Sharing:  "exclusive",
					Status:   "lazy",
					Platform: lp.Platform,
					Socket:   lazy.BrokerSocket,
					Exports:  lp.Exports,
				})
			}
			for _, exp := range lp.Exports {
				if ReservedCommands[exp.Name] {
					continue
				}
				if _, exists := routes[exp.Name]; exists {
					continue
				}
				routes[exp.Name] = lp.Pod
				cat.Tools = append(cat.Tools, protocol.CatalogExport{
					Name:    exp.Name,
					Pod:     lp.Pod,
					Summary: exp.Summary,
				})
			}
		}
	}

	sort.Slice(pods, func(i, j int) bool {
		return pods[i].Pod < pods[j].Pod
	})
	sort.Slice(cat.Tools, func(i, j int) bool {
		return cat.Tools[i].Name < cat.Tools[j].Name
	})
	cat.Pods = pods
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

	// Ensure toolrun and command symlinks point to tool-shim in deterministic sorted order.
	names := make([]string, 0, len(desired))
	for name := range desired {
		if name == "tool-shim" {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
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
