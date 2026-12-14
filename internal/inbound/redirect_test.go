package inbound

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// T-281: a 3xx from the consumer must be the FINAL answer. Following it would
// re-POST the raw body plus the signature headers to whatever host the
// Location names, including a plain http:// one, defeating the TLS guarantee
// that ValidateCallbackURL only checks on the REGISTERED url.
func TestDeliveryDoesNotFollowARedirectFromTheConsumer(t *testing.T) {
	var reached atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
	}))
	defer elsewhere.Close()

	consumer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	consumer.TLS = &tls.Config{Certificates: []tls.Certificate{
		selfSignedCertificate(t, "consumidor", time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour)),
	}}
	consumer.StartTLS()
	defer consumer.Close()
	inst := instWithBundle(consumer.URL, certificatePEM(t, consumer.Certificate()))

	status, err := NewDeliverer(nil).
		Deliver(context.Background(), inst, []byte(`{}`), nil, "X-Hub-Signature-256", "c", "")
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if status != http.StatusTemporaryRedirect {
		t.Errorf("status = %d, want 307 (the redirect itself is the final answer)", status)
	}
	if n := reached.Load(); n != 0 {
		t.Fatalf("the redirect target received %d request(s), want 0 — the signed body was re-POSTed to another host", n)
	}
}
