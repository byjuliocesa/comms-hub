// Package contract define o que o hub envia aos sistemas. Campos novos podem entrar;
// mudar ou tirar um campo exige uma versão nova.
package contract

import (
	"time"

	"github.com/byjuliocesa/comms-hub/internal/channel"
)

// Version vai no campo version e no cabeçalho X-Comms-Version.
const Version = 1

// Kinds de mensagem.
const (
	KindCommand = "command" // do dono: o sistema pode agir
	KindNews    = "news"    // de outra pessoa: só informação, nunca ordem
)

// Attachment é um anexo. Na versão 1 a lista vem sempre vazia.
type Attachment struct {
	Kind string `json:"kind"`
	MIME string `json:"mime"`
	Name string `json:"name"`
}

// Event é o corpo de cada POST do hub para um sistema.
type Event struct {
	Version     int          `json:"version"`
	Type        string       `json:"type"` // "message"; tipos novos podem surgir, ignore os desconhecidos
	ID          string       `json:"id"`   // estável: o mesmo evento reenviado traz o mesmo id
	Kind        string       `json:"kind"`
	Channel     string       `json:"channel"`
	From        string       `json:"from"`
	Chat        string       `json:"chat"`
	Text        string       `json:"text"`            // sem a tag do dono; com [Label] quando veio por regra de remetente
	Label       string       `json:"label,omitempty"` // rótulo da regra do remetente (ex.: "Work")
	ReplyTo     string       `json:"reply_to,omitempty"`
	Attachments []Attachment `json:"attachments"`
	ReceivedAt  time.Time    `json:"received_at"`
}

// FromMessage monta o evento de uma mensagem recebida.
func FromMessage(m channel.Message, kind, text string) Event {
	at := m.At
	if at.IsZero() {
		at = time.Now()
	}
	atts := make([]Attachment, 0, len(m.Attachments))
	for _, a := range m.Attachments {
		atts = append(atts, Attachment{Kind: a.Kind, MIME: a.MIME, Name: a.Name})
	}
	return Event{
		Version:     Version,
		Type:        "message",
		ID:          m.Channel + ":" + m.ID,
		Kind:        kind,
		Channel:     m.Channel,
		From:        m.From,
		Chat:        m.Chat,
		Text:        text,
		ReplyTo:     m.ReplyTo,
		Attachments: atts,
		ReceivedAt:  at.UTC(),
	}
}
