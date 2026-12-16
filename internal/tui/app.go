package tui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"mangahub/internal/config"
	"mangahub/internal/protocol"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

var libraryStatuses = []string{"plan-to-read", "reading", "completed"}

type App struct {
	cfg config.Config
	app *tview.Application

	httpClient *HTTPClient
	tcpClient  *TCPClient
	udpClient  *UDPClient
	wsClient   *WSClient

	// UI layout containers
	pages      *tview.Pages
	headerBar  *tview.TextView
	statusBar  *tview.TextView
	activePage string

	// Auth screen widgets
	authUserInput *tview.InputField
	authPassInput *tview.InputField
	authMsgView   *tview.TextView

	// Browser screen widgets
	searchInput   *tview.InputField
	mangaListView *tview.List
	mangaDetView  *tview.TextView
	addLibBtn     *tview.Button

	// Library screen widgets
	libTable      *tview.Table
	libMangaLabel *tview.TextView
	libStatusDD   *tview.DropDown
	libChapterIn  *tview.InputField
	libForm       *tview.Form

	// Discussion screen widgets
	roomInput *tview.InputField
	chatLog   *tview.TextView
	chatInput *tview.InputField

	// Notifications screen widgets
	notifStatusView *tview.TextView
	notifLog        *tview.TextView

	// Status / Help screen widgets
	statusDetailsView *tview.TextView

	// Application state guarded by mu
	mu               sync.Mutex
	loggedIn         bool
	username         string
	userID           int64
	sessionID        string
	mangaItems       []protocol.MangaDTO
	selectedManga    *protocol.MangaDTO
	libraryEntries   []protocol.LibraryEntryDTO
	selectedLibID    string
	currentRoom      string
	unreadAlerts     int
	alertHistory     []string
	tcpConnected     bool
	tcpDetail        string
	udpSubscribed    bool
	udpLocalAddr     string
	udpDetail        string
	wsConnected      bool
	wsDetail         string
	lastHTTPActivity string
}

func NewApp(cfg config.Config) (*App, error) {
	sid := newSessionID()
	a := &App{
		cfg:              cfg,
		app:              tview.NewApplication(),
		httpClient:       NewHTTPClient(cfg.BackendHTTPURL, sid),
		activePage:       "auth",
		sessionID:        sid,
		tcpDetail:        "not connected",
		udpLocalAddr:     "not bound",
		udpDetail:        "unsubscribed",
		wsDetail:         "not connected",
		lastHTTPActivity: "idle",
	}

	a.tcpClient = NewTCPClient(cfg.BackendTCPAddr, a.handleTCPProgress, a.handleTCPStatus)
	udpClient, err := NewUDPClient(cfg.BackendUDPAddr, a.handleUDPMessage, a.handleUDPStatus)
	if err != nil {
		return nil, fmt.Errorf("init UDP client: %w", err)
	}
	a.udpClient = udpClient
	a.wsClient = NewWSClient(cfg.BackendWSURL, a.handleWSMessage, a.handleWSStatus)

	a.buildUI()
	return a, nil
}

func (a *App) Run() error {
	defer a.shutdownClients()
	return a.app.Run()
}

func (a *App) shutdownClients() {
	if a.httpClient.Token() != "" {
		_ = a.udpClient.Unsubscribe(a.httpClient.Token())
	}
	a.tcpClient.Close()
	a.udpClient.Close()
	a.wsClient.Close()
}

func (a *App) buildUI() {
	a.headerBar = tview.NewTextView().
		SetDynamicColors(true).
		SetTextAlign(tview.AlignLeft)
	a.headerBar.SetBackgroundColor(tcell.ColorDarkBlue)

	a.statusBar = tview.NewTextView().
		SetDynamicColors(true).
		SetTextAlign(tview.AlignLeft)
	a.statusBar.SetBackgroundColor(tcell.ColorBlack)

	a.pages = tview.NewPages()
	a.pages.AddPage("auth", a.buildAuthPage(), true, true)
	a.pages.AddPage("browser", a.buildBrowserPage(), true, false)
	a.pages.AddPage("library", a.buildLibraryPage(), true, false)
	a.pages.AddPage("chat", a.buildChatPage(), true, false)
	a.pages.AddPage("notifications", a.buildNotificationsPage(), true, false)
	a.pages.AddPage("status", a.buildStatusPage(), true, false)

	root := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.headerBar, 1, 0, false).
		AddItem(a.pages, 0, 1, true).
		AddItem(a.statusBar, 1, 0, false)

	a.refreshHeaderAndStatus("Welcome to MangaHub — Sign in or register to start.")
	a.app.SetRoot(root, true).EnableMouse(true)

	a.app.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
		if event.Key() == tcell.KeyCtrlQ {
			a.app.Stop()
			return nil
		}

		a.mu.Lock()
		loggedIn := a.loggedIn
		a.mu.Unlock()
		if !loggedIn {
			return event
		}

		switch event.Key() {
		case tcell.KeyF1:
			a.switchPage("browser")
			return nil
		case tcell.KeyF2:
			a.switchPage("library")
			return nil
		case tcell.KeyF3:
			a.switchPage("chat")
			return nil
		case tcell.KeyF4:
			a.switchPage("notifications")
			return nil
		case tcell.KeyF5:
			a.switchPage("status")
			return nil
		}

		// Backup Alt+1..5 shortcuts for terminals that intercept F-keys
		if event.Modifiers()&tcell.ModAlt != 0 {
			switch event.Rune() {
			case '1':
				a.switchPage("browser")
				return nil
			case '2':
				a.switchPage("library")
				return nil
			case '3':
				a.switchPage("chat")
				return nil
			case '4':
				a.switchPage("notifications")
				return nil
			case '5':
				a.switchPage("status")
				return nil
			}
		}

		return event
	})
}

