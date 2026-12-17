// Package api é a porta que os sistemas chamam para escrever ao dono pelo hub.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/byjuliocesa/comms-hub/internal/channel"
	"github.com/byjuliocesa/comms-hub/internal/contract"
	"github.com/byjuliocesa/comms-hub/internal/store"
)

// MaxText é o tamanho máximo de uma mensagem, em caracteres.
const MaxText = 3800

// Limites de mensagens iniciadas a um contato: dois robôs conversando não param sozinhos.
const (
	MaxContactHour = 30
	MaxContactDay  = 150
)

// Sender é o canal por onde o hub escreve.
type Sender interface {
	Send(ctx context.Context, to string, m channel.Message) (string, error)
	Connected() bool
}

// Server atende os sistemas cadastrados. Cada sistema só usa o canal da própria conta
// e só cita mensagens que essa conta recebeu.
type Server struct {
	Store *store.Store
	// Channels liga cada conta de roteamento ao seu canal. Conta de arquivo não entra.
	Channels map[string]Sender
	// OwnerChat devolve o endereço de conversa do dono na conta.
	OwnerChat func(ctx context.Context, account string) (string, error)
	// Resolve devolve o endereço de conversa de um número, pela conta.
	Resolve func(ctx context.Context, account, number string) (string, error)

	mu    sync.Mutex
	times map[string][]time.Time // envios do último dia, por sistema e contato
}

// SendRequest é o corpo de POST /v1/send.
type SendRequest struct {
	Text string `json:"text"`
	// ReplyTo cita uma mensagem recebida (o id do evento, como "whatsapp:3EB0..."),
	// e a resposta vai para quem a escreveu. Vazio escreve ao dono.
	ReplyTo string `json:"reply_to,omitempty"`
	// To escreve a um contato autorizado pelo dono (`comms contact add`), sem a tag.
	// Não combina com ReplyTo.
	To string `json:"to,omitempty"`
}

// SendResponse traz o id da mensagem enviada: um reply do dono a ela chega ao sistema
// com esse valor em reply_to.
type SendResponse struct {
	ID string `json:"id"`
}

// Handler devolve as rotas da API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", s.health)
	mux.HandleFunc("POST /v1/send", s.send)
	return mux
}

// health diz se o WhatsApp está conectado. Com o token de um sistema, responde pela conta dele;
// sem token, como na versão 1: conectado se alguma conta de roteamento estiver.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"version": contract.Version}
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if sys, ok, _ := s.Store.SystemByToken(r.Context(), strings.TrimSpace(token)); ok {
		ch := s.Channels[sys.Account]
		out["account"] = sys.Account
		out["whatsapp"] = ch != nil && ch.Connected()
	} else {
		up := false
		for _, ch := range s.Channels {
			up = up || ch.Connected()
		}
		out["whatsapp"] = up
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) send(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	sys, ok, err := s.Store.SystemByToken(ctx, strings.TrimSpace(token))
	if err != nil {
		fail(w, http.StatusInternalServerError, "erro interno")
		return
	}
	if !ok {
		fail(w, http.StatusUnauthorized, "token inválido")
		return
	}
	var req SendRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "corpo inválido: esperado JSON com text")
		return
	}
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" {
		fail(w, http.StatusBadRequest, "text vazio")
		return
	}
	ch := s.Channels[sys.Account]
	if ch == nil || !ch.Connected() {
		fail(w, http.StatusServiceUnavailable, "WhatsApp desconectado")
		return
	}

	out := channel.Message{Text: clip("[" + sys.Tag + "] " + req.Text)}
	var to string
	if req.To != "" {
		if req.ReplyTo != "" {
			fail(w, http.StatusBadRequest, "use to ou reply_to, não os dois")
			return
		}
		contact, ok, err := s.contact(ctx, sys, req.To)
		if err != nil {
			fail(w, http.StatusInternalServerError, "erro interno")
			return
		}
		if !ok {
			fail(w, http.StatusForbidden, "contato não autorizado: o dono libera com comms contact add")
			return
		}
		if to = contact.Chat; to == "" {
			if to, err = s.Resolve(ctx, sys.Account, contact.Number); err != nil {
				log.Printf("envio de %s a contato: sem endereço: %v", sys.Name, err)
				fail(w, http.StatusBadGateway, "o WhatsApp não achou esse número")
				return
			}
			if err := s.Store.SetContactChat(ctx, contact, to); err != nil {
				log.Printf("envio de %s: não guardou o endereço do contato: %v", sys.Name, err)
			}
		}
		if !s.allow(sys.Name+" "+contact.Number, time.Now()) {
			fail(w, http.StatusTooManyRequests, "limite de mensagens a este contato atingido")
			return
		}
		out.Text = clip(req.Text)
	} else if req.ReplyTo != "" {
		id := strings.TrimPrefix(req.ReplyTo, "whatsapp:")
		got, found, err := s.Store.MessageByID(ctx, sys.Account, id)
		if err != nil {
			fail(w, http.StatusInternalServerError, "erro interno")
			return
		}
		if !found {
			fail(w, http.StatusNotFound, "reply_to não é uma mensagem recebida pelo hub")
			return
		}
		to, out.ReplyTo, out.QuoteText = got.Chat, id, got.Text
	} else {
		if to, err = s.OwnerChat(ctx, sys.Account); err != nil {
			log.Printf("envio de %s: dono sem endereço: %v", sys.Name, err)
			fail(w, http.StatusConflict, "dono não definido ou fora do WhatsApp")
			return
		}
	}

	id, err := ch.Send(ctx, to, out)
	if err != nil {
		log.Printf("envio de %s falhou: %v", sys.Name, err)
		fail(w, http.StatusBadGateway, "o WhatsApp recusou o envio")
		return
	}
	if err := s.Store.RememberSent(ctx, sys.Account, id, sys.Name); err != nil {
		log.Printf("envio de %s: não guardou o id para o reply: %v", sys.Name, err)
	}
	log.Printf("mensagem de %s enviada", sys.Name)
	writeJSON(w, http.StatusOK, SendResponse{ID: id})
}

// contact acha, entre os contatos do sistema, o que tem esse número.
func (s *Server) contact(ctx context.Context, sys store.System, number string) (store.Contact, bool, error) {
	all, err := s.Store.Contacts(ctx, sys.Name)
	if err != nil {
		return store.Contact{}, false, err
	}
	for _, c := range all {
		if channel.SamePhone(c.Number, number) {
			return c, true, nil
		}
	}
	return store.Contact{}, false, nil
}

// allow conta um envio ao contato e diz se ele cabe nos limites.
func (s *Server) allow(key string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.times == nil {
		s.times = map[string][]time.Time{}
	}
	var day []time.Time
	hour := 0
	for _, t := range s.times[key] {
		if now.Sub(t) < 24*time.Hour {
			day = append(day, t)
			if now.Sub(t) < time.Hour {
				hour++
			}
		}
	}
	ok := hour < MaxContactHour && len(day) < MaxContactDay
	if ok {
		day = append(day, now)
	}
	s.times[key] = day
	return ok
}

// clip mantém a mensagem abaixo do limite prático do WhatsApp.
func clip(s string) string {
	if utf8.RuneCountInString(s) <= MaxText {
		return s
	}
	return string([]rune(s)[:MaxText]) + "…"
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// ErrNoOwner indica que o dono ainda não foi definido.
var ErrNoOwner = errors.New("dono não definido")
