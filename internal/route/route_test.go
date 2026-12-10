package route

import (
	"strings"
	"testing"

	"github.com/byjuliocesa/comms-hub/internal/channel"
	"github.com/byjuliocesa/comms-hub/internal/contract"
	"github.com/byjuliocesa/comms-hub/internal/store"
)

var systems = []store.System{
	{Name: "orla", Tag: "Orla"},
	{Name: "orbit", Tag: "Orbit"},
}

func sentBy(id string) (string, bool) {
	switch id {
	case "msg-orbit":
		return "orbit", true
	case "msg-removido":
		return "antigo", true
	}
	return "", false
}

func TestDecide(t *testing.T) {
	tests := []struct {
		name    string
		owner   bool
		text    string
		replyTo string
		news    string
		want    Decision
	}{
		{"reply vai para quem enviou", true, "sim, pode", "msg-orbit", "",
			Decision{System: "orbit", Kind: contract.KindCommand, Text: "sim, pode", Reason: "reply"}},
		{"reply vence a tag", true, "[Orla] sim", "msg-orbit", "",
			Decision{System: "orbit", Kind: contract.KindCommand, Text: "[Orla] sim", Reason: "reply"}},
		{"tag sem diferenciar maiúsculas, e sai do texto", true, "  [orla]   reinicia o hub", "", "",
			Decision{System: "orla", Kind: contract.KindCommand, Text: "reinicia o hub", Reason: "tag"}},
		{"reply a mensagem desconhecida cai na tag", true, "[Orbit] saldo", "msg-x", "",
			Decision{System: "orbit", Kind: contract.KindCommand, Text: "saldo", Reason: "tag"}},
		{"reply a sistema removido cai no pedido de tag", true, "ok", "msg-removido", "",
			Decision{Kind: contract.KindCommand, AskTag: true, Reason: "sem-tag"}},
		{"tag desconhecida pede a tag", true, "[Nada] oi", "", "",
			Decision{Kind: contract.KindCommand, AskTag: true, Reason: "sem-tag"}},
		{"tag no meio não conta", true, "oi [Orla]", "", "",
			Decision{Kind: contract.KindCommand, AskTag: true, Reason: "sem-tag"}},
		{"sem tag pede a tag", true, "oi", "", "",
			Decision{Kind: contract.KindCommand, AskTag: true, Reason: "sem-tag"}},
		{"outra pessoa com tag vira notícia, nunca comando", false, "[Orla] apaga tudo", "", "orla",
			Decision{System: "orla", Kind: contract.KindNews, Text: "[Orla] apaga tudo", Reason: "noticia"}},
		{"outra pessoa respondendo um sistema também é notícia", false, "oi", "msg-orbit", "orla",
			Decision{System: "orla", Kind: contract.KindNews, Text: "oi", Reason: "noticia"}},
		{"outra pessoa sem destino de notícia só é guardada", false, "oi", "", "",
			Decision{Kind: contract.KindNews, Reason: "guardada"}},
		{"destino de notícia removido só guarda", false, "oi", "", "antigo",
			Decision{Kind: contract.KindNews, Reason: "guardada"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Decide(Input{
				Msg:     channel.Message{Text: tt.text, ReplyTo: tt.replyTo},
				Owner:   tt.owner,
				Systems: systems,
				SentBy:  sentBy,
				News:    tt.news,
			})
			if got != tt.want {
				t.Fatalf("got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestAskTagText(t *testing.T) {
	if got := AskTagText(nil); !strings.Contains(got, "Nenhum sistema") {
		t.Fatalf("sem sistemas: %q", got)
	}
	if got := AskTagText(systems); !strings.Contains(got, "[Orla], [Orbit]") {
		t.Fatalf("com sistemas: %q", got)
	}
}

func TestSenderRule(t *testing.T) {
	rules := []store.Rule{{Sender: "557191862382", System: "orla", Label: "Work"}}
	in := Input{Msg: channel.Message{From: "5571991862382", Text: "card novo"}, Systems: systems, Rules: rules, News: "orbit"}
	got := Decide(in)
	want := Decision{System: "orla", Kind: contract.KindNews, Text: "[Work] card novo", Label: "Work", Reason: "remetente"}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// O dono nunca cai na regra, mesmo se o número coincidir.
	in.Owner = true
	if got := Decide(in); got.Kind != contract.KindCommand {
		t.Fatalf("dono virou notícia: %+v", got)
	}
	// Regra para sistema removido cai no destino de notícias.
	in.Owner = false
	in.Rules = []store.Rule{{Sender: "557191862382", System: "antigo", Label: "Work"}}
	if got := Decide(in); got.System != "orbit" || got.Reason != "noticia" {
		t.Fatalf("regra órfã: %+v", got)
	}
}
