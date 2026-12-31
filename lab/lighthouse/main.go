// Serve built UI directories with roarr's own static handler and a loopback mock API.
package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"

	"github.com/noxaur/roarr/internal/app"
	"github.com/noxaur/roarr/internal/server"
)

func main() {
	dir, err := os.MkdirTemp("", "roarr-lighthouse-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)

	for _, dist := range os.Args[2:] {
		ui, err := server.New(&app.App{DataDir: dir}, os.DirFS(dist))
		if err != nil {
			log.Fatal(err)
		}
		mux := http.NewServeMux()
		api := &url.URL{Scheme: "http", Host: "127.0.0.1:" + os.Args[1]}
		mux.Handle("/api/", httputil.NewSingleHostReverseProxy(api))
		mux.Handle("/", ui.Handler())
		s := httptest.NewServer(mux)
		defer s.Close()
		fmt.Println(s.URL)
	}
	io.Copy(io.Discard, os.Stdin)
}
