package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"runtime"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const appVersion = "1.0.0"

func main() {
	showVersion := flag.Bool("version", false, "Exibe versão e informações do catálogo")
	checkMode := flag.Bool("check", false, "Executa verificação de ambiente e prévia da TUI sem modo interativo")
	flag.Parse()

	cat, err := LoadEmbeddedCatalog()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Erro fatal: %v\n", err)
		os.Exit(1)
	}

	if *showVersion {
		fmt.Printf("setup-cli v%s (%s/%s) — %d categorias, %d aplicativos\n",
			appVersion, runtime.GOOS, runtime.GOARCH, len(cat.Categories), cat.TotalItems())
		return
	}

	if *checkMode {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		pmStatus, pmOK := CheckSystemPM(ctx)
		installed := DetectInstalledApps(ctx, cat)

		m := NewModel(cat, runtime.GOOS, DefaultSelectionFile)
		m.width = 120
		m.height = 36
		m.pmStatus = pmStatus
		m.pmReady = pmOK
		m.installed = installed
		m.detectingApps = false
		m.resizeComponents()

		fmt.Printf("setup-cli v%s (%s/%s)\n", appVersion, runtime.GOOS, runtime.GOARCH)
		fmt.Printf("Gerenciador: %s (ok=%v)\n", pmStatus, pmOK)
		fmt.Printf("Catálogo embutido: %d categorias, %d aplicativos\n", len(cat.Categories), cat.TotalItems())
		fmt.Printf("Detectados como já instalados na máquina: %d\n\n", len(installed))
		fmt.Println(m.View())
		return
	}

	m := NewModel(cat, runtime.GOOS, DefaultSelectionFile)
	p := tea.NewProgram(m, tea.WithAltScreen())
	if _, err := p.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "Erro ao executar TUI: %v\n", err)
		os.Exit(1)
	}
}
