# loadout

Provisionador interativo de estações de trabalho em lote (TUI) escrito em Go, projetado para configurar máquinas **Windows 10/11** e **Ubuntu/Debian Linux** a partir de um **binário único sem dependências externas** (`CGO_ENABLED=0`) com catálogo embutido via `//go:embed`.

---

## Sumário

- [Visão Geral e Arquitetura](#visão-geral-e-arquitetura)
- [Instalação e Execução (Releases)](#instalação-e-execução-releases)
- [Flags de Linha de Comando](#flags-de-linha-de-comando)
- [Pipeline de Execução e Concorrência](#pipeline-de-execução-e-concorrência)
- [Otimizações e Tratamento de Erros (Windows / Linux)](#otimizações-e-tratamento-de-erros-windows--linux)
- [Detecção Automática de Pacotes Instalados](#detecção-automática-de-pacotes-instalados)
- [Schema do Catálogo Embutido e Persistência](#schema-do-catálogo-embutido-e-persistência)
- [Interface TUI e Atalhos](#interface-tui-e-atalhos)
- [Logs e Diagnóstico](#logs-e-diagnóstico)
- [Compilação Local e Testes](#compilação-local-e-testes)
- [Automação de Releases (CI/CD)](#automação-de-releases-cicd)

---

## Visão Geral e Arquitetura

O `loadout` combina uma interface baseada na **Elm Architecture** ([Bubble Tea](https://github.com/charmbracelet/bubbletea) + [Lip Gloss](https://github.com/charmbracelet/lipgloss) + [Bubbles](https://github.com/charmbracelet/bubbles)) com um executor assíncrono de instalações que transmite stdout/stderr sanitizados em tempo real para a TUI e para disco sem bloquear o loop de renderização.

```text
┌───────────────────────────────────────────────────────────────────────────┐
│                                loadout                                    │
├───────────────────────────────────────────────────────────────────────────┤
│  main.go           Flags (--version, --check), bootstrap do tea.Program   │
│  catalog.go        //go:embed catalog.json (9 categorias, 134 apps),      │
│                    filtros por SO/perfil e persistência selection.json    │
│  ui.go             Model Bubble Tea (Browse / Installing / Summary),      │
│                    viewport com wrap + sticky-scroll, spinner e timers    │
│  installer.go      Detecção de instalados, ordenação por dependência,     │
│                    worker pool Windows, pipeline Linux, sanitização ANSI  │
│  bootstrap_win.go  Resolução/bootstrap automático do winget via GitHub    │
│                    API oficial, otimização wininet e downloader HTTP/2    │
└───────────────────────────────────────────────────────────────────────────┘
```

### Princípios técnicos
- **Fontes 100% oficiais:** `winget` / `msstore` / `npm` no Windows e `apt` / `snap` / `.deb` oficiais do fabricante / `npm` no Ubuntu/Debian.
- **Binário estático auto-contido:** `catalog.json` é compilado dentro do executável via `//go:embed`; não exige runtime externo, scripts auxiliares ou pasta de assets.
- **Event-driven sem bloqueio:** subprocessos executam em goroutines isoladas com `context.Context` cancelável, enviando eventos tipados (`installItemStartMsg`, `installLogLineMsg`, `installItemDoneMsg`, `installBatchDoneMsg`) através de um canal bufferizado (`512`) com fallback anti-deadlock em cancelamento.

---

## Instalação e Execução (Releases)

Baixe o executável correspondente à sua plataforma na página de **Releases** do repositório:

| Plataforma | Arquitetura | Artefato |
| :--- | :--- | :--- |
| Windows 10 / 11 | `amd64` | `loadout-windows-amd64.exe` |
| Ubuntu / Debian Linux | `amd64` | `loadout-linux-amd64` |
| Integridade | SHA-256 | `SHA256SUMS.txt` |

### Windows (PowerShell / Windows Terminal)

```powershell
# Verificação opcional de integridade
Get-FileHash .\loadout-windows-amd64.exe -Algorithm SHA256

# Executar TUI interativa
.\loadout-windows-amd64.exe
```

### Ubuntu / Debian Linux

```bash
# Verificação opcional de integridade
sha256sum -c SHA256SUMS.txt --ignore-missing

# Permissão de execução e inicialização
chmod +x ./loadout-linux-amd64
./loadout-linux-amd64
```

---

## Flags de Linha de Comando

```text
loadout [flags]
```

| Flag | Descrição |
| :--- | :--- |
| `-version` | Exibe versão compilada (`appVersion`), `GOOS/GOARCH`, número de categorias e total de aplicativos embutidos. |
| `-check` | Executa diagnóstico não-interativo (timeout de 30s): verifica o gerenciador de pacotes do SO, executa a detecção de apps já instalados e renderiza um snapshot da TUI em `120x36`. |

---

## Pipeline de Execução e Concorrência

A função `OrderInstallQueue` ordena a fila selecionada antes do disparo para garantir satisfação determinística de pré-requisitos:

1. **Fase 1 — Runtimes e Pré-requisitos (Sequencial):**
   - Pacotes de `DLLs & Runtimes` (Visual C++ 2008–2022 x86/x64, DirectX, .NET Desktop 8/9, .NET Framework 4.8.1, OpenAL, Vulkan) e `Node.js LTS`.
   - Executados sequencialmente para evitar contenção de `msiexec.exe` / Burn e garantir que o runtime `node`/`npm` esteja disponível antes das CLIs globais.
2. **Fase 2 — Aplicativos Independentes:**
   - **Windows:** executados em um **worker pool paralelo de até 3 workers simultâneos** (`maxWindowsParallelWorkers = 3`), sobrepondo download de rede e descompactação/instalação. Quando mais de 1 worker está ativo, cada linha de log recebe prefixo `[NomeDoApp]`.
   - **Linux:** executados sequencialmente para respeitar o lock global do `dpkg` (`/var/lib/dpkg/lock-frontend`), utilizando `-o DPkg::Lock::Timeout=60` em todas as invocações `apt-get`.
3. **Fase 3 — CLIs Globais via `npm` (Sequencial):**
   - Instaladas ao final (`npm install -g --no-audit --no-fund --loglevel=info`), evitando disputas no cache global do `npm`. Caso `npm` não esteja no `PATH`, o `loadout` instala `OpenJS.NodeJS.LTS` (Windows) ou `nodejs npm` (Linux) automaticamente.

---

## Otimizações e Tratamento de Erros (Windows / Linux)

### Windows (`winget` + `bootstrap_win.go`)

- **Bootstrap automático do `winget`:** se `winget.exe` não for encontrado no `PATH` nem em `%LOCALAPPDATA%\Microsoft\WindowsApps\winget.exe`, o `loadout` consulta a API oficial `microsoft/winget-cli/releases/latest`, baixa o `.msixbundle` do `Microsoft.DesktopAppInstaller` e executa `Add-AppxPackage` (com fallback automático para extração segura das dependências da arquitetura em `DesktopAppInstaller_Dependencies.zip`, incluindo proteção contra Zip Slip).
- **Otimização automática de velocidade (`wininet`):** antes de iniciar lotes no Windows, `EnsureFastWingetSettings` verifica `%LOCALAPPDATA%\Packages\Microsoft.DesktopAppInstaller_8wekyb3d8bbwe\LocalState\settings.json`. Caso `network.downloader` não esteja definido pelo usuário, configura `"wininet"` (substituindo o Delivery Optimization padrão do Windows, notoriamente sujeito a throttling). Arquivos JSONC com comentários ou com `downloader` já definido são preservados intactos.
- **Flags não-interativas:** toda instalação usa:
  ```text
  winget install --id <ID> --source <SRC> --exact --silent --accept-package-agreements --accept-source-agreements --disable-interactivity
  ```
- **Matriz de códigos de saída (`classifyWingetExitCode`):**

| Código (Hex / Dec) | Significado (`AppInstallerErrors.h` / MSI) | Ação do `loadout` |
| :--- | :--- | :--- |
| `0x0` | Sucesso | Marca como `Concluído ✓` |
| `0x8A15002B` | `UPDATE_NOT_APPLICABLE` (já na última versão) | Trata como `Concluído ✓` |
| `0x8A150061` | `PACKAGE_ALREADY_INSTALLED` | Trata como `Concluído ✓` |
| `0x8A150109` / `3010` / `1641` | Instalado; reinicialização recomendada/iniciada | Trata como `Concluído ✓` com aviso no log |
| `1618` / `0x8A150001` / `0x8A15010E` | `ERROR_INSTALL_ALREADY_RUNNING` / lock SQLite winget | **Retry automático** (até 3 tentativas) com mutex serializado e backoff |
| `0x8A150011` | `INSTALLER_HASH_MISMATCH` (SHA-256 divergente) | Falha explícita (`Erro ✗`) com mensagem de segurança |
| `0x8A150014` | `NO_APPLICATIONS_FOUND` | Falha explícita (`Erro ✗`) informando manifesto indisponível |
| `0x8A15002C` | `INSTALL_TECHNOLOGY_INCOMPATIBLE` | Falha explícita (`Erro ✗`) |

- **Proteção contra travamento de pipes:** `runCommandStreaming` define `cmd.WaitDelay = 8s` para evitar que `cmd.Wait()` bloqueie indefinidamente caso um instalador filho (ex.: Electron/atualizadores em segundo plano) herde descritores de `stdout`/`stderr`.

### Linux (`apt` / `snap` / `.deb` / `npm`)

- `apt-get update -qq` é executado uma única vez por lote (`aptUpdated`), com `DEBIAN_FRONTEND=noninteractive` e `-o DPkg::Lock::Timeout=60`.
- Pacotes `.deb` oficiais são baixados via HTTP/2 com buffer de 256 KB, `ResponseHeaderTimeout: 30s`, remoção de arquivo parcial em erro, telemetria em MB / % / MB/s no log e `chmod 0644` antes de passar ao `apt-get install -y` (evitando erro de leitura pelo usuário `_apt`).

---

## Detecção Automática de Pacotes Instalados

Executada de forma assíncrona no `Init()` da TUI (timeout de 45s) e mesclada em `Model.installed`:

- **Windows:** executa `winget list --accept-source-agreements --disable-interactivity` e realiza parsing tolerante a localização (PT-BR, EN-US etc.) localizando o divisor `---` e o offset em runas da coluna `ID`. Suporta correspondência exata por `winget_id`, correspondência por prefixo para IDs truncados com reticências (`…`, ex.: `Intel.IntelDriverAndSupportAssis…`), correspondência por coluna de nome (evitando falsos positivos curtos) e fallback via `exec.LookPath(bin_check)`.
- **Linux:** consulta `dpkg-query -W -f=${Package}\n`, `snap list` e `exec.LookPath(bin_check)`.

---

## Schema do Catálogo Embutido e Persistência

O arquivo [catalog.json](catalog.json) contém **9 categorias** e **134 aplicativos** validados por testes unitários (`TestEmbeddedCatalogIntegrity`):

```json
{
  "id": "vscode",
  "name": "VS Code",
  "description": "Visual Studio Code oficial da Microsoft",
  "winget_id": "Microsoft.VisualStudioCode",
  "winget_source": "",
  "win_npm_pkg": "",
  "bin_check": "code",
  "linux": {
    "method": "snap",
    "package": "code",
    "snap_classic": true,
    "deb_url": "",
    "dpkg_name": ""
  },
  "profiles": ["dev"]
}
```

### Persistência de Seleção (`selection.json`)
As teclas `S` e `L` serializam e restauram IDs selecionados no diretório atual (`version: 1`), filtrando automaticamente IDs desconhecidos ou incompatíveis com o `GOOS` em execução:

```json
{
  "version": 1,
  "selected_ids": [
    "7zip",
    "git",
    "google-chrome",
    "vscode"
  ]
}
```

---

## Interface TUI e Atalhos

### Tela de Catálogo (`viewBrowse`)
| Tecla | Ação |
| :--- | :--- |
| `↑` `↓` `←` `→` / `h` `j` `k` | Navega pela grade responsiva (2 colunas quando `width >= 100`, 1 coluna em terminais estreitos) |
| `Tab` / `Shift+Tab` / `1`–`9` | Alterna entre as 9 categorias |
| `Espaço` | Marca ou desmarca o aplicativo sob o cursor |
| `A` | Marca ou desmarca todos os aplicativos suportados da visualização atual |
| `/` | Abre busca instantânea por nome, `id`, categoria, descrição, `winget_id`, pacote `npm` ou Linux (`Enter` fixa filtro, `Esc` limpa) |
| `F1` / `F2` / `F3` / `F4` | Aplica perfis rápidos: **Dev**, **Gamer**, **Essencial + DLLs/Runtimes**, **IA & Agentes** |
| `F5` | Limpa toda a seleção |
| `S` / `L` | Salva / carrega `selection.json` |
| `Enter` | Inicia a fila de instalação (requer gerenciador de pacotes pronto) |
| `Q` / `Ctrl+C` | Sai do programa |

### Tela de Instalação e Resumo (`viewInstalling` / `viewSummary`)
| Tecla | Ação |
| :--- | :--- |
| `↑` `↓` `PgUp` `PgDn` | Rola o viewport de log (pausa o auto-scroll ao subir) |
| `g` / `Home` e `G` / `End` | Vai para o início ou retoma o acompanhamento ao vivo no final do log |
| `←` `→` / `[` `]` | Rola a fila de instalação na tela de resumo quando há muitos itens |
| `Esc` | Na instalação: cancela os itens restantes e exibe o resumo; no resumo: volta ao catálogo |
| `R` | Na tela de resumo: reexecuta apenas os aplicativos com status `Erro ✗` |
| `B` | Volta ao catálogo (tela de resumo) |
| `Ctrl+C` | Cancela imediatamente e encerra o processo |

---

## Logs e Diagnóstico

- **Sanitização ANSI:** sequências CSI (`\x1b[...]`), OSC (`\x1b]...`), caracteres de controle e frames de spinner/barra de blocos são removidos antes da renderização, impedindo corrupção do terminal.
- **Quebra de linha e sticky-scroll:** o viewport mantém até `2000` linhas com wrap dinâmico ao redimensionar a janela (`tea.WindowSizeMsg`).
- **Arquivo de log em disco:** toda sessão de instalação grava linhas com timestamp `[HH:MM:SS]` em:
  - **Windows:** `%TEMP%\loadout-install.log`
  - **Linux:** `/tmp/loadout-install.log`
- Ao final do lote, eventuais falhas são resumidas automaticamente nas últimas linhas do log.

---

## Compilação Local e Testes

Requer **Go 1.24+**.

```bash
# Análise estática e suíte completa de testes
go vet ./...
go test -v ./...

# Build estático Windows (amd64)
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 \
  go build -trimpath -ldflags="-s -w -X main.appVersion=1.1.0" \
  -o loadout-windows-amd64.exe .

# Build estático Linux (amd64)
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
  go build -trimpath -ldflags="-s -w -X main.appVersion=1.1.0" \
  -o loadout-linux-amd64 .
```

---

## Automação de Releases (CI/CD)

O workflow [.github/workflows/release.yml](.github/workflows/release.yml) é disparado automaticamente a cada push de tag semântica (`v*`, ex.: `v1.1.0`):

1. Executa `go vet ./...` e `go test -v ./...`.
2. Compila `loadout-windows-amd64.exe` e `loadout-linux-amd64` com `CGO_ENABLED=0`, `-trimpath` e versão injetada via `-ldflags "-X main.appVersion=..."`.
3. Gera `SHA256SUMS.txt` para verificação de integridade.
4. Publica a GitHub Release anexando os dois executáveis e os checksums.
