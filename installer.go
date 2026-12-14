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
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
)

const maxWindowsParallelWorkers = 3

var (
	ansiCSIRegex = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	ansiOSCRegex = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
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
		cmd.WaitDelay = 5 * time.Second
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
	var truncatedIDPrefixes []string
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
			low := strings.ToLower(tok)
			tokens[low] = true
			if strings.HasSuffix(low, "…") {
				prefix := strings.TrimSuffix(low, "…")
				if utf8.RuneCountInString(prefix) >= 12 && strings.Contains(prefix, ".") {
					truncatedIDPrefixes = append(truncatedIDPrefixes, prefix)
				}
			}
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
			if item.WingetID != "" {
				widLower := strings.ToLower(item.WingetID)
				if tokens[widLower] {
					installed[item.ID] = true
					continue
				}
				matchedTrunc := false
				for _, pref := range truncatedIDPrefixes {
					if strings.HasPrefix(widLower, pref) {
						matchedTrunc = true
						break
					}
				}
				if matchedTrunc {
					installed[item.ID] = true
					continue
				}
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

// batchLogger writes install logs both to the TUI events channel and to a persistent file on disk.
type batchLogger struct {
	mu     sync.Mutex
	file   *os.File
	path   string
	events chan<- tea.Msg
}

func newBatchLogger(events chan<- tea.Msg) *batchLogger {
	bl := &batchLogger{events: events}
	logPath := filepath.Join(os.TempDir(), "setup-cli-install.log")
	f, err := os.Create(logPath)
	if err == nil {
		bl.file = f
		bl.path = logPath
	}
	return bl
}

func (bl *batchLogger) Close() {
	bl.mu.Lock()
	defer bl.mu.Unlock()
	if bl.file != nil {
		_ = bl.file.Close()
		bl.file = nil
	}
}

func (bl *batchLogger) WriteLine(ctx context.Context, idx int, line string) {
	bl.mu.Lock()
	if bl.file != nil {
		_, _ = fmt.Fprintf(bl.file, "[%s] %s\n", time.Now().Format("15:04:05"), line)
	}
	bl.mu.Unlock()

	sendEvent(ctx, bl.events, installLogLineMsg{index: idx, line: line})
}

func sendEvent(ctx context.Context, events chan<- tea.Msg, msg tea.Msg) {
	if events == nil {
		return
	}
	select {
	case events <- msg:
		return
	case <-ctx.Done():
		// Context was canceled (e.g., Esc returns to summary while Ctrl+C exits).
		// Give the UI a brief window to receive cancellation updates without deadlocking if it already quit.
		timer := time.NewTimer(250 * time.Millisecond)
		defer timer.Stop()
		select {
		case events <- msg:
		case <-timer.C:
		}
	}
}

// RunInstallBatch installs each item in items and streams real-time progress
// and output lines over events before closing the channel.
// On Windows, runtimes/prerequisites run sequentially first, independent winget apps
// install in parallel (up to 3 workers) with automatic MSI-busy retry, and npm CLIs run last.
func RunInstallBatch(ctx context.Context, items []AppItem, events chan<- tea.Msg) {
	defer close(events)

	logger := newBatchLogger(events)
	defer logger.Close()

	if logger.path != "" {
		logger.WriteLine(ctx, -1, fmt.Sprintf("Log salvo em: %s", logger.path))
	}

	if runtime.GOOS == "windows" {
		runInstallBatchWindows(ctx, items, events, logger)
		return
	}

	aptUpdated := false
	for idx, item := range items {
		if ctx.Err() != nil {
			sendEvent(ctx, events, installItemDoneMsg{index: idx, item: item, err: ctx.Err()})
			break
		}

		sendEvent(ctx, events, installItemStartMsg{index: idx, item: item})
		emitLog := func(line string) {
			logger.WriteLine(ctx, idx, line)
		}

		var err error
		switch runtime.GOOS {
		case "linux":
			err = installItemLinux(ctx, item, &aptUpdated, emitLog)
		default:
			err = fmt.Errorf("sistema operacional não suportado: %s", runtime.GOOS)
		}

		sendEvent(ctx, events, installItemDoneMsg{index: idx, item: item, err: err})
	}
}

type indexedItem struct {
	idx  int
	item AppItem
}

func isSerialWindowsPhase(item AppItem) bool {
	if item.ID == "node-lts" || item.ID == "directx-runtime" || item.ID == "openal" || item.ID == "vulkan-runtime" {
		return true
	}
	return strings.HasPrefix(item.ID, "vcredist-") ||
		strings.HasPrefix(item.ID, "dotnet-desktop-") ||
		strings.HasPrefix(item.ID, "dotnet-framework-")
}

func runInstallBatchWindows(ctx context.Context, items []AppItem, events chan<- tea.Msg, logger *batchLogger) {
	EnsureFastWingetSettings(func(msg string) {
		logger.WriteLine(ctx, -1, msg)
	})

	var serialFirst []indexedItem
	var parallelApps []indexedItem
	var npmAfter []indexedItem

	for i, it := range items {
		entry := indexedItem{idx: i, item: it}
		switch {
		case isSerialWindowsPhase(it):
			serialFirst = append(serialFirst, entry)
		case it.WinNpmPkg != "":
			npmAfter = append(npmAfter, entry)
		default:
			parallelApps = append(parallelApps, entry)
		}
	}

	var retryMu sync.Mutex

	runOne := func(entry indexedItem, prefixName bool) {
		if ctx.Err() != nil {
			sendEvent(ctx, events, installItemDoneMsg{index: entry.idx, item: entry.item, err: ctx.Err()})
			return
		}
		sendEvent(ctx, events, installItemStartMsg{index: entry.idx, item: entry.item})
		emitLog := func(line string) {
			if prefixName {
				line = fmt.Sprintf("[%s] %s", entry.item.Name, line)
			}
			logger.WriteLine(ctx, entry.idx, line)
		}
		err := installItemWindows(ctx, entry.item, emitLog, &retryMu)
		sendEvent(ctx, events, installItemDoneMsg{index: entry.idx, item: entry.item, err: err})
	}

	// Phase 1: Runtimes & Node.js LTS sequentially (avoid MSI/Burn contention and satisfy prerequisites).
	for _, entry := range serialFirst {
		if ctx.Err() != nil {
			break
		}
		runOne(entry, false)
	}

	// Phase 2: Independent apps in parallel for much faster batch downloads & installs.
	if len(parallelApps) > 0 && ctx.Err() == nil {
		workers := maxWindowsParallelWorkers
		if len(parallelApps) < workers {
			workers = len(parallelApps)
		}
		prefixLogs := workers > 1
		if prefixLogs {
			logger.WriteLine(ctx, -1, fmt.Sprintf("Iniciando downloads/instalações paralelas (%d simultâneos)...", workers))
		}

		jobs := make(chan indexedItem, len(parallelApps))
		for _, e := range parallelApps {
			jobs <- e
		}
		close(jobs)

		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for entry := range jobs {
					if ctx.Err() != nil {
						return
					}
					runOne(entry, prefixLogs)
				}
			}()
		}
		wg.Wait()
	}

	// Phase 3: Global npm CLI tools sequentially (avoids npm global cache/directory lock conflicts).
	for _, entry := range npmAfter {
		if ctx.Err() != nil {
			break
		}
		runOne(entry, false)
	}
}

