package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/byjuliocesa/comms-hub/internal/channel"
	"github.com/byjuliocesa/comms-hub/internal/store"
)

type fakeChannel struct {
	up   bool
	to   []string
	sent []channel.Message
}

func (f *fakeChannel) Connected() bool { return f.up }
func (f *fakeChannel) Send(_ context.Context, to string, m channel.Message) (string, error) {
	f.to = append(f.to, to)
	f.sent = append(f.sent, m)
	return "WA1", nil
}

func setup(t *testing.T) (*httptest.Server, *fakeChannel, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	_ = st.AddSystem(ctx, store.System{Name: "orla", Tag: "Orla", URL: "http://x", Token: "tok"})
	_, _ = st.SaveMessage(ctx, channel.Message{ID: "IN1", Channel: "whatsapp", From: "5511", Chat: "5511@s.whatsapp.net", Text: "pergunta"}, "news", "orla")
	ch := &fakeChannel{up: true}
	srv := httptest.NewServer((&Server{Store: st, Channel: ch, OwnerChat: func(context.Context) (string, error) {
		return "dono@s.whatsapp.net", nil
	}}).Handler())
	t.Cleanup(srv.Close)
	return srv, ch, st
}

func post(t *testing.T, url, token, body string) (int, map[string]string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url+"/v1/send", strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestSendToOwnerAddsTagAndRemembers(t *testing.T) {
	srv, ch, st := setup(t)
	code, out := post(t, srv.URL, "tok", `{"text":"build quebrou"}`)
	if code != 200 || out["id"] != "WA1" {
		t.Fatalf("code=%d out=%v", code, out)
	}
	if ch.to[0] != "dono@s.whatsapp.net" || ch.sent[0].Text != "[Orla] build quebrou" {
		t.Fatalf("enviado para %q: %+v", ch.to[0], ch.sent[0])
	}
	if sys, ok, _ := st.SentBy(context.Background(), "WA1"); !ok || sys != "orla" {
		t.Fatalf("SentBy = %q %v", sys, ok)
	}
}

func TestReplyQuotesReceivedMessage(t *testing.T) {
	srv, ch, _ := setup(t)
	code, _ := post(t, srv.URL, "tok", `{"text":"respondido","reply_to":"whatsapp:IN1"}`)
	if code != 200 {
		t.Fatalf("code=%d", code)
	}
	m := ch.sent[0]
	if ch.to[0] != "5511@s.whatsapp.net" || m.ReplyTo != "IN1" || m.QuoteText != "pergunta" {
		t.Fatalf("to=%q msg=%+v", ch.to[0], m)
	}
}

func TestSendErrors(t *testing.T) {
	srv, ch, _ := setup(t)
	for _, tt := range []struct {
		token, body string
		want        int
	}{
		{"", `{"text":"x"}`, 401},
		{"errado", `{"text":"x"}`, 401},
		{"tok", `nada`, 400},
		{"tok", `{"text":"   "}`, 400},
		{"tok", `{"text":"x","reply_to":"whatsapp:NAO"}`, 404},
	} {
		if code, _ := post(t, srv.URL, tt.token, tt.body); code != tt.want {
			t.Errorf("token=%q body=%s: code=%d, want %d", tt.token, tt.body, code, tt.want)
		}
	}
	ch.up = false
	if code, _ := post(t, srv.URL, "tok", `{"text":"x"}`); code != 503 {
		t.Errorf("desconectado: code=%d, want 503", code)
	}
	if len(ch.sent) != 0 {
		t.Fatalf("enviou em caso de erro: %+v", ch.sent)
	}
}

func TestClip(t *testing.T) {
	long := strings.Repeat("é", MaxText+10)
	if got := []rune(clip(long)); len(got) != MaxText+1 {
		t.Fatalf("len = %d", len(got))
	}
}
