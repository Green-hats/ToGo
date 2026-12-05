// Command ToGo is the desktop app: a todo list that syncs with a ToGo cloud,
// remembers how the user likes to work, and takes dictation.
//
// The window is a web page, the frontend in index.html and src/, which calls
// the Go services below through the typed client `mygo generate` writes. The
// Go side owns the data (one SQLite file under the user data directory), the
// sync engine and the calls to the cloud, so the list works offline and the
// page never touches the network directly.
//
//	bun run dev     # develop, with live reload
//	bun run build   # the app and a disk image in build/
package main

import (
	"errors"
	"log"
	"log/slog"
	"os"
	"time"

	"github.com/egoist/mygo"

	"togo/app/internal/local"
	syncpkg "togo/app/internal/sync"
)

func main() {
	app := mygo.App
	// The name decides the user data directory, so set it before anything
	// reads a path.
	app.SetName("ToGo")

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	// TOGO_DATA_DIR moves the app's data, which development builds and tests
	// use to keep their list apart from the installed app's.
	if dir := os.Getenv("TOGO_DATA_DIR"); dir != "" {
		app.SetPath(mygo.PathUserData, dir)
	}
	// The database lives in the app's user data directory, beside the settings
	// the app keeps in it and the window state MyGo saves.
	dir, err := app.Path(mygo.PathUserData)
	if err != nil {
		log.Fatal(err)
	}
	store, err := newStore(dir + "/togo.db")
	if err != nil {
		log.Fatal(err)
	}
	defer store.db.Close()

	// Bind the services the page calls. `mygo generate` turns their exported
	// methods into src/mygo.ts.
	mygo.Bind(store)
	mygo.Bind(&Cloud{store: store})
	mygo.Bind(&Voice{store: store})

	app.WhenReady(func() {
		app.SetMenu(appMenu(store))
		window := openWindow()
		watchNetwork(store)
		startSyncLoop(store, window)
		updateBadge(store.db)
		installReminders(store, window)
	})
	// Keep the app in the Dock after its last window closes, and reopen a
	// window when the Dock icon is clicked.
	app.OnWindowAllClosed(func() {})
	app.OnActivate(func(hasVisibleWindows bool) {
		if !hasVisibleWindows {
			openWindow()
		}
	})
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}

// openWindow shows the app's window.
func openWindow() *mygo.Window {
	return mygo.NewWindow(mygo.WindowOptions{
		Title:           "ToGo",
		Width:           980,
		Height:          720,
		MinWidth:        560,
		MinHeight:       420,
		TitleBarStyle:   mygo.TitleBarHidden,
		TitleBarHeight:  52,                             // the page's top bar
		BackgroundColor: "light-dark(#f6f7f9, #101114)", // the page's --bg
		StateKey:        "main",                         // remembers size and place
		URL:             "/",
	})
}

// appMenu builds the menu bar: the standard roles, plus what the app does.
func appMenu(store *Store) *mygo.Menu {
	return mygo.NewMenu([]*mygo.MenuItem{
		{Role: mygo.RoleAppMenu},
		{Label: "文件", Submenu: []*mygo.MenuItem{
			{Label: "新建任务", Accelerator: "CmdOrCtrl+N", Click: func(*mygo.MenuItem, *mygo.Window) {
				// The page listens for this through a window event; the
				// frontend focuses the composer.
				FocusComposer.Broadcast("")
			}},
			{Label: "立即同步", Accelerator: "CmdOrCtrl+R", Click: func(*mygo.MenuItem, *mygo.Window) {
				go syncNow(store)
			}},
			mygo.Separator(),
			{Role: mygo.RoleClose},
		}},
		{Role: mygo.RoleEditMenu},
		{Label: "视图", Submenu: []*mygo.MenuItem{
			{Label: "清单", Accelerator: "CmdOrCtrl+1", Click: func(*mygo.MenuItem, *mygo.Window) { ShowView.Broadcast("list") }},
			{Label: "看板", Accelerator: "CmdOrCtrl+2", Click: func(*mygo.MenuItem, *mygo.Window) { ShowView.Broadcast("board") }},
			{Label: "记忆", Accelerator: "CmdOrCtrl+3", Click: func(*mygo.MenuItem, *mygo.Window) { ShowView.Broadcast("memory") }},
			mygo.Separator(),
			{Role: mygo.RoleToggleDevTools},
		}},
		{Role: mygo.RoleWindowMenu},
	})
}

// FocusComposer asks the page to put the cursor in the new-task field.
var FocusComposer = mygo.NewEvent[string]("focus-composer")

// ShowView asks the page to switch to a view.
var ShowView = mygo.NewEvent[string]("show-view")

// syncNow runs one sync and tells the page how it went.
func syncNow(store *Store) {
	ctx, cancel := contextWithTimeout(60 * time.Second)
	defer cancel()
	if _, err := store.eng.Sync(ctx); err != nil && !errors.Is(err, syncpkg.ErrSignedOut) {
		slog.Info("sync", "err", err)
	}
}

// startSyncLoop syncs in the background: on a timer the user sets, and when the
// machine comes back from sleep.
func startSyncLoop(store *Store, window *mygo.Window) {
	seconds := store.GetSettings().SyncSeconds
	if seconds <= 0 {
		return
	}
	go func() {
		ticker := time.NewTicker(time.Duration(seconds) * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			if !store.SignedIn() {
				continue
			}
			ctx, cancel := contextWithTimeout(45 * time.Second)
			_, err := store.eng.Sync(ctx)
			cancel()
			if err != nil {
				slog.Debug("background sync", "err", err)
				SyncState.Emit(window, SyncStatus{State: "error", Message: err.Error()})
				continue
			}
			SyncState.Emit(window, SyncStatus{State: "idle"})
		}
	}()
}

// updateBadge shows how many tasks are still open on the Dock's icon.
func updateBadge(db *local.DB) {
	tasks, err := db.Tasks(mustContext())
	if err != nil {
		return
	}
	open := 0
	for _, task := range tasks {
		if !task.Done() {
			open++
		}
	}
	if open > 0 {
		mygo.App.Dock.SetBadge(itoa(open))
	} else {
		mygo.App.Dock.SetBadge("")
	}
}