func installItemWindows(ctx context.Context, item AppItem, logFn func(string), retryMu *sync.Mutex) error {
	if item.WingetID != "" {
		return runWingetInstall(ctx, item.WingetID, item.WingetSource, logFn, retryMu)
	}
	if item.WinNpmPkg != "" {
		npmPath := resolveNpmWindows()
		if npmPath == "" {
			logFn("npm não encontrado no PATH. Instalando Node.js LTS oficial via winget primeiro...")
			if err := runWingetInstall(ctx, "OpenJS.NodeJS.LTS", "winget", logFn, retryMu); err != nil {
				return fmt.Errorf("falha ao instalar Node.js pré-requisito para %s: %w", item.Name, err)
			}
			npmPath = resolveNpmWindows()
			if npmPath == "" {
				return fmt.Errorf("Node.js instalado, mas npm não foi localizado nesta sessão. Reabra o terminal e tente novamente")
			}
		}
		logFn(fmt.Sprintf("Executando: %s install -g --no-audit --no-fund %s", filepath.Base(npmPath), item.WinNpmPkg))
		return runCommandStreaming(ctx, logFn, npmPath, "install", "-g", "--no-audit", "--no-fund", "--loglevel=info", item.WinNpmPkg)
	}
	return fmt.Errorf("nenhum método de instalação Windows definido para %s", item.Name)
}

func runWingetInstall(ctx context.Context, id, source string, logFn func(string), retryMu *sync.Mutex) error {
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
		"--disable-interactivity",
	}

	const maxAttempts = 3
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if attempt == 1 {
			logFn(fmt.Sprintf("Executando: winget %s", strings.Join(args, " ")))
		} else {
			logFn(fmt.Sprintf("Tentativa %d/%d: winget install --id %s", attempt, maxAttempts, id))
		}

		err := runCommandStreaming(ctx, logFn, wingetBin, args...)
		if err == nil {
			return nil
		}

		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			ok, retryable, note := classifyWingetExitCode(exitErr.ExitCode())
			if note != "" {
				logFn(note)
			}
			if ok {
				return nil
			}
			if retryable && attempt < maxAttempts && ctx.Err() == nil {
				if retryMu != nil {
					retryMu.Lock()
				}
				logFn("Instalador do Windows/winget ocupado — aguardando para tentar novamente...")
				select {
				case <-time.After(time.Duration(attempt*3) * time.Second):
				case <-ctx.Done():
					if retryMu != nil {
						retryMu.Unlock()
					}
					return ctx.Err()
				}
				if retryMu != nil {
					retryMu.Unlock()
				}
				continue
			}
		}
		return err
	}
	return fmt.Errorf("falha ao instalar %s após %d tentativas", id, maxAttempts)
}

