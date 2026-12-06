# setup-cli

Instalador de aplicativos em lote estilo Ninite com interface interativa no terminal (TUI) em Go, compatível com **Windows 10/11** (`winget`) e **Ubuntu/Debian** (`apt`, `snap` e `.deb` oficiais).

## Recursos
- **Fontes 100% oficiais:** `winget` no Windows (com bootstrap automático do `Microsoft.DesktopAppInstaller` via GitHub oficial da Microsoft caso ausente) e `apt`/`snap`/`.deb` oficiais no Ubuntu/Debian.
- **Catálogo embutido (`catalog.json`):** 9 categorias e 134 aplicativos compilados dentro do binário único via `//go:embed`.
- **Detecção automática:** marca com `[Instalado]` os aplicativos já presentes na máquina.
- **Seleção livre + Perfis rápidos:** `F1` Dev, `F2` Gamer, `F3` Essencial + DLLs/Runtimes, `F4` IA & Agentes, `F5` Limpar tudo.
- **Persistência:** salva (`S`) e carrega (`L`) seleções em `selection.json`.
- **Instalação em tempo real:** fila completa, progresso geral, log em tempo real sem travar a interface e opção de tentar novamente apenas falhas (`R`).

## Atalhos na TUI
- `↑↓←→` / `Tab` / `1-9`: navegar entre aplicativos e categorias
- `Espaço`: marcar/desmarcar item
- `A`: marcar/desmarcar toda a categoria atual
- `/`: busca instantânea por nome, categoria ou ID
- `F1`–`F5`: perfis rápidos e limpar seleção
- `S` / `L`: salvar / carregar `selection.json`
- `Enter`: iniciar instalação
- `R`: tentar novamente apenas falhas (na tela de resumo)
- `Q` / `Ctrl+C`: sair

## Uso

### Windows (CMD / PowerShell)
```powershell
.\setup-win.exe
```

### Ubuntu / Debian (Bash)
```bash
chmod +x ./setup-linux
./setup-linux
```

## Compilação Local
```bash
# Windows (amd64)
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o setup-win.exe .

# Linux (amd64)
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o setup-linux .
```
