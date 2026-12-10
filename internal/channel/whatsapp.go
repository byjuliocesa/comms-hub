package channel

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	waEvents "go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"
)

// WhatsApp liga o hub a um número como dispositivo do WhatsApp Web.
// A chave do dispositivo fica no arquivo SQLite DBPath; cada conta tem o seu.
type WhatsApp struct {
	DBPath string
	// Account é o nome da conta no hub, usado no log e nas mensagens.
	Account string
	// Archive guarda tudo o que passa pelo número: as mensagens do próprio dono, as de grupos
	// e o histórico que o celular envia. Conta em arquivo nunca responde nem roteia.
	Archive bool

	client *whatsmeow.Client
}

// Open abre o arquivo de chaves e prepara o cliente (sem conectar).
func (w *WhatsApp) Open(ctx context.Context) (*store.Device, error) {
	// WAL deixa outro processo (comms account list, status) ler enquanto o serviço grava.
	db, err := sql.Open("sqlite", "file:"+w.DBPath+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	container := sqlstore.NewWithDB(db, "sqlite3", waLog.Noop)
	if err := container.Upgrade(ctx); err != nil {
		return nil, fmt.Errorf("armazenamento do WhatsApp: %w", err)
	}
	// O arquivo guarda as chaves do número: só o dono lê.
	if err := os.Chmod(w.DBPath, 0o600); err != nil {
		return nil, err
	}
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		return nil, err
	}
	w.client = whatsmeow.NewClient(device, waLog.Noop)
	return device, nil
}

// Paired diz se o número já foi vinculado.
func (w *WhatsApp) Paired() bool {
	return w.client != nil && w.client.Store.ID != nil
}

// Pair mostra o QR em out e espera o celular escanear. Vale para o primeiro vínculo.
// Em conta de arquivo, pede ao celular o histórico completo; ele decide quanto manda.
// Depois do "Pareado.", a conexão fica aberta para o histórico chegar: quem chamou desconecta.
func (w *WhatsApp) Pair(ctx context.Context, out io.Writer, qrText func(io.Writer, string)) error {
	if w.Archive {
		store.DeviceProps.RequireFullSync = proto.Bool(true)
	}
	qr, err := w.client.GetQRChannel(ctx)
	if err != nil {
		return err
	}
	if err := w.client.Connect(); err != nil {
		return err
	}
	for evt := range qr {
		switch evt.Event {
		case "code":
			fmt.Fprintln(out, "Escaneie no celular: WhatsApp > Aparelhos conectados > Conectar aparelho")
			qrText(out, evt.Code)
		case "success":
			fmt.Fprintln(out, "Pareado.")
			return nil
		default:
			return fmt.Errorf("pareamento falhou: %s", evt.Event)
		}
	}
	return fmt.Errorf("pareamento interrompido")
}

func (w *WhatsApp) Name() string { return "whatsapp" }

// Phone devolve o número pareado, só dígitos; vazio se não pareado.
func (w *WhatsApp) Phone() string {
	if !w.Paired() {
		return ""
	}
	return w.client.Store.ID.User
}

// Logout desvincula o aparelho no celular. Precisa conectar para avisar o WhatsApp.
func (w *WhatsApp) Logout(ctx context.Context) error {
	if !w.Paired() {
		return nil
	}
	if !w.client.IsConnected() {
		if err := w.client.Connect(); err != nil {
			return err
		}
	}
	return w.client.Logout(ctx)
}

// Start conecta (se ainda não estiver) e envia para in cada mensagem recebida, até ctx acabar.
func (w *WhatsApp) Start(ctx context.Context, in chan<- Message) error {
	if !w.Paired() {
		return fmt.Errorf("conta %s não pareada: rode `comms account pair %s`", w.Account, w.Account)
	}
	w.Listen(ctx, in)
	if !w.client.IsConnected() {
		if err := w.client.Connect(); err != nil {
			return err
		}
	}
	<-ctx.Done()
	w.client.Disconnect()
	return nil
}

// Listen passa a enviar para in cada mensagem recebida, sem conectar. Serve para ouvir desde o
// pareamento: o histórico chega logo depois dele.
func (w *WhatsApp) Listen(ctx context.Context, in chan<- Message) {
	push := func(m Message) {
		m.Account = w.Account
		select {
		case in <- m:
		case <-ctx.Done():
		}
	}
	w.client.AddEventHandler(func(raw any) {
		switch e := raw.(type) {
		case *waEvents.Connected:
			log.Printf("%s: conectado", w.Account)
		case *waEvents.Disconnected:
			log.Printf("%s: desconectado; tentando de novo", w.Account)
		case *waEvents.LoggedOut:
			log.Printf("%s: o celular desconectou este aparelho; pareie de novo", w.Account)
		case *waEvents.HistorySync:
			if !w.Archive {
				return
			}
			n := 0
			for _, conv := range e.Data.GetConversations() {
				chat, err := types.ParseJID(conv.GetID())
				if err != nil {
					continue
				}
				for _, h := range conv.GetMessages() {
					ev, err := w.client.ParseWebMessage(chat, h.GetMessage())
					if err != nil {
						continue
					}
					if m, ok := incoming(ev, true); ok {
						m.Old = true
						push(m)
						n++
					}
				}
			}
			log.Printf("%s: histórico recebido, %d mensagens de texto", w.Account, n)
		case *waEvents.Message:
			if m, ok := incoming(e, w.Archive); ok {
				push(m)
			}
		}
	})
}

