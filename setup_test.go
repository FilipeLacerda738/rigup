package main

import (
	"encoding/json"
	"errors"
	"os"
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

func TestWaitForInstallEventNilSafe(t *testing.T) {
	if cmd := waitForInstallEvent(nil); cmd != nil {
		t.Errorf("expected nil tea.Cmd when events channel is nil")
	}
}

func TestEnterStartsInstallAndStreamsLogs(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	cat, err := LoadEmbeddedCatalog()
	if err != nil {
		t.Fatalf("LoadEmbeddedCatalog: %v", err)
	}

	selPath := filepath.Join(t.TempDir(), "selection.json")
	m := NewModel(cat, "windows", selPath)
	m.selected["7zip"] = true

	// 1. Pressing Enter before PM is ready must stay in browse mode with warning.
	m.pmReady = false
	u, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = u.(Model)
	if m.mode != viewBrowse {
		t.Fatalf("expected browse mode while pmReady=false, got %v", m.mode)
	}
	if cmd != nil {
		t.Errorf("expected nil cmd while pmReady=false")
	}

	// 2. Pressing Enter when PM is ready starts install and binds non-nil installEvents.
	m.pmReady = true
	u, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = u.(Model)
	if m.installCancel != nil {
		defer m.installCancel()
	}
	if m.mode != viewInstalling {
		t.Fatalf("expected viewInstalling after Enter, got %v", m.mode)
	}
	if m.installEvents == nil {
		t.Fatalf("expected non-nil installEvents after Enter")
	}
	if cmd == nil {
		t.Fatalf("expected non-nil tea.Cmd listening to installEvents after Enter")
	}
	// Cancel background goroutine immediately so we can feed deterministic UI events.
	m.installCancel()

	item := m.queue[0].item
	u, _ = m.Update(installItemStartMsg{index: 0, item: item})
	m = u.(Model)
	u, _ = m.Update(installLogLineMsg{index: 0, line: "Baixando https://7-zip.org/a/7z.msi"})
	m = u.(Model)
	if m.queue[0].status != StatusInstalling {
		t.Errorf("expected item status Installing, got %v", m.queue[0].status)
	}
	view := m.View()
	if !strings.Contains(view, "Baixando https://7-zip.org/a/7z.msi") {
		t.Errorf("expected real-time log line in View(), got:\n%s", view)
	}

	u, _ = m.Update(installItemDoneMsg{index: 0, item: item, err: nil})
	m = u.(Model)
	if m.queue[0].status != StatusDone || !m.installed[item.ID] {
		t.Errorf("expected item marked done & installed")
	}

	u, _ = m.Update(installBatchDoneMsg{})
	m = u.(Model)
	if m.mode != viewSummary {
		t.Errorf("expected viewSummary after installBatchDoneMsg, got %v", m.mode)
	}
}

func TestClassifyWingetExitCode(t *testing.T) {
	cases := []struct {
		name      string
		code      uint32
		wantOK    bool
		wantRetry bool
	}{
		{"success", 0, true, false},
		{"no applicable update", 0x8A15002B, true, false},
		{"already installed", 0x8A150061, true, false},
		{"reboot required winget", 0x8A150109, true, false},
		{"reboot required msi 3010", 3010, true, false},
		{"reboot initiated msi 1641", 1641, true, false},
		{"hash mismatch must fail", 0x8A150011, false, false},
		{"not found", 0x8A150014, false, false},
		{"msi busy 1618 retryable", 1618, false, true},
		{"winget db busy retryable", 0x8A150001, false, true},
		{"installer busy retryable", 0x8A15010E, false, true},
		{"unknown failure", 1, false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, retry, _ := classifyWingetExitCode(int(tc.code))
			if ok != tc.wantOK || retry != tc.wantRetry {
				t.Errorf("code=0x%X: got (ok=%v, retry=%v), want (ok=%v, retry=%v)",
					tc.code, ok, retry, tc.wantOK, tc.wantRetry)
			}
		})
	}
}

func TestSanitizeLogLineAndSpinner(t *testing.T) {
	raw := "\x1b[?25l\x1b[32mBaixando\x1b[0m https://example.com/app.msi\x1b[K"
	got := sanitizeLogLine(raw)
	want := "Baixando https://example.com/app.msi"
	if got != want {
		t.Errorf("sanitizeLogLine: got %q, want %q", got, want)
	}

	for _, noisy := range []string{"", "-", "\\", "|", "/", "███░░░", "  ▓▒░  "} {
		if !isSpinnerFrame(noisy) {
			t.Errorf("expected %q to be treated as spinner/noise frame", noisy)
		}
	}
	if isSpinnerFrame("12.4 MB / 48.0 MB") {
		t.Errorf("progress text with bytes should not be filtered as spinner frame")
	}
}

