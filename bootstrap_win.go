package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const wingetLatestReleaseAPI = "https://api.github.com/repos/microsoft/winget-cli/releases/latest"

type githubRelease struct {
	TagName string        `json:"tag_name"`
	Assets  []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// ResolveWingetPath locates winget.exe in PATH or the standard WindowsApps directory.
func ResolveWingetPath() string {
	if p, err := exec.LookPath("winget"); err == nil && p != "" {
		return p
	}
	if runtime.GOOS == "windows" {
		localAppData := os.Getenv("LOCALAPPDATA")
		if localAppData != "" {
			candidate := filepath.Join(localAppData, "Microsoft", "WindowsApps", "winget.exe")
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate
			}
		}
	}
	return "winget"
}

// CheckWingetVersion runs `winget --version` and returns the trimmed version string.
func CheckWingetVersion(ctx context.Context) (string, error) {
	wingetBin := ResolveWingetPath()
	cmd := exec.CommandContext(ctx, wingetBin, "--version")
	out, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(out))
	if err != nil {
		return "", fmt.Errorf("winget indisponível: %w (%s)", err, trimmed)
	}
	if trimmed == "" {
		return "instalado", nil
	}
	return trimmed, nil
}

// BootstrapWinget downloads and installs the latest official Microsoft.DesktopAppInstaller
// .msixbundle from Microsoft's GitHub releases API when winget is missing on Windows 10/11.
func BootstrapWinget(ctx context.Context, logFn func(string)) (string, error) {
	if runtime.GOOS != "windows" {
		return "", fmt.Errorf("bootstrap do winget suportado apenas no Windows")
	}

	emit := func(msg string) {
		if logFn != nil {
			logFn(msg)
		}
	}

	emit("winget não detectado. Consultando API oficial da Microsoft (microsoft/winget-cli)...")
	rel, err := fetchLatestWingetRelease(ctx)
	if err != nil {
		return "", err
	}

	var msixBundleURL, msixBundleName string
	var depsZipURL string
	for _, a := range rel.Assets {
		lower := strings.ToLower(a.Name)
		if strings.HasSuffix(lower, ".msixbundle") && strings.Contains(lower, "desktopappinstaller") {
			msixBundleURL = a.BrowserDownloadURL
			msixBundleName = a.Name
		} else if strings.EqualFold(a.Name, "DesktopAppInstaller_Dependencies.zip") {
			depsZipURL = a.BrowserDownloadURL
		}
	}

	if msixBundleURL == "" {
		return "", fmt.Errorf("asset .msixbundle não encontrado na release %s", rel.TagName)
	}

	tmpDir, err := os.MkdirTemp("", "setup-cli-winget-*")
	if err != nil {
		return "", fmt.Errorf("erro ao criar pasta temporária: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	bundlePath := filepath.Join(tmpDir, msixBundleName)
	emit(fmt.Sprintf("Baixando %s (%s)...", msixBundleName, rel.TagName))
	if err := downloadFile(ctx, msixBundleURL, bundlePath); err != nil {
		return "", fmt.Errorf("falha ao baixar %s: %w", msixBundleName, err)
	}

	emit("Instalando Microsoft.DesktopAppInstaller via Add-AppxPackage...")
	if err := runAddAppxPackage(ctx, bundlePath, nil); err != nil {
		if depsZipURL == "" {
			return "", fmt.Errorf("falha ao instalar App Installer: %w", err)
		}
		emit("Tentando novamente com dependências oficiais (DesktopAppInstaller_Dependencies.zip)...")
		depsZipPath := filepath.Join(tmpDir, "DesktopAppInstaller_Dependencies.zip")
		if dlErr := downloadFile(ctx, depsZipURL, depsZipPath); dlErr != nil {
			return "", fmt.Errorf("falha no Add-AppxPackage (%w) e no download de dependências (%v)", err, dlErr)
		}
		depsDir := filepath.Join(tmpDir, "deps")
		depFiles, exErr := extractArchPackages(depsZipPath, depsDir, runtime.GOARCH)
		if exErr != nil {
			return "", fmt.Errorf("falha ao extrair dependências do winget: %w", exErr)
		}
		if retryErr := runAddAppxPackage(ctx, bundlePath, depFiles); retryErr != nil {
			return "", fmt.Errorf("falha ao instalar App Installer com dependências: %w", retryErr)
		}
	}

	// Give WindowsApp alias a moment to register if needed.
	time.Sleep(1 * time.Second)
	ver, err := CheckWingetVersion(ctx)
	if err != nil {
		return "", fmt.Errorf("instalação concluída, mas winget ainda não respondeu: %w", err)
	}
	emit(fmt.Sprintf("winget %s instalado com sucesso!", ver))
	return ver, nil
}

func fetchLatestWingetRelease(ctx context.Context) (*githubRelease, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, wingetLatestReleaseAPI, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "setup-cli/1.0")
	req.Header.Set("Accept", "application/vnd.github+json")

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("erro ao consultar API do GitHub: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("API do GitHub retornou HTTP %d", resp.StatusCode)
	}

	var rel githubRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, fmt.Errorf("erro ao decodificar JSON da release do winget: %w", err)
	}
	return &rel, nil
}

