package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
)

// ItemStatus represents the installation state of an item in the batch queue.
type ItemStatus int

const (
	StatusWaiting ItemStatus = iota
	StatusInstalling
	StatusDone
	StatusError
)

func (s ItemStatus) Label() string {
	switch s {
	case StatusWaiting:
		return "Aguardando"
	case StatusInstalling:
		return "Instalando..."
	case StatusDone:
		return "Concluído ✓"
	case StatusError:
		return "Erro ✗"
	default:
		return ""
	}
}

type installItemStartMsg struct {
	index int
	item  AppItem
}

type installLogLineMsg struct {
	index int
	line  string
}

type installItemDoneMsg struct {
	index int
	item  AppItem
	err   error
}

type installBatchDoneMsg struct{}

// CheckSystemPM checks the availability of the OS package manager (`winget` or `apt-get`).
func CheckSystemPM(ctx context.Context) (string, bool) {
	if runtime.GOOS == "windows" {
		ver, err := CheckWingetVersion(ctx)
		if err != nil {
			return "winget ausente (iniciando bootstrap...)", false
		}
		return "winget " + ver, true
	}

	if runtime.GOOS == "linux" {
		if _, err := exec.LookPath("apt-get"); err == nil {
			hasSnap := false
			if _, sErr := exec.LookPath("snap"); sErr == nil {
				hasSnap = true
			}
			if hasSnap {
				return "apt + snap disponíveis", true
			}
			return "apt disponível (snap ausente)", true
		}
		return "apt-get não encontrado", false
	}

	return fmt.Sprintf("SO %s", runtime.GOOS), false
}

// DetectInstalledApps checks which catalog items are already installed on the host.
func DetectInstalledApps(ctx context.Context, cat *Catalog) map[string]bool {
	installed := make(map[string]bool)
	if cat == nil {
		return installed
	}

	switch runtime.GOOS {
	case "windows":
		wingetBin := ResolveWingetPath()
		cmd := exec.CommandContext(ctx, wingetBin, "list", "--accept-source-agreements", "--disable-interactivity")
		out, err := cmd.Output()
		if err == nil {
			for id, ok := range ParseWingetListOutput(string(out), cat) {
				if ok {
					installed[id] = true
				}
			}
		}
		for _, c := range cat.Categories {
			for _, item := range c.Items {
				if !installed[item.ID] && item.BinCheck != "" {
					if _, lErr := exec.LookPath(item.BinCheck); lErr == nil {
						installed[item.ID] = true
					}
				}
			}
		}

	case "linux":
		dpkgInstalled := make(map[string]bool)
		if out, err := exec.CommandContext(ctx, "dpkg-query", "-W", "-f=${Package}\n").Output(); err == nil {
			for _, line := range strings.Split(string(out), "\n") {
				pkg := strings.TrimSpace(line)
				if pkg != "" {
					dpkgInstalled[strings.ToLower(pkg)] = true
				}
			}
		}

		snapInstalled := make(map[string]bool)
		if out, err := exec.CommandContext(ctx, "snap", "list").Output(); err == nil {
			lines := strings.Split(string(out), "\n")
			for i, line := range lines {
				if i == 0 {
					continue
				}
				fields := strings.Fields(line)
				if len(fields) > 0 {
					snapInstalled[strings.ToLower(fields[0])] = true
				}
			}
		}

		for _, c := range cat.Categories {
			for _, item := range c.Items {
				if !item.IsSupportedOnOS("linux") {
					continue
				}
				switch item.Linux.Method {
				case "apt", "deb":
					checkName := item.Linux.DpkgName
					if checkName == "" {
						fields := strings.Fields(item.Linux.Package)
						if len(fields) > 0 {
							checkName = fields[0]
						}
					}
					if checkName != "" && dpkgInstalled[strings.ToLower(checkName)] {
						installed[item.ID] = true
					}
				case "snap":
					if snapInstalled[strings.ToLower(item.Linux.Package)] {
						installed[item.ID] = true
					}
				case "npm":
					if item.BinCheck != "" {
						if _, err := exec.LookPath(item.BinCheck); err == nil {
							installed[item.ID] = true
						}
					}
				}
				if !installed[item.ID] && item.BinCheck != "" {
					if _, err := exec.LookPath(item.BinCheck); err == nil {
						installed[item.ID] = true
					}
				}
			}
		}
	}

	return installed
}