// ===== Screen 1: Login / Register =====

func (a *App) buildAuthPage() tview.Primitive {
	a.authUserInput = tview.NewInputField().SetLabel("Username: ").SetFieldWidth(28)
	a.authPassInput = tview.NewInputField().SetLabel("Password: ").SetFieldWidth(28).SetMaskCharacter('*')

	form := tview.NewForm().
		AddFormItem(a.authUserInput).
		AddFormItem(a.authPassInput).
		AddButton("Login", func() {
			a.submitAuth(false)
		}).
		AddButton("Register", func() {
			a.submitAuth(true)
		}).
		AddButton("Quit", func() {
			a.app.Stop()
		})
	form.SetBorder(true).SetTitle(" MangaHub — Login / Register (HTTP + JWT) ")

	a.authMsgView = tview.NewTextView().
		SetDynamicColors(true).
		SetWrap(true)
	a.authMsgView.SetBorder(true).SetTitle(" Auth Feedback ")
	a.authMsgView.SetText(fmt.Sprintf(
		"Backend HTTP: [aqua]%s[-]\nTCP Sync:     [aqua]%s[-]\nUDP Alerts:   [aqua]%s[-]\nWebSocket:    [aqua]%s[-]\n\nUse Tab/Shift+Tab to move between fields. Press Enter on Login or Register.",
		a.cfg.BackendHTTPURL, a.cfg.BackendTCPAddr, a.cfg.BackendUDPAddr, a.cfg.BackendWSURL,
	))

	center := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(nil, 0, 1, false).
		AddItem(form, 11, 0, true).
		AddItem(a.authMsgView, 8, 0, false).
		AddItem(nil, 0, 1, false)

	return tview.NewFlex().
		AddItem(nil, 0, 1, false).
		AddItem(center, 66, 0, true).
		AddItem(nil, 0, 1, false)
}

func (a *App) submitAuth(isRegister bool) {
	username := strings.TrimSpace(a.authUserInput.GetText())
	password := a.authPassInput.GetText()
	if username == "" || password == "" {
		a.authMsgView.SetText("[red]Username and password are required.[-]")
		return
	}

	action := "Logging in..."
	if isRegister {
		action = "Registering account..."
	}
	a.authMsgView.SetText("[yellow]" + action + "[-]")

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		var (
			resp protocol.AuthResponse
			err  error
		)
		if isRegister {
			resp, err = a.httpClient.Register(ctx, username, password)
		} else {
			resp, err = a.httpClient.Login(ctx, username, password)
		}

		if err != nil {
			a.app.QueueUpdateDraw(func() {
				a.authMsgView.SetText("[red]" + tview.Escape(err.Error()) + "[-]")
				a.refreshHeaderAndStatus("[red]Auth failed: " + tview.Escape(err.Error()) + "[-]")
			})
			return
		}

		a.mu.Lock()
		a.loggedIn = true
		a.username = resp.Username
		a.userID = resp.UserID
		a.lastHTTPActivity = "authenticated as " + resp.Username
		a.mu.Unlock()

		// Start background realtime connections after successful HTTP auth
		go a.connectRealtime(resp.Token)

		a.app.QueueUpdateDraw(func() {
			a.authPassInput.SetText("")
			a.switchPage("browser")
			a.refreshHeaderAndStatus(fmt.Sprintf("[green]Signed in as %s (session %s). Loading catalog & library...[-]", tview.Escape(resp.Username), a.sessionID))
		})

		a.fetchMangaAsync("")
		a.fetchLibraryAsync()
	}()
}

func (a *App) connectRealtime(token string) {
	if err := a.tcpClient.Connect(token, a.sessionID); err != nil {
		a.app.QueueUpdateDraw(func() {
			a.refreshHeaderAndStatus("[yellow]TCP sync connect error: " + tview.Escape(err.Error()) + "[-]")
		})
	}
	if err := a.udpClient.Start(); err != nil {
		a.app.QueueUpdateDraw(func() {
			a.refreshHeaderAndStatus("[yellow]UDP socket start error: " + tview.Escape(err.Error()) + "[-]")
		})
	}
	if err := a.wsClient.Connect(token); err != nil {
		a.app.QueueUpdateDraw(func() {
			a.refreshHeaderAndStatus("[yellow]WebSocket connect error: " + tview.Escape(err.Error()) + "[-]")
		})
		return
	}
	// Auto-join "general" room on login so chat is immediately ready
	if err := a.wsClient.JoinRoom("general"); err == nil {
		a.mu.Lock()
		a.currentRoom = "general"
		a.mu.Unlock()
		a.app.QueueUpdateDraw(func() {
			a.roomInput.SetText("general")
			a.chatLog.SetTitle(" Discussion — Room: general ")
			a.refreshStatusScreen()
		})
	}
}

// ===== Screen 2: Manga Browser & Details (HTTP -> gRPC) =====

