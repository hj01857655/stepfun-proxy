package main

import (
	"io/fs"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServeWebAsset(t *testing.T) {
	asset := ""
	_ = fs.WalkDir(webAssets, "web/dist/assets", func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasSuffix(path, ".js") {
			asset = strings.TrimPrefix(path, "web/dist/")
		}
		return nil
	})
	if asset == "" {
		t.Fatal("no built web asset found")
	}
	app := &app{}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest("GET", "/"+asset, nil)
	app.serveWeb(recorder, request)
	if !strings.Contains(recorder.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("unexpected content type %q", recorder.Header().Get("Content-Type"))
	}
}
