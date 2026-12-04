//go:build linux

package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"testing"
)

// Who owns a socket is a Linux answer (/proc/net/tcp): these two tests ask the kernel itself, so they build where it can answer.
// The rest of the trust tests (trust_test.go) use a made-up owner and run everywhere.

// The real lookup, on a real connection: the kernel names this process's user as the owner of its own client socket, and the editor takes the
// save; the same request from a stranger's address does not.
func TestTrustLocalOnARealConnection(t *testing.T) {
	if _, err := os.Stat("/proc/net/tcp"); err != nil {
		t.Skip("no /proc/net/tcp")
	}
	r := newEditRig(t, nil)
	must(t, r.ed.EnableTrustLocal("owner", nil))
	srv := httptest.NewServer(HandlerWithEditor(r.p, "", nil, nil, r.ed))
	defer srv.Close()
	b, _ := json.Marshal(r.edit(move(0, 0, 21, 1)))
	post := func(nonce string) int {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/edit/edit1", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		if nonce != "" {
			req.Header.Set(nonceHeader, nonce)
		}
		resp, err := http.DefaultClient.Do(req)
		must(t, err)
		resp.Body.Close()
		return resp.StatusCode
	}
	// the nonce comes from the status answer, which is only given to a trusted caller
	resp, err := http.Get(srv.URL + "/api/edit/status")
	must(t, err)
	var st struct {
		Nonce string `json:"trust_nonce"`
	}
	must(t, json.NewDecoder(resp.Body).Decode(&st))
	resp.Body.Close()
	if st.Nonce == "" {
		t.Fatal("no nonce for a local caller")
	}
	if c := post(""); c != http.StatusUnauthorized {
		t.Errorf("no nonce: %d", c)
	}
	if c := post(st.Nonce); c != http.StatusOK {
		t.Fatalf("a save from this process over loopback: %d", c)
	}
	// and a socket that is not in the kernel's table (a made-up port) has no owner
	if _, ok := socketOwner(netip.MustParseAddrPort("127.0.0.1:1")); ok {
		t.Error("an owner was found for a socket that is not there")
	}
}

func TestParseProcAddr(t *testing.T) {
	for in, want := range map[string]string{
		"0100007F:1F96":                         "127.0.0.1:8086",
		"00000000000000000000000001000000:0050": "[::1]:80",
		"0000000000000000FFFF00000100007F:0050": "127.0.0.1:80",
	} {
		got, ok := parseProcAddr(in)
		if !ok || got.String() != want {
			t.Errorf("%s: %v %v, want %s", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "zz:1", "0100007F", "0100007F:zz", "0100:1"} {
		if _, ok := parseProcAddr(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}