func (a *App) buildBrowserPage() tview.Primitive {
	a.searchInput = tview.NewInputField().
		SetLabel("Search: ").
		SetFieldWidth(26)
	a.searchInput.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter {
			a.fetchMangaAsync(a.searchInput.GetText())
			a.app.SetFocus(a.mangaListView)
		}
	})

	searchBtn := tview.NewButton("Search").SetSelectedFunc(func() {
		a.fetchMangaAsync(a.searchInput.GetText())
		a.app.SetFocus(a.mangaListView)
	})
	clearBtn := tview.NewButton("All").SetSelectedFunc(func() {
		a.searchInput.SetText("")
		a.fetchMangaAsync("")
		a.app.SetFocus(a.mangaListView)
	})

	searchBar := tview.NewFlex().
		AddItem(a.searchInput, 0, 1, true).
		AddItem(searchBtn, 10, 0, false).
		AddItem(clearBtn, 7, 0, false)
	searchBar.SetBorder(true).SetTitle(" Search Catalog (HTTP -> gRPC) ")

	a.mangaListView = tview.NewList().ShowSecondaryText(true)
	a.mangaListView.SetBorder(true).SetTitle(" Manga Results (Up/Down to inspect, Enter -> Add) ")
	a.mangaListView.SetChangedFunc(func(index int, _, _ string, _ rune) {
		a.onSelectMangaIndex(index)
	})
	a.mangaListView.SetSelectedFunc(func(index int, _, _ string, _ rune) {
		a.onSelectMangaIndex(index)
		a.app.SetFocus(a.addLibBtn)
	})

	leftCol := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(searchBar, 3, 0, true).
		AddItem(a.mangaListView, 0, 1, false)

	a.mangaDetView = tview.NewTextView().
		SetDynamicColors(true).
		SetWordWrap(true)
	a.mangaDetView.SetBorder(true).SetTitle(" Manga Details ")
	a.mangaDetView.SetText("Select a manga from the list to inspect details.")

	a.addLibBtn = tview.NewButton("Add to My Library").SetSelectedFunc(func() {
		a.addSelectedMangaToLibrary()
	})
	refreshDetBtn := tview.NewButton("Fetch Live Details").SetSelectedFunc(func() {
		a.refreshSelectedMangaDetail()
	})

	detActions := tview.NewFlex().
		AddItem(a.addLibBtn, 22, 0, false).
		AddItem(tview.NewBox(), 1, 0, false).
		AddItem(refreshDetBtn, 22, 0, false).
		AddItem(tview.NewBox(), 0, 1, false)

	rightCol := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.mangaDetView, 0, 1, false).
		AddItem(detActions, 3, 0, false)

	return tview.NewFlex().
		AddItem(leftCol, 0, 1, true).
		AddItem(rightCol, 0, 1, false)
}

func (a *App) fetchMangaAsync(query string) {
	a.refreshHeaderAndStatus("[yellow]Searching catalog via gRPC...[-]")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		resp, err := a.httpClient.SearchManga(ctx, query, "")
		a.app.QueueUpdateDraw(func() {
			if err != nil {
				a.mangaListView.Clear()
				a.mangaDetView.SetText("[red]Catalog search error:\n" + tview.Escape(err.Error()) + "[-]")
				a.refreshHeaderAndStatus("[red]Catalog error: " + tview.Escape(err.Error()) + "[-]")
				return
			}

			a.mu.Lock()
			a.mangaItems = resp.Manga
			a.selectedManga = nil
			a.lastHTTPActivity = fmt.Sprintf("GET /api/manga -> %d items", resp.Total)
			a.mu.Unlock()

			a.mangaListView.Clear()
			if len(resp.Manga) == 0 {
				a.mangaDetView.SetText("[yellow]No manga matched your search query.[-]")
				a.refreshHeaderAndStatus("Search returned 0 results.")
				return
			}

			for _, m := range resp.Manga {
				secondary := fmt.Sprintf("  %s | %s | %d ch", m.Author, m.Status, m.TotalChapters)
				a.mangaListView.AddItem(m.Title, secondary, 0, nil)
			}
			a.mangaListView.SetCurrentItem(0)
			a.onSelectMangaIndex(0)
			a.refreshHeaderAndStatus(fmt.Sprintf("[green]Loaded %d manga from Catalog gRPC service.[-]", resp.Total))
		})
	}()
}

func (a *App) onSelectMangaIndex(index int) {
	a.mu.Lock()
	if index < 0 || index >= len(a.mangaItems) {
		a.selectedManga = nil
		a.mu.Unlock()
		return
	}
	m := a.mangaItems[index]
	a.selectedManga = &m
	a.mu.Unlock()

	a.renderMangaDetails(m)
}

func (a *App) renderMangaDetails(m protocol.MangaDTO) {
	text := fmt.Sprintf(
		"[yellow::b]%s[-::-]\n\n"+
			"[aqua]ID:[-]             %s\n"+
			"[aqua]Author:[-]         %s\n"+
			"[aqua]Genres:[-]         %s\n"+
			"[aqua]Status:[-]         %s\n"+
			"[aqua]Total Chapters:[-] %d\n\n"+
			"[aqua]Description:[-]\n%s",
		tview.Escape(m.Title),
		tview.Escape(m.ID),
		tview.Escape(m.Author),
		tview.Escape(strings.Join(m.Genres, ", ")),
		tview.Escape(m.Status),
		m.TotalChapters,
		tview.Escape(m.Description),
	)
	a.mangaDetView.SetText(text)
}

func (a *App) refreshSelectedMangaDetail() {
	a.mu.Lock()
	sel := a.selectedManga
	a.mu.Unlock()
	if sel == nil {
		a.refreshHeaderAndStatus("[yellow]Select a manga first.[-]")
		return
	}
	id := sel.ID

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		fresh, err := a.httpClient.GetManga(ctx, id)
		a.app.QueueUpdateDraw(func() {
			if err != nil {
				a.refreshHeaderAndStatus("[red]Get details failed: " + tview.Escape(err.Error()) + "[-]")
				return
			}
			a.mu.Lock()
			for i := range a.mangaItems {
				if a.mangaItems[i].ID == fresh.ID {
					a.mangaItems[i] = fresh
					break
				}
			}
			copyFresh := fresh
			a.selectedManga = &copyFresh
			a.mu.Unlock()

			a.renderMangaDetails(fresh)
			a.refreshHeaderAndStatus(fmt.Sprintf("[green]Refreshed %s (total chapters: %d).[-]", tview.Escape(fresh.Title), fresh.TotalChapters))
		})
	}()
}

