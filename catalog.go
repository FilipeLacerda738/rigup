package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

//go:embed catalog.json
var embeddedCatalogJSON []byte

// DefaultSelectionFile is the local filename used for saving and loading selections.
const DefaultSelectionFile = "selection.json"

// Catalog holds all application categories embedded in the binary.
type Catalog struct {
	Categories []Category `json:"categories"`
}

// Category groups related applications in the TUI.
type Category struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Items []AppItem `json:"items"`
}

// LinuxSpec describes how an application is installed from official sources on Ubuntu/Debian.
type LinuxSpec struct {
	Method      string `json:"method"`       // "apt", "snap", "deb", "npm", or "" (Windows-only)
	Package     string `json:"package"`      // apt package(s), snap name, or npm package
	SnapClassic bool   `json:"snap_classic"` // whether snap requires --classic
	DebURL      string `json:"deb_url"`      // official vendor .deb URL
	DpkgName    string `json:"dpkg_name"`    // installed package name for dpkg-query detection
}

// AppItem represents a single installable application in the catalog.
type AppItem struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Description  string    `json:"description"`
	WingetID     string    `json:"winget_id"`
	WingetSource string    `json:"winget_source"`
	WinNpmPkg    string    `json:"win_npm_pkg"`
	BinCheck     string    `json:"bin_check"`
	Linux        LinuxSpec `json:"linux"`
	Profiles     []string  `json:"profiles"`
}

// SelectionFile is the JSON structure persisted to selection.json.
type SelectionFile struct {
	Version     int      `json:"version"`
	SelectedIDs []string `json:"selected_ids"`
}

// LoadEmbeddedCatalog parses the embedded catalog.json into a Catalog struct.
func LoadEmbeddedCatalog() (*Catalog, error) {
	var cat Catalog
	if err := json.Unmarshal(embeddedCatalogJSON, &cat); err != nil {
		return nil, fmt.Errorf("erro ao carregar catalog.json embutido: %w", err)
	}
	if len(cat.Categories) == 0 {
		return nil, fmt.Errorf("catalog.json está vazio")
	}
	return &cat, nil
}

// IsSupportedOnOS reports whether the item can be installed on the given GOOS ("windows" or "linux").
func (item AppItem) IsSupportedOnOS(goos string) bool {
	switch goos {
	case "windows":
		return item.WingetID != "" || item.WinNpmPkg != ""
	case "linux":
		return item.Linux.Method != ""
	default:
		return false
	}
}

// SourceBadge returns a short label identifying the official package source for the given GOOS.
func (item AppItem) SourceBadge(goos string) string {
	switch goos {
	case "windows":
		if item.WingetID != "" {
			src := item.WingetSource
			if src == "" {
				src = "winget"
			}
			return fmt.Sprintf("%s: %s", src, item.WingetID)
		}
		if item.WinNpmPkg != "" {
			return fmt.Sprintf("npm: %s", item.WinNpmPkg)
		}
		return "Indisponível"
	case "linux":
		switch item.Linux.Method {
		case "apt":
			return fmt.Sprintf("apt: %s", item.Linux.Package)
		case "snap":
			if item.Linux.SnapClassic {
				return fmt.Sprintf("snap (--classic): %s", item.Linux.Package)
			}
			return fmt.Sprintf("snap: %s", item.Linux.Package)
		case "deb":
			return fmt.Sprintf("deb oficial: %s", item.Linux.DebURL)
		case "npm":
			return fmt.Sprintf("npm: %s", item.Linux.Package)
		default:
			return "Apenas Windows"
		}
	default:
		return "SO não suportado"
	}
}

// HasProfile reports whether the item belongs to the named quick profile.
func (item AppItem) HasProfile(profile string) bool {
	for _, p := range item.Profiles {
		if strings.EqualFold(p, profile) {
			return true
		}
	}
	return false
}

// ItemsByProfile returns all item IDs belonging to a profile that are supported on goos.
func (c *Catalog) ItemsByProfile(profile, goos string) []string {
	var ids []string
	for _, cat := range c.Categories {
		for _, item := range cat.Items {
			if item.HasProfile(profile) && item.IsSupportedOnOS(goos) {
				ids = append(ids, item.ID)
			}
		}
	}
	return ids
}

// FindItemByID looks up an application item by its catalog ID.
func (c *Catalog) FindItemByID(id string) (AppItem, bool) {
	for _, cat := range c.Categories {
		for _, item := range cat.Items {
			if item.ID == id {
				return item, true
			}
		}
	}
	return AppItem{}, false
}

// TotalItems returns the total number of applications in the catalog.
func (c *Catalog) TotalItems() int {
	total := 0
	for _, cat := range c.Categories {
		total += len(cat.Items)
	}
	return total
}

// SaveSelection writes the selected application IDs to a local JSON file.
func SaveSelection(path string, selected map[string]bool) (int, error) {
	ids := make([]string, 0, len(selected))
	for id, ok := range selected {
		if ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)

	payload := SelectionFile{
		Version:     1,
		SelectedIDs: ids,
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return 0, fmt.Errorf("erro ao serializar seleção: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0644); err != nil {
		return 0, fmt.Errorf("erro ao gravar %s: %w", path, err)
	}
	return len(ids), nil
}

// LoadSelection reads selected application IDs from a local JSON file and filters
// out unknown IDs or items unsupported on the given OS.
func LoadSelection(path string, cat *Catalog, goos string) (map[string]bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("erro ao ler %s: %w", path, err)
	}

	var payload SelectionFile
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("arquivo %s inválido: %w", path, err)
	}

	loaded := make(map[string]bool, len(payload.SelectedIDs))
	for _, id := range payload.SelectedIDs {
		item, ok := cat.FindItemByID(id)
		if ok && item.IsSupportedOnOS(goos) {
			loaded[id] = true
		}
	}
	return loaded, nil
}
