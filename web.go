package main

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func (a *app) serveWeb(w http.ResponseWriter, r *http.Request) int {
	sub, err := fs.Sub(webAssets, "web/dist")
	if err != nil {
		apiError(w, http.StatusInternalServerError, "Web assets unavailable", "internal_error")
		return http.StatusInternalServerError
	}
	name := strings.TrimPrefix(r.URL.Path, "/ui")
	name = strings.TrimPrefix(name, "/")
	if name == "" {
		name = "index.html"
	}
	if _, err := fs.Stat(sub, name); err != nil {
		name = "index.html"
	}
	data, err := fs.ReadFile(sub, name)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "Web asset unavailable", "internal_error")
		return http.StatusInternalServerError
	}
	switch {
	case strings.HasSuffix(name, ".js"):
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	case strings.HasSuffix(name, ".css"):
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case strings.HasSuffix(name, ".svg"):
		w.Header().Set("Content-Type", "image/svg+xml")
	default:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
	return http.StatusOK
}

func (a *app) serveProtocolReport(w http.ResponseWriter) int {
	data, err := os.ReadFile(filepath.Join(dataDir, "protocol-report.json"))
	if err != nil {
		status := http.StatusInternalServerError
		message := "Protocol report unavailable"
		if os.IsNotExist(err) {
			status = http.StatusNotFound
			message = "Protocol report not found. Run npm run test:protocol first."
		}
		apiError(w, status, message, "report_error")
		return status
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
	return http.StatusOK
}
