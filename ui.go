package main

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/progress"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type viewMode int

const (
	viewBrowse viewMode = iota
	viewInstalling
	viewSummary
)

const maxLogBufferLines = 2000

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

type gridEntry struct {
	categoryName string
	item         AppItem
}

type queueEntry struct {
	item   AppItem
	status ItemStatus
	errMsg string
}

type pmCheckedMsg struct {
	status       string
	ok           bool
	needBoot     bool
	bootstrapped bool
}

type detectedInstalledMsg struct {
	installed map[string]bool
}

type installTickMsg struct{}

var (
	colorPrimary = lipgloss.Color("39")  // Cyan-blue
	colorAccent  = lipgloss.Color("205") // Magenta
	colorGreen   = lipgloss.Color("42")  // Green
	colorYellow  = lipgloss.Color("220") // Yellow
	colorRed     = lipgloss.Color("196") // Red
	colorMuted   = lipgloss.Color("243") // Gray
	colorBorder  = lipgloss.Color("238") // Dark gray
	colorWhite   = lipgloss.Color("255")
	colorCursorBg = lipgloss.Color("237")

	styleHeaderBox = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorPrimary).
			Padding(0, 1)

	stylePanelBox = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorBorder).
			Padding(0, 1)

	styleTitle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorPrimary)

	styleTabActive = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("16")).
			Background(colorPrimary).
			Padding(0, 1)

	styleTabInactive = lipgloss.NewStyle().
				Foreground(lipgloss.Color("250")).
				Background(lipgloss.Color("236")).
				Padding(0, 1)

	styleSelectedMark = lipgloss.NewStyle().Bold(true).Foreground(colorGreen)
	styleInstalledTag = lipgloss.NewStyle().Foreground(colorGreen)
	styleWinOnlyTag   = lipgloss.NewStyle().Foreground(colorMuted)
	styleCursorBase   = lipgloss.NewStyle().Background(colorCursorBg)
	styleMuted        = lipgloss.NewStyle().Foreground(colorMuted)
	styleWarn         = lipgloss.NewStyle().Foreground(colorYellow)
	styleErr          = lipgloss.NewStyle().Bold(true).Foreground(colorRed)
	styleOk           = lipgloss.NewStyle().Bold(true).Foreground(colorGreen)
	styleFooter       = lipgloss.NewStyle().Foreground(lipgloss.Color("248"))
)

// Model is the root Bubble Tea model for setup-cli.
type Model struct {
	catalog       *Catalog
	targetOS      string
	selectionPath string

	width  int
	height int

	mode          viewMode
	activeCat     int
	cursor        int
	scrollRow     int
	selected      map[string]bool
	installed     map[string]bool
	pmStatus      string
	pmReady       bool
	detectingApps bool
	statusMsg     string
	statusIsErr   bool

	searchInput textinput.Model
	searching   bool
	searchQuery string

	progress         progress.Model
	logViewport      viewport.Model
	logLines         []string
	queue            []queueEntry
	currentIdx       int
	queueScroll      int
	spinnerFrame     int
	installStartedAt time.Time
	canceling        bool
	installEvents    chan tea.Msg
	installCancel    context.CancelFunc
}

// NewModel creates an initialized Bubble Tea TUI model.
func NewModel(cat *Catalog, targetOS, selectionPath string) Model {
	ti := textinput.New()
	ti.Placeholder = "Digite para buscar por nome, categoria ou ID..."
	ti.CharLimit = 80
	ti.Width = 48

	prog := progress.New(progress.WithDefaultGradient())
	vp := viewport.New(70, 14)

	pmInitial := "Verificando gerenciador oficial..."
	if targetOS == "windows" {
		pmInitial = "Verificando winget..."
	} else if targetOS == "linux" {
		pmInitial = "Verificando apt/snap..."
	}

	return Model{
		catalog:       cat,
		targetOS:      targetOS,
		selectionPath: selectionPath,
		width:         110,
		height:        34,
		mode:          viewBrowse,
		selected:      make(map[string]bool),
		installed:     make(map[string]bool),
		pmStatus:      pmInitial,
		detectingApps: true,
		searchInput:   ti,
		progress:      prog,
		logViewport:   vp,
	}
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(
		checkPMCmd(m.targetOS),
		detectInstalledCmd(m.catalog),
	)
}

func checkPMCmd(targetOS string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		status, ok := CheckSystemPM(ctx)
		return pmCheckedMsg{
			status:   status,
			ok:       ok,
			needBoot: targetOS == "windows" && !ok,
		}
	}
}

func bootstrapWingetCmd() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
		defer cancel()
		ver, err := BootstrapWinget(ctx, nil)
		if err != nil {
			return pmCheckedMsg{
				status: fmt.Sprintf("Erro no bootstrap winget: %v", err),
				ok:     false,
			}
		}
		return pmCheckedMsg{
			status:       "winget " + ver + " (bootstrap OK)",
			ok:           true,
			bootstrapped: true,
		}
	}
}

func detectInstalledCmd(cat *Catalog) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		return detectedInstalledMsg{
			installed: DetectInstalledApps(ctx, cat),
		}
	}
}

