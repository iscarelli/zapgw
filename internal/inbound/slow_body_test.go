package inbound

import (
	"bufio"
	"database/sql"
	"net"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/iscarelli/zapgw/internal/config"
)

// T-280: the inbound route is public (through the tunnel) and needs neither
// token nor signature to be reached, so a client that sends the headers and
// then drips (or never sends) the body must not hold the connection forever.
func TestInboundDropsAClientThatNeverSendsTheBody(t *testing.T) {
	vault, err := config.NewVault(testCipherKey)
	if err != nil {
		t.Fatalf("NewVault: %v", err)
	}
	path := filepath.Join(t.TempDir(), "t.db")
	store, err := config.OpenStore(path, vault)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.CreateInstance(config.Instance{
		Slug: "lojinha", WabaID: "WABA1", PhoneNumberID: "PNID1",
		AppSecret: "app-secret-de-teste", VerifyToken: "vt", SendToken: "te",
		CallbackURL: "http://127.0.0.1:1", DeliverySecret: "se", TimeoutMs: 100,
	}); err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	if _, err := db.Exec(`UPDATE instancia SET ativo = 1 WHERE slug = ?`, "lojinha"); err != nil {
		t.Fatalf("activate: %v", err)
	}
	db.Close()

	h, mux := newHandler(store, NewDeliverer(nil), 1<<20, config.NewCounter(store), config.NewTransit(store), nil, time.Now)
	h.bodyReadTimeout = 200 * time.Millisecond
	srv := httptest.NewServer(mux)
	defer srv.Close()

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_, err = conn.Write([]byte("POST /v1/inbound/lojinha HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\n"))
	if err != nil {
		t.Fatalf("write headers: %v", err)
	}

	// The body never comes. The server must answer (or close) well before
	// this 5s guard; without the deadline the read blocks until it fires.
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	start := time.Now()
	line, readErr := bufio.NewReader(conn).ReadString('\n')
	elapsed := time.Since(start)
	if ne, ok := readErr.(net.Error); ok && ne.Timeout() {
		t.Fatalf("the server held the connection for %s waiting for a body that never came", elapsed)
	}
	if elapsed > 3*time.Second {
		t.Errorf("took %s to let go of the stalled client (line %q, err %v)", elapsed, line, readErr)
	}
}

func TestInboundHandlerDefaultsTheBodyReadDeadlineTo30Seconds(t *testing.T) {
	h, _ := newHandler(nil, nil, 1, nil, nil, nil, time.Now)
	if h.bodyReadTimeout != 30*time.Second {
		t.Errorf("bodyReadTimeout = %s, want 30s", h.bodyReadTimeout)
	}
}
