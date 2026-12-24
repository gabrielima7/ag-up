// Package desktop generates XDG .desktop launcher files for GUI Antigravity
// applications. The generated files comply with the freedesktop.org Desktop
// Entry Specification v1.5 and are placed in ~/.local/share/applications/
// so that the desktop environment registers them without any elevated privileges.
package desktop

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/gabrielima7/GopherCore/guard"
	"github.com/gabrielima7/ag-up/internal/config"
	"github.com/gabrielima7/ag-up/pkg/xdg"
)

// desktopTemplate is the XDG Desktop Entry template.
// All user-supplied values are sanitised before being injected.
const desktopTemplate = `[Desktop Entry]
Version=1.5
Type=Application
Name={{.Name}}
Comment={{.Comment}}
Exec={{.Exec}}
Icon={{.Icon}}
Terminal=false
Categories={{.Categories}}
StartupNotify=true
StartupWMClass={{.StartupWMClass}}
`

// compiledDesktopTemplate is the pre-compiled template for generating desktop entries.
var compiledDesktopTemplate = template.Must(template.New("desktop").Parse(desktopTemplate))

var newlineStripper = strings.NewReplacer("\r", "", "\n", "")

// sanitizeDesktopValue strips control characters and line breaks so a single
// field cannot inject extra keys or sections into a .desktop file.
func sanitizeDesktopValue(s string) string {
	return newlineStripper.Replace(guard.SanitizeString(s))
}

// desktopData is the data bag fed into desktopTemplate.
type desktopData struct {
	Name           string
	Comment        string
	Exec           string
	Icon           string
	Categories     string
	StartupWMClass string
}

