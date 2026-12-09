package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/byjuliocesa/comms-hub/internal/channel"
	"github.com/byjuliocesa/comms-hub/internal/contract"
	"github.com/byjuliocesa/comms-hub/internal/store"
)

type fakeReplier struct{ sent []string }

func (f *fakeReplier) Send(_ context.Context, to string, m channel.Message) (string, error) {
	f.sent = append(f.sent, to+"|"+m.Text)
	return "id", nil
}

func TestHandle(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_ = st.SetSetting(ctx, keyOwner, "5571988880000")
	_ = st.AddSystem(ctx, store.System{Name: "orla", Tag: "Orla", URL: "http://127.0.0.1:1", Token: "t"})
	r := &fakeReplier{}
	owner := "557188880000" // sem o 9, como o WhatsApp entrega contas antigas

	// Sem tag: o hub pede a tag na própria conversa e não enfileira.
	if err := handle(ctx, r, st, channel.Message{ID: "1", Channel: "whatsapp", From: owner, Chat: "c@s", Text: "oi"}); err != nil {
		t.Fatal(err)
	}
	if len(r.sent) != 1 || !strings.HasPrefix(r.sent[0], "c@s|Para qual sistema?") {
		t.Fatalf("respostas = %q", r.sent)
	}

	// Com tag: enfileira o evento sem a tag.
	at := time.Date(2026, 12, 9, 18, 0, 0, 0, time.UTC)
	m := channel.Message{ID: "2", Channel: "whatsapp", From: owner, Chat: "c@s", Text: "[Orla] reinicia", At: at}
	if err := handle(ctx, r, st, m); err != nil {
		t.Fatal(err)
	}
	due, _ := st.Due(ctx, time.Now(), 10)
	if len(due) != 1 || due[0].System != "orla" {
		t.Fatalf("fila = %+v", due)
	}
	var ev contract.Event
	if err := json.Unmarshal(due[0].Body, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Version != 1 || ev.Kind != contract.KindCommand || ev.Text != "reinicia" || ev.ID != "whatsapp:2" || !ev.ReceivedAt.Equal(at) {
		t.Fatalf("evento = %+v", ev)
	}

	// O canal reentregou a mesma mensagem: nada novo na fila.
	if err := handle(ctx, r, st, m); err != nil {
		t.Fatal(err)
	}
	if due, _ := st.Due(ctx, time.Now(), 10); len(due) != 1 {
		t.Fatalf("duplicou: %d na fila", len(due))
	}

	// Outra pessoa, sem destino de notícia: só guarda, não responde.
	if err := handle(ctx, r, st, channel.Message{ID: "3", Channel: "whatsapp", From: "5511900000000", Chat: "x@s", Text: "[Orla] oi"}); err != nil {
		t.Fatal(err)
	}
	if len(r.sent) != 1 {
		t.Fatalf("respondeu a outra pessoa: %q", r.sent)
	}
	if due, _ := st.Due(ctx, time.Now(), 10); len(due) != 1 {
		t.Fatalf("enfileirou mensagem de outra pessoa: %d", len(due))
	}
}
