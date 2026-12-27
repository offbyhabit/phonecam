package web

import "embed"

// Assets contains the embedded static files and local liquidglass.dev modules.
//
//go:embed index.html styles.css app.js lib/*.js
var Assets embed.FS