// Disconnect fecha a conexão.
func (w *WhatsApp) Disconnect() {
	if w.client != nil {
		w.client.Disconnect()
	}
}

// Send envia texto para to: o Chat de uma mensagem recebida ou um número só com dígitos.
func (w *WhatsApp) Send(ctx context.Context, to string, m Message) (string, error) {
	jid := types.NewJID(Digits(to), types.DefaultUserServer)
	if strings.Contains(to, "@") {
		var err error
		if jid, err = types.ParseJID(to); err != nil {
			return "", err
		}
	}
	msg := &waE2E.Message{Conversation: proto.String(m.Text)}
	if m.ReplyTo != "" {
		// Citação: o WhatsApp mostra o trecho citado e quem recebe casa a resposta por ele.
		msg = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String(m.Text),
			ContextInfo: &waE2E.ContextInfo{
				StanzaID:      proto.String(m.ReplyTo),
				Participant:   proto.String(jid.String()),
				QuotedMessage: &waE2E.Message{Conversation: proto.String(m.QuoteText)},
			},
		}}
	}
	resp, err := w.client.SendMessage(ctx, jid, msg)
	if err != nil {
		return "", err
	}
	return resp.ID, nil
}

// Connected diz se o canal está conectado e com o pareamento válido.
func (w *WhatsApp) Connected() bool {
	return w.client != nil && w.client.IsConnected() && w.client.IsLoggedIn()
}

// Resolve devolve o endereço de conversa de um número no WhatsApp.
// Contas antigas no Brasil não têm o 9 depois do DDD; o WhatsApp diz qual vale.
func (w *WhatsApp) Resolve(ctx context.Context, phone string) (string, error) {
	resp, err := w.client.IsOnWhatsApp(ctx, []string{"+" + Digits(phone)})
	if err != nil {
		return "", err
	}
	for _, r := range resp {
		if r.IsIn {
			return r.JID.String(), nil
		}
	}
	return "", fmt.Errorf("o número %s não está no WhatsApp", Digits(phone))
}

// incoming converte uma mensagem de texto. Ignora reações e o status. Sem archive, fica só com as
// mensagens diretas de outras pessoas; com archive, guarda também as do próprio número e as de grupos.
// O remetente pode vir como LID (id interno do WhatsApp); nesse caso o número está em SenderAlt.
func incoming(e *waEvents.Message, archive bool) (Message, bool) {
	info := e.Info
	if e.Message == nil || e.Message.GetReactionMessage() != nil || info.Chat.Server == types.BroadcastServer {
		return Message{}, false
	}
	if !archive && (info.IsFromMe || info.IsGroup) {
		return Message{}, false
	}
	m := Message{ID: info.ID, Channel: "whatsapp", Chat: info.Chat.String(), At: info.Timestamp,
		FromMe: info.IsFromMe, Group: info.IsGroup}
	switch {
	case info.Sender.Server == types.DefaultUserServer:
		m.From = info.Sender.User
	case info.SenderAlt.Server == types.DefaultUserServer:
		m.From = info.SenderAlt.User
	}
	m.Text = e.Message.GetConversation()
	if x := e.Message.GetExtendedTextMessage(); x != nil {
		m.Text = x.GetText()
		m.ReplyTo = x.GetContextInfo().GetStanzaID()
	}
	m.Text = strings.TrimSpace(m.Text)
	return m, m.Text != ""
}

// SamePhone compara dois números brasileiros ou estrangeiros, com ou sem o 55 e com ou sem o 9
// depois do DDD, que contas antigas do WhatsApp não têm.
func SamePhone(a, b string) bool {
	na, nb := localPhone(Digits(a)), localPhone(Digits(b))
	return na != "" && na == nb
}

func localPhone(d string) string {
	d = strings.TrimPrefix(d, "55")
	if len(d) == 11 && d[2] == '9' {
		d = d[:2] + d[3:]
	}
	return d
}

// Digits deixa só os dígitos de um número, para comparar com o do WhatsApp.
func Digits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