// ParseWingetListOutput parses `winget list` tabular output (in English or localized Windows locales)
// and returns a map of installed catalog item IDs.
func ParseWingetListOutput(raw string, cat *Catalog) map[string]bool {
	installed := make(map[string]bool)
	if cat == nil || strings.TrimSpace(raw) == "" {
		return installed
	}

	lines := strings.Split(raw, "\n")
	dividerIdx := -1
	for i, line := range lines {
		clean := cleanCRLine(line)
		trimmed := strings.TrimSpace(clean)
		if len(trimmed) >= 10 && strings.Trim(trimmed, "-") == "" {
			dividerIdx = i
			break
		}
	}

	tokens := make(map[string]bool)
	names := make(map[string]bool)

	nameColEndRune := -1
	startRow := 0
	if dividerIdx > 0 {
		startRow = dividerIdx + 1
		for j := dividerIdx - 1; j >= 0; j-- {
			hdr := cleanCRLine(lines[j])
			if strings.TrimSpace(hdr) != "" {
				nameColEndRune = findIDColumnRuneOffset(hdr)
				break
			}
		}
	}

	for i := startRow; i < len(lines); i++ {
		clean := cleanCRLine(lines[i])
		trimmed := strings.TrimSpace(clean)
		if trimmed == "" {
			continue
		}
		for _, tok := range strings.Fields(trimmed) {
			tokens[strings.ToLower(tok)] = true
		}
		if nameColEndRune > 0 {
			runes := []rune(clean)
			if len(runes) >= nameColEndRune {
				col1 := strings.TrimSpace(string(runes[:nameColEndRune]))
				if col1 != "" {
					names[strings.ToLower(col1)] = true
				}
			}
		}
	}

	for _, c := range cat.Categories {
		for _, item := range c.Items {
			if item.WingetID != "" && tokens[strings.ToLower(item.WingetID)] {
				installed[item.ID] = true
				continue
			}
			itemNameLower := strings.ToLower(item.Name)
			if names[itemNameLower] {
				installed[item.ID] = true
				continue
			}
			if len(itemNameLower) >= 6 {
				for n := range names {
					if strings.HasPrefix(n, itemNameLower+" ") {
						installed[item.ID] = true
						break
					}
				}
			}
		}
	}

	return installed
}

func cleanCRLine(line string) string {
	line = strings.TrimSuffix(line, "\r")
	if idx := strings.LastIndex(line, "\r"); idx >= 0 {
		line = line[idx+1:]
	}
	return line
}

func findIDColumnRuneOffset(header string) int {
	lower := strings.ToLower(header)
	for _, marker := range []string{" id ", " id\t"} {
		if byteIdx := strings.Index(lower, marker); byteIdx >= 0 {
			return utf8.RuneCountInString(header[:byteIdx]) + 1
		}
	}
	if strings.HasSuffix(lower, " id") {
		byteIdx := len(lower) - 2
		return utf8.RuneCountInString(header[:byteIdx])
	}
	return -1
}

// OrderInstallQueue builds an ordered slice of selected items:
// 1) Runtimes/DLLs first, 2) Node.js LTS before npm CLI agents, 3) all other apps, 4) npm CLIs.
func OrderInstallQueue(cat *Catalog, selected map[string]bool) []AppItem {
	var runtimes []AppItem
	var nodeItems []AppItem
	var normal []AppItem
	var npmItems []AppItem

	for _, c := range cat.Categories {
		for _, item := range c.Items {
			if !selected[item.ID] {
				continue
			}
			switch {
			case c.ID == "runtimes":
				runtimes = append(runtimes, item)
			case item.ID == "node-lts":
				nodeItems = append(nodeItems, item)
			case (runtime.GOOS == "windows" && item.WinNpmPkg != "") || (runtime.GOOS == "linux" && item.Linux.Method == "npm"):
				npmItems = append(npmItems, item)
			default:
				normal = append(normal, item)
			}
		}
	}

	queue := make([]AppItem, 0, len(runtimes)+len(nodeItems)+len(normal)+len(npmItems))
	queue = append(queue, runtimes...)
	queue = append(queue, nodeItems...)
	queue = append(queue, normal...)
	queue = append(queue, npmItems...)
	return queue
}