func (a *App) addSelectedMangaToLibrary() {
	a.mu.Lock()
	sel := a.selectedManga
	a.mu.Unlock()
	if sel == nil {
		a.refreshHeaderAndStatus("[yellow]Select a manga to add first.[-]")
		return
	}
	mangaID := sel.ID
	mangaTitle := sel.Title

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		_, err := a.httpClient.AddToLibrary(ctx, mangaID, "plan-to-read")
		a.app.QueueUpdateDraw(func() {
			if err != nil {
				a.refreshHeaderAndStatus("[red]Add failed: " + tview.Escape(err.Error()) + "[-]")
				return
			}
			a.refreshHeaderAndStatus(fmt.Sprintf("[green]Added '%s' to your library! Press F2 to view My Library.[-]", tview.Escape(mangaTitle)))
		})
		if err == nil {
			a.fetchLibraryAsync()
		}
	}()
}

// ===== Screen 3: My Library & Progress Update (HTTP + Live TCP Sync) =====

func (a *App) buildLibraryPage() tview.Primitive {
	a.libTable = tview.NewTable().
		SetBorders(false).
		SetSelectable(true, false).
		SetFixed(1, 0)
	a.libTable.SetBorder(true).SetTitle(" My Library (Live TCP Sync — Enter to edit progress) ")

	a.libTable.SetSelectionChangedFunc(func(row, _ int) {
		a.populateLibraryFormFromRow(row)
	})
	a.libTable.SetSelectedFunc(func(row, _ int) {
		a.populateLibraryFormFromRow(row)
		a.app.SetFocus(a.libForm)
	})

	a.libMangaLabel = tview.NewTextView().SetDynamicColors(true)
	a.libMangaLabel.SetBorder(true).SetTitle(" Selected Manga ")
	a.libMangaLabel.SetText("Select a row in My Library.")

	a.libStatusDD = tview.NewDropDown().
		SetLabel("Status: ").
		SetOptions(libraryStatuses, nil).
		SetCurrentOption(0)

	a.libChapterIn = tview.NewInputField().
		SetLabel("Current Chapter: ").
		SetFieldWidth(12).
		SetAcceptanceFunc(tview.InputFieldInteger)

	a.libForm = tview.NewForm().
		AddFormItem(a.libStatusDD).
		AddFormItem(a.libChapterIn).
		AddButton("Save Progress", func() {
			a.saveLibraryProgress()
		}).
		AddButton("Reload Library", func() {
			a.fetchLibraryAsync()
		})
	a.libForm.SetBorder(true).SetTitle(" Update Progress (HTTP PUT -> TCP Push) ")

	rightCol := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.libMangaLabel, 5, 0, false).
		AddItem(a.libForm, 0, 1, false)

	return tview.NewFlex().
		AddItem(a.libTable, 0, 2, true).
		AddItem(rightCol, 0, 1, false)
}

func (a *App) fetchLibraryAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		entries, err := a.httpClient.ListLibrary(ctx)
		a.app.QueueUpdateDraw(func() {
			if err != nil {
				a.refreshHeaderAndStatus("[red]Load library error: " + tview.Escape(err.Error()) + "[-]")
				return
			}
			a.mu.Lock()
			a.libraryEntries = entries
			a.lastHTTPActivity = fmt.Sprintf("GET /api/library -> %d items", len(entries))
			a.mu.Unlock()

			a.renderLibraryTable()
		})
	}()
}

func (a *App) renderLibraryTable() {
	a.mu.Lock()
	entries := make([]protocol.LibraryEntryDTO, len(a.libraryEntries))
	copy(entries, a.libraryEntries)
	selectedID := a.selectedLibID
	a.mu.Unlock()

	a.libTable.Clear()
	headers := []string{"Manga", "Status", "Chapter", "Ver", "Updated"}
	for col, h := range headers {
		a.libTable.SetCell(0, col, tview.NewTableCell(h).
			SetTextColor(tcell.ColorYellow).
			SetAttributes(tcell.AttrBold).
			SetSelectable(false))
	}

	if len(entries) == 0 {
		a.libTable.SetCell(1, 0, tview.NewTableCell("(Library empty — add manga from F1 Browser)").SetSelectable(false))
		a.libMangaLabel.SetText("No manga in your library yet.")
		return
	}

	selectedRow := 1
	for i, e := range entries {
		row := i + 1
		name := e.Title
		if name == "" {
			name = e.MangaID
		}
		chapStr := fmt.Sprintf("%d", e.CurrentChapter)
		if e.TotalChapters > 0 {
			chapStr = fmt.Sprintf("%d / %d", e.CurrentChapter, e.TotalChapters)
		}

		a.libTable.SetCell(row, 0, tview.NewTableCell(name).SetExpansion(2))
		a.libTable.SetCell(row, 1, tview.NewTableCell(e.Status).SetTextColor(tcell.ColorAqua))
		a.libTable.SetCell(row, 2, tview.NewTableCell(chapStr).SetTextColor(tcell.ColorGreen))
		a.libTable.SetCell(row, 3, tview.NewTableCell(fmt.Sprintf("v%d", e.Version)))
		a.libTable.SetCell(row, 4, tview.NewTableCell(e.UpdatedAt).SetTextColor(tcell.ColorGray))

		if e.MangaID == selectedID {
			selectedRow = row
		}
	}

	a.libTable.Select(selectedRow, 0)
	a.populateLibraryFormFromRow(selectedRow)
}