func waitForInstallEvent(events <-chan tea.Msg) tea.Cmd {
	if events == nil {
		return nil
	}
	return func() tea.Msg {
		msg, ok := <-events
		if !ok {
			return installBatchDoneMsg{}
		}
		return msg
	}
}

func installTickCmd() tea.Cmd {
	return tea.Tick(250*time.Millisecond, func(time.Time) tea.Msg {
		return installTickMsg{}
	})
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.resizeComponents()
		m.ensureCursorVisible()
		return m, nil

	case pmCheckedMsg:
		m.pmStatus = msg.status
		m.pmReady = msg.ok
		if msg.needBoot {
			m.setStatus("winget ausente — baixando Microsoft.DesktopAppInstaller oficial...", false)
			return m, bootstrapWingetCmd()
		}
		if msg.bootstrapped {
			m.setStatus("winget instalado automaticamente! Atualizando lista de instalados...", false)
			m.detectingApps = true
			return m, detectInstalledCmd(m.catalog)
		}
		if !msg.ok {
			m.setStatus(msg.status, true)
		}
		return m, nil

	case detectedInstalledMsg:
		for id, ok := range msg.installed {
			if ok {
				m.installed[id] = true
			}
		}
		m.detectingApps = false
		return m, nil

	case installTickMsg:
		if m.mode == viewInstalling {
			m.spinnerFrame = (m.spinnerFrame + 1) % len(spinnerFrames)
			return m, installTickCmd()
		}
		return m, nil

	case installItemStartMsg:
		if msg.index >= 0 && msg.index < len(m.queue) {
			m.currentIdx = msg.index
			m.queue[msg.index].status = StatusInstalling
			m.appendLog(fmt.Sprintf("=== [%d/%d] Instalando %s ===", msg.index+1, len(m.queue), msg.item.Name))
		}
		return m, waitForInstallEvent(m.installEvents)

	case installLogLineMsg:
		m.appendLog(msg.line)
		return m, waitForInstallEvent(m.installEvents)

	case installItemDoneMsg:
		if msg.index >= 0 && msg.index < len(m.queue) {
			if msg.err != nil {
				m.queue[msg.index].status = StatusError
				m.queue[msg.index].errMsg = msg.err.Error()
				m.appendLog(fmt.Sprintf("ERRO em %s: %v", msg.item.Name, msg.err))
			} else {
				m.queue[msg.index].status = StatusDone
				m.installed[msg.item.ID] = true
				delete(m.selected, msg.item.ID)
				m.appendLog(fmt.Sprintf("CONCLUÍDO: %s", msg.item.Name))
			}
		}
		return m, waitForInstallEvent(m.installEvents)

	case installBatchDoneMsg:
		m.mode = viewSummary
		m.canceling = false
		m.installEvents = nil
		if m.installCancel != nil {
			m.installCancel()
			m.installCancel = nil
		}
		okCount, errCount := m.summaryCounts()
		elapsed := ""
		if !m.installStartedAt.IsZero() {
			elapsed = fmt.Sprintf(" em %s", formatDuration(time.Since(m.installStartedAt)))
		}
		m.appendLog(fmt.Sprintf("=== Finalizado%s: %d concluído(s), %d erro(s) ===", elapsed, okCount, errCount))
		if errCount > 0 {
			for _, q := range m.queue {
				if q.status == StatusError {
					m.appendLog(fmt.Sprintf("ERRO [%s]: %s", q.item.Name, q.errMsg))
				}
			}
		}
		return m, nil

	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			if m.installCancel != nil {
				m.installCancel()
			}
			return m, tea.Quit
		}

		switch m.mode {
		case viewBrowse:
			return m.updateBrowse(msg)
		case viewInstalling:
			return m.updateInstalling(msg)
		case viewSummary:
			return m.updateSummary(msg)
		}
	}

	return m, nil
}

