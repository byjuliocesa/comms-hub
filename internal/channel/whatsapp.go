package channel

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"strings"
	"sync"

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
// A chave do dispositivo fica no arquivo SQLite dbPath.
type WhatsApp struct {
	DBPath string

	mu     sync.Mutex
	client *whatsmeow.Client
}

// Open abre o arquivo de chaves e prepara o cliente (sem conectar).
func (w *WhatsApp) Open(ctx context.Context) (*store.Device, error) {
	db, err := sql.Open("sqlite", "file:"+w.DBPath+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	container := sqlstore.NewWithDB(db, "sqlite3", waLog.Noop)
	if err := container.Upgrade(ctx); err != nil {
		return nil, fmt.Errorf("armazenamento do WhatsApp: %w", err)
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
func (w *WhatsApp) Pair(ctx context.Context, out io.Writer, qrText func(io.Writer, string)) error {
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
			w.client.Disconnect()
			return nil
		default:
			return fmt.Errorf("pareamento falhou: %s", evt.Event)
		}
	}
	return fmt.Errorf("pareamento interrompido")
}

func (w *WhatsApp) Name() string { return "whatsapp" }

// Start conecta e envia para in cada mensagem de texto recebida.
func (w *WhatsApp) Start(ctx context.Context, in chan<- Message) error {
	if !w.Paired() {
		return fmt.Errorf("WhatsApp não pareado: rode `comms pair whatsapp` antes")
	}
	w.client.AddEventHandler(func(raw any) {
		e, ok := raw.(*waEvents.Message)
		if !ok || e.Info.IsFromMe || e.Message == nil {
			return
		}
		text := e.Message.GetConversation()
		if text == "" {
			text = e.Message.GetExtendedTextMessage().GetText()
		}
		if text == "" {
			return
		}
		select {
		case in <- Message{
			ID:      e.Info.ID,
			Channel: w.Name(),
			From:    e.Info.Sender.User,
			Text:    text,
			ReplyTo: e.Message.GetExtendedTextMessage().GetContextInfo().GetStanzaID(),
		}:
		case <-ctx.Done():
		}
	})
	if err := w.client.Connect(); err != nil {
		return err
	}
	<-ctx.Done()
	w.client.Disconnect()
	return nil
}

// Send envia texto para o número to (só dígitos, com DDI).
func (w *WhatsApp) Send(ctx context.Context, to string, m Message) (string, error) {
	jid := types.NewJID(to, types.DefaultUserServer)
	resp, err := w.client.SendMessage(ctx, jid, &waE2E.Message{Conversation: proto.String(m.Text)})
	if err != nil {
		return "", err
	}
	return resp.ID, nil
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