func (a *App) populateLibraryFormFromRow(row int) {
	idx := row - 1
	a.mu.Lock()
	if idx < 0 || idx >= len(a.libraryEntries) {
		a.mu.Unlock()
		return
	}
	e := a.libraryEntries[idx]
	a.selectedLibID = e.MangaID
	a.mu.Unlock()

	title := e.Title
	if title == "" {
		title = e.MangaID
	}
	a.libMangaLabel.SetText(fmt.Sprintf(
		"[yellow::b]%s[-::-] (%s)\nCurrent: [green]%d[-] / %d  |  Version: v%d",
		tview.Escape(title), tview.Escape(e.MangaID), e.CurrentChapter, e.TotalChapters, e.Version,
	))

	optIdx := 0
	for i, st := range libraryStatuses {
		if st == e.Status {
			optIdx = i
			break
		}
	}
	a.libStatusDD.SetCurrentOption(optIdx)
	a.libChapterIn.SetText(strconv.Itoa(e.CurrentChapter))
}

func (a *App) saveLibraryProgress() {
	a.mu.Lock()
	mangaID := a.selectedLibID
	a.mu.Unlock()
	if mangaID == "" {
		a.refreshHeaderAndStatus("[yellow]Select a manga in My Library first.[-]")
		return
	}

	_, statusVal := a.libStatusDD.GetCurrentOption()
	chapStr := strings.TrimSpace(a.libChapterIn.GetText())
	chap, err := strconv.Atoi(chapStr)
	if err != nil {
		a.refreshHeaderAndStatus("[red]Current chapter must be a valid integer.[-]")
		return
	}

	a.refreshHeaderAndStatus("[yellow]Saving progress via HTTP & publishing TCP sync...[-]")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		updated, err := a.httpClient.UpdateProgress(ctx, mangaID, statusVal, chap)
		a.app.QueueUpdateDraw(func() {
			if err != nil {
				a.refreshHeaderAndStatus("[red]Update rejected: " + tview.Escape(err.Error()) + "[-]")
				return
			}
			a.mu.Lock()
			for i := range a.libraryEntries {
				if a.libraryEntries[i].MangaID == updated.MangaID {
					a.libraryEntries[i] = updated
					break
				}
			}
			a.lastHTTPActivity = fmt.Sprintf("PUT progress %s -> ch %d (v%d)", updated.MangaID, updated.CurrentChapter, updated.Version)
			a.mu.Unlock()

			a.renderLibraryTable()
			a.app.SetFocus(a.libTable)
			a.refreshHeaderAndStatus(fmt.Sprintf("[green]Saved %s: ch %d (%s, v%d). TCP push sent to other sessions.[-]",
				tview.Escape(updated.MangaID), updated.CurrentChapter, updated.Status, updated.Version))
		})
	}()
}

// ===== Screen 4: Live Discussion (WebSocket) =====

func (a *App) buildChatPage() tview.Primitive {
	a.roomInput = tview.NewInputField().
		SetLabel("Room: ").
		SetText("general").
		SetFieldWidth(18)
	a.roomInput.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter {
			a.joinChatRoom(a.roomInput.GetText())
		}
	})

	joinBtn := tview.NewButton("Join").SetSelectedFunc(func() {
		a.joinChatRoom(a.roomInput.GetText())
	})
	generalBtn := tview.NewButton("#general").SetSelectedFunc(func() {
		a.roomInput.SetText("general")
		a.joinChatRoom("general")
	})
	spoilersBtn := tview.NewButton("#spoilers").SetSelectedFunc(func() {
		a.roomInput.SetText("spoilers")
		a.joinChatRoom("spoilers")
	})

	roomBar := tview.NewFlex().
		AddItem(a.roomInput, 26, 0, false).
		AddItem(joinBtn, 8, 0, false).
		AddItem(tview.NewBox(), 1, 0, false).
		AddItem(generalBtn, 12, 0, false).
		AddItem(tview.NewBox(), 1, 0, false).
		AddItem(spoilersBtn, 13, 0, false).
		AddItem(tview.NewBox(), 0, 1, false)
	roomBar.SetBorder(true).SetTitle(" Select Discussion Room (WebSocket /ws) ")

	a.chatLog = tview.NewTextView().
		SetDynamicColors(true).
		SetScrollable(true).
		SetWordWrap(true).
		SetChangedFunc(func() {
			a.chatLog.ScrollToEnd()
		})
	a.chatLog.SetBorder(true).SetTitle(" Discussion — Room: general ")

	a.chatInput = tview.NewInputField().
		SetLabel("Message (Enter to send): ").
		SetFieldWidth(0)
	a.chatInput.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter {
			a.sendChatMessage()
		}
	})
	sendBtn := tview.NewButton("Send").SetSelectedFunc(func() {
		a.sendChatMessage()
	})

	inputBar := tview.NewFlex().
		AddItem(a.chatInput, 0, 1, true).
		AddItem(sendBtn, 10, 0, false)
	inputBar.SetBorder(true)

	return tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(roomBar, 3, 0, false).
		AddItem(a.chatLog, 0, 1, false).
		AddItem(inputBar, 3, 0, true)
}

