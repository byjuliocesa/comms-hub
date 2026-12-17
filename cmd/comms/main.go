// Comando comms: liga números de WhatsApp ao hub, cadastra sistemas e roda o hub.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/byjuliocesa/comms-hub/internal/channel"
	"github.com/byjuliocesa/comms-hub/internal/store"
)

const usage = `uso:
  comms status                                   contas, dono, sistemas e fila

  comms account add <conta> [--mode route|archive]   liga um número (mostra o QR)
  comms account list                             contas, números e quantas mensagens guardaram
  comms account pair <conta>                     pareia de novo uma conta já criada
  comms account rm <conta> --confirmar           desliga o número e apaga tudo da conta

  comms owner <número>                           define o dono (só ele manda comandos)
  comms system add <nome> --account <conta> --tag <T> --url <U>   cadastra um sistema e mostra o token
  comms system list | comms system rm <nome>
  comms rule add <número> --system <S> --label <L>   mensagens desse número vão para S como [L]
  comms rule list | comms rule rm <número>
  comms contact add <número> --system <S>        deixa S escrever primeiro a esse número
  comms contact list | comms contact rm <número>
  comms news <conta> <sistema>                   quem recebe mensagens de outras pessoas ("-" desliga)
  comms export <conta> [--minhas]                mensagens guardadas, uma por linha em JSON

  comms serve [--listen 127.0.0.1:4420]          roda o hub e a API dos sistemas
  comms version                                  versão instalada ("dev" se compilada do código)

Modos de conta:
  route    o hub roteia: o dono fala com sistemas pela tag ou pelo reply. Aceita sistemas.
  archive  o hub só guarda o que passa pelo número, com o histórico. Nunca responde, nunca
           entrega a sistemas, e nenhum sistema enxerga essas mensagens.

<número>: só dígitos, com DDI (ex.: 5571999999999).
Dados ficam em $COMMS_DATA (padrão: ~/.local/share/comms-hub), legíveis só pelo dono.`

// version é preenchida pela release.
var version = "dev"

const (
	keyOwner     = "owner"
	keyOwnerChat = "owner_chat:" // + conta: endereço do dono nela, descoberto no primeiro envio
	keyNews      = "news:"       // + conta: sistema que recebe as mensagens de outras pessoas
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

func ensureDir(parts ...string) string {
	dir := filepath.Join(append([]string{dataDir()}, parts...)...)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Fatal(err)
	}
	return dir
}

// accountPath é o arquivo com as chaves do número da conta.
func accountPath(name string) string { return filepath.Join(ensureDir("accounts"), name+".db") }

func openAccount(ctx context.Context, a store.Account) *channel.WhatsApp {
	w, err := tryOpenAccount(ctx, a)
	if err != nil {
		log.Fatal(err)
	}
	return w
}

// tryOpenAccount abre a conta sem encerrar o programa: em listagens, uma conta ocupada
// não pode esconder as outras.
func tryOpenAccount(ctx context.Context, a store.Account) (*channel.WhatsApp, error) {
	w := &channel.WhatsApp{DBPath: accountPath(a.Name), Account: a.Name, Archive: a.Mode == store.ModeArchive}
	_, err := w.Open(ctx)
	return w, err
}

// phoneOf descreve o número da conta para listagens.
func phoneOf(ctx context.Context, a store.Account) string {
	w, err := tryOpenAccount(ctx, a)
	switch {
	case err != nil:
		return "ocupada, tente de novo"
	case w.Paired():
		return w.Phone()
	default:
		return "não pareada"
	}
}

// openStore abre o banco e traz o número da versão sem contas para a conta "agente".
func openStore(ctx context.Context) *store.Store {
	st, err := store.Open(filepath.Join(ensureDir(), "hub.db"))
	if err != nil {
		log.Fatal(err)
	}
	if err := adoptLegacy(ctx, st); err != nil {
		log.Fatal(err)
	}
	return st
}

