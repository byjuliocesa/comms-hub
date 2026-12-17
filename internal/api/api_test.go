package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	_ = st.AddAccount(ctx, store.Account{Name: "agente", Mode: store.ModeRoute})
	_ = st.AddAccount(ctx, store.Account{Name: "trabalho", Mode: store.ModeRoute})
	if err := st.AddSystem(ctx, store.System{Name: "orla", Account: "agente", Tag: "Orla", URL: "http://x", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	_, _ = st.SaveMessage(ctx, channel.Message{Account: "agente", ID: "IN1", Channel: "whatsapp", From: "5511", Chat: "5511@s.whatsapp.net", Text: "pergunta"}, "news", "orla")
	// Mensagem de outra conta: o sistema da conta agente não pode citá-la.
	_, _ = st.SaveMessage(ctx, channel.Message{Account: "trabalho", ID: "OUTRA", Channel: "whatsapp", From: "5522", Chat: "5522@s.whatsapp.net", Text: "segredo"}, "news", "")
	ch := &fakeChannel{up: true}
	srv := httptest.NewServer((&Server{Store: st, Channels: map[string]Sender{"agente": ch}, OwnerChat: func(_ context.Context, acc string) (string, error) {
		return "dono-" + acc + "@s.whatsapp.net", nil
	}, Resolve: func(_ context.Context, _, number string) (string, error) {
		return number + "@s.whatsapp.net", nil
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
	if ch.to[0] != "dono-agente@s.whatsapp.net" || ch.sent[0].Text != "[Orla] build quebrou" {
		t.Fatalf("enviado para %q: %+v", ch.to[0], ch.sent[0])
	}
	if sys, ok, _ := st.SentBy(context.Background(), "agente", "WA1"); !ok || sys != "orla" {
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
		{"tok", `{"text":"x","reply_to":"whatsapp:OUTRA"}`, 404}, // mensagem de outra conta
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

func TestHealthKeepsV1AnswerWithoutToken(t *testing.T) {
	srv, ch, _ := setup(t)
	get := func(token string) map[string]any {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/health", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}
	if out := get(""); out["whatsapp"] != true || out["account"] != nil {
		t.Fatalf("sem token = %v", out)
	}
	if out := get("tok"); out["whatsapp"] != true || out["account"] != "agente" {
		t.Fatalf("com token = %v", out)
	}
	ch.up = false
	if out := get(""); out["whatsapp"] != false {
		t.Fatalf("desconectado sem token = %v", out)
	}
}

func TestSendToContactOnlyWhenAllowed(t *testing.T) {
	srv, ch, st := setup(t)
	ctx := context.Background()
	if code, _ := post(t, srv.URL, "tok", `{"text":"oi","to":"5511900000000"}`); code != 403 || len(ch.sent) != 0 {
		t.Fatalf("sem autorização: code=%d enviadas=%d", code, len(ch.sent))
	}
	if err := st.AddContact(ctx, "+55 11 90000-0000", "orla"); err != nil {
		t.Fatal(err)
	}
	// O número vale com ou sem DDI, e a mensagem vai sem a tag.
	if code, out := post(t, srv.URL, "tok", `{"text":"oi","to":"11900000000"}`); code != 200 || out["id"] != "WA1" {
		t.Fatalf("code=%d out=%v", code, out)
	}
	if ch.to[0] != "5511900000000@s.whatsapp.net" || ch.sent[0].Text != "oi" {
		t.Fatalf("to=%q msg=%+v", ch.to[0], ch.sent[0])
	}
	if cs, _ := st.Contacts(ctx, "orla"); len(cs) != 1 || cs[0].Chat != "5511900000000@s.whatsapp.net" {
		t.Fatalf("endereço não guardado: %+v", cs)
	}
	if code, _ := post(t, srv.URL, "tok", `{"text":"x","to":"5511900000000","reply_to":"whatsapp:IN1"}`); code != 400 {
		t.Fatalf("to com reply_to: code=%d", code)
	}
	for i := 1; i < MaxContactHour; i++ {
		if code, _ := post(t, srv.URL, "tok", `{"text":"oi","to":"5511900000000"}`); code != 200 {
			t.Fatalf("envio %d: code=%d", i+1, code)
		}
	}
	if code, _ := post(t, srv.URL, "tok", `{"text":"oi","to":"5511900000000"}`); code != 429 {
		t.Fatalf("acima do limite: code=%d", code)
	}
	if err := st.RemoveContact(ctx, "5511900000000"); err != nil {
		t.Fatal(err)
	}
	if code, _ := post(t, srv.URL, "tok", `{"text":"oi","to":"5511900000000"}`); code != 403 {
		t.Fatalf("depois de tirar: code=%d", code)
	}
}

func TestContactLimitsFreeUpWithTime(t *testing.T) {
	s, now := &Server{}, time.Now()
	for i := 0; i < MaxContactHour; i++ {
		s.allow("a", now)
	}
	if s.allow("a", now) || !s.allow("b", now) || !s.allow("a", now.Add(61*time.Minute)) {
		t.Fatal("limite por hora errado")
	}
}
