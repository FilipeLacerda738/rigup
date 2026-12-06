package main

import (
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestEmbeddedCatalogIntegrity(t *testing.T) {
	cat, err := LoadEmbeddedCatalog()
	if err != nil {
		t.Fatalf("LoadEmbeddedCatalog() failed: %v", err)
	}

	expectedCats := []string{
		"browsers", "ai", "runtimes", "hardware", "gaming",
		"dev", "downloads", "multimedia", "utilities",
	}
	if len(cat.Categories) != len(expectedCats) {
		t.Fatalf("expected %d categories, got %d", len(expectedCats), len(cat.Categories))
	}
	for i, wantID := range expectedCats {
		if cat.Categories[i].ID != wantID {
			t.Errorf("category[%d]: want %q, got %q", i, wantID, cat.Categories[i].ID)
		}
	}

	if got := cat.TotalItems(); got != 134 {
		t.Errorf("expected 134 apps in catalog, got %d", got)
	}

	seenIDs := make(map[string]bool)
	validProfiles := map[string]bool{"dev": true, "gamer": true, "essential": true, "ai": true}
	validLinuxMethods := map[string]bool{"": true, "apt": true, "snap": true, "deb": true, "npm": true}

	for _, c := range cat.Categories {
		if len(c.Items) == 0 {
			t.Errorf("category %q has no items", c.ID)
		}
		for _, item := range c.Items {
			if item.ID == "" || item.Name == "" || item.Description == "" {
				t.Errorf("item in %q missing required metadata: %+v", c.ID, item)
			}
			if seenIDs[item.ID] {
				t.Errorf("duplicate item ID %q", item.ID)
			}
			seenIDs[item.ID] = true

			if !item.IsSupportedOnOS("windows") {
				t.Errorf("item %q must have a Windows installation method", item.ID)
			}
			if !validLinuxMethods[item.Linux.Method] {
				t.Errorf("item %q has invalid Linux method %q", item.ID, item.Linux.Method)
			}
			for _, p := range item.Profiles {
				if !validProfiles[p] {
					t.Errorf("item %q has invalid profile %q", item.ID, p)
				}
			}
		}
	}
}

func TestParseWingetListOutput(t *testing.T) {
	cat, err := LoadEmbeddedCatalog()
	if err != nil {
		t.Fatalf("LoadEmbeddedCatalog: %v", err)
	}

	sample := strings.Join([]string{
		"-\r\\\r|\r/\rNome                                                           ID                                   Versão          Disponível\r",
		"--------------------------------------------------------------------------------------------------------------------------------\r",
		"Antigravity 2.38.0                                             Google.Antigravity                   2.38.0          \r",
		"Google Chrome                                                  ARP\\Machine\\X86\\Google Chrome        158.0.8127.108  \r",
		"Microsoft Visual C++ v14 Redistributable (x64) - 14.52.37029   Microsoft.VCRedist.2015+.x64         14.52.37029.0   \r",
		"Janitor Helper                                                 Someone.Janitor                      1.0.0           \r",
		"Goober Tool                                                    Someone.Goober                       2.0.0           \r",
	}, "\n")

	installed := ParseWingetListOutput(sample, cat)

	if !installed["google-antigravity"] {
		t.Errorf("expected google-antigravity to be detected")
	}
	if !installed["google-chrome"] {
		t.Errorf("expected google-chrome ARP entry to be detected")
	}
	if !installed["vcredist-2015-x64"] {
		t.Errorf("expected vcredist-2015-x64 to be detected")
	}
	if installed["jan"] {
		t.Errorf("did not expect 'Janitor Helper' to false-positive as 'Jan'")
	}
	if installed["go"] {
		t.Errorf("did not expect 'Goober Tool' to false-positive as 'Go'")
	}
}

func TestSelectionSaveAndLoad(t *testing.T) {
	cat, err := LoadEmbeddedCatalog()
	if err != nil {
		t.Fatalf("LoadEmbeddedCatalog: %v", err)
	}

	tmpPath := filepath.Join(t.TempDir(), "selection.json")
	sel := map[string]bool{
		"google-chrome":   true,
		"vcredist-2015-x64": true,
		"git":             true,
	}

	count, err := SaveSelection(tmpPath, sel)
	if err != nil {
		t.Fatalf("SaveSelection failed: %v", err)
	}
	if count != 3 {
		t.Fatalf("expected 3 saved items, got %d", count)
	}

	winLoaded, err := LoadSelection(tmpPath, cat, "windows")
	if err != nil {
		t.Fatalf("LoadSelection (windows) failed: %v", err)
	}
	if len(winLoaded) != 3 {
		t.Errorf("expected 3 items on windows, got %d", len(winLoaded))
	}

	linuxLoaded, err := LoadSelection(tmpPath, cat, "linux")
	if err != nil {
		t.Fatalf("LoadSelection (linux) failed: %v", err)
	}
	if !linuxLoaded["google-chrome"] || !linuxLoaded["git"] || linuxLoaded["vcredist-2015-x64"] {
		t.Errorf("unexpected linux filtered selection: %+v", linuxLoaded)
	}
}

func TestOrderInstallQueue(t *testing.T) {
	cat, err := LoadEmbeddedCatalog()
	if err != nil {
		t.Fatalf("LoadEmbeddedCatalog: %v", err)
	}

	sel := map[string]bool{
		"gemini-cli":        true,
		"google-chrome":     true,
		"node-lts":          true,
		"vcredist-2015-x64": true,
	}
	q := OrderInstallQueue(cat, sel)
	if len(q) != 4 {
		t.Fatalf("expected 4 queued items, got %d", len(q))
	}
	if q[0].ID != "vcredist-2015-x64" {
		t.Errorf("expected runtime first, got %s", q[0].ID)
	}
	if q[1].ID != "node-lts" {
		t.Errorf("expected node-lts second, got %s", q[1].ID)
	}
	if q[2].ID != "google-chrome" {
		t.Errorf("expected normal app third, got %s", q[2].ID)
	}
	if q[3].ID != "gemini-cli" {
		t.Errorf("expected npm CLI last, got %s", q[3].ID)
	}
}

func TestUIModelTransitions(t *testing.T) {
	cat, err := LoadEmbeddedCatalog()
	if err != nil {
		t.Fatalf("LoadEmbeddedCatalog: %v", err)
	}

	// 1. Test Linux [Apenas Windows] protection
	selPath := filepath.Join(t.TempDir(), "selection.json")
	mLinux := NewModel(cat, "linux", selPath)
	mLinux.activeCat = 2 // DLLs & Runtimes; first item is Windows-only VC++ 2015 x64
	updated, _ := mLinux.Update(tea.KeyMsg{Type: tea.KeySpace})
	mLinux = updated.(Model)
	if len(mLinux.selected) != 0 {
		t.Errorf("expected Windows-only item to stay unselected on Linux")
	}

	// 2. Test Windows browsing, profiles, search, save/load, and retry flow
	m := NewModel(cat, "windows", selPath)

	// Toggle first item (Google Chrome) with Space
	u, _ := m.Update(tea.KeyMsg{Type: tea.KeySpace})
	m = u.(Model)
	if !m.selected["google-chrome"] {
		t.Errorf("expected google-chrome selected after Space")
	}

	// Apply F1 (Dev), then F5 (Clear)
	u, _ = m.Update(tea.KeyMsg{Type: tea.KeyF1})
	m = u.(Model)
	if len(m.selected) == 0 || !m.selected["git"] {
		t.Errorf("expected F1 Dev profile to select git")
	}

	u, _ = m.Update(tea.KeyMsg{Type: tea.KeyF5})
	m = u.(Model)
	if len(m.selected) != 0 {
		t.Errorf("expected F5 to clear selection, got %d", len(m.selected))
	}

	// Toggle entire category with 'a'
	m.activeCat = 0 // Browsers (7 items)
	u, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	m = u.(Model)
	if len(m.selected) != 7 {
		t.Errorf("expected 'a' to select all 7 browsers, got %d", len(m.selected))
	}

	// Save with 's', clear with F5, reload with 'l'
	u, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	m = u.(Model)
	u, _ = m.Update(tea.KeyMsg{Type: tea.KeyF5})
	m = u.(Model)
	u, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'l'}})
	m = u.(Model)
	if len(m.selected) != 7 {
		t.Errorf("expected 'l' to restore 7 saved browsers, got %d", len(m.selected))
	}

	// Instant search '/'
	u, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	m = u.(Model)
	for _, r := range "ollama" {
		u, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = u.(Model)
	}
	if len(m.visibleEntries()) == 0 || m.visibleEntries()[0].item.ID != "ollama" {
		t.Errorf("expected search 'ollama' to match ollama")
	}

	// Summary + Retry ('R') simulation
	m.mode = viewSummary
	m.queue = []queueEntry{
		{item: cat.Categories[0].Items[0], status: StatusDone},
		{item: cat.Categories[0].Items[1], status: StatusError, errMsg: "simulated failure"},
	}
	done, failed := m.summaryCounts()
	if done != 1 || failed != 1 {
		t.Errorf("expected 1 done, 1 failed; got %d done, %d failed", done, failed)
	}
	// Verify view renders cleanly in all modes
	if out := m.View(); !strings.Contains(out, "Resumo da Instalação") {
		t.Errorf("expected summary view output")
	}
}
