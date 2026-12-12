package platformadmin

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed ui/index.html ui/theme.js ui/platform-admin.css ui/platform-admin.js
var embeddedUI embed.FS

var embeddedAssetTypes = map[string]string{
	"platform-admin.css": "text/css; charset=utf-8",
	"platform-admin.js":  "application/javascript; charset=utf-8",
	"theme.js":           "application/javascript; charset=utf-8",
}

var brandAssetTypes = map[string]string{
	"flowops-mark.png":    "image/png",
	"fonts/golos-400.ttf": "font/ttf",
	"fonts/golos-500.ttf": "font/ttf",
	"fonts/golos-600.ttf": "font/ttf",
	"fonts/golos-700.ttf": "font/ttf",
}

// WithBrandAssets supplies an optional fs.FS containing flowops-mark.png and
// fonts/golos-*.ttf so /platform-admin/assets/... remains self-contained even
// when FLOWOPS_SUPERADMIN_BIND_ADDR runs on a separate VPN listener.
func (h *Handler) WithBrandAssets(fsys fs.FS) *Handler {
	h.brandAssets = fsys
	return h
}

func (h *Handler) serveUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(w, r)
		return
	}
	path := r.URL.Path
	if path == "/platform-admin" || path == "/platform-admin/" {
		data, err := embeddedUI.ReadFile("ui/index.html")
		if err != nil {
			http.Error(w, "superadmin ui unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
		return
	}

	assetName, ok := strings.CutPrefix(path, "/platform-admin/assets/")
	if !ok || assetName == "" || strings.Contains(assetName, "..") {
		http.NotFound(w, r)
		return
	}
	if contentType, allowed := embeddedAssetTypes[assetName]; allowed {
		data, err := embeddedUI.ReadFile("ui/" + assetName)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
		return
	}
	if contentType, allowed := brandAssetTypes[assetName]; allowed && h.brandAssets != nil {
		data, err := fs.ReadFile(h.brandAssets, assetName)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
		return
	}
	http.NotFound(w, r)
}