// RunInstallBatch installs each item in items sequentially and streams real-time progress
// and output lines over events before closing the channel.
func RunInstallBatch(ctx context.Context, items []AppItem, events chan<- tea.Msg) {
	defer close(events)

	aptUpdated := false
	for idx, item := range items {
		if ctx.Err() != nil {
			events <- installItemDoneMsg{index: idx, item: item, err: ctx.Err()}
			break
		}

		events <- installItemStartMsg{index: idx, item: item}
		emitLog := func(line string) {
			events <- installLogLineMsg{index: idx, line: line}
		}

		var err error
		switch runtime.GOOS {
		case "windows":
			err = installItemWindows(ctx, item, emitLog)
		case "linux":
			err = installItemLinux(ctx, item, &aptUpdated, emitLog)
		default:
			err = fmt.Errorf("sistema operacional não suportado: %s", runtime.GOOS)
		}

		events <- installItemDoneMsg{index: idx, item: item, err: err}
	}
}

func installItemWindows(ctx context.Context, item AppItem, logFn func(string)) error {
	if item.WingetID != "" {
		return runWingetInstall(ctx, item.WingetID, item.WingetSource, logFn)
	}
	if item.WinNpmPkg != "" {
		npmPath := resolveNpmWindows()
		if npmPath == "" {
			logFn("npm não encontrado no PATH. Instalando Node.js LTS oficial via winget primeiro...")
			if err := runWingetInstall(ctx, "OpenJS.NodeJS.LTS", "winget", logFn); err != nil {
				return fmt.Errorf("falha ao instalar Node.js pré-requisito para %s: %w", item.Name, err)
			}
			npmPath = resolveNpmWindows()
			if npmPath == "" {
				return fmt.Errorf("Node.js instalado, mas npm não foi localizado nesta sessão. Reabra o terminal e tente novamente")
			}
		}
		logFn(fmt.Sprintf("Executando: %s install -g %s", filepath.Base(npmPath), item.WinNpmPkg))
		return runCommandStreaming(ctx, logFn, npmPath, "install", "-g", item.WinNpmPkg)
	}
	return fmt.Errorf("nenhum método de instalação Windows definido para %s", item.Name)
}

func runWingetInstall(ctx context.Context, id, source string, logFn func(string)) error {
	if source == "" {
		source = "winget"
	}
	wingetBin := ResolveWingetPath()
	args := []string{
		"install",
		"--id", id,
		"--source", source,
		"--exact",
		"--silent",
		"--accept-package-agreements",
		"--accept-source-agreements",
	}
	logFn(fmt.Sprintf("Executando: winget %s", strings.Join(args, " ")))
	err := runCommandStreaming(ctx, logFn, wingetBin, args...)
	if err == nil {
		return nil
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code := exitErr.ExitCode()
		// Winget exit codes:
		// 0x8A15002B (-1978335189 / 2316632107): No applicable update found (already latest)
		// 0x8A150011 (-1978335215 / 2316632081): Package already installed
		// 0x8A150014 (-1978335212 / 2316632084): No package found matching input criteria
		switch uint32(code) {
		case 0x8A15002B, 0x8A150011:
			logFn("Pacote já instalado na versão mais recente (winget).")
			return nil
		case 0x8A150014:
			logFn(fmt.Sprintf("Pacote %s não encontrado na fonte %s (manifesto oficial indisponível no momento).", id, source))
		}
	}
	return err
}

func resolveNpmWindows() string {
	if p, err := exec.LookPath("npm"); err == nil && p != "" {
		return p
	}
	candidates := []string{
		filepath.Join(os.Getenv("ProgramFiles"), "nodejs", "npm.cmd"),
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "nodejs", "npm.cmd"),
		filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "nodejs", "npm.cmd"),
	}
	for _, c := range candidates {
		if c != "" {
			if info, err := os.Stat(c); err == nil && !info.IsDir() {
				return c
			}
		}
	}
	return ""
}