// classifyWingetExitCode interprets Windows/winget exit codes according to Microsoft's
// AppInstallerErrors.h and MSI standard return codes.
func classifyWingetExitCode(code int) (ok bool, retryable bool, note string) {
	switch uint32(code) {
	case 0:
		return true, false, ""
	case 0x8A15002B: // APPINSTALLER_CLI_ERROR_UPDATE_NOT_APPLICABLE
		return true, false, "Pacote já instalado na versão mais recente (winget)."
	case 0x8A150061: // APPINSTALLER_CLI_ERROR_PACKAGE_ALREADY_INSTALLED
		return true, false, "Pacote já instalado nesta máquina (winget)."
	case 0x8A150109, 3010, 1641: // Reboot required to finish installation
		return true, false, "Instalação concluída (reinicialização do Windows recomendada para finalizar)."
	case 0x8A150011: // APPINSTALLER_CLI_ERROR_INSTALLER_HASH_MISMATCH
		return false, false, "Falha de segurança: hash SHA256 do instalador não corresponde ao manifesto do winget."
	case 0x8A150014: // APPINSTALLER_CLI_ERROR_NO_APPLICATIONS_FOUND
		return false, false, "Pacote não encontrado na fonte informada (manifesto oficial indisponível no momento)."
	case 0x8A15002C: // APPINSTALLER_CLI_ERROR_INSTALL_TECHNOLOGY_INCOMPATIBLE
		return false, false, "Tecnologia de instalador incompatível com a versão já instalada."
	case 1618, 0x8A150001, 0x8A15010E: // ERROR_INSTALL_ALREADY_RUNNING / SQLite lock / installer busy
		return false, true, "Outro instalador ou banco de dados do winget está ocupado no momento."
	default:
		return false, false, ""
	}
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
		if err := runCommandStreaming(ctx, logFn, "sudo", "apt-get", "-o", "DPkg::Lock::Timeout=60", "update", "-qq"); err != nil {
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
		args := append([]string{"env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "-o", "DPkg::Lock::Timeout=60", "install", "-y"}, pkgs...)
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
		_ = tmpFile.Close()
		defer os.Remove(tmpPath)

		logFn(fmt.Sprintf("Baixando pacote oficial .deb: %s", item.Linux.DebURL))
		if err := downloadFile(ctx, item.Linux.DebURL, tmpPath, logFn); err != nil {
			return fmt.Errorf("falha ao baixar .deb oficial: %w", err)
		}
		_ = os.Chmod(tmpPath, 0644)
		logFn(fmt.Sprintf("Instalando .deb via apt: sudo apt-get install -y %s", tmpPath))
		return runCommandStreaming(ctx, logFn, "sudo", "env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "-o", "DPkg::Lock::Timeout=60", "install", "-y", tmpPath)

	case "npm":
		if _, err := exec.LookPath("npm"); err != nil {
			if err := ensureAptUpdated(); err != nil {
				return err
			}
			logFn("npm ausente. Instalando nodejs e npm oficiais via apt...")
			if err := runCommandStreaming(ctx, logFn, "sudo", "env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "-o", "DPkg::Lock::Timeout=60", "install", "-y", "nodejs", "npm"); err != nil {
				return fmt.Errorf("falha ao instalar nodejs/npm: %w", err)
			}
		}
		logFn(fmt.Sprintf("Executando: sudo npm install -g --no-audit --no-fund %s", item.Linux.Package))
		return runCommandStreaming(ctx, logFn, "sudo", "npm", "install", "-g", "--no-audit", "--no-fund", "--loglevel=info", item.Linux.Package)

	default:
		return fmt.Errorf("%s é exclusivo de Windows", item.Name)
	}
}

func runCommandStreaming(ctx context.Context, logFn func(string), name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 8 * time.Second
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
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
			line := sanitizeLogLine(scanner.Text())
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
	_ = pw.Close()
	wg.Wait()
	_ = pr.Close()
	return waitErr
}

// sanitizeLogLine strips ANSI escape sequences and non-printable control characters
// so subprocess output never corrupts the Bubble Tea viewport.
func sanitizeLogLine(s string) string {
	if strings.ContainsRune(s, '\x1b') {
		s = ansiOSCRegex.ReplaceAllString(s, "")
		s = ansiCSIRegex.ReplaceAllString(s, "")
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\t' {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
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
	if s == "" {
		return true
	}
	for _, r := range s {
		switch r {
		case '-', '\\', '|', '/', '█', '▓', '▒', '░', ' ':
			continue
		default:
			return false
		}
	}
	return true
}
