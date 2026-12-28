package feed

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFavicon(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/page", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<link rel="shortcut icon" href="/favicon.ico">`)
	})
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/vnd.microsoft.icon")
		fmt.Fprint(w, "icon data")
	})
	mux.HandleFunc("/empty", func(w http.ResponseWriter, r *http.Request) {})
	server := httptest.NewServer(mux)
	defer server.Close()

	for _, tt := range []struct {
		name, site, want, wantCT string
		wantErr                  bool
	}{
		{"no url", "", "", "", true},
		{"broken url", "http://[bad", "", "", true},
		{"no icon", server.URL + "/empty", "", "", false},
		{"relative icon", server.URL + "/page", "icon data", "image/vnd.microsoft.icon", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ct, err := Favicon(tt.site)
			if (err != nil) != tt.wantErr || string(got) != tt.want || ct != tt.wantCT {
				t.Errorf("Favicon() = %q, %q, %v", got, ct, err)
			}
		})
	}
}
