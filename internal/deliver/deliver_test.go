package deliver

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/byjuliocesa/comms-hub/internal/store"
)

func setup(t *testing.T, h http.HandlerFunc) (*Worker, *store.Store) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	st, err := store.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	_ = st.AddAccount(context.Background(), store.Account{Name: "agente", Mode: store.ModeRoute})
	if err := st.AddSystem(context.Background(), store.System{Name: "orla", Account: "agente", Tag: "Orla", URL: srv.URL, Token: "segredo"}); err != nil {
		t.Fatal(err)
	}
	return New(st), st
}

func TestDelivers(t *testing.T) {
	var gotAuth, gotVersion, gotBody string
	w, st := setup(t, func(rw http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotVersion = r.Header.Get("X-Comms-Version")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
	})
	ctx := context.Background()
	_ = st.Enqueue(ctx, "orla", []byte(`{"text":"oi"}`))
	if err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer segredo" || gotVersion != "1" || gotBody != `{"text":"oi"}` {
		t.Fatalf("auth=%q version=%q body=%q", gotAuth, gotVersion, gotBody)
	}
	if c, _ := st.Counts(ctx); c.Pending != 0 || c.Failed != 0 {
		t.Fatalf("counts = %+v", c)
	}
}

func TestRetriesThenFails(t *testing.T) {
	var calls atomic.Int32
	w, st := setup(t, func(rw http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		rw.WriteHeader(http.StatusServiceUnavailable)
	})
	w.MaxAttempts = 3
	clock := time.Now()
	w.Now = func() time.Time { return clock }
	ctx := context.Background()
	_ = st.Enqueue(ctx, "orla", []byte(`{}`))

	_ = w.Tick(ctx) // 1ª falha: espera 5 s
	_ = w.Tick(ctx) // ainda na espera: não chama
	if calls.Load() != 1 {
		t.Fatalf("chamou %d vezes durante a espera", calls.Load())
	}
	clock = clock.Add(6 * time.Second)
	_ = w.Tick(ctx) // 2ª falha: espera 10 s
	clock = clock.Add(11 * time.Second)
	_ = w.Tick(ctx) // 3ª falha: desiste
	if calls.Load() != 3 {
		t.Fatalf("calls = %d, want 3", calls.Load())
	}
	if c, _ := st.Counts(ctx); c.Pending != 0 || c.Failed != 1 {
		t.Fatalf("counts = %+v", c)
	}
}

func TestBackoff(t *testing.T) {
	for attempt, want := range map[int]time.Duration{1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second, 20: 10 * time.Minute} {
		if got := Backoff(attempt); got != want {
			t.Errorf("Backoff(%d) = %v, want %v", attempt, got, want)
		}
	}
}
