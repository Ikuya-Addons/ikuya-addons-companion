package main

import _ "embed"

// iconICO is the tray icon.
// The same pictures are the program's own icon, through the resource file
// that genicon.go makes from it.
//
//go:embed icon.ico
var iconICO []byte