func (m Model) updateBrowse(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	if m.searching {
		switch key {
		case "esc":
			m.searching = false
			m.searchInput.Blur()
			m.searchInput.SetValue("")
			m.searchQuery = ""
			m.cursor = 0
			m.scrollRow = 0
			m.setStatus("Busca limpa", false)
			return m, nil
		case "enter":
			m.searching = false
			m.searchInput.Blur()
			m.setStatus("Filtro ativo (Espaço marca/desmarca, Esc limpa busca)", false)
			return m, nil
		case "up":
			m.moveCursorVertical(-1)
			return m, nil
		case "down":
			m.moveCursorVertical(1)
			return m, nil
		}

		var cmd tea.Cmd
		m.searchInput, cmd = m.searchInput.Update(msg)
		newQ := strings.TrimSpace(m.searchInput.Value())
		if newQ != m.searchQuery {
			m.searchQuery = newQ
			m.cursor = 0
			m.scrollRow = 0
		}
		return m, cmd
	}

	switch key {
	case "q":
		return m, tea.Quit

	case "/":
		m.searching = true
		m.searchInput.Focus()
		return m, textinput.Blink

	case "esc":
		if m.searchQuery != "" {
			m.searchQuery = ""
			m.searchInput.SetValue("")
			m.cursor = 0
			m.scrollRow = 0
			m.setStatus("Filtro de busca limpo", false)
		}
		return m, nil

	case "tab":
		m.switchCategory(1)
		return m, nil

	case "shift+tab":
		m.switchCategory(-1)
		return m, nil

	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		idx := int(key[0] - '1')
		if idx >= 0 && idx < len(m.catalog.Categories) {
			m.searchQuery = ""
			m.searchInput.SetValue("")
			m.activeCat = idx
			m.cursor = 0
			m.scrollRow = 0
		}
		return m, nil

	case "up", "k":
		m.moveCursorVertical(-1)
		return m, nil

	case "down", "j":
		m.moveCursorVertical(1)
		return m, nil

	case "left", "h":
		m.moveCursorHorizontal(-1)
		return m, nil

	case "right":
		m.moveCursorHorizontal(1)
		return m, nil

	case " ":
		entries := m.visibleEntries()
		if m.cursor >= 0 && m.cursor < len(entries) {
			item := entries[m.cursor].item
			if !item.IsSupportedOnOS(m.targetOS) {
				m.setStatus(fmt.Sprintf("%s está disponível apenas no Windows", item.Name), true)
				return m, nil
			}
			if m.selected[item.ID] {
				delete(m.selected, item.ID)
			} else {
				m.selected[item.ID] = true
			}
		}
		return m, nil

	case "a", "A":
		m.toggleVisibleAll()
		return m, nil

	case "f1":
		m.applyProfile("dev", "Dev")
		return m, nil
	case "f2":
		m.applyProfile("gamer", "Gamer")
		return m, nil
	case "f3":
		m.applyProfile("essential", "Essencial + DLLs/Runtimes")
		return m, nil
	case "f4":
		m.applyProfile("ai", "IA & Agentes")
		return m, nil
	case "f5":
		m.selected = make(map[string]bool)
		m.setStatus("Seleção limpa (0 itens)", false)
		return m, nil

	case "s", "S":
		count, err := SaveSelection(m.selectionPath, m.selected)
		if err != nil {
			m.setStatus(err.Error(), true)
		} else {
			m.setStatus(fmt.Sprintf("Seleção salva em %s (%d itens)", m.selectionPath, count), false)
		}
		return m, nil

	case "l", "L":
		return m.handleLoadSelection(), nil

	case "enter":
		if !m.pmReady {
			m.setStatus("Aguarde o gerenciador de pacotes ficar pronto ("+m.pmStatus+")", true)
			return m, nil
		}
		queue := OrderInstallQueue(m.catalog, m.selected)
		if len(queue) == 0 {
			m.setStatus("Selecione pelo menos 1 aplicativo antes de pressionar Enter", true)
			return m, nil
		}
		next := m.startInstallQueue(queue)
		return next, tea.Batch(waitForInstallEvent(next.installEvents), installTickCmd())
	}

	return m, nil
}

func (m Model) handleLoadSelection() Model {
	loaded, err := LoadSelection(m.selectionPath, m.catalog, m.targetOS)
	if err != nil {
		m.setStatus(err.Error(), true)
		return m
	}
	m.selected = loaded
	m.setStatus(fmt.Sprintf("Seleção carregada de %s (%d itens)", m.selectionPath, len(loaded)), false)
	return m
}

func (m Model) updateInstalling(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch msg.String() {
	case "up", "down", "pgup", "pgdown":
		m.logViewport, cmd = m.logViewport.Update(msg)
		return m, cmd
	case "home", "g":
		m.logViewport.GotoTop()
		return m, nil
	case "end", "G":
		m.logViewport.GotoBottom()
		return m, nil
	case "esc":
		if !m.canceling && m.installCancel != nil {
			m.canceling = true
			m.appendLog("=== Cancelando instalações restantes (aguardando encerramento)... ===")
			m.installCancel()
		}
		return m, nil
	}
	return m, nil
}

func (m Model) updateSummary(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q":
		return m, tea.Quit
	case "b", "B", "esc":
		m.mode = viewBrowse
		return m, nil
	case "r", "R":
		var failed []AppItem
		for _, q := range m.queue {
			if q.status == StatusError {
				failed = append(failed, q.item)
			}
		}
		if len(failed) == 0 {
			m.setStatus("Não há falhas para tentar novamente", false)
			return m, nil
		}
		next := m.startInstallQueue(failed)
		return next, tea.Batch(waitForInstallEvent(next.installEvents), installTickCmd())
	case "up", "down", "pgup", "pgdown":
		var cmd tea.Cmd
		m.logViewport, cmd = m.logViewport.Update(msg)
		return m, cmd
	case "home", "g":
		m.logViewport.GotoTop()
		return m, nil
	case "end", "G":
		m.logViewport.GotoBottom()
		return m, nil
	case "left", "[":
		if m.queueScroll > 0 {
			m.queueScroll--
		}
		return m, nil
	case "right", "]":
		if m.queueScroll < maxInt(0, len(m.queue)-1) {
			m.queueScroll++
		}
		return m, nil
	}
	return m, nil
}