func adoptLegacy(ctx context.Context, st *store.Store) error {
	old := filepath.Join(dataDir(), "whatsapp.db")
	if _, err := os.Stat(old); err != nil {
		return nil
	}
	if _, ok, err := st.GetAccount(ctx, store.LegacyAccount); err != nil || ok {
		return err
	}
	for _, suf := range []string{"", "-wal", "-shm"} {
		if err := os.Rename(old+suf, accountPath(store.LegacyAccount)+suf); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	log.Printf("número da versão anterior movido para a conta %q", store.LegacyAccount)
	return st.AddAccount(ctx, store.Account{Name: store.LegacyAccount, Mode: store.ModeRoute})
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		fail(usage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	args := os.Args[2:]

	switch os.Args[1] {
	case "version":
		fmt.Println(version)
	case "status":
		status(ctx)
	case "account":
		accountCmd(ctx, args)
	case "owner":
		if len(args) != 1 || channel.Digits(args[0]) == "" {
			fail("uso: comms owner <número>")
		}
		st := openStore(ctx)
		defer st.Close()
		if err := setOwner(ctx, st, args[0]); err != nil {
			log.Fatal(err)
		}
		fmt.Println("Dono definido.")
	case "system":
		systemCmd(ctx, args)
	case "rule":
		ruleCmd(ctx, args)
	case "contact":
		contactCmd(ctx, args)
	case "news":
		if len(args) != 2 {
			fail("uso: comms news <conta> <sistema>   (\"-\" no lugar do sistema só guarda)")
		}
		newsCmd(ctx, args[0], args[1])
	case "export":
		exportCmd(ctx, args)
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ExitOnError)
		owner := fs.String("owner", "", "define o dono antes de rodar (mesmo que `comms owner`)")
		listen := fs.String("listen", "127.0.0.1:4420", "endereço da API dos sistemas")
		_ = fs.Parse(args)
		st := openStore(ctx)
		defer st.Close()
		if *owner != "" {
			if err := setOwner(ctx, st, *owner); err != nil {
				log.Fatal(err)
			}
		}
		serve(ctx, st, *listen)
	default:
		fail(usage)
	}
}

func status(ctx context.Context) {
	st := openStore(ctx)
	defer st.Close()
	owner, _ := st.Setting(ctx, keyOwner)
	if owner == "" {
		owner = "não definido (rode `comms owner <número>`)"
	}
	fmt.Println("Dono:", owner)
	accs, err := st.Accounts(ctx)
	if err != nil {
		log.Fatal(err)
	}
	if len(accs) == 0 {
		fmt.Println("Contas: nenhuma (rode `comms account add <conta>`)")
	}
	for _, a := range accs {
		line := fmt.Sprintf("Conta %s (%s): número %s", a.Name, a.Mode, phoneOf(ctx, a))
		if a.Mode == store.ModeRoute {
			news, _ := st.Setting(ctx, keyNews+a.Name)
			if news == "" {
				news = "ninguém"
			}
			line += "; mensagens de outros vão para " + news
		}
		fmt.Println(line)
	}
	systems, err := st.Systems(ctx, "")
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

// setOwner troca o dono e esquece o endereço do anterior em todas as contas.
func setOwner(ctx context.Context, st *store.Store, number string) error {
	if err := st.SetSetting(ctx, keyOwner, channel.Digits(number)); err != nil {
		return err
	}
	accs, err := st.Accounts(ctx)
	if err != nil {
		return err
	}
	for _, a := range accs {
		if err := st.SetSetting(ctx, keyOwnerChat+a.Name, ""); err != nil {
			return err
		}
	}
	return nil
}

func systemCmd(ctx context.Context, args []string) {
	if len(args) == 0 {
		fail(usage)
	}
	st := openStore(ctx)
	defer st.Close()
	switch args[0] {
	case "add":
		const u = "uso: comms system add <nome> --account <conta> --tag <T> --url <U>"
		if len(args) < 2 {
			fail(u)
		}
		fs := flag.NewFlagSet("system add", flag.ExitOnError)
		account := fs.String("account", "", "conta de roteamento por onde o sistema fala (padrão: a única que houver)")
		tag := fs.String("tag", "", "tag curta, usada como [Tag] no começo da mensagem")
		url := fs.String("url", "", "endereço onde o hub entrega as mensagens")
		_ = fs.Parse(args[2:])
		if *tag == "" || *url == "" {
			fail(u)
		}
		if *account == "" {
			*account = onlyRouteAccount(ctx, st)
		}
		token := newToken()
		if err := st.AddSystem(ctx, store.System{Name: args[1], Account: *account, Tag: *tag, URL: *url, Token: token}); err != nil {
			fail(err.Error())
		}
		fmt.Println("Sistema cadastrado. Token (guarde no sistema; não aparece de novo):")
		fmt.Println(token)
		restartHint()
	case "list":
		systems, err := st.Systems(ctx, "")
		if err != nil {
			log.Fatal(err)
		}
		if len(systems) == 0 {
			fmt.Println("Nenhum sistema cadastrado.")
			return
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NOME\tCONTA\tTAG\tENDEREÇO")
		for _, s := range systems {
			fmt.Fprintf(tw, "%s\t%s\t[%s]\t%s\n", s.Name, s.Account, s.Tag, s.URL)
		}
		tw.Flush()
	case "rm":
		if len(args) != 2 {
			fail("uso: comms system rm <nome>")
		}
		systems, _ := st.Systems(ctx, "")
		if err := st.RemoveSystem(ctx, args[1]); errors.Is(err, store.ErrNotFound) {
			fail("sistema não encontrado")
		} else if err != nil {
			log.Fatal(err)
		}
		for _, s := range systems {
			if news, _ := st.Setting(ctx, keyNews+s.Account); s.Name == args[1] && news == args[1] {
				_ = st.SetSetting(ctx, keyNews+s.Account, "")
			}
		}
		fmt.Println("Sistema removido.")
	default:
		fail(usage)
	}
}

// onlyRouteAccount devolve a única conta de roteamento, ou pede --account.
func onlyRouteAccount(ctx context.Context, st *store.Store) string {
	accs, err := st.Accounts(ctx)
	if err != nil {
		log.Fatal(err)
	}
	var route []string
	for _, a := range accs {
		if a.Mode == store.ModeRoute {
			route = append(route, a.Name)
		}
	}
	if len(route) != 1 {
		fail("diga a conta com --account (contas de roteamento: " + strings.Join(route, ", ") + ")")
	}
	return route[0]
}

func contactCmd(ctx context.Context, args []string) {
	if len(args) == 0 {
		fail(usage)
	}
	st := openStore(ctx)
	defer st.Close()
	switch args[0] {
	case "add":
		if len(args) < 2 {
			fail("uso: comms contact add <número> --system <S>")
		}
		fs := flag.NewFlagSet("contact add", flag.ExitOnError)
		sys := fs.String("system", "", "sistema que pode escrever a esse número")
		_ = fs.Parse(args[2:])
		if err := st.AddContact(ctx, args[1], *sys); err != nil {
			fail(err.Error())
		}
		fmt.Println("Contato autorizado.")
	case "list":
		contacts, err := st.Contacts(ctx, "")
		if err != nil {
			log.Fatal(err)
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "CONTA\tNÚMERO\tSISTEMA")
		for _, c := range contacts {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", c.Account, c.Number, c.System)
		}
		tw.Flush()
	case "rm":
		if len(args) != 2 {
			fail("uso: comms contact rm <número>")
		}
		if err := st.RemoveContact(ctx, args[1]); errors.Is(err, store.ErrNotFound) {
			fail("contato não encontrado")
		} else if err != nil {
			log.Fatal(err)
		}
		fmt.Println("Contato removido.")
	default:
		fail(usage)
	}
}

func ruleCmd(ctx context.Context, args []string) {
	if len(args) == 0 {
		fail(usage)
	}
	st := openStore(ctx)
	defer st.Close()
	switch args[0] {
	case "add":
		if len(args) < 2 {
			fail("uso: comms rule add <número> --system <S> --label <L>")
		}
		fs := flag.NewFlagSet("rule add", flag.ExitOnError)
		sys := fs.String("system", "", "sistema que recebe; a regra vale na conta dele")
		label := fs.String("label", "", "rótulo, vai como [L] no começo do texto")
		_ = fs.Parse(args[2:])
		if err := st.AddRule(ctx, store.Rule{Sender: args[1], System: *sys, Label: *label}); err != nil {
			fail(err.Error())
		}
		fmt.Println("Regra salva.")
	case "list":
		rules, err := st.Rules(ctx, "")
		if err != nil {
			log.Fatal(err)
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "CONTA\tREMETENTE\tSISTEMA\tRÓTULO")
		for _, r := range rules {
			fmt.Fprintf(tw, "%s\t%s\t%s\t[%s]\n", r.Account, r.Sender, r.System, r.Label)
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

func newsCmd(ctx context.Context, account, name string) {
	st := openStore(ctx)
	defer st.Close()
	acc, ok, err := st.GetAccount(ctx, account)
	if err != nil {
		log.Fatal(err)
	}
	if !ok || acc.Mode != store.ModeRoute {
		fail("conta de roteamento não encontrada")
	}
	if name == "-" {
		name = ""
	} else {
		systems, err := st.Systems(ctx, account)
		if err != nil {
			log.Fatal(err)
		}
		found := false
		for _, s := range systems {
			found = found || s.Name == name
		}
		if !found {
			fail("sistema não encontrado nesta conta")
		}
	}
	if err := st.SetSetting(ctx, keyNews+account, name); err != nil {
		log.Fatal(err)
	}
	fmt.Println("Feito.")
}

func exportCmd(ctx context.Context, args []string) {
	if len(args) == 0 {
		fail("uso: comms export <conta> [--minhas]")
	}
	fs := flag.NewFlagSet("export", flag.ExitOnError)
	mine := fs.Bool("minhas", false, "só as mensagens escritas pelo próprio número")
	_ = fs.Parse(args[1:])
	st := openStore(ctx)
	defer st.Close()
	if _, ok, err := st.GetAccount(ctx, args[0]); err != nil || !ok {
		fail("conta não encontrada")
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	if err := st.Messages(ctx, args[0], *mine, func(m store.Stored) error { return enc.Encode(m) }); err != nil {
		log.Fatal(err)
	}
}

func newToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		log.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// restartService reinicia o serviço do hub, se ele estiver rodando, para ele ver a mudança.
func restartService() {
	if exec.Command("systemctl", "--user", "is-active", "--quiet", "comms-hub").Run() != nil {
		return
	}
	if err := exec.Command("systemctl", "--user", "restart", "comms-hub").Run(); err != nil {
		fmt.Println("Não consegui reiniciar o serviço; rode: systemctl --user restart comms-hub")
		return
	}
	fmt.Println("Serviço do hub reiniciado.")
}

func restartHint() {
	if exec.Command("systemctl", "--user", "is-active", "--quiet", "comms-hub").Run() == nil {
		fmt.Println("O serviço já está rodando: a mudança vale na hora para roteamento e API.")
	}
}