func downloadFile(ctx context.Context, url, destPath string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "setup-cli/1.0")

	client := &http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d ao baixar %s", resp.StatusCode, url)
	}

	f, err := os.Create(destPath)
	if err != nil {
		return err
	}
	defer f.Close()

	if _, err := io.Copy(f, resp.Body); err != nil {
		return err
	}
	return f.Close()
}

func runAddAppxPackage(ctx context.Context, bundlePath string, depPaths []string) error {
	escapedBundle := escapePSString(bundlePath)
	script := fmt.Sprintf("Add-AppxPackage -Path '%s'", escapedBundle)
	if len(depPaths) > 0 {
		quotedDeps := make([]string, 0, len(depPaths))
		for _, d := range depPaths {
			quotedDeps = append(quotedDeps, "'"+escapePSString(d)+"'")
		}
		script += " -DependencyPath " + strings.Join(quotedDeps, ",")
	}
	cmd := exec.CommandContext(ctx, "powershell.exe",
		"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func escapePSString(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

func extractArchPackages(zipPath, destDir, goarch string) ([]string, error) {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, err
	}
	defer r.Close()

	archToken := "x64"
	switch goarch {
	case "arm64":
		archToken = "arm64"
	case "386":
		archToken = "x86"
	}

	if err := os.MkdirAll(destDir, 0755); err != nil {
		return nil, err
	}

	cleanDest := filepath.Clean(destDir) + string(os.PathSeparator)
	var extracted []string

	for _, f := range r.File {
		if f.FileInfo().IsDir() {
			continue
		}
		lower := strings.ToLower(f.Name)
		if !strings.HasSuffix(lower, ".appx") && !strings.HasSuffix(lower, ".msix") {
			continue
		}
		if !strings.Contains(lower, "/"+archToken+"/") && !strings.HasPrefix(lower, archToken+"/") && !strings.Contains(lower, "_"+archToken+"_") {
			continue
		}

		targetPath := filepath.Join(destDir, filepath.FromSlash(f.Name))
		cleanTarget := filepath.Clean(targetPath)
		if !strings.HasPrefix(cleanTarget, cleanDest) {
			return nil, fmt.Errorf("caminho inválido no zip: %s", f.Name)
		}

		if err := os.MkdirAll(filepath.Dir(cleanTarget), 0755); err != nil {
			return nil, err
		}

		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		outFile, err := os.Create(cleanTarget)
		if err != nil {
			rc.Close()
			return nil, err
		}
		_, copyErr := io.Copy(outFile, rc)
		closeErr := outFile.Close()
		rc.Close()
		if copyErr != nil {
			return nil, copyErr
		}
		if closeErr != nil {
			return nil, closeErr
		}

		extracted = append(extracted, cleanTarget)
	}
	return extracted, nil
}
