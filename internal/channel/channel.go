// Package channel define o contrato que todo canal de mensagem implementa.
package channel

import (
	"context"
	"time"
)

// Attachment descreve um anexo. Só o texto é entregue hoje; o tipo já existe
// para que imagem, áudio e documento entrem sem mudar o contrato.
type Attachment struct {
	Kind string // "image", "audio", "document"
	MIME string
	Name string
}

// Message é o que entra ou sai de um canal, sem interpretação.
type Message struct {
	ID          string
	Channel     string // nome do canal de origem
	From        string // remetente: no WhatsApp, o número só com dígitos
	Chat        string // endereço da conversa no canal, para onde vai a resposta
	ReplyTo     string // ID da mensagem citada, vazio se não houver
	QuoteText   string // ao enviar com ReplyTo: o texto citado, mostrado no balão
	Text        string
	At          time.Time // quando o canal recebeu
	Attachments []Attachment
	FromOwner   bool   // true só para o dono; outros entram como notícia
	Account     string // conta do hub que recebeu
	FromMe      bool   // escrita pelo próprio número (só em conta de arquivo)
	Group       bool   // veio de um grupo (só em conta de arquivo)
	Old         bool   // veio do histórico que o celular enviou
}

// Channel é um canal de mensagem (WhatsApp, Telegram, e-mail...).
type Channel interface {
	Name() string
	// Start recebe mensagens até ctx ser cancelado; cada uma vai para in.
	Start(ctx context.Context, in chan<- Message) error
	// Send envia uma mensagem para o destino e devolve o ID dela no canal.
	Send(ctx context.Context, to string, m Message) (string, error)
}
