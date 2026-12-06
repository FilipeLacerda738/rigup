package main

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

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

var (
	colorPrimary = lipgloss.Color("39")  // Cyan-blue
	colorAccent  = lipgloss.Color("205") // Magenta
	colorGreen   = lipgloss.Color("42")  // Green
	colorYellow  = lipgloss.Color("220") // Yellow
	colorRed     = lipgloss.Color("196") // Red
	colorMuted   = lipgloss.Color("243") // Gray
	colorBorder  = lipgloss.Color("238") // Dark gray
	colorWhite   = lipgloss.Color("255")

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
	styleCursorItem   = lipgloss.NewStyle().Bold(true).Foreground(colorWhite).Background(lipgloss.Color("237"))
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

	progress      progress.Model
	logViewport   viewport.Model
	logLines      []string
	queue         []queueEntry
	currentIdx    int
	installEvents chan tea.Msg
	installCancel context.CancelFunc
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
	return func() tea.Msg {
		msg, ok := <-events
		if !ok {
			return installBatchDoneMsg{}
		}
		return msg
	}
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
		return m, nil

	case detectedInstalledMsg:
		m.installed = msg.installed
		m.detectingApps = false
		return m, nil

	case installItemStartMsg:
		if msg.index >= 0 && msg.index < len(m.queue) {
			m.currentIdx = msg.index
			m.queue[msg.index].status = StatusInstalling
			m.appendLog(fmt.Sprintf("=== [%d/%d] Instalando %s ===", msg.index+1, len(m.queue), msg.item.Name))
		}
		if m.installEvents != nil {
			return m, waitForInstallEvent(m.installEvents)
		}
		return m, nil

	case installLogLineMsg:
		m.appendLog(msg.line)
		if m.installEvents != nil {
			return m, waitForInstallEvent(m.installEvents)
		}
		return m, nil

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
		if m.installEvents != nil {
			return m, waitForInstallEvent(m.installEvents)
		}
		return m, nil

	case installBatchDoneMsg:
		m.mode = viewSummary
		m.installEvents = nil
		if m.installCancel != nil {
			m.installCancel()
			m.installCancel = nil
		}
		okCount, errCount := m.summaryCounts()
		m.appendLog(fmt.Sprintf("=== Finalizado: %d concluído(s), %d erro(s) ===", okCount, errCount))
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

	case "right", "l":
		if key == "l" {
			return m.handleLoadSelection(), nil
		}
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

	case "L":
		return m.handleLoadSelection(), nil

	case "enter":
		queue := OrderInstallQueue(m.catalog, m.selected)
		if len(queue) == 0 {
			m.setStatus("Selecione pelo menos 1 aplicativo antes de pressionar Enter", true)
			return m, nil
		}
		return m.startInstallQueue(queue), waitForInstallEvent(m.installEvents)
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
	case "q":
		if m.installCancel != nil {
			m.installCancel()
		}
		return m, tea.Quit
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
		return next, waitForInstallEvent(next.installEvents)
	case "up", "down", "pgup", "pgdown":
		var cmd tea.Cmd
		m.logViewport, cmd = m.logViewport.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m Model) startInstallQueue(items []AppItem) Model {
	m.mode = viewInstalling
	m.currentIdx = 0
	m.logLines = nil
	m.queue = make([]queueEntry, len(items))
	for i, it := range items {
		m.queue[i] = queueEntry{item: it, status: StatusWaiting}
	}
	m.resizeComponents()
	m.logViewport.SetContent("")

	ctx, cancel := context.WithCancel(context.Background())
	m.installCancel = cancel
	events := make(chan tea.Msg, 128)
	m.installEvents = events

	go RunInstallBatch(ctx, items, events)
	return m
}