func (m Model) startInstallQueue(items []AppItem) Model {
	if m.installCancel != nil {
		m.installCancel()
		m.installCancel = nil
	}

	m.mode = viewInstalling
	m.currentIdx = 0
	m.queueScroll = 0
	m.spinnerFrame = 0
	m.canceling = false
	m.installStartedAt = time.Now()
	m.logLines = nil
	m.queue = make([]queueEntry, len(items))
	for i, it := range items {
		m.queue[i] = queueEntry{item: it, status: StatusWaiting}
	}
	m.resizeComponents()
	m.logViewport.SetContent("")
	m.logViewport.GotoTop()

	ctx, cancel := context.WithCancel(context.Background())
	m.installCancel = cancel
	events := make(chan tea.Msg, 512)
	m.installEvents = events

	go RunInstallBatch(ctx, items, events)
	return m
}

func (m *Model) appendLog(line string) {
	wasAtBottom := m.logViewport.AtBottom() || m.logViewport.TotalLineCount() <= m.logViewport.Height
	m.logLines = append(m.logLines, line)
	if len(m.logLines) > maxLogBufferLines {
		m.logLines = m.logLines[len(m.logLines)-maxLogBufferLines:]
	}
	m.refreshLogViewport(wasAtBottom)
}

func (m *Model) refreshLogViewport(keepBottom bool) {
	wrapW := m.logViewport.Width
	if wrapW < 20 {
		wrapW = 20
	}
	rendered := make([]string, 0, len(m.logLines))
	for _, raw := range m.logLines {
		for _, wrapped := range wrapRunes(raw, wrapW) {
			rendered = append(rendered, styleLogLine(wrapped))
		}
	}
	m.logViewport.SetContent(strings.Join(rendered, "\n"))
	if keepBottom {
		m.logViewport.GotoBottom()
	}
}

func styleLogLine(line string) string {
	switch {
	case strings.HasPrefix(line, "==="):
		return styleTitle.Render(line)
	case strings.HasPrefix(line, "CONCLUÍDO:"):
		return styleOk.Render(line)
	case strings.HasPrefix(line, "ERRO"):
		return styleErr.Render(line)
	case strings.HasPrefix(line, "Otimização"), strings.HasPrefix(line, "Log salvo em:"):
		return styleWarn.Render(line)
	default:
		return line
	}
}

func wrapRunes(s string, width int) []string {
	if width <= 0 {
		return []string{s}
	}
	runes := []rune(s)
	if len(runes) <= width {
		return []string{s}
	}
	var out []string
	for len(runes) > width {
		splitAt := width
		// Prefer breaking on whitespace when possible near the end of the line.
		for i := width; i > width/2; i-- {
			if runes[i-1] == ' ' {
				splitAt = i
				break
			}
		}
		chunk := strings.TrimRight(string(runes[:splitAt]), " ")
		out = append(out, chunk)
		runes = []rune(strings.TrimLeft(string(runes[splitAt:]), " "))
	}
	if len(runes) > 0 {
		out = append(out, string(runes))
	}
	return out
}

func (m *Model) setStatus(msg string, isErr bool) {
	m.statusMsg = msg
	m.statusIsErr = isErr
}

func (m *Model) applyProfile(profile, label string) {
	ids := m.catalog.ItemsByProfile(profile, m.targetOS)
	m.selected = make(map[string]bool, len(ids))
	for _, id := range ids {
		m.selected[id] = true
	}
	m.setStatus(fmt.Sprintf("Perfil [%s] aplicado: %d itens selecionados (edite livremente)", label, len(ids)), false)
}

func (m *Model) toggleVisibleAll() {
	entries := m.visibleEntries()
	if len(entries) == 0 {
		return
	}
	allSelected := true
	supportedCount := 0
	for _, e := range entries {
		if !e.item.IsSupportedOnOS(m.targetOS) {
			continue
		}
		supportedCount++
		if !m.selected[e.item.ID] {
			allSelected = false
			break
		}
	}
	if supportedCount == 0 {
		m.setStatus("Nenhum item desta lista é suportado neste SO", true)
		return
	}
	if allSelected {
		for _, e := range entries {
			if e.item.IsSupportedOnOS(m.targetOS) {
				delete(m.selected, e.item.ID)
			}
		}
		m.setStatus("Categoria atual desmarcada", false)
	} else {
		for _, e := range entries {
			if e.item.IsSupportedOnOS(m.targetOS) {
				m.selected[e.item.ID] = true
			}
		}
		m.setStatus(fmt.Sprintf("%d itens da visualização marcados", supportedCount), false)
	}
}

func (m *Model) switchCategory(delta int) {
	if len(m.catalog.Categories) == 0 {
		return
	}
	m.searchQuery = ""
	m.searchInput.SetValue("")
	n := len(m.catalog.Categories)
	m.activeCat = (m.activeCat + delta + n) % n
	m.cursor = 0
	m.scrollRow = 0
}

