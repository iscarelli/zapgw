package main

import (
	"net/http"
	"testing"
	"time"
)

// T-280: http.ListenAndServe has no timeouts at all. The header timeout and
// the idle timeout close the slow-client hole; ReadTimeout/WriteTimeout must
// stay ZERO because /v1/uploads and /v1/media legitimately run for minutes.
func TestNewServerSetsHeaderAndIdleTimeoutsButNoGlobalBodyCaps(t *testing.T) {
	s := newServer(":0", http.NewServeMux())
	if s.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %s, want 10s", s.ReadHeaderTimeout)
	}
	if s.IdleTimeout != 120*time.Second {
		t.Errorf("IdleTimeout = %s, want 120s", s.IdleTimeout)
	}
	if s.ReadTimeout != 0 || s.WriteTimeout != 0 {
		t.Errorf("ReadTimeout=%s WriteTimeout=%s, want both zero (long media uploads)", s.ReadTimeout, s.WriteTimeout)
	}
	if s.Addr != ":0" || s.Handler == nil {
		t.Errorf("Addr=%q Handler=%v, want the arguments carried through", s.Addr, s.Handler)
	}
}
