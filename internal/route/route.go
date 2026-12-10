// Package route decide para qual sistema vai cada mensagem recebida. Não interpreta conteúdo.
package route

import (
	"regexp"
	"strings"

	"github.com/byjuliocesa/comms-hub/internal/channel"
	"github.com/byjuliocesa/comms-hub/internal/contract"
	"github.com/byjuliocesa/comms-hub/internal/store"
)

// Decision é o resultado do roteamento.
type Decision struct {
	System string // vazio: não entregar
	Kind   string // contract.KindCommand ou contract.KindNews
	Text   string // texto a entregar, sem a tag
	AskTag bool   // o hub deve pedir a tag ao dono
	Label  string // rótulo da regra do remetente, se houver
	Reason string // para o log: reply, tag, sem-tag, remetente, noticia, guardada
}

// Input reúne o que o roteamento precisa saber.
type Input struct {
	Msg     channel.Message
	Owner   bool
	Systems []store.System
	// SentBy diz qual sistema enviou a mensagem citada.
	SentBy func(messageID string) (string, bool)
	// News é o sistema que recebe as mensagens de outras pessoas; vazio só guarda.
	News string
	// Rules manda remetentes conhecidos a um sistema, antes de News.
	Rules []store.Rule
}

var leadingTag = regexp.MustCompile(`^\s*\[([^\]\s]{1,32})\]\s*`)

// Decide aplica, para o dono: reply, depois tag, depois pedir a tag.
// Mensagem de outra pessoa vai como notícia para News, nunca como comando.
func Decide(in Input) Decision {
	if !in.Owner {
		for _, r := range in.Rules {
			if channel.SamePhone(in.Msg.From, r.Sender) && registered(in.Systems, r.System) {
				return Decision{System: r.System, Kind: contract.KindNews, Text: "[" + r.Label + "] " + in.Msg.Text, Label: r.Label, Reason: "remetente"}
			}
		}
		if in.News != "" && registered(in.Systems, in.News) {
			return Decision{System: in.News, Kind: contract.KindNews, Text: in.Msg.Text, Reason: "noticia"}
		}
		return Decision{Kind: contract.KindNews, Reason: "guardada"}
	}
	if in.Msg.ReplyTo != "" && in.SentBy != nil {
		if sys, ok := in.SentBy(in.Msg.ReplyTo); ok && registered(in.Systems, sys) {
			return Decision{System: sys, Kind: contract.KindCommand, Text: in.Msg.Text, Reason: "reply"}
		}
	}
	if m := leadingTag.FindStringSubmatch(in.Msg.Text); m != nil {
		for _, s := range in.Systems {
			if strings.EqualFold(s.Tag, m[1]) {
				text := strings.TrimSpace(in.Msg.Text[len(m[0]):])
				return Decision{System: s.Name, Kind: contract.KindCommand, Text: text, Reason: "tag"}
			}
		}
	}
	return Decision{Kind: contract.KindCommand, AskTag: true, Reason: "sem-tag"}
}

// AskTagText é a resposta do hub quando a mensagem do dono não diz o destino.
func AskTagText(systems []store.System) string {
	if len(systems) == 0 {
		return "Nenhum sistema cadastrado no hub ainda."
	}
	tags := make([]string, len(systems))
	for i, s := range systems {
		tags[i] = "[" + s.Tag + "]"
	}
	return "Para qual sistema? Comece a mensagem com a tag: " + strings.Join(tags, ", ") + "."
}

func registered(systems []store.System, name string) bool {
	for _, s := range systems {
		if s.Name == name {
			return true
		}
	}
	return false
}