func (m Model) visibleEntries() []gridEntry {
	if m.searchQuery != "" {
		q := strings.ToLower(m.searchQuery)
		var out []gridEntry
		for _, cat := range m.catalog.Categories {
			for _, item := range cat.Items {
				if strings.Contains(strings.ToLower(item.Name), q) ||
					strings.Contains(strings.ToLower(item.ID), q) ||
					strings.Contains(strings.ToLower(cat.Name), q) ||
					strings.Contains(strings.ToLower(item.Description), q) ||
					strings.Contains(strings.ToLower(item.WingetID), q) ||
					strings.Contains(strings.ToLower(item.WinNpmPkg), q) ||
					strings.Contains(strings.ToLower(item.Linux.Package), q) {
					out = append(out, gridEntry{categoryName: cat.Name, item: item})
				}
			}
		}
		return out
	}

	if m.activeCat < 0 || m.activeCat >= len(m.catalog.Categories) {
		return nil
	}
	cat := m.catalog.Categories[m.activeCat]
	out := make([]gridEntry, len(cat.Items))
	for i, item := range cat.Items {
		out[i] = gridEntry{categoryName: cat.Name, item: item}
	}
	return out
}

func (m Model) gridCols() int {
	if m.width >= 100 {
		return 2
	}
	return 1
}

func (m Model) tabLineCount() int {
	tabsStr := m.renderTabs()
	if tabsStr == "" {
		return 1
	}
	return strings.Count(tabsStr, "\n") + 1
}

func (m Model) gridVisibleRows() int {
	// Chrome lines: header(4) + tabs(tabLines) + search(0/1) + grid borders(2) + scroll indicators(2) + detail(4) + footer(2)
	overhead := 14 + m.tabLineCount()
	if m.searching || m.searchQuery != "" {
		overhead++
	}
	rows := m.height - overhead
	if rows < 4 {
		rows = 4
	}
	return rows
}

func (m *Model) moveCursorVertical(delta int) {
	entries := m.visibleEntries()
	if len(entries) == 0 {
		return
	}
	cols := m.gridCols()
	next := m.cursor + delta*cols
	if next < 0 {
		next = 0
	}
	if next >= len(entries) {
		next = len(entries) - 1
	}
	m.cursor = next
	m.ensureCursorVisible()
}

func (m *Model) moveCursorHorizontal(delta int) {
	entries := m.visibleEntries()
	if len(entries) == 0 {
		return
	}
	cols := m.gridCols()
	if cols == 1 {
		m.switchCategory(delta)
		return
	}
	next := m.cursor + delta
	if next < 0 {
		next = 0
	}
	if next >= len(entries) {
		next = len(entries) - 1
	}
	m.cursor = next
	m.ensureCursorVisible()
}

func (m *Model) ensureCursorVisible() {
	cols := m.gridCols()
	visRows := m.gridVisibleRows()
	curRow := m.cursor / cols
	if curRow < m.scrollRow {
		m.scrollRow = curRow
	}
	if curRow >= m.scrollRow+visRows {
		m.scrollRow = curRow - visRows + 1
	}
	if m.scrollRow < 0 {
		m.scrollRow = 0
	}
}

func (m Model) installLayoutDims() (sideBySide bool, qW, lW, queueH, logW, logH int) {
	headerW := maxInt(60, m.width-2)
	if m.width >= 104 {
		sideBySide = true
		qW = (m.width * 40 / 100) - 2
		if qW < 34 {
			qW = 34
		}
		lW = m.width - qW - 5
		if lW < 40 {
			lW = 40
		}
		// Total screen height: header(4) + panel border(2) + title(1) + content(queueH) + footer(1) = queueH + 8
		queueH = maxInt(6, m.height-9)
		logH = queueH
		logW = maxInt(26, lW-4)
		return
	}

	sideBySide = false
	qW = headerW
	lW = headerW
	// Stacked: header(4) + qPanel(border 2 + title 1 + queueH) + lPanel(border 2 + title 1 + logH) + footer(1) = queueH + logH + 11
	avail := maxInt(10, m.height-11)
	queueH = maxInt(4, avail*40/100)
	logH = maxInt(5, avail-queueH)
	logW = maxInt(26, lW-4)
	return
}

func (m *Model) resizeComponents() {
	progW := m.width - 14
	if progW < 20 {
		progW = 20
	}
	if progW > 80 {
		progW = 80
	}
	m.progress.Width = progW

	_, _, _, _, logW, logH := m.installLayoutDims()
	wasAtBottom := m.logViewport.AtBottom() || m.logViewport.TotalLineCount() <= m.logViewport.Height
	m.logViewport.Width = logW
	m.logViewport.Height = logH
	if len(m.logLines) > 0 {
		m.refreshLogViewport(wasAtBottom)
	}
	m.searchInput.Width = minInt(56, maxInt(24, m.width-26))
}

func (m Model) summaryCounts() (done int, failed int) {
	for _, q := range m.queue {
		switch q.status {
		case StatusDone:
			done++
		case StatusError:
			failed++
		}
	}
	return done, failed
}

func (m Model) activeInstallingCount() int {
	n := 0
	for _, q := range m.queue {
		if q.status == StatusInstalling {
			n++
		}
	}
	return n
}

// View renders the TUI screen.
func (m Model) View() string {
	switch m.mode {
	case viewInstalling, viewSummary:
		return m.renderInstallView()
	default:
		return m.renderBrowseView()
	}
}