func (m *Model) appendLog(line string) {
	m.logLines = append(m.logLines, line)
	if len(m.logLines) > 500 {
		m.logLines = m.logLines[len(m.logLines)-500:]
	}
	m.logViewport.SetContent(strings.Join(m.logLines, "\n"))
	m.logViewport.GotoBottom()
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
					strings.Contains(strings.ToLower(cat.Name), q) ||
					strings.Contains(strings.ToLower(item.Description), q) ||
					strings.Contains(strings.ToLower(item.WingetID), q) ||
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

func (m Model) gridVisibleRows() int {
	rows := m.height - 17
	if rows < 6 {
		rows = 6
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

func (m *Model) resizeComponents() {
	progW := m.width - 10
	if progW < 20 {
		progW = 20
	}
	if progW > 80 {
		progW = 80
	}
	m.progress.Width = progW

	logW := m.width - 6
	logH := m.height - 16
	if m.width >= 104 {
		logW = (m.width * 55 / 100) - 4
		logH = m.height - 12
	}
	if logW < 30 {
		logW = 30
	}
	if logH < 6 {
		logH = 6
	}
	m.logViewport.Width = logW
	m.logViewport.Height = logH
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
	var tabs []string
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
		tabs = append(tabs, rendered)
	}
	_ = tabs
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

	tag := ""
	tagPlain := ""
	if !supported {
		tagPlain = " [Apenas Windows]"
		tag = styleWinOnlyTag.Render(tagPlain)
	} else if m.installed[item.ID] {
		tagPlain = " [Instalado]"
		tag = styleInstalledTag.Render(tagPlain)
	}

	prefixLen := 2 + 3 + 1 // cursor + check + space
	maxNameLen := colW - prefixLen - utf8.RuneCountInString(tagPlain)
	if maxNameLen < 10 {
		maxNameLen = 10
	}

	nameDisplay := item.Name
	if m.searchQuery != "" {
		nameDisplay = fmt.Sprintf("%s (%s)", item.Name, entry.categoryName)
	}
	nameDisplay = truncateRunes(nameDisplay, maxNameLen)

	padLen := colW - prefixLen - utf8.RuneCountInString(nameDisplay) - utf8.RuneCountInString(tagPlain)
	if padLen < 0 {
		padLen = 0
	}

	checkStyled := check
	if m.selected[item.ID] && supported {
		checkStyled = styleSelectedMark.Render(check)
	} else if !supported {
		checkStyled = styleMuted.Render(check)
	}

	nameStyled := nameDisplay
	if !supported {
		nameStyled = styleMuted.Render(nameDisplay)
	} else if isCursor {
		nameStyled = lipgloss.NewStyle().Bold(true).Foreground(colorWhite).Render(nameDisplay)
	}

	line := cursorGlyph + checkStyled + " " + nameStyled + strings.Repeat(" ", padLen) + tag
	if isCursor {
		return styleCursorItem.Render(line)
	}
	return line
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
	if m.mode == viewInstalling && m.currentIdx >= 0 && m.currentIdx < total {
		subtitle = fmt.Sprintf("Item atual (%d/%d): %s", m.currentIdx+1, total, m.queue[m.currentIdx].item.Name)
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

	var queueLines []string
	queueH := maxInt(6, m.height-12)
	if m.width < 104 {
		queueH = maxInt(5, (m.height-14)/2)
	}

	startQ := 0
	if m.currentIdx >= queueH {
		startQ = m.currentIdx - queueH + 2
	}
	endQ := minInt(len(m.queue), startQ+queueH)

	for i := startQ; i < endQ; i++ {
		q := m.queue[i]
		var st string
		switch q.status {
		case StatusWaiting:
			st = styleMuted.Render(q.status.Label())
		case StatusInstalling:
			st = styleWarn.Render(q.status.Label())
		case StatusDone:
			st = styleOk.Render(q.status.Label())
		case StatusError:
			st = styleErr.Render(q.status.Label())
		}
		queueLines = append(queueLines, fmt.Sprintf("%2d. %-26s %s", i+1, truncateRunes(q.item.Name, 26), st))
	}

	var body string
	if m.width >= 104 {
		qW := (m.width * 42 / 100) - 2
		lW := m.width - qW - 4
		qPanel := stylePanelBox.Width(qW).Height(queueH + 2).Render("Fila de Instalação\n" + strings.Join(queueLines, "\n"))
		lPanel := stylePanelBox.Width(lW).Height(queueH + 2).Render("Log em Tempo Real\n" + m.logViewport.View())
		body = lipgloss.JoinHorizontal(lipgloss.Top, qPanel, " ", lPanel)
	} else {
		qPanel := stylePanelBox.Width(headerW).Render("Fila de Instalação\n" + strings.Join(queueLines, "\n"))
		lPanel := stylePanelBox.Width(headerW).Render("Log em Tempo Real\n" + m.logViewport.View())
		body = qPanel + "\n" + lPanel
	}

	var footer string
	if m.mode == viewInstalling {
		footer = styleFooter.Render(" ↑↓/PgUp/PgDn Rolar Log  •  Ctrl+C Cancelar e Sair")
	} else {
		retryHint := ""
		if errCount > 0 {
			retryHint = "R Tentar Novamente Falhas  •  "
		}
		footer = styleFooter.Render(" " + retryHint + "B/Esc Voltar ao Catálogo  •  ↑↓/PgUp/PgDn Rolar Log  •  Q Sair")
	}

	return header + "\n" + body + "\n" + footer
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
