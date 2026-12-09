package channel

import (
	"context"
	"fmt"
	"sync"
)

// Echo é um canal de teste: devolve tudo o que recebe em Send.
// Serve para validar roteamento e entrega sem depender de WhatsApp.
type Echo struct {
	mu   sync.Mutex
	sent []Message
	seq  int
}

func NewEcho() *Echo { return &Echo{} }

func (e *Echo) Name() string { return "echo" }

// Start não gera mensagens sozinho; o teste injeta-as em in.
func (e *Echo) Start(ctx context.Context, in chan<- Message) error {
	<-ctx.Done()
	return nil
}

func (e *Echo) Send(_ context.Context, to string, m Message) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seq++
	m.Channel = e.Name()
	m.From = to
	e.sent = append(e.sent, m)
	return fmt.Sprintf("echo-%d", e.seq), nil
}

// Sent devolve uma cópia das mensagens enviadas até agora.
func (e *Echo) Sent() []Message {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]Message(nil), e.sent...)
}