func (m Model) renderBrowseView() string {
	var b strings.Builder

	b.WriteString(m.renderHeader())
	b.WriteString("\n")
	b.WriteString(m.renderTabs())
	b.WriteString("\n")

	if m.searching || m.searchQuery != "" {
		searchLabel := lipgloss.NewStyle().Bold(true).Foreground(colorAccent).Render("Buscar (/): ")
		b.WriteString(" " + searchLabel + m.searchInput.View())
		if m.searchQuery != "" {
			b.WriteString(styleMuted.Render(fmt.Sprintf("  (%d resultados)", len(m.visibleEntries()))))
		}
		b.WriteString("\n")
	}

	b.WriteString(m.renderCatalogGrid())
	b.WriteString("\n")
	b.WriteString(m.renderDetailStrip())
	b.WriteString("\n")
	b.WriteString(m.renderFooter())

	return b.String()
}

func (m Model) renderHeader() string {
	osLabel := "Windows"
	if m.targetOS == "linux" {
		osLabel = "Ubuntu/Debian Linux"
	}

	pmStyled := styleWarn.Render(m.pmStatus)
	if m.pmReady {
		pmStyled = styleOk.Render(m.pmStatus)
	}

	detectTag := ""
	if m.detectingApps {
		detectTag = styleMuted.Render(" | Detectando instalados...")
	} else {
		detectTag = styleMuted.Render(fmt.Sprintf(" | Instalados: %d", len(m.installed)))
	}

	line1 := fmt.Sprintf("%s  %s  |  %s  |  Selecionados: %s%s",
		styleTitle.Render("setup-cli"),
		styleMuted.Render(fmt.Sprintf("[%s/%s]", osLabel, runtime.GOARCH)),
		pmStyled,
		styleSelectedMark.Render(fmt.Sprintf("%d", len(m.selected))),
		detectTag,
	)

	statusLine := styleMuted.Render("Fontes 100% oficiais  •  Catálogo embutido (" + fmt.Sprintf("%d", m.catalog.TotalItems()) + " apps)")
	if m.statusMsg != "" {
		if m.statusIsErr {
			statusLine = styleErr.Render("Aviso: " + m.statusMsg)
		} else {
			statusLine = styleWarn.Render(m.statusMsg)
		}
	}

	boxWidth := maxInt(60, m.width-2)
	return styleHeaderBox.Width(boxWidth).Render(line1 + "\n" + statusLine)
}

func (m Model) renderTabs() string {
	maxW := maxInt(60, m.width-2)
	curLineW := 0
	var lines []string
	var curLine []string

	for i, cat := range m.catalog.Categories {
		selInCat := 0
		for _, item := range cat.Items {
			if m.selected[item.ID] {
				selInCat++
			}
		}
		label := fmt.Sprintf("%d.%s", i+1, cat.Name)
		if selInCat > 0 {
			label = fmt.Sprintf("%s [%d]", label, selInCat)
		}

		var rendered string
		if i == m.activeCat && m.searchQuery == "" {
			rendered = styleTabActive.Render(label)
		} else {
			rendered = styleTabInactive.Render(label)
		}

		w := lipgloss.Width(rendered) + 1
		if curLineW+w > maxW && len(curLine) > 0 {
			lines = append(lines, strings.Join(curLine, " "))
			curLine = nil
			curLineW = 0
		}
		curLine = append(curLine, rendered)
		curLineW += w
	}
	if len(curLine) > 0 {
		lines = append(lines, strings.Join(curLine, " "))
	}
	return strings.Join(lines, "\n")
}

func (m Model) renderCatalogGrid() string {
	entries := m.visibleEntries()
	boxWidth := maxInt(60, m.width-2)
	innerW := boxWidth - 4

	if len(entries) == 0 {
		return stylePanelBox.Width(boxWidth).Render(styleMuted.Render("Nenhum aplicativo encontrado para a busca atual."))
	}

	cols := m.gridCols()
	visRows := m.gridVisibleRows()
	totalRows := (len(entries) + cols - 1) / cols
	startRow := m.scrollRow
	if startRow > totalRows-1 {
		startRow = maxInt(0, totalRows-1)
	}
	endRow := minInt(totalRows, startRow+visRows)

	colW := innerW
	if cols == 2 {
		colW = (innerW - 2) / 2
	}

	var rowsOut []string
	if startRow > 0 {
		rowsOut = append(rowsOut, styleMuted.Render(fmt.Sprintf("  ▲ %d linha(s) acima", startRow)))
	}

	for r := startRow; r < endRow; r++ {
		idx1 := r * cols
		cell1 := m.renderGridCell(entries[idx1], idx1 == m.cursor, colW)
		if cols == 2 {
			idx2 := idx1 + 1
			cell2 := ""
			if idx2 < len(entries) {
				cell2 = m.renderGridCell(entries[idx2], idx2 == m.cursor, colW)
			} else {
				cell2 = strings.Repeat(" ", colW)
			}
			rowsOut = append(rowsOut, cell1+"  "+cell2)
		} else {
			rowsOut = append(rowsOut, cell1)
		}
	}

	if endRow < totalRows {
		rowsOut = append(rowsOut, styleMuted.Render(fmt.Sprintf("  ▼ %d linha(s) abaixo", totalRows-endRow)))
	}

	return stylePanelBox.Width(boxWidth).Render(strings.Join(rowsOut, "\n"))
}

