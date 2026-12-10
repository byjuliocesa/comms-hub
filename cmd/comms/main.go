// Comando comms: pareia o WhatsApp, cadastra sistemas e roda o hub.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/mdp/qrterminal/v3"

	"github.com/byjuliocesa/comms-hub/internal/api"
	"github.com/byjuliocesa/comms-hub/internal/channel"
	"github.com/byjuliocesa/comms-hub/internal/contract"
	"github.com/byjuliocesa/comms-hub/internal/deliver"
	"github.com/byjuliocesa/comms-hub/internal/route"
	"github.com/byjuliocesa/comms-hub/internal/store"
)

const usage = `uso:
  comms pair whatsapp                          mostra o QR para parear o número
  comms status                                 pareamento, dono, sistemas e fila
  comms owner <número>                         define o dono (só ele manda comandos)
  comms system add <nome> --tag <T> --url <U>  cadastra um sistema e mostra o token dele
  comms system list                            lista os sistemas
  comms system rm <nome>                       remove um sistema
  comms rule add <número> --system <S> --label <L>   mensagens desse número vão para S como [L]
  comms rule list | comms rule rm <número>
  comms news <sistema>                         quem recebe mensagens de outras pessoas ("-" desliga)
  comms serve [--listen 127.0.0.1:4420]        roda o hub e a API dos sistemas

<número>: só dígitos, com DDI (ex.: 5571999999999).
Dados ficam em $COMMS_DATA (padrão: ~/.local/share/comms-hub).`

const (
	keyOwner     = "owner"
	keyOwnerChat = "owner_chat" // endereço do dono no WhatsApp, descoberto no primeiro envio
	keyNews      = "news"
)

func dataDir() string {
	if d := os.Getenv("COMMS_DATA"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatal(err)
	}
	return filepath.Join(home, ".local", "share", "comms-hub")
}

func ensureDir() string {
	dir := dataDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Fatal(err)
	}
	return dir
}

func whatsappPath() string { return filepath.Join(ensureDir(), "whatsapp.db") }

func openWhatsApp(ctx context.Context) *channel.WhatsApp {
	w := &channel.WhatsApp{DBPath: whatsappPath()}
	if _, err := w.Open(ctx); err != nil {
		log.Fatal(err)
	}
	return w
}

func openStore() *store.Store {
	st, err := store.Open(filepath.Join(ensureDir(), "hub.db"))
	if err != nil {
		log.Fatal(err)
	}
	return st
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(2)
}