func (a *App) joinChatRoom(room string) {
	room = strings.TrimSpace(room)
	if room == "" {
		a.refreshHeaderAndStatus("[yellow]Room name cannot be empty.[-]")
		return
	}

	a.mu.Lock()
	prevRoom := a.currentRoom
	a.mu.Unlock()

	go func() {
		if prevRoom != "" && prevRoom != room {
			_ = a.wsClient.LeaveRoom(prevRoom)
		}
		if err := a.wsClient.JoinRoom(room); err != nil {
			a.app.QueueUpdateDraw(func() {
				a.refreshHeaderAndStatus("[red]WS join error: " + tview.Escape(err.Error()) + "[-]")
			})
			return
		}

		a.mu.Lock()
		a.currentRoom = room
		a.mu.Unlock()

		a.app.QueueUpdateDraw(func() {
			a.chatLog.SetTitle(" Discussion — Room: " + tview.Escape(room) + " ")
			fmt.Fprintf(a.chatLog, "[gray]--- Switched to room #%s ---[-]\n", tview.Escape(room))
			a.app.SetFocus(a.chatInput)
			a.refreshHeaderAndStatus("[green]Joined WebSocket room #" + tview.Escape(room) + "[-]")
			a.refreshStatusScreen()
		})
	}()
}

func (a *App) sendChatMessage() {
	text := strings.TrimSpace(a.chatInput.GetText())
	if text == "" {
		return
	}
	a.chatInput.SetText("")

	a.mu.Lock()
	room := a.currentRoom
	a.mu.Unlock()
	if room == "" {
		a.refreshHeaderAndStatus("[yellow]Join a room before sending messages.[-]")
		return
	}

	go func() {
		if err := a.wsClient.SendChat(room, text); err != nil {
			a.app.QueueUpdateDraw(func() {
				a.refreshHeaderAndStatus("[red]WS send failed: " + tview.Escape(err.Error()) + "[-]")
			})
		}
	}()
}

// ===== Screen 5: Notifications (UDP New-Chapter Alerts) =====

func (a *App) buildNotificationsPage() tview.Primitive {
	a.notifStatusView = tview.NewTextView().SetDynamicColors(true)
	a.notifStatusView.SetText("UDP Alerts: [yellow]Unsubscribed[-] — click Subscribe to receive new-chapter datagrams.")

	subBtn := tview.NewButton("Subscribe UDP").SetSelectedFunc(func() {
		go func() {
			if err := a.udpClient.Subscribe(a.httpClient.Token()); err != nil {
				a.app.QueueUpdateDraw(func() {
					a.refreshHeaderAndStatus("[red]UDP subscribe failed: " + tview.Escape(err.Error()) + "[-]")
				})
			}
		}()
	})
	unsubBtn := tview.NewButton("Unsubscribe UDP").SetSelectedFunc(func() {
		go func() {
			if err := a.udpClient.Unsubscribe(a.httpClient.Token()); err != nil {
				a.app.QueueUpdateDraw(func() {
					a.refreshHeaderAndStatus("[red]UDP unsubscribe failed: " + tview.Escape(err.Error()) + "[-]")
				})
			}
		}()
	})
	clearBtn := tview.NewButton("Clear").SetSelectedFunc(func() {
		a.mu.Lock()
		a.alertHistory = nil
		a.unreadAlerts = 0
		a.mu.Unlock()
		a.notifLog.SetText("")
		a.refreshHeaderAndStatus("Cleared notification log.")
	})

	controls := tview.NewFlex().
		AddItem(subBtn, 18, 0, true).
		AddItem(tview.NewBox(), 1, 0, false).
		AddItem(unsubBtn, 20, 0, false).
		AddItem(tview.NewBox(), 1, 0, false).
		AddItem(clearBtn, 10, 0, false).
		AddItem(tview.NewBox(), 1, 0, false).
		AddItem(a.notifStatusView, 0, 1, false)
	controls.SetBorder(true).SetTitle(" UDP Chapter Alert Subscription (:9091) ")

	a.notifLog = tview.NewTextView().
		SetDynamicColors(true).
		SetScrollable(true).
		SetWordWrap(true).
		SetChangedFunc(func() {
			a.notifLog.ScrollToEnd()
		})
	a.notifLog.SetBorder(true).SetTitle(" Incoming UDP Datagrams (Best-Effort Alerts) ")

	return tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(controls, 3, 0, true).
		AddItem(a.notifLog, 0, 1, false)
}

// ===== Screen 6: Connection Status & Help =====

func (a *App) buildStatusPage() tview.Primitive {
	a.statusDetailsView = tview.NewTextView().
		SetDynamicColors(true).
		SetWordWrap(true)
	a.statusDetailsView.SetBorder(true).SetTitle(" Connection Status & Keyboard Help ")

	reconnectBtn := tview.NewButton("Reconnect TCP & WS").SetSelectedFunc(func() {
		token := a.httpClient.Token()
		if token == "" {
			return
		}
		a.refreshHeaderAndStatus("[yellow]Reconnecting TCP & WebSocket...[-]")
		go a.connectRealtime(token)
	})
	logoutBtn := tview.NewButton("Logout").SetSelectedFunc(func() {
		a.logout()
	})

	btnBar := tview.NewFlex().
		AddItem(reconnectBtn, 24, 0, true).
		AddItem(tview.NewBox(), 1, 0, false).
		AddItem(logoutBtn, 14, 0, false).
		AddItem(tview.NewBox(), 0, 1, false)

	return tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.statusDetailsView, 0, 1, false).
		AddItem(btnBar, 3, 0, true)
}

