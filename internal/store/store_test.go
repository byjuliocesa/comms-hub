package store

import (
	"context"
	"database/sql"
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

// withAccounts abre um banco com a conta de roteamento "agente" e a de arquivo "pessoal".
func withAccounts(t *testing.T) *Store {
	t.Helper()
	st, _ := open(t)
	ctx := context.Background()
	if err := st.AddAccount(ctx, Account{Name: "agente", Mode: ModeRoute}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddAccount(ctx, Account{Name: "pessoal", Mode: ModeArchive}); err != nil {
		t.Fatal(err)
	}
	return st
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

func TestMigratesV1KeepingData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaV1); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO systems VALUES ('orla', 'Orla', 'http://x', 'tok', 1)`,
		`INSERT INTO sent VALUES ('WA1', 'orla', 1)`,
		`INSERT INTO messages VALUES ('M1', 'whatsapp', '5511', 'c', 'oi', 'news', 'orla', 1)`,
		`INSERT INTO sender_rules VALUES ('557191862382', 'orla', 'Work')`,
		`INSERT INTO settings VALUES ('news', 'orla')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if sys, _ := st.Systems(ctx, LegacyAccount); len(sys) != 1 || sys[0].Account != LegacyAccount {
		t.Fatalf("systems = %+v", sys)
	}
	if s, ok, _ := st.SentBy(ctx, LegacyAccount, "WA1"); !ok || s != "orla" {
		t.Fatalf("sent = %q %v", s, ok)
	}
	if _, ok, _ := st.MessageByID(ctx, LegacyAccount, "M1"); !ok {
		t.Fatal("mensagem antiga sumiu")
	}
	if r, _ := st.Rules(ctx, LegacyAccount); len(r) != 1 {
		t.Fatalf("rules = %+v", r)
	}
	if v, _ := st.Setting(ctx, "news:"+LegacyAccount); v != "orla" {
		t.Fatalf("news = %q", v)
	}
	// Abrir de novo não migra outra vez.
	st.Close()
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
}

func TestAccounts(t *testing.T) {
	st := withAccounts(t)
	ctx := context.Background()
	for _, bad := range []Account{
		{Name: "agente", Mode: ModeRoute}, // repetida
		{Name: "com espaço", Mode: ModeRoute},
		{Name: "x", Mode: "outro"},
	} {
		if err := st.AddAccount(ctx, bad); err == nil {
			t.Errorf("aceitou %+v", bad)
		}
	}
	accs, _ := st.Accounts(ctx)
	if len(accs) != 2 || accs[0].Name != "agente" || accs[1].Mode != ModeArchive {
		t.Fatalf("accounts = %+v", accs)
	}
}

func TestSystemsBelongToRouteAccount(t *testing.T) {
	st := withAccounts(t)
	ctx := context.Background()
	if err := st.AddSystem(ctx, System{Name: "orla", Account: "agente", Tag: "[Orla]", URL: "http://127.0.0.1:1/x", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []System{
		{Name: "espiao", Account: "pessoal", Tag: "E", URL: "http://x"},  // conta de arquivo
		{Name: "sem", Account: "nenhuma", Tag: "S", URL: "http://x"},     // conta inexistente
		{Name: "outro", Account: "agente", Tag: "orla", URL: "http://x"}, // tag repetida, outra caixa
		{Name: "orla", Account: "agente", Tag: "Novo", URL: "http://x"},  // nome repetido
		{Name: "x", Account: "agente", Tag: "com espaço", URL: "http://x"},
		{Name: "y", Account: "agente", Tag: "Y", URL: "ftp://x"},
	} {
		if err := st.AddSystem(ctx, bad); err == nil {
			t.Errorf("aceitou %+v", bad)
		}
	}
	if got, _ := st.Systems(ctx, "agente"); len(got) != 1 || got[0].Tag != "Orla" {
		t.Fatalf("systems = %+v (a tag deve ser salva sem colchetes)", got)
	}
	if got, _ := st.Systems(ctx, "pessoal"); len(got) != 0 {
		t.Fatalf("conta de arquivo com sistema: %+v", got)
	}
	_ = st.Enqueue(ctx, "orla", []byte("{}"))
	_ = st.AddRule(ctx, Rule{Sender: "5511", System: "orla", Label: "X"})
	if err := st.RemoveSystem(ctx, "orla"); err != nil {
		t.Fatal(err)
	}
	if c, _ := st.Counts(ctx); c.Pending != 0 {
		t.Fatalf("pendentes do sistema removido ficaram: %+v", c)
	}
	if r, _ := st.Rules(ctx, ""); len(r) != 0 {
		t.Fatalf("regras do sistema removido ficaram: %+v", r)
	}
	if err := st.RemoveSystem(ctx, "orla"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestMessagesAreIsolatedByAccount(t *testing.T) {
	st := withAccounts(t)
	ctx := context.Background()
	_, _ = st.SaveMessage(ctx, channel.Message{Account: "pessoal", ID: "P1", Text: "particular", FromMe: true}, "archive", "")
	_, _ = st.SaveMessage(ctx, channel.Message{Account: "pessoal", ID: "P2", Text: "de outro"}, "archive", "")
	_, _ = st.SaveMessage(ctx, channel.Message{Account: "agente", ID: "A1", Text: "trabalho"}, "news", "")
	if _, ok, _ := st.MessageByID(ctx, "agente", "P1"); ok {
		t.Fatal("conta agente achou mensagem da conta pessoal")
	}
	_ = st.RememberSent(ctx, "agente", "WA1", "orla")
	if _, ok, _ := st.SentBy(ctx, "pessoal", "WA1"); ok {
		t.Fatal("envio de uma conta apareceu em outra")
	}
	var got []string
	_ = st.Messages(ctx, "pessoal", true, func(m Stored) error { got = append(got, m.ID); return nil })
	if len(got) != 1 || got[0] != "P1" {
		t.Fatalf("só minhas = %v", got)
	}
	if total, mine, _ := st.MessageCount(ctx, "pessoal"); total != 2 || mine != 1 {
		t.Fatalf("count = %d %d", total, mine)
	}
}

func TestRemoveAccountDeletesItsData(t *testing.T) {
	st := withAccounts(t)
	ctx := context.Background()
	_ = st.AddSystem(ctx, System{Name: "orla", Account: "agente", Tag: "Orla", URL: "http://x", Token: "t"})
	if err := st.RemoveAccount(ctx, "agente"); err == nil {
		t.Fatal("removeu conta com sistema")
	}
	_, _ = st.SaveMessage(ctx, channel.Message{Account: "pessoal", ID: "P1", Text: "x"}, "archive", "")
	if err := st.RemoveAccount(ctx, "pessoal"); err != nil {
		t.Fatal(err)
	}
	if total, _, _ := st.MessageCount(ctx, "pessoal"); total != 0 {
		t.Fatalf("ficaram %d mensagens", total)
	}
	if err := st.RemoveAccount(ctx, "pessoal"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestSettings(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	_ = st.SetSetting(ctx, "owner", "1")
	_ = st.SetSetting(ctx, "owner", "2")
	if v, _ := st.Setting(ctx, "owner"); v != "2" {
		t.Fatalf("owner = %q", v)
	}
	_ = st.SetSetting(ctx, "owner", "")
	if v, _ := st.Setting(ctx, "owner"); v != "" {
		t.Fatalf("owner apagado = %q", v)
	}
}

func TestSaveMessageIgnoresRedelivery(t *testing.T) {
	st := withAccounts(t)
	ctx := context.Background()
	m := channel.Message{Account: "agente", ID: "a", Channel: "whatsapp", From: "1", Text: "oi"}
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
	st := withAccounts(t)
	ctx := context.Background()
	if err := st.AddRule(ctx, Rule{Sender: "+55 71 9186-2382", System: "orla", Label: "Work"}); err == nil {
		t.Fatal("aceitou regra para sistema não cadastrado")
	}
	_ = st.AddSystem(ctx, System{Name: "orla", Account: "agente", Tag: "Orla", URL: "http://x", Token: "t"})
	if err := st.AddRule(ctx, Rule{Sender: "+55 71 9186-2382", System: "orla", Label: "[Work]"}); err != nil {
		t.Fatal(err)
	}
	rules, _ := st.Rules(ctx, "agente")
	if len(rules) != 1 || rules[0].Sender != "557191862382" || rules[0].Label != "Work" || rules[0].Account != "agente" {
		t.Fatalf("rules = %+v", rules)
	}
	if r, _ := st.Rules(ctx, "pessoal"); len(r) != 0 {
		t.Fatalf("regra vazou para outra conta: %+v", r)
	}
	if err := st.RemoveRule(ctx, "557191862382"); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveRule(ctx, "557191862382"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}
