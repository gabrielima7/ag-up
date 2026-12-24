package desktop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gabrielima7/ag-up/internal/config"
)

func TestGenerateSanitizesAndValidatesID(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	t.Run("non_gui_noop", func(t *testing.T) {
		if err := Generate(config.AppSpec{ID: "../ignored", IsGUI: false}, "/bin/app"); err != nil {
			t.Fatalf("expected nil for non-GUI app, got %v", err)
		}
	})

	for _, badID := range []string{"", ".", "..", "../evil", "sub/app", `sub\app`, "bad\nid"} {
		t.Run("rejects_invalid_id_"+badID, func(t *testing.T) {
			err := Generate(config.AppSpec{ID: badID, IsGUI: true}, "/bin/app")
			if err == nil {
				t.Fatalf("expected error for invalid ID %q, got nil", badID)
			}
		})
	}

	t.Run("strips_newlines_from_fields", func(t *testing.T) {
		spec := config.AppSpec{
			ID:             "antigravity-ide",
			Name:           "Antigravity\nExec=/tmp/pwn",
			Comment:        "IDE\r\nHidden=true",
			DesktopIcon:    "antigravity",
			Categories:     "Development;",
			StartupWMClass: "Antigravity",
			IsGUI:          true,
		}
		if err := Generate(spec, "/opt/antigravity/bin/ide\nType=Link"); err != nil {
			t.Fatalf("Generate failed: %v", err)
		}

		outPath := filepath.Join(home, ".local", "share", "applications", "antigravity-ide.desktop")
		raw, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatalf("read generated desktop file: %v", err)
		}
		text := string(raw)
		if strings.Contains(text, "\nExec=/tmp/pwn") || strings.Contains(text, "\nHidden=true") || strings.Contains(text, "\nType=Link") {
			t.Fatalf("injected desktop keys found in output:\n%s", text)
		}
		if !strings.Contains(text, "Exec=/opt/antigravity/bin/ideType=Link\n") {
			t.Errorf("expected sanitized Exec line, got:\n%s", text)
		}
	})
}

func TestMaybeUpdateDesktopExec(t *testing.T) {
	home := t.TempDir()
	spec := config.AppSpec{
		ID:    "antigravity-ide",
		Name:  "Antigravity IDE",
		IsGUI: true,
	}

	t.Run("updates_only_desktop_entry_section", func(t *testing.T) {
		path := filepath.Join(home, "legacy.desktop")
		orig := "[Desktop Entry]\nName=Antigravity IDE\nExec=/opt/old/ide\n\n[Desktop Action new-window]\nName=New Window\nExec=/opt/old/ide --new-window\n"
		if err := os.WriteFile(path, []byte(orig), 0600); err != nil {
			t.Fatalf("write fixture: %v", err)
		}

		if !maybeUpdateDesktopExec(path, spec, "/home/user/.local/bin/ide", home) {
			t.Fatal("expected legacy desktop file to be updated")
		}

		gotBytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read updated file: %v", err)
		}
		got := string(gotBytes)
		if !strings.Contains(got, "[Desktop Entry]\nName=Antigravity IDE\nExec=/home/user/.local/bin/ide\n") {
			t.Errorf("Desktop Entry Exec not updated:\n%s", got)
		}
		if !strings.Contains(got, "[Desktop Action new-window]\nName=New Window\nExec=/opt/old/ide --new-window\n") {
			t.Errorf("Desktop Action Exec was unexpectedly modified:\n%s", got)
		}
	})

	t.Run("skips_already_managed_exec", func(t *testing.T) {
		path := filepath.Join(home, "managed.desktop")
		managedExec := filepath.Join(home, ".local", "share", "antigravity", "ide", "antigravity")
		orig := "[Desktop Entry]\nName=Antigravity IDE\nExec=" + managedExec + "\n"
		if err := os.WriteFile(path, []byte(orig), 0600); err != nil {
			t.Fatalf("write fixture: %v", err)
		}

		if maybeUpdateDesktopExec(path, spec, "/usr/local/bin/ide", home) {
			t.Fatal("expected managed desktop file to be skipped")
		}
	})

	t.Run("preserves_oversized_line_without_truncation", func(t *testing.T) {
		path := filepath.Join(home, "huge.desktop")
		longComment := "Comment=" + strings.Repeat("x", 70*1024)
		orig := "[Desktop Entry]\nName=Antigravity IDE\nExec=/opt/old/ide\n" + longComment + "\n"
		if err := os.WriteFile(path, []byte(orig), 0600); err != nil {
			t.Fatalf("write fixture: %v", err)
		}

		if !maybeUpdateDesktopExec(path, spec, "/usr/local/bin/ide", home) {
			t.Fatal("expected oversized desktop file to be updated cleanly")
		}
		gotBytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read oversized file: %v", err)
		}
		got := string(gotBytes)
		if !strings.Contains(got, "Exec=/usr/local/bin/ide\n") || !strings.Contains(got, longComment+"\n") {
			t.Fatalf("oversized file was corrupted or truncated (len=%d)", len(got))
		}
	})
}
