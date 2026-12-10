package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/byjuliocesa/comms-hub/internal/channel"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hub.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, path
}

func TestFileOnlyOwnerReads(t *testing.T) {
	_, path := open(t)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("perm = %o, want 600", info.Mode().Perm())
	}
}

func TestSystems(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	if err := st.AddSystem(ctx, System{Name: "orla", Tag: "[Orla]", URL: "http://127.0.0.1:1/x", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []System{
		{Name: "outro", Tag: "orla", URL: "http://x"},   // tag repetida, outra caixa
		{Name: "orla", Tag: "Novo", URL: "http://x"},    // nome repetido
		{Name: "x", Tag: "com espaço", URL: "http://x"}, // tag inválida
		{Name: "y", Tag: "Y", URL: "ftp://x"},           // endereço inválido
		{Name: "com espaço", Tag: "Z", URL: "http://x"}, // nome inválido
	} {
		if err := st.AddSystem(ctx, bad); err == nil {
			t.Errorf("aceitou %+v", bad)
		}
	}
	got, err := st.Systems(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Tag != "Orla" {
		t.Fatalf("systems = %+v (a tag deve ser salva sem colchetes)", got)
	}
	if err := st.Enqueue(ctx, "orla", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveSystem(ctx, "orla"); err != nil {
		t.Fatal(err)
	}
	if c, _ := st.Counts(ctx); c.Pending != 0 {
		t.Fatalf("pendentes do sistema removido ficaram: %+v", c)
	}
	if err := st.RemoveSystem(ctx, "orla"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestSettingsAndSent(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	if v, _ := st.Setting(ctx, "owner"); v != "" {
		t.Fatalf("vazio esperado, veio %q", v)
	}
	_ = st.SetSetting(ctx, "owner", "1")
	_ = st.SetSetting(ctx, "owner", "2")
	if v, _ := st.Setting(ctx, "owner"); v != "2" {
		t.Fatalf("owner = %q", v)
	}
	_ = st.SetSetting(ctx, "owner", "")
	if v, _ := st.Setting(ctx, "owner"); v != "" {
		t.Fatalf("owner apagado = %q", v)
	}
	_ = st.RememberSent(ctx, "m1", "orbit")
	if sys, ok, err := st.SentBy(ctx, "m1"); !ok || sys != "orbit" || err != nil {
		t.Fatalf("SentBy = %q %v %v", sys, ok, err)
	}
	if _, ok, err := st.SentBy(ctx, "nada"); ok || err != nil {
		t.Fatalf("SentBy desconhecido = %v %v", ok, err)
	}
}

func TestSaveMessageIgnoresRedelivery(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	m := channel.Message{ID: "a", Channel: "whatsapp", From: "1", Text: "oi"}
	if first, err := st.SaveMessage(ctx, m, "command", ""); !first || err != nil {
		t.Fatalf("primeira = %v %v", first, err)
	}
	if again, err := st.SaveMessage(ctx, m, "command", ""); again || err != nil {
		t.Fatalf("repetida = %v %v", again, err)
	}
}

func TestQueue(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	now := time.Now()
	_ = st.Enqueue(ctx, "a", []byte("1"))
	_ = st.Enqueue(ctx, "a", []byte("2"))
	due, err := st.Due(ctx, now, 10)
	if err != nil || len(due) != 2 || string(due[0].Body) != "1" {
		t.Fatalf("due = %+v %v", due, err)
	}
	_ = st.MarkDelivered(ctx, due[0].ID)
	_ = st.MarkRetry(ctx, due[1].ID, now.Add(time.Minute), "status 500")
	if due, _ := st.Due(ctx, now, 10); len(due) != 0 {
		t.Fatalf("a nova tentativa saiu antes da hora: %+v", due)
	}
	due, _ = st.Due(ctx, now.Add(2*time.Minute), 10)
	if len(due) != 1 || due[0].Attempts != 1 {
		t.Fatalf("depois da espera = %+v", due)
	}
	_ = st.MarkFailed(ctx, due[0].ID, "x")
	if c, _ := st.Counts(ctx); c.Pending != 0 || c.Failed != 1 {
		t.Fatalf("counts = %+v", c)
	}
}

func TestRules(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	if err := st.AddRule(ctx, Rule{Sender: "+55 71 9186-2382", System: "orla", Label: "Work"}); err == nil {
		t.Fatal("aceitou regra para sistema não cadastrado")
	}
	_ = st.AddSystem(ctx, System{Name: "orla", Tag: "Orla", URL: "http://x", Token: "t"})
	if err := st.AddRule(ctx, Rule{Sender: "+55 71 9186-2382", System: "orla", Label: "[Work]"}); err != nil {
		t.Fatal(err)
	}
	rules, _ := st.Rules(ctx)
	if len(rules) != 1 || rules[0].Sender != "557191862382" || rules[0].Label != "Work" {
		t.Fatalf("rules = %+v", rules)
	}
	if err := st.RemoveRule(ctx, "557191862382"); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveRule(ctx, "557191862382"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}
