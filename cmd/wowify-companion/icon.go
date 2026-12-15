package main

import _ "embed"

// iconICO is the tray icon: a copy of logos/wowify.ico at the repository root.
// The same pictures are the program's own icon, through the resource file
// that genicon.go makes from it.
//
//go:embed icon.ico
var iconICO []byte