func main() {
	log.SetFlags(log.LstdFlags)
	if len(os.Args) < 2 {
		fail(usage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	args := os.Args[2:]

	switch os.Args[1] {
	case "pair":
		if len(args) != 1 || args[0] != "whatsapp" {
			fail(usage)
		}
		w := openWhatsApp(ctx)
		if w.Paired() {
			fmt.Println("Já pareado. Para parear de novo, desconecte o aparelho no celular e apague", whatsappPath())
			return
		}
		if err := w.Pair(ctx, os.Stdout, showQR); err != nil {
			log.Fatal(err)
		}
	case "status":
		status(ctx)
	case "owner":
		if len(args) != 1 || channel.Digits(args[0]) == "" {
			fail("uso: comms owner <número>")
		}
		st := openStore()
		defer st.Close()
		if err := setOwner(ctx, st, args[0]); err != nil {
			log.Fatal(err)
		}
		fmt.Println("Dono definido.")
	case "system":
		systemCmd(ctx, args)
	case "rule":
		ruleCmd(ctx, args)
	case "news":
		if len(args) != 1 {
			fail("uso: comms news <sistema>   (ou \"-\" para só guardar)")
		}
		newsCmd(ctx, args[0])
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ExitOnError)
		owner := fs.String("owner", "", "define o dono antes de rodar (mesmo que `comms owner`)")
		listen := fs.String("listen", "127.0.0.1:4420", "endereço da API dos sistemas")
		_ = fs.Parse(args)
		st := openStore()
		defer st.Close()
		if *owner != "" {
			if err := setOwner(ctx, st, *owner); err != nil {
				log.Fatal(err)
			}
		}
		serve(ctx, openWhatsApp(ctx), st, *listen)
	default:
		fail(usage)
	}
}

func status(ctx context.Context) {
	w := openWhatsApp(ctx)
	if w.Paired() {
		fmt.Println("WhatsApp: pareado")
	} else {
		fmt.Println("WhatsApp: não pareado (rode `comms pair whatsapp`)")
	}
	st := openStore()
	defer st.Close()
	owner, _ := st.Setting(ctx, keyOwner)
	if owner == "" {
		owner = "não definido (rode `comms owner <número>`)"
	}
	fmt.Println("Dono:", owner)
	news, _ := st.Setting(ctx, keyNews)
	if news == "" {
		news = "ninguém (só guardadas)"
	}
	fmt.Println("Mensagens de outras pessoas vão para:", news)
	systems, err := st.Systems(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("Sistemas:", len(systems))
	c, err := st.Counts(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Fila: %d pendentes, %d falharam\n", c.Pending, c.Failed)
}

func systemCmd(ctx context.Context, args []string) {
	if len(args) == 0 {
		fail(usage)
	}
	st := openStore()
	defer st.Close()
	switch args[0] {
	case "add":
		if len(args) < 2 {
			fail("uso: comms system add <nome> --tag <T> --url <U>")
		}
		fs := flag.NewFlagSet("system add", flag.ExitOnError)
		tag := fs.String("tag", "", "tag curta, usada como [Tag] no começo da mensagem")
		url := fs.String("url", "", "endereço onde o hub entrega as mensagens")
		_ = fs.Parse(args[2:])
		if *tag == "" || *url == "" {
			fail("uso: comms system add <nome> --tag <T> --url <U>")
		}
		token := newToken()
		if err := st.AddSystem(ctx, store.System{Name: args[1], Tag: *tag, URL: *url, Token: token}); err != nil {
			fail(err.Error())
		}
		fmt.Println("Sistema cadastrado. Token (guarde no sistema; não aparece de novo):")
		fmt.Println(token)
	case "list":
		systems, err := st.Systems(ctx)
		if err != nil {
			log.Fatal(err)
		}
		if len(systems) == 0 {
			fmt.Println("Nenhum sistema cadastrado.")
			return
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NOME\tTAG\tENDEREÇO")
		for _, s := range systems {
			fmt.Fprintf(tw, "%s\t[%s]\t%s\n", s.Name, s.Tag, s.URL)
		}
		tw.Flush()
	case "rm":
		if len(args) != 2 {
			fail("uso: comms system rm <nome>")
		}
		if err := st.RemoveSystem(ctx, args[1]); errors.Is(err, store.ErrNotFound) {
			fail("sistema não encontrado")
		} else if err != nil {
			log.Fatal(err)
		}
		if news, _ := st.Setting(ctx, keyNews); news == args[1] {
			_ = st.SetSetting(ctx, keyNews, "")
		}
		fmt.Println("Sistema removido.")
	default:
		fail(usage)
	}
}

func ruleCmd(ctx context.Context, args []string) {
	if len(args) == 0 {
		fail(usage)
	}
	st := openStore()
	defer st.Close()
	switch args[0] {
	case "add":
		if len(args) < 2 {
			fail("uso: comms rule add <número> --system <S> --label <L>")
		}
		fs := flag.NewFlagSet("rule add", flag.ExitOnError)
		sys := fs.String("system", "", "sistema que recebe")
		label := fs.String("label", "", "rótulo, vai como [L] no começo do texto")
		_ = fs.Parse(args[2:])
		if err := st.AddRule(ctx, store.Rule{Sender: args[1], System: *sys, Label: *label}); err != nil {
			fail(err.Error())
		}
		fmt.Println("Regra salva.")
	case "list":
		rules, err := st.Rules(ctx)
		if err != nil {
			log.Fatal(err)
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "REMETENTE\tSISTEMA\tRÓTULO")
		for _, r := range rules {
			fmt.Fprintf(tw, "%s\t%s\t[%s]\n", r.Sender, r.System, r.Label)
		}
		tw.Flush()
	case "rm":
		if len(args) != 2 {
			fail("uso: comms rule rm <número>")
		}
		if err := st.RemoveRule(ctx, args[1]); errors.Is(err, store.ErrNotFound) {
			fail("regra não encontrada")
		} else if err != nil {
			log.Fatal(err)
		}
		fmt.Println("Regra removida.")
	default:
		fail(usage)
	}
}

func newsCmd(ctx context.Context, name string) {
	st := openStore()
	defer st.Close()
	if name == "-" {
		name = ""
	} else {
		systems, err := st.Systems(ctx)
		if err != nil {
			log.Fatal(err)
		}
		found := false
		for _, s := range systems {
			found = found || s.Name == name
		}
		if !found {
			fail("sistema não encontrado")
		}
	}
	if err := st.SetSetting(ctx, keyNews, name); err != nil {
		log.Fatal(err)
	}
	fmt.Println("Feito.")
}

// setOwner troca o dono e esquece o endereço do anterior.
func setOwner(ctx context.Context, st *store.Store, number string) error {
	if err := st.SetSetting(ctx, keyOwner, channel.Digits(number)); err != nil {
		return err
	}
	return st.SetSetting(ctx, keyOwnerChat, "")
}

func newToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		log.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func serve(ctx context.Context, w *channel.WhatsApp, st *store.Store, listen string) {
	if !w.Paired() {
		log.Fatal("WhatsApp não pareado: rode `comms pair whatsapp` antes")
	}
	if owner, _ := st.Setting(ctx, keyOwner); owner == "" {
		log.Fatal("dono não definido: rode `comms owner <número>` antes")
	}
	go deliver.New(st).Run(ctx)

	srv := &http.Server{
		Addr:              listen,
		ReadHeaderTimeout: 5 * time.Second,
		Handler: (&api.Server{
			Store:   st,
			Channel: w,
			OwnerChat: func(ctx context.Context) (string, error) {
				return ownerChat(ctx, st, w)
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

	in := make(chan channel.Message)
	go func() {
		for m := range in {
			if err := handle(ctx, w, st, m); err != nil {
				log.Printf("mensagem não tratada: %v", err)
			}
		}
	}()
	log.Print("hub ligando")
	if err := w.Start(ctx, in); err != nil {
		log.Fatal(err)
	}
}

// ownerChat devolve o endereço do dono, perguntando ao WhatsApp na primeira vez.
func ownerChat(ctx context.Context, st *store.Store, w *channel.WhatsApp) (string, error) {
	if chat, err := st.Setting(ctx, keyOwnerChat); err != nil || chat != "" {
		return chat, err
	}
	owner, err := st.Setting(ctx, keyOwner)
	if err != nil {
		return "", err
	}
	if owner == "" {
		return "", api.ErrNoOwner
	}
	chat, err := w.Resolve(ctx, owner)
	if err != nil {
		return "", err
	}
	return chat, st.SetSetting(ctx, keyOwnerChat, chat)
}

// replier envia uma resposta do próprio hub na conversa de origem.
type replier interface {
	Send(ctx context.Context, to string, m channel.Message) (string, error)
}

// handle roteia, guarda e enfileira uma mensagem recebida. Não registra o conteúdo no log.
func handle(ctx context.Context, w replier, st *store.Store, m channel.Message) error {
	owner, err := st.Setting(ctx, keyOwner)
	if err != nil {
		return err
	}
	news, err := st.Setting(ctx, keyNews)
	if err != nil {
		return err
	}
	systems, err := st.Systems(ctx)
	if err != nil {
		return err
	}
	rules, err := st.Rules(ctx)
	if err != nil {
		return err
	}
	d := route.Decide(route.Input{
		Rules:   rules,
		Msg:     m,
		Owner:   channel.SamePhone(m.From, owner),
		Systems: systems,
		SentBy: func(id string) (string, bool) {
			sys, ok, _ := st.SentBy(ctx, id)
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
		log.Print("mensagem do dono sem destino; pedindo a tag")
		_, err = w.Send(ctx, m.Chat, channel.Message{Text: route.AskTagText(systems)})
		return err
	case d.System == "":
		log.Print("mensagem de outra pessoa guardada")
		return nil
	}
	ev := contract.FromMessage(m, d.Kind, d.Text)
	ev.Label = d.Label
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	log.Printf("mensagem (%s, por %s) para %s", d.Kind, d.Reason, d.System)
	return st.Enqueue(ctx, d.System, body)
}

func showQR(out io.Writer, code string) {
	qrterminal.GenerateHalfBlock(code, qrterminal.L, out)
}