func TestStickyLogScrollAndWrap(t *testing.T) {
	cat, err := LoadEmbeddedCatalog()
	if err != nil {
		t.Fatalf("LoadEmbeddedCatalog: %v", err)
	}
	m := NewModel(cat, "windows", filepath.Join(t.TempDir(), "selection.json"))
	m.width = 110
	m.height = 24
	m.resizeComponents()

	for i := 0; i < 40; i++ {
		m.appendLog("Linha de teste longa para verificar quebra e rolagem automática no viewport do log")
	}
	if !m.logViewport.AtBottom() {
		t.Errorf("expected viewport to stay at bottom while tailing")
	}

	// Scroll up; subsequent log appends must NOT yank the user back to bottom.
	m.logViewport.GotoTop()
	if m.logViewport.AtBottom() {
		t.Fatalf("expected viewport not at bottom after GotoTop")
	}
	m.appendLog("Nova linha enquanto usuário lê o topo")
	if m.logViewport.AtBottom() {
		t.Errorf("expected sticky scroll to preserve user's scroll position when not at bottom")
	}
}

func TestEnsureFastWingetSettingsAt(t *testing.T) {
	// 1. Missing file -> creates settings.json with wininet
	dir1 := t.TempDir()
	p1 := filepath.Join(dir1, "settings.json")
	changed, err := ensureFastWingetSettingsAt(p1, nil)
	if err != nil || !changed {
		t.Fatalf("case 1: expected changed=true, err=nil; got changed=%v, err=%v", changed, err)
	}
	var cfg map[string]any
	raw, _ := os.ReadFile(p1)
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("case 1: invalid json written: %v", err)
	}
	netMap := cfg["network"].(map[string]any)
	if netMap["downloader"] != "wininet" {
		t.Errorf("case 1: expected downloader=wininet, got %v", netMap["downloader"])
	}

	// 2. Existing custom downloader -> untouched
	dir2 := t.TempDir()
	p2 := filepath.Join(dir2, "settings.json")
	_ = os.WriteFile(p2, []byte(`{"network":{"downloader":"do"}}`), 0644)
	changed, err = ensureFastWingetSettingsAt(p2, nil)
	if err != nil || changed {
		t.Fatalf("case 2: expected changed=false, err=nil; got changed=%v, err=%v", changed, err)
	}

	// 3. JSONC with comments -> preserved untouched
	dir3 := t.TempDir()
	p3 := filepath.Join(dir3, "settings.json")
	commented := "// user comment\n{\n  \"visual\": {\"progressBar\": \"rainbow\"}\n}\n"
	_ = os.WriteFile(p3, []byte(commented), 0644)
	changed, err = ensureFastWingetSettingsAt(p3, nil)
	if err != nil || changed {
		t.Fatalf("case 3: expected JSONC untouched; got changed=%v, err=%v", changed, err)
	}
	after, _ := os.ReadFile(p3)
	if string(after) != commented {
		t.Errorf("case 3: JSONC file was modified")
	}
}

func TestParseWingetListTruncatedIDsAndSearchByID(t *testing.T) {
	cat, err := LoadEmbeddedCatalog()
	if err != nil {
		t.Fatalf("LoadEmbeddedCatalog: %v", err)
	}

	sample := strings.Join([]string{
		"Nome                                       ID                                 Versão\r",
		"-------------------------------------------------------------------------------------\r",
		"Intel Driver & Support Assistant           Intel.IntelDriverAndSupportAssis…  24.2.0\r",
	}, "\n")
	installed := ParseWingetListOutput(sample, cat)
	if !installed["intel-dsa"] {
		t.Errorf("expected truncated winget ID to match intel-dsa")
	}

	m := NewModel(cat, "windows", filepath.Join(t.TempDir(), "sel.json"))
	m.searchQuery = "vcredist-2015-x64"
	entries := m.visibleEntries()
	if len(entries) == 0 || entries[0].item.ID != "vcredist-2015-x64" {
		t.Errorf("expected search by catalog ID to match vcredist-2015-x64")
	}

	m.searchQuery = "@google/gemini-cli"
	entries = m.visibleEntries()
	if len(entries) == 0 || entries[0].item.ID != "gemini-cli" {
		t.Errorf("expected search by npm package to match gemini-cli")
	}

	// Ensure narrow and wide install views render cleanly without errors.
	m.mode = viewInstalling
	m.queue = []queueEntry{
		{item: cat.Categories[0].Items[0], status: StatusInstalling},
		{item: cat.Categories[0].Items[1], status: StatusError, errMsg: errors.New("boom").Error()},
	}
	for _, dims := range [][2]int{{80, 24}, {120, 36}} {
		m.width = dims[0]
		m.height = dims[1]
		m.resizeComponents()
		if out := m.View(); out == "" {
			t.Errorf("empty View() at %dx%d", dims[0], dims[1])
		}
	}
}
