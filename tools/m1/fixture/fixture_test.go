package fixture

import (
	"io"
	"net/http"
	"testing"
	"time"
)

func TestDirect(t *testing.T) {
	lab := New(t)
	tr := &http.Transport{TLSClientConfig: lab.TLSConfig()}
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{Transport: tr, Timeout: 3 * time.Second}
	for _, target := range []string{lab.HTTPURL, lab.HTTPSURL} {
		checkGET(t, client, target+"/health", http.StatusNoContent, "")
		checkGET(t, client, target, http.StatusOK, "DIRECT")
	}
	if got := lab.Counts(); got != (Counts{Direct: 2}) {
		t.Fatalf("target counts = %+v, want only 2 direct", got)
	}
}

func checkGET(t *testing.T, client *http.Client, url string, status int, body string) {
	t.Helper()
	res, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != status || string(b) != body {
		t.Fatalf("GET %s: got (%d, %q, %v), want (%d, %q, nil)", url, res.StatusCode, b, err, status, body)
	}
}