func (m Model) renderGridCell(entry gridEntry, isCursor bool, colW int) string {
	item := entry.item
	supported := item.IsSupportedOnOS(m.targetOS)

	cursorGlyph := "  "
	if isCursor {
		cursorGlyph = "▸ "
	}

	check := "[ ]"
	if !supported {
		check = "[-]"
	} else if m.selected[item.ID] {
		check = "[x]"
	}

	tagPlain := ""
	if !supported {
		tagPlain = " [Apenas Windows]"
	} else if m.installed[item.ID] {
		tagPlain = " [Instalado]"
	}

	prefixW := lipgloss.Width(cursorGlyph) + lipgloss.Width(check) + 1
	tagW := lipgloss.Width(tagPlain)
	maxNameLen := colW - prefixW - tagW
	if maxNameLen < 10 {
		maxNameLen = 10
	}

	nameDisplay := item.Name
	if m.searchQuery != "" {
		nameDisplay = fmt.Sprintf("%s (%s)", item.Name, entry.categoryName)
	}
	nameDisplay = truncateRunes(nameDisplay, maxNameLen)

	padLen := colW - prefixW - lipgloss.Width(nameDisplay) - tagW
	if padLen < 0 {
		padLen = 0
	}
	padStr := strings.Repeat(" ", padLen)

	// Build each styled segment with consistent cursor background so ANSI resets never break the highlight bar.
	cursorStyle := lipgloss.NewStyle()
	checkStyle := lipgloss.NewStyle()
	spaceStyle := lipgloss.NewStyle()
	nameStyle := lipgloss.NewStyle()
	padStyle := lipgloss.NewStyle()
	tagStyle := lipgloss.NewStyle()

	if isCursor {
		cursorStyle = styleCursorBase.Bold(true).Foreground(colorPrimary)
		checkStyle = styleCursorBase
		spaceStyle = styleCursorBase
		nameStyle = styleCursorBase.Bold(true).Foreground(colorWhite)
		padStyle = styleCursorBase
		tagStyle = styleCursorBase
	}

	if m.selected[item.ID] && supported {
		checkStyle = checkStyle.Bold(true).Foreground(colorGreen)
	} else if !supported {
		checkStyle = checkStyle.Foreground(colorMuted)
	} else if isCursor {
		checkStyle = checkStyle.Foreground(colorWhite)
	}

	if !supported {
		nameStyle = nameStyle.Bold(false).Foreground(colorMuted)
		tagStyle = tagStyle.Foreground(colorMuted)
	} else if tagPlain != "" {
		tagStyle = tagStyle.Foreground(colorGreen)
	}

	return cursorStyle.Render(cursorGlyph) +
		checkStyle.Render(check) +
		spaceStyle.Render(" ") +
		nameStyle.Render(nameDisplay) +
		padStyle.Render(padStr) +
		tagStyle.Render(tagPlain)
}

func (m Model) renderDetailStrip() string {
	entries := m.visibleEntries()
	boxWidth := maxInt(60, m.width-2)
	if m.cursor < 0 || m.cursor >= len(entries) {
		return stylePanelBox.Width(boxWidth).Render(styleMuted.Render("Nenhum item selecionado"))
	}
	item := entries[m.cursor].item
	src := item.SourceBadge(m.targetOS)

	var profs []string
	for _, p := range item.Profiles {
		switch p {
		case "dev":
			profs = append(profs, "Dev")
		case "gamer":
			profs = append(profs, "Gamer")
		case "essential":
			profs = append(profs, "Essencial")
		case "ai":
			profs = append(profs, "IA")
		}
	}
	profStr := ""
	if len(profs) > 0 {
		profStr = "  |  Perfis: " + strings.Join(profs, ", ")
	}

	text := fmt.Sprintf("%s — %s\n%s%s",
		lipgloss.NewStyle().Bold(true).Foreground(colorPrimary).Render(item.Name),
		item.Description,
		styleMuted.Render("Fonte oficial: "+src),
		styleMuted.Render(profStr),
	)
	return stylePanelBox.Width(boxWidth).Render(text)
}

func (m Model) renderFooter() string {
	line1 := " ↑↓←→ Navegar  •  Tab/1-9 Categoria  •  Espaço Marcar  •  A Toda Cat.  •  / Buscar"
	line2 := " F1 Dev  •  F2 Gamer  •  F3 Essencial+DLLs  •  F4 IA  •  F5 Limpar  •  S Salvar  •  L Carregar  •  Enter Instalar  •  Q Sair"
	return styleFooter.Render(line1 + "\n" + line2)
}