func (a *App) refreshStatusScreen() {
	a.mu.Lock()
	user := a.username
	uid := a.userID
	sid := a.sessionID
	tcpOK, tcpDet := a.tcpConnected, a.tcpDetail
	udpSub, udpLocal, udpDet := a.udpSubscribed, a.udpLocalAddr, a.udpDetail
	wsOK, wsDet, room := a.wsConnected, a.wsDetail, a.currentRoom
	lastHTTP := a.lastHTTPActivity
	a.mu.Unlock()

	badge := func(ok bool, onText, offText string) string {
		if ok {
			return "[green]" + onText + "[-]"
		}
		return "[yellow]" + offText + "[-]"
	}

	text := fmt.Sprintf(
		"[yellow::b]Session Identity[-::-]\n"+
			"  User:        %s (id=%d)\n"+
			"  Session ID:  %s\n\n"+
			"[yellow::b]Live Network Connections[-::-]\n"+
			"  HTTP REST:   [aqua]%s[-] (%s)\n"+
			"  TCP Sync:    %s — %s\n"+
			"  UDP Alerts:  %s — local %s (%s)\n"+
			"  WebSocket:   %s — %s (room: #%s)\n\n"+
			"[yellow::b]Keyboard Navigation & Shortcuts[-::-]\n"+
			"  [aqua]F1[-] or [aqua]Alt+1[-]  Manga Browser & Details (HTTP -> gRPC)\n"+
			"  [aqua]F2[-] or [aqua]Alt+2[-]  My Library & Chapter Progress (HTTP + TCP Sync)\n"+
			"  [aqua]F3[-] or [aqua]Alt+3[-]  Live Room Discussion (WebSocket)\n"+
			"  [aqua]F4[-] or [aqua]Alt+4[-]  New-Chapter Notifications (UDP Subscribe/Alerts)\n"+
			"  [aqua]F5[-] or [aqua]Alt+5[-]  Connection Status & Help\n"+
			"  [aqua]Tab / Arrows[-] Navigate widgets, [aqua]Enter[-] activate, [aqua]Ctrl+Q[-] quit cleanly",
		tview.Escape(user), uid, sid,
		a.cfg.BackendHTTPURL, tview.Escape(lastHTTP),
		badge(tcpOK, "CONNECTED", "DISCONNECTED"), tview.Escape(tcpDet),
		badge(udpSub, "SUBSCRIBED", "UNSUBSCRIBED"), tview.Escape(udpLocal), tview.Escape(udpDet),
		badge(wsOK, "CONNECTED", "DISCONNECTED"), tview.Escape(wsDet), tview.Escape(room),
	)
	a.statusDetailsView.SetText(text)
}

func (a *App) logout() {
	a.shutdownClients()
	a.httpClient.SetToken("")

	a.mu.Lock()
	a.loggedIn = false
	a.username = ""
	a.userID = 0
	a.libraryEntries = nil
	a.selectedLibID = ""
	a.currentRoom = ""
	a.unreadAlerts = 0
	a.tcpConnected = false
	a.tcpDetail = "logged out"
	a.udpSubscribed = false
	a.udpDetail = "unsubscribed"
	a.wsConnected = false
	a.wsDetail = "logged out"
	a.mu.Unlock()

	a.chatLog.SetText("")
	a.notifLog.SetText("")
	a.activePage = "auth"
	a.pages.SwitchToPage("auth")
	a.app.SetFocus(a.authUserInput)
	a.authMsgView.SetText("[yellow]Logged out. Sign in with another account or register.[-]")
	a.refreshHeaderAndStatus("Logged out.")
}

// ===== Thread-Safe Realtime Callbacks (Background Goroutines -> QueueUpdateDraw) =====

func (a *App) handleTCPProgress(msg protocol.TCPMessage) {
	needReload := false
	a.mu.Lock()
	found := false
	for i := range a.libraryEntries {
		if a.libraryEntries[i].MangaID == msg.MangaID {
			a.libraryEntries[i].CurrentChapter = msg.Chapter
			if msg.Status != "" {
				a.libraryEntries[i].Status = msg.Status
			}
			a.libraryEntries[i].Version = msg.Version
			a.libraryEntries[i].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			found = true
			break
		}
	}
	if !found {
		needReload = true
	}
	a.mu.Unlock()

	a.app.QueueUpdateDraw(func() {
		a.renderLibraryTable()
		a.refreshHeaderAndStatus(fmt.Sprintf(
			"[green::b][TCP SYNC][-::-] [green]%s updated to ch %d (%s, v%d) from another session![-]",
			tview.Escape(msg.MangaID), msg.Chapter, tview.Escape(msg.Status), msg.Version,
		))
	})

	if needReload {
		a.fetchLibraryAsync()
	}
}

func (a *App) handleTCPStatus(connected bool, detail string) {
	a.mu.Lock()
	a.tcpConnected = connected
	a.tcpDetail = detail
	a.mu.Unlock()

	a.app.QueueUpdateDraw(func() {
		a.refreshHeaderOnly()
		a.refreshStatusScreen()
	})
}

func (a *App) handleUDPStatus(subscribed bool, localAddr, detail string) {
	a.mu.Lock()
	a.udpSubscribed = subscribed
	a.udpLocalAddr = localAddr
	a.udpDetail = detail
	a.mu.Unlock()

	a.app.QueueUpdateDraw(func() {
		if subscribed {
			a.notifStatusView.SetText(fmt.Sprintf("UDP Alerts: [green::b]SUBSCRIBED[-::-] on %s", tview.Escape(localAddr)))
		} else {
			a.notifStatusView.SetText(fmt.Sprintf("UDP Alerts: [yellow]UNSUBSCRIBED[-] (%s)", tview.Escape(detail)))
		}
		a.refreshHeaderOnly()
		a.refreshStatusScreen()
	})
}