// Generate writes a valid .desktop launcher file for the given GUI AppSpec.
// The file is placed at ~/.local/share/applications/<appID>.desktop.
// It is safe to call on non-GUI apps — this function returns immediately
// with nil if spec.IsGUI is false.
func Generate(spec config.AppSpec, binaryPath string) error {
	if !spec.IsGUI {
		return nil
	}

	safeID := sanitizeDesktopValue(spec.ID)
	if safeID == "" || safeID != spec.ID || safeID == "." || safeID == ".." || strings.ContainsAny(safeID, `/\`) {
		return fmt.Errorf("desktop: invalid app ID %q", spec.ID)
	}

	appsDir, err := xdg.ApplicationsDir()
	if err != nil {
		return fmt.Errorf("desktop: resolve applications dir: %w", err)
	}

	if err := os.MkdirAll(appsDir, 0750); err != nil {
		return fmt.Errorf("desktop: create applications dir %q: %w", appsDir, err)
	}

	// Sanitise all string fields before rendering.
	data := desktopData{
		Name:           sanitizeDesktopValue(spec.Name),
		Comment:        sanitizeDesktopValue(spec.Comment),
		Exec:           sanitizeDesktopValue(binaryPath),
		Icon:           sanitizeDesktopValue(spec.DesktopIcon),
		Categories:     sanitizeDesktopValue(spec.Categories),
		StartupWMClass: sanitizeDesktopValue(spec.StartupWMClass),
	}

	destPath := filepath.Join(appsDir, safeID+".desktop")

	dir, file := filepath.Split(destPath)
	f, err := os.CreateTemp(dir, file+".tmp.*")
	if err != nil {
		return fmt.Errorf("desktop: create temp file in %q: %w", dir, err)
	}
	tmpPath := f.Name()
	defer func() { _ = os.Remove(filepath.Clean(tmpPath)) }()

	// Ensure the file is readable by the desktop environment (0644).
	// #nosec G302
	if err := f.Chmod(0644); err != nil {
		_ = f.Close()
		return fmt.Errorf("desktop: chmod %q: %w", tmpPath, err)
	}

	if err := compiledDesktopTemplate.Execute(f, data); err != nil {
		_ = f.Close()
		return fmt.Errorf("desktop: render %q: %w", tmpPath, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("desktop: sync temp file %q: %w", tmpPath, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("desktop: close temp file %q: %w", tmpPath, err)
	}

	// Atomically replace the destination file
	if err := os.Rename(tmpPath, destPath); err != nil {
		return fmt.Errorf("desktop: rename to %q: %w", destPath, err)
	}

	return nil
}

// SyncLegacyLaunchers finds .desktop files in well-known locations that still
// point to old, unmanaged installations of the given app and updates their
// Exec= line to point at newBinaryPath.
//
// Search locations:
//   - ~/.local/share/applications/<any>.desktop
//   - ~/Desktop/*.desktop  (and localised equivalents under XDG_DESKTOP_DIR)
//
// A file is considered a legacy launcher if:
//  1. It contains the app name (spec.Name) or any known legacy Exec= path.
//  2. Its Exec= line does NOT already point at newBinaryPath.
//
// Errors are logged as warnings and do not abort the update.
func SyncLegacyLaunchers(spec config.AppSpec, newBinaryPath string) {
	if !spec.IsGUI || newBinaryPath == "" {
		return
	}

	home, err := os.UserHomeDir()
	if err != nil {
		slog.Warn("desktop: sync legacy: cannot determine home dir", "error", err)
		return
	}

	appsDir, err := xdg.ApplicationsDir()
	if err != nil {
		slog.Warn("desktop: sync legacy: cannot resolve applications dir", "error", err)
		return
	}

	// Build the list of directories to scan for legacy .desktop files.
	scanDirs := []string{appsDir}
	// Add common desktop directory candidates (localised and standard).
	scanDirs = append(scanDirs,
		filepath.Join(home, "Desktop"),
		filepath.Join(home, "Área de trabalho"),
		filepath.Join(home, "Área de Trabalho"),
		filepath.Join(home, "Bureau"),       // French
		filepath.Join(home, "Escritorio"),   // Spanish
		filepath.Join(home, "Schreibtisch"), // German
	)

	// Also check XDG_DESKTOP_DIR if set.
	if xdgDesktop := os.Getenv("XDG_DESKTOP_DIR"); xdgDesktop != "" {
		scanDirs = append(scanDirs, xdgDesktop)
	}

	for _, dir := range scanDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".desktop") {
				continue
			}
			path := filepath.Join(dir, e.Name())
			if updated := maybeUpdateDesktopExec(path, spec, newBinaryPath, home); updated {
				slog.Info("desktop: legacy launcher updated",
					"app_id", spec.ID,
					"file", path,
					"new_exec", newBinaryPath,
				)
			}
		}
	}
}

// maybeUpdateDesktopExec reads a single .desktop file, checks if it is a
// legacy launcher for spec, and rewrites the [Desktop Entry] Exec= line if needed.
// Returns true if the file was modified.
func maybeUpdateDesktopExec(path string, spec config.AppSpec, newBinaryPath, home string) bool {
	path = filepath.Clean(path)
	safeExec := sanitizeDesktopValue(newBinaryPath)
	if safeExec == "" {
		return false
	}

	// #nosec G703
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	content := string(data)

	// Quick pre-check: the file must mention the app in some way.
	appHint := strings.ToLower(spec.ID)
	if !strings.Contains(strings.ToLower(content), appHint) &&
		!strings.Contains(strings.ToLower(content), strings.ToLower(spec.Name)) {
		return false
	}

	// Parse and locate Exec= inside [Desktop Entry] in a single pass
	// (avoids bufio.Scanner's 64KB line limit and preserves all other sections).
	lines := strings.Split(content, "\n")
	var currentExec string
	execIdx := -1
	inDesktopEntry := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			inDesktopEntry = trimmed == "[Desktop Entry]"
			continue
		}
		if inDesktopEntry && strings.HasPrefix(line, "Exec=") {
			currentExec = strings.TrimPrefix(line, "Exec=")
			execIdx = i
			break
		}
	}

	// No Exec= found, or already points to the correct binary.
	if execIdx < 0 || currentExec == "" || currentExec == safeExec {
		return false
	}

	// Skip desktop files that are already managed by ag-up (pointing to our
	// managed paths) — avoid double-updating.
	if home != "" {
		managedPrefix := filepath.Join(home, ".local", "share", "antigravity") + string(filepath.Separator)
		if strings.HasPrefix(currentExec, managedPrefix) {
			return false
		}
	}

	lines[execIdx] = "Exec=" + safeExec
	newContent := strings.Join(lines, "\n")

	// Atomic write.
	dir, base := filepath.Split(path)
	tmp, err := os.CreateTemp(dir, base+".tmp.*")
	if err != nil {
		slog.Warn("desktop: sync legacy: cannot create temp file", "path", path, "error", err)
		return false
	}
	tmpPath := tmp.Name()
	// #nosec G703
	defer func() { _ = os.Remove(filepath.Clean(tmpPath)) }()

	// Preserve original permissions.
	// #nosec G703
	if info, err := os.Stat(path); err == nil {
		_ = tmp.Chmod(info.Mode())
	} else {
		_ = tmp.Chmod(0644)
	}

	if _, err := tmp.WriteString(newContent); err != nil {
		_ = tmp.Close()
		slog.Warn("desktop: sync legacy: write failed", "path", tmpPath, "error", err)
		return false
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		slog.Warn("desktop: sync legacy: sync failed", "path", tmpPath, "error", err)
		return false
	}
	if err := tmp.Close(); err != nil {
		slog.Warn("desktop: sync legacy: close failed", "path", tmpPath, "error", err)
		return false
	}

	// #nosec G703
	if err := os.Rename(tmpPath, path); err != nil {
		slog.Warn("desktop: sync legacy: rename failed", "path", path, "error", err)
		return false
	}

	return true
}