func installItemLinux(ctx context.Context, item AppItem, aptUpdated *bool, logFn func(string)) error {
	ensureAptUpdated := func() error {
		if *aptUpdated {
			return nil
		}
		logFn("Atualizando índice oficial APT: sudo apt-get update -qq")
		if err := runCommandStreaming(ctx, logFn, "sudo", "apt-get", "update", "-qq"); err != nil {
			return fmt.Errorf("falha no apt-get update: %w", err)
		}
		*aptUpdated = true
		return nil
	}

	switch item.Linux.Method {
	case "apt":
		if err := ensureAptUpdated(); err != nil {
			return err
		}
		pkgs := strings.Fields(item.Linux.Package)
		args := append([]string{"env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "install", "-y"}, pkgs...)
		logFn(fmt.Sprintf("Executando: sudo apt-get install -y %s", item.Linux.Package))
		return runCommandStreaming(ctx, logFn, "sudo", args...)

	case "snap":
		args := []string{"snap", "install", item.Linux.Package}
		if item.Linux.SnapClassic {
			args = append(args, "--classic")
		}
		logFn(fmt.Sprintf("Executando: sudo %s", strings.Join(args, " ")))
		return runCommandStreaming(ctx, logFn, "sudo", args...)

	case "deb":
		if err := ensureAptUpdated(); err != nil {
			return err
		}
		tmpFile, err := os.CreateTemp("", "setup-cli-*.deb")
		if err != nil {
			return err
		}
		tmpPath := tmpFile.Name()
		tmpFile.Close()
		defer os.Remove(tmpPath)

		logFn(fmt.Sprintf("Baixando pacote oficial .deb: %s", item.Linux.DebURL))
		if err := downloadFile(ctx, item.Linux.DebURL, tmpPath); err != nil {
			return fmt.Errorf("falha ao baixar .deb oficial: %w", err)
		}
		logFn(fmt.Sprintf("Instalando .deb via apt: sudo apt-get install -y %s", tmpPath))
		return runCommandStreaming(ctx, logFn, "sudo", "env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "install", "-y", tmpPath)

	case "npm":
		if _, err := exec.LookPath("npm"); err != nil {
			if err := ensureAptUpdated(); err != nil {
				return err
			}
			logFn("npm ausente. Instalando nodejs e npm oficiais via apt...")
			if err := runCommandStreaming(ctx, logFn, "sudo", "env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "install", "-y", "nodejs", "npm"); err != nil {
				return fmt.Errorf("falha ao instalar nodejs/npm: %w", err)
			}
		}
		logFn(fmt.Sprintf("Executando: sudo npm install -g %s", item.Linux.Package))
		return runCommandStreaming(ctx, logFn, "sudo", "npm", "install", "-g", item.Linux.Package)

	default:
		return fmt.Errorf("%s é exclusivo de Windows", item.Name)
	}
}

func runCommandStreaming(ctx context.Context, logFn func(string), name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		pw.Close()
		pr.Close()
		return err
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
		scanner.Split(scanCRLFOrCR)
		lastLine := ""
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || isSpinnerFrame(line) {
				continue
			}
			if line == lastLine {
				continue
			}
			lastLine = line
			logFn(line)
		}
	}()

	waitErr := cmd.Wait()
	pw.Close()
	wg.Wait()
	pr.Close()
	return waitErr
}

// scanCRLFOrCR splits streaming output on either '\n' or '\r' so winget/apt progress
// updates appear immediately in the log viewport without waiting for a newline.
func scanCRLFOrCR(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		adv := i + 1
		if data[i] == '\r' && adv < len(data) && data[adv] == '\n' {
			adv++
		}
		return adv, data[0:i], nil
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func isSpinnerFrame(s string) bool {
	switch s {
	case "-", "\\", "|", "/", "█", "▓", "▒", "░":
		return true
	default:
		return false
	}
}
