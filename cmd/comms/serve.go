package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/byjuliocesa/comms-hub/internal/api"
	"github.com/byjuliocesa/comms-hub/internal/channel"
	"github.com/byjuliocesa/comms-hub/internal/contract"
	"github.com/byjuliocesa/comms-hub/internal/deliver"
	"github.com/byjuliocesa/comms-hub/internal/route"
	"github.com/byjuliocesa/comms-hub/internal/store"
)

func serve(ctx context.Context, st *store.Store, listen string) {
	accs, err := st.Accounts(ctx)
	if err != nil {
		log.Fatal(err)
	}
	modes := map[string]string{}
	chans := map[string]*channel.WhatsApp{}
	routeChans := map[string]api.Sender{}
	for _, a := range accs {
		w := openAccount(ctx, a)
		if !w.Paired() {
			log.Printf("%s: não pareada; rode `comms account pair %s`", a.Name, a.Name)
			continue
		}
		modes[a.Name], chans[a.Name] = a.Mode, w
		if a.Mode == store.ModeRoute {
			routeChans[a.Name] = w
		}
	}
	if owner, _ := st.Setting(ctx, keyOwner); owner == "" && len(routeChans) > 0 {
		log.Fatal("dono não definido: rode `comms owner <número>` antes")
	}
	go deliver.New(st).Run(ctx)

	srv := &http.Server{
		Addr:              listen,
		ReadHeaderTimeout: 5 * time.Second,
		Handler: (&api.Server{
			Store:    st,
			Channels: routeChans,
			OwnerChat: func(ctx context.Context, account string) (string, error) {
				return ownerChat(ctx, st, chans[account], account)
			},
			Resolve: func(ctx context.Context, account, number string) (string, error) {
				return chans[account].Resolve(ctx, number)
			},
		}).Handler(),
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	go func() {
		log.Printf("API dos sistemas em http://%s", listen)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("API: %v", err)
		}
	}()

	in := make(chan channel.Message, 256)
	go func() {
		for m := range in {
			if err := handle(ctx, chans[m.Account], st, modes[m.Account], m); err != nil {
				log.Printf("%s: mensagem não tratada: %v", m.Account, err)
			}
		}
	}()
	if len(chans) == 0 {
		// Recém-instalado: sair aqui faria o systemd reiniciar o hub sem parar.
		log.Print("nenhuma conta pareada: rode `comms owner <número>` e `comms account add <conta>`")
		<-ctx.Done()
		return
	}
	log.Printf("hub ligando com %d conta(s)", len(chans))
	done := make(chan struct{}, len(chans))
	for _, w := range chans {
		go func(w *channel.WhatsApp) {
			if err := w.Start(ctx, in); err != nil {
				log.Printf("%s: %v", w.Account, err)
			}
			done <- struct{}{}
		}(w)
	}
	for range chans {
		<-done
	}
}

// ownerChat devolve o endereço do dono na conta, perguntando ao WhatsApp na primeira vez.
func ownerChat(ctx context.Context, st *store.Store, w *channel.WhatsApp, account string) (string, error) {
	if chat, err := st.Setting(ctx, keyOwnerChat+account); err != nil || chat != "" {
		return chat, err
	}
	owner, err := st.Setting(ctx, keyOwner)
	if err != nil {
		return "", err
	}
	if owner == "" || w == nil {
		return "", api.ErrNoOwner
	}
	chat, err := w.Resolve(ctx, owner)
	if err != nil {
		return "", err
	}
	return chat, st.SetSetting(ctx, keyOwnerChat+account, chat)
}

// replier envia uma resposta do próprio hub na conversa de origem.
type replier interface {
	Send(ctx context.Context, to string, m channel.Message) (string, error)
}

// handle guarda e, em conta de roteamento, roteia e enfileira uma mensagem recebida.
// Tudo fica restrito à conta que recebeu. Não registra o conteúdo no log.
func handle(ctx context.Context, w replier, st *store.Store, mode string, m channel.Message) error {
	if mode == store.ModeArchive {
		_, err := st.SaveMessage(ctx, m, "archive", "")
		return err
	}
	owner, err := st.Setting(ctx, keyOwner)
	if err != nil {
		return err
	}
	news, err := st.Setting(ctx, keyNews+m.Account)
	if err != nil {
		return err
	}
	systems, err := st.Systems(ctx, m.Account)
	if err != nil {
		return err
	}
	rules, err := st.Rules(ctx, m.Account)
	if err != nil {
		return err
	}
	d := route.Decide(route.Input{
		Msg:     m,
		Owner:   channel.SamePhone(m.From, owner),
		Systems: systems,
		Rules:   rules,
		SentBy: func(id string) (string, bool) {
			sys, ok, _ := st.SentBy(ctx, m.Account, id)
			return sys, ok
		},
		News: news,
	})
	isNew, err := st.SaveMessage(ctx, m, d.Kind, d.System)
	if err != nil {
		return err
	}
	if !isNew {
		return nil // o canal reentregou uma mensagem já tratada
	}
	switch {
	case d.AskTag:
		log.Printf("%s: mensagem do dono sem destino; pedindo a tag", m.Account)
		_, err = w.Send(ctx, m.Chat, channel.Message{Text: route.AskTagText(systems)})
		return err
	case d.System == "":
		log.Printf("%s: mensagem de outra pessoa guardada", m.Account)
		return nil
	}
	ev := contract.FromMessage(m, d.Kind, d.Text)
	ev.Label = d.Label
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	log.Printf("%s: mensagem (%s, por %s) para %s", m.Account, d.Kind, d.Reason, d.System)
	return st.Enqueue(ctx, d.System, body)
}
