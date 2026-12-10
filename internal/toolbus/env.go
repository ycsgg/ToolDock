package toolbus

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/tooldock/tooldock/internal/protocol"
)

// DefaultForwardEnvPatterns defines safe, non-secret environment variables
// allowed to cross from Harness to Tool Pods by default.
var DefaultForwardEnvPatterns = []string{
	"TERM",
	"COLORTERM",
	"LANG",
	"LC_*",
	"NO_COLOR",
	"FORCE_COLOR",
	"CLICOLOR",
	"CLICOLOR_FORCE",
	"TZ",
	"TMPDIR",
	"HTTP_PROXY",
	"HTTPS_PROXY",
	"NO_PROXY",
	"http_proxy",
	"https_proxy",
	"no_proxy",
	"TOOLBUS_CHAIN",
	"TOOLBUS_MAX_HOPS",
	"TOOLBUS_SOCKET_DIR",
	"TOOLBUS_CLIENT_ID",
	"TOOLBUS_EXEC_TIMEOUT",
}

// ApplyEnvSteps applies ordered EnvOps onto a base environment map.
func ApplyEnvSteps(base map[string]string, steps []protocol.EnvOps) map[string]string {
	out := make(map[string]string, len(base))
	for k, v := range base {
		out[k] = v
	}
	for _, step := range steps {
		sep := step.Separator
		if sep == "" {
			sep = ":"
		}
		for k, v := range step.Set {
			out[k] = v
		}
		for k, v := range step.Prepend {
			if v == "" {
				continue
			}
			if existing := out[k]; existing != "" {
				out[k] = v + sep + existing
			} else {
				out[k] = v
			}
		}
		for k, v := range step.Append {
			if v == "" {
				continue
			}
			if existing := out[k]; existing != "" {
				out[k] = existing + sep + v
			} else {
				out[k] = v
			}
		}
	}
	return out
}

// EnvironToMap converts os.Environ() slice to a map.
func EnvironToMap(environ []string) map[string]string {
	m := make(map[string]string, len(environ))
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

// MapToEnviron converts an env map to sorted KEY=VALUE slice.
func MapToEnviron(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	return out
}

// MatchEnvPattern checks if env key matches an exact name or prefix* pattern.
func MatchEnvPattern(key, pattern string) bool {
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(key, strings.TrimSuffix(pattern, "*"))
	}
	return key == pattern
}

// FilterForwardEnv selects only allowlisted variables from environ.
func FilterForwardEnv(environ []string, extraPatterns []string) map[string]string {
	patterns := make([]string, 0, len(DefaultForwardEnvPatterns)+len(extraPatterns))
	patterns = append(patterns, DefaultForwardEnvPatterns...)
	patterns = append(patterns, extraPatterns...)

	out := make(map[string]string)
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		for _, p := range patterns {
			if MatchEnvPattern(k, p) {
				out[k] = v
				break
			}
		}
	}
	return out
}

// AtomicWriteFile writes data to a temporary file in the same directory and renames it.
func AtomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// WithFileLock executes fn while holding an exclusive flock on lockPath.
func WithFileLock(lockPath string, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		return fmt.Errorf("open lock %s: %w", lockPath, err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("flock %s: %w", lockPath, err)
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}()
	return fn()
}

// ArchSlug normalizes platform strings like "linux/amd64" -> "linux-amd64".
func ArchSlug(platform string) string {
	p := NormalizePlatform(platform)
	if p == "" {
		return ""
	}
	return strings.ReplaceAll(p, "/", "-")
}

// NormalizePlatform canonicalizes platform strings such as "linux/x86_64",
// "linux/aarch64", "linux/arm64/v8", "amd64", or "arm64" into standard OCI
// "os/arch" form (e.g. "linux/amd64", "linux/arm64"). Empty strings and "auto"
// return "" to signal automatic host/daemon architecture selection.
func NormalizePlatform(raw string) string {
	p := strings.ToLower(strings.TrimSpace(raw))
	if p == "" || p == "auto" {
		return ""
	}
	parts := strings.Split(p, "/")
	var osName, arch string
	switch len(parts) {
	case 1:
		osName = "linux"
		arch = parts[0]
	case 2:
		osName = parts[0]
		arch = parts[1]
	default:
		osName = parts[0]
		arch = parts[1]
		if canonical := canonicalArch(arch); canonical != "" {
			if canonical == "arm64" || canonical == "amd64" {
				return osName + "/" + canonical
			}
			parts[1] = canonical
		}
		return strings.Join(parts, "/")
	}
	if osName == "" {
		osName = "linux"
	}
	if canonical := canonicalArch(arch); canonical != "" {
		arch = canonical
	}
	return osName + "/" + arch
}

func canonicalArch(arch string) string {
	switch strings.ToLower(strings.TrimSpace(arch)) {
	case "amd64", "x86_64", "x64":
		return "amd64"
	case "arm64", "aarch64":
		return "arm64"
	default:
		return arch
	}
}

// SanitizeClientID produces a safe lowercase identifier for container names, sockets, and temp dirs.
func SanitizeClientID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "default"
	}
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + ('a' - 'A'))
		default:
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "default"
	}
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}

// ExclusivePodID returns the per-client instance pod ID for an exclusive pod.
func ExclusivePodID(basePod, clientID string) string {
	return basePod + "--" + SanitizeClientID(clientID)
}
