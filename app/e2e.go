//go:build e2e

package main

// This file adds MyGo's automation plugin to an e2e build, which lets a test
// drive the running app from another process: read and evaluate the page, type
// into it, choose menus, and capture it as a PNG. It is behind a build tag so
// that the release build leaves it out.
//
//	go build -tags e2e -o togo-e2e .
//	MYGO_AUTOMATION=/tmp/togo.sock ./togo-e2e
//
// The socket speaks newline-delimited JSON; `mygo-automation` is its command
// line client. A build made this way embeds the frontend the way `mygo build`
// does, so the window shows the real app rather than a blank page.

import (
	"embed"
	"io/fs"

	"github.com/egoist/mygo"

	_ "github.com/egoist/mygo/plugins/automation"
)

//go:embed all:dist
var e2eFrontend embed.FS

func init() {
	web, err := fs.Sub(e2eFrontend, "dist")
	if err != nil {
		panic(err)
	}
	mygo.SetFrontend(web)
}
