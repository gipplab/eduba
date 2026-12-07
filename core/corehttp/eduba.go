package corehttp

import (
	"embed"
	"io/fs"
	"net"
	"net/http"

	core "github.com/ipfs/kubo/core"
)

//go:embed eduba
var edubaFiles embed.FS

// EdubaOption serves the Eduba UI on the RPC API port.
func EdubaOption(_ *core.IpfsNode, _ net.Listener, mux *http.ServeMux) (*http.ServeMux, error) {
	ui, err := fs.Sub(edubaFiles, "eduba")
	if err != nil {
		return nil, err
	}
	files := http.StripPrefix("/eduba/", http.FileServerFS(ui))
	mux.HandleFunc("/eduba/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		files.ServeHTTP(w, r)
	})
	return mux, nil
}