func (a *App) handleUDPMessage(msg protocol.UDPMessage) {
	ts := time.Now().Format("15:04:05")
	a.app.QueueUpdateDraw(func() {
		switch msg.Type {
		case protocol.UDPTypeNewChapter:
			title := msg.Title
			if title == "" {
				title = msg.MangaID
			}
			line := fmt.Sprintf("[%s] [yellow::b]NEW CHAPTER[-::-] [aqua]%s[-] (%s) -> Chapter [green::b]%d[-::-]",
				ts, tview.Escape(title), tview.Escape(msg.MangaID), msg.Chapter)

			a.mu.Lock()
			a.alertHistory = append(a.alertHistory, line)
			if a.activePage != "notifications" {
				a.unreadAlerts++
			}
			// Keep local catalog/library total chapters fresh when a release arrives
			for i := range a.mangaItems {
				if a.mangaItems[i].ID == msg.MangaID {
					a.mangaItems[i].TotalChapters = msg.Chapter
				}
			}
			for i := range a.libraryEntries {
				if a.libraryEntries[i].MangaID == msg.MangaID {
					a.libraryEntries[i].TotalChapters = msg.Chapter
				}
			}
			a.mu.Unlock()

			fmt.Fprintln(a.notifLog, line)
			a.renderLibraryTable()
			a.refreshHeaderAndStatus(fmt.Sprintf(
				"[yellow::b][UDP ALERT][-::-] [yellow]%s released Chapter %d! (Press F4 to view)[-]",
				tview.Escape(title), msg.Chapter,
			))
		case protocol.UDPTypeAck:
			fmt.Fprintf(a.notifLog, "[%s] [gray]UDP server ACK: %s[-]\n", ts, tview.Escape(msg.Message))
		}
	})
}

func (a *App) handleWSStatus(connected bool, detail string) {
	a.mu.Lock()
	a.wsConnected = connected
	a.wsDetail = detail
	a.mu.Unlock()

	a.app.QueueUpdateDraw(func() {
		a.refreshHeaderOnly()
		a.refreshStatusScreen()
	})
}

func (a *App) handleWSMessage(msg protocol.WSMessage) {
	ts := time.Now().Format("15:04:05")
	if !msg.Timestamp.IsZero() {
		ts = msg.Timestamp.Local().Format("15:04:05")
	}

	a.app.QueueUpdateDraw(func() {
		switch msg.Type {
		case protocol.WSTypeChat:
			fmt.Fprintf(a.chatLog, "[gray][%s][-] [aqua::b]%s[-::-]: %s\n",
				ts, tview.Escape(msg.Sender), tview.Escape(msg.Text))
		case protocol.WSTypeSystem:
			fmt.Fprintf(a.chatLog, "[gray][%s] * %s[-]\n", ts, tview.Escape(msg.Text))
		case protocol.WSTypeError:
			fmt.Fprintf(a.chatLog, "[red][%s] ERROR: %s[-]\n", ts, tview.Escape(msg.Text))
		}
	})
}

// ===== Navigation & Header Helpers (Main UI Goroutine Only) =====

func (a *App) switchPage(name string) {
	a.mu.Lock()
	a.activePage = name
	if name == "notifications" {
		a.unreadAlerts = 0
	}
	a.mu.Unlock()

	a.pages.SwitchToPage(name)
	switch name {
	case "browser":
		a.app.SetFocus(a.mangaListView)
	case "library":
		a.renderLibraryTable()
		a.app.SetFocus(a.libTable)
	case "chat":
		a.app.SetFocus(a.chatInput)
	case "notifications":
		a.app.SetFocus(a.notifLog)
	case "status":
		a.refreshStatusScreen()
	}
	a.refreshHeaderOnly()
}

func (a *App) refreshHeaderOnly() {
	a.mu.Lock()
	loggedIn := a.loggedIn
	user := a.username
	page := a.activePage
	alerts := a.unreadAlerts
	tcpOK := a.tcpConnected
	udpSub := a.udpSubscribed
	wsOK := a.wsConnected
	a.mu.Unlock()

	if !loggedIn {
		a.headerBar.SetText(" [white::b]MangaHub TUI[-::-] | Sign in or Register | [yellow]Ctrl+Q[-]: Quit")
		return
	}

	tab := func(id, label string) string {
		if page == id {
			return "[black:yellow:b] " + label + " [-:-:-]"
		}
		return "[white]" + label + "[-]"
	}

	alertLabel := "F4:Alerts"
	if alerts > 0 {
		alertLabel = fmt.Sprintf("F4:Alerts(%d)", alerts)
	}

	dot := func(ok bool, name string) string {
		if ok {
			return "[green]" + name + "[-]"
		}
		return "[gray]" + name + "[-]"
	}

	a.headerBar.SetText(fmt.Sprintf(
		" [white::b]MangaHub[-::-] (%s) | %s %s %s %s %s | %s %s %s | Ctrl+Q",
		tview.Escape(user),
		tab("browser", "F1:Browser"),
		tab("library", "F2:Library"),
		tab("chat", "F3:Chat"),
		tab("notifications", alertLabel),
		tab("status", "F5:Status"),
		dot(tcpOK, "TCP"),
		dot(udpSub, "UDP"),
		dot(wsOK, "WS"),
	))
}

func (a *App) refreshHeaderAndStatus(msg string) {
	a.refreshHeaderOnly()
	a.statusBar.SetText(" " + msg)
}

func newSessionID() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("s%d", time.Now().UnixNano()%100000)
	}
	return "tui-" + hex.EncodeToString(b)
}
