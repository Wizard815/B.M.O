// Package runner is the helper that runs inside each throwaway run
// container. It prepares the game project, keeps Godot MCP Runtime running
// over stdio, and serves a small HTTP API the Lab uses for tool calls, logs
// and frame-rate samples.
package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ProbeName is the autoload name of the B.M.O probe.
const ProbeName = "BmoProbe"

// SetINI sets key=value in [section] of a Godot project.godot text,
// replacing an existing key, adding the section when missing.
func SetINI(text, section, key, value string) string {
	lines := strings.Split(text, "\n")
	header := "[" + section + "]"
	start := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == header {
			start = i
			break
		}
	}
	entry := key + "=" + value
	if start < 0 {
		if !strings.HasSuffix(text, "\n") && text != "" {
			text += "\n"
		}
		return text + "\n" + header + "\n\n" + entry + "\n"
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			end = i
			break
		}
	}
	for i := start + 1; i < end; i++ {
		t := strings.TrimSpace(lines[i])
		if eq := strings.IndexByte(t, '='); eq > 0 && strings.TrimSpace(t[:eq]) == key {
			lines[i] = entry
			return strings.Join(lines, "\n")
		}
	}
	// Insert after the last non-blank line of the section.
	at := end
	for at > start+1 && strings.TrimSpace(lines[at-1]) == "" {
		at--
	}
	out := append([]string{}, lines[:at]...)
	out = append(out, entry)
	out = append(out, lines[at:]...)
	return strings.Join(out, "\n")
}

// Prepare adds the probe autoload and file logging to the run's copy of the
// project. The copy is thrown away with the container, so editing
// project.godot here never touches the person's repository.
func Prepare(projectDir, probeSource, logPath string) error {
	pg := filepath.Join(projectDir, "project.godot")
	raw, err := os.ReadFile(pg)
	if err != nil {
		return fmt.Errorf("no project.godot in %s: %w", projectDir, err)
	}
	probe, err := os.ReadFile(probeSource)
	if err != nil {
		return fmt.Errorf("probe script: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(projectDir, ".bmo"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(projectDir, ".bmo", "bmo_probe.gd"), probe, 0o644); err != nil {
		return err
	}
	text := string(raw)
	text = SetINI(text, "autoload", ProbeName, `"*res://.bmo/bmo_probe.gd"`)
	text = SetINI(text, "debug", "file_logging/enable_file_logging", "true")
	text = SetINI(text, "debug", "file_logging/enable_file_logging.pc", "true")
	text = SetINI(text, "debug", "file_logging/log_path", fmt.Sprintf("%q", logPath))
	return os.WriteFile(pg, []byte(text), 0o644)
}

// FindProject returns the directory holding project.godot: dir itself, or
// the only project one or two levels down.
func FindProject(dir string) (string, error) {
	if _, err := os.Stat(filepath.Join(dir, "project.godot")); err == nil {
		return dir, nil
	}
	var found []string
	for _, pat := range []string{"*/project.godot", "*/*/project.godot"} {
		m, _ := filepath.Glob(filepath.Join(dir, pat))
		for _, p := range m {
			if !strings.Contains(p, "/.") {
				found = append(found, filepath.Dir(p))
			}
		}
		if len(found) > 0 {
			break
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("no project.godot found in %s; pass path to the folder that holds it", dir)
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("several Godot projects found (%s); pass path to pick one", strings.Join(found, ", "))
	}
}

// CapFPS sets application/run/max_fps in the run's copy of the project.
func CapFPS(projectDir, fps string) error {
	n, err := strconv.Atoi(fps)
	if err != nil || n < 1 || n > 1000 {
		return fmt.Errorf("BMO_MAX_FPS must be a number from 1 to 1000")
	}
	pg := filepath.Join(projectDir, "project.godot")
	raw, err := os.ReadFile(pg)
	if err != nil {
		return err
	}
	return os.WriteFile(pg, []byte(SetINI(string(raw), "application", "run/max_fps", strconv.Itoa(n))), 0o644)
}

// UsesCSharp says whether the project is a C# (Godot .NET) project: a
// .csproj or .sln next to project.godot, or a [dotnet] section in it.
func UsesCSharp(projectDir string) bool {
	for _, pat := range []string{"*.csproj", "*.sln", "*.slnx"} {
		if m, _ := filepath.Glob(filepath.Join(projectDir, pat)); len(m) > 0 {
			return true
		}
	}
	b, err := os.ReadFile(filepath.Join(projectDir, "project.godot"))
	return err == nil && strings.Contains(string(b), "\n[dotnet]")
}

// goEnvKeys are the settings B.M.O may pass in the go-ahead file.
var goEnvKeys = map[string]bool{"MESA_VK_WSI_DEBUG": true, "BMO_GPU_KIND": true}

// GoEnv reads KEY=VALUE lines from B.M.O's go-ahead file. Only the keys in
// goEnvKeys count; anything else is ignored.
func GoEnv(path string) map[string]string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if ok && goEnvKeys[k] && len(v) < 100 {
			out[k] = v
		}
	}
	return out
}
