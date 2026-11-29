package dashboard

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestView3DCharNeedsClient(t *testing.T) {
	p := NewPoller(Options{TestsDir: t.TempDir(), ConfigDir: t.TempDir()})
	srv := httptest.NewServer(Handler(p, p.opt.TestsDir, nil))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/view3d/char?spec=e30")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503 without --install/--db2", resp.StatusCode)
	}
}

func TestView3DCharRejectsBadSpec(t *testing.T) {
	p := NewPoller(Options{
		TestsDir: t.TempDir(), ConfigDir: t.TempDir(),
		Scene3DDir: t.TempDir(), Install: t.TempDir(), DB2Dir: t.TempDir(),
	})
	srv := httptest.NewServer(Handler(p, p.opt.TestsDir, nil))
	defer srv.Close()
	cases := []struct {
		name string
		url  string
		want int
	}{
		{"empty", "/api/view3d/char", http.StatusBadRequest},
		{"not base64", "/api/view3d/char?spec=%2A%2A%2A", http.StatusBadRequest},
		{"not json", "/api/view3d/char?spec=" + base64.RawURLEncoding.EncodeToString([]byte("nope")), http.StatusBadRequest},
	}
	for _, c := range cases {
		resp, err := http.Get(srv.URL + c.url)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s: status = %d, want %d", c.name, resp.StatusCode, c.want)
		}
	}
}
