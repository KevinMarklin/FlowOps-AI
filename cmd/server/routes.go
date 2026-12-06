package main

import (
	"net/http"
	"strconv"
)

// Only known page routes serve the application shell. Unknown paths keep 404.
var sectionPaths = []string{
	"/requests", "/tickets", "/incidents", "/analytics", "/analytics/assistant", "/digital-twin", "/optimization", "/administration", "/notifications", "/tasks", "/analytics/processes", "/reports",
	"/settings/workflows", "/settings/assets", "/settings/governance", "/settings/structure", "/settings/organization", "/settings/knowledge", "/settings/api-check", "/settings/1c",
	"/settings/connections", "/settings/communication", "/settings/import", "/settings/preview", "/settings/evaluation", "/settings/shadow", "/settings/widget", "/settings/api",
}

func serveShell(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, "web/index.html")
}

func registerSectionRoutes(mux *http.ServeMux) {
	for _, path := range sectionPaths {
		p := path
		handler := func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != p && r.URL.Path != p+"/" {
				http.NotFound(w, r)
				return
			}
			serveShell(w, r)
		}
		mux.HandleFunc("GET "+p, handler)
		mux.HandleFunc("GET "+p+"/{$}", handler)
	}
	ticketHandler := func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil || id <= 0 {
			http.NotFound(w, r)
			return
		}
		serveShell(w, r)
	}
	mux.HandleFunc("GET /tickets/{id}", ticketHandler)
	mux.HandleFunc("GET /tickets/{id}/{$}", ticketHandler)
}