func (m Model) renderInstallView() string {
	doneCount, errCount := m.summaryCounts()
	completed := doneCount + errCount
	total := len(m.queue)
	ratio := 0.0
	if total > 0 {
		ratio = float64(completed) / float64(total)
	}

	title := "Instalação em Lote"
	subtitle := ""
	if m.mode == viewInstalling {
		spin := spinnerFrames[m.spinnerFrame%len(spinnerFrames)]
		elapsed := ""
		if !m.installStartedAt.IsZero() {
			elapsed = " • " + formatDuration(time.Since(m.installStartedAt))
		}
		active := m.activeInstallingCount()
		if m.canceling {
			subtitle = fmt.Sprintf("%s Cancelando...%s", spin, elapsed)
		} else if active > 1 {
			subtitle = fmt.Sprintf("%s %d apps em paralelo (%d/%d concluídos)%s", spin, active, completed, total, elapsed)
		} else if m.currentIdx >= 0 && m.currentIdx < total {
			subtitle = fmt.Sprintf("%s Item atual (%d/%d): %s%s", spin, m.currentIdx+1, total, m.queue[m.currentIdx].item.Name, elapsed)
		} else {
			subtitle = fmt.Sprintf("%s Preparando fila...%s", spin, elapsed)
		}
	} else if m.mode == viewSummary {
		title = "Resumo da Instalação"
		subtitle = fmt.Sprintf("Concluídos ✓: %d  |  Falhas ✗: %d  |  Total: %d", doneCount, errCount, total)
	}

	headerW := maxInt(60, m.width-2)
	header := styleHeaderBox.Width(headerW).Render(
		fmt.Sprintf("%s  —  %s\n%s  %d/%d",
			styleTitle.Render(title),
			subtitle,
			m.progress.ViewAs(ratio),
			completed, total,
		),
	)

	sideBySide, qW, lW, queueH, _, _ := m.installLayoutDims()

	startQ := 0
	if m.mode == viewSummary {
		maxStart := maxInt(0, len(m.queue)-queueH)
		startQ = minInt(m.queueScroll, maxStart)
	} else if m.currentIdx >= queueH {
		startQ = m.currentIdx - queueH + 2
	}
	if startQ < 0 {
		startQ = 0
	}
	endQ := minInt(len(m.queue), startQ+queueH)

	innerQW := maxInt(24, qW-4)
	statusColW := 15 // enough for "⠋ Instalando..." / "Concluído ✓"
	nameColW := innerQW - 5 - statusColW
	if nameColW < 10 {
		nameColW = 10
	}

	spin := spinnerFrames[m.spinnerFrame%len(spinnerFrames)]
	var queueLines []string
	for i := startQ; i < endQ; i++ {
		q := m.queue[i]
		var st string
		switch q.status {
		case StatusWaiting:
			st = styleMuted.Render(q.status.Label())
		case StatusInstalling:
			st = styleWarn.Render(spin + " " + q.status.Label())
		case StatusDone:
			st = styleOk.Render(q.status.Label())
		case StatusError:
			st = styleErr.Render(q.status.Label())
		}
		nameStr := truncateRunes(q.item.Name, nameColW)
		pad := nameColW - lipgloss.Width(nameStr)
		if pad < 0 {
			pad = 0
		}
		queueLines = append(queueLines, fmt.Sprintf("%2d. %s%s %s", i+1, nameStr, strings.Repeat(" ", pad), st))
	}

	queueHeader := "Fila de Instalação"
	if len(m.queue) > queueH {
		queueHeader = fmt.Sprintf("Fila de Instalação (%d–%d de %d)", startQ+1, endQ, len(m.queue))
	}

	logHeader := "Log em Tempo Real"
	if len(m.logLines) == 0 {
		logHeader += " (aguardando saída...)"
	} else if m.logViewport.AtBottom() {
		logHeader += " (ao vivo)"
	} else {
		logHeader += fmt.Sprintf(" (%d%%)", int(m.logViewport.ScrollPercent()*100))
	}

	var body string
	if sideBySide {
		qPanel := stylePanelBox.Width(qW).Height(queueH + 1).Render(
			styleTitle.Render(queueHeader) + "\n" + strings.Join(queueLines, "\n"),
		)
		lPanel := stylePanelBox.Width(lW).Height(queueH + 1).Render(
			styleTitle.Render(logHeader) + "\n" + m.logViewport.View(),
		)
		body = lipgloss.JoinHorizontal(lipgloss.Top, qPanel, " ", lPanel)
	} else {
		qPanel := stylePanelBox.Width(qW).Render(
			styleTitle.Render(queueHeader) + "\n" + strings.Join(queueLines, "\n"),
		)
		lPanel := stylePanelBox.Width(lW).Render(
			styleTitle.Render(logHeader) + "\n" + m.logViewport.View(),
		)
		body = qPanel + "\n" + lPanel
	}

	var footer string
	if m.mode == viewInstalling {
		footer = styleFooter.Render(" ↑↓/PgUp/PgDn Rolar Log  •  G Fim  •  Esc Cancelar Fila  •  Ctrl+C Sair")
	} else {
		retryHint := ""
		if errCount > 0 {
			retryHint = "R Tentar Novamente Falhas  •  "
		}
		queueHint := ""
		if len(m.queue) > queueH {
			queueHint = "←→ Rolar Fila  •  "
		}
		footer = styleFooter.Render(" " + retryHint + "B/Esc Voltar ao Catálogo  •  " + queueHint + "↑↓/PgUp/PgDn Rolar Log  •  Q Sair")
	}

	return header + "\n" + body + "\n" + footer
}

func formatDuration(d time.Duration) string {
	d = d.Round(time.Second)
	m := int(d.Minutes())
	s := int(d.Seconds()) % 60
	return fmt.Sprintf("%02d:%02d", m, s)
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return string(r[:maxLen])
	}
	return string(r[:maxLen-3]) + "..."
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
