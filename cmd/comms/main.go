// Comando comms: pareia o WhatsApp, mostra o estado e roda o canal com eco.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/mdp/qrterminal/v3"

	"github.com/byjuliocesa/comms-hub/internal/channel"
)

const usage = `uso:
  comms pair whatsapp            mostra o QR para parear o número
  comms status                   mostra se o WhatsApp está pareado
  comms serve --owner <número>   roda o canal; responde ao dono com o próprio texto (eco)

<número>: só dígitos, com DDI (ex.: 5571999999999).
Dados ficam em $COMMS_DATA (padrão: ~/.local/share/comms-hub).`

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

func openWhatsApp(ctx context.Context) *channel.WhatsApp {
	dir := dataDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Fatal(err)
	}
	w := &channel.WhatsApp{DBPath: filepath.Join(dir, "whatsapp.db")}
	if _, err := w.Open(ctx); err != nil {
		log.Fatal(err)
	}
	return w
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch os.Args[1] {
	case "pair":
		if len(os.Args) != 3 || os.Args[2] != "whatsapp" {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		w := openWhatsApp(ctx)
		if w.Paired() {
			fmt.Println("Já pareado. Para parear de novo, apague", dataDir())
			return
		}
		if err := w.Pair(ctx, os.Stdout, showQR); err != nil {
			log.Fatal(err)
		}
	case "status":
		w := openWhatsApp(ctx)
		if w.Paired() {
			fmt.Println("WhatsApp: pareado")
		} else {
			fmt.Println("WhatsApp: não pareado (rode `comms pair whatsapp`)")
		}
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ExitOnError)
		owner := fs.String("owner", "", "número do dono, só dígitos com DDI")
		_ = fs.Parse(os.Args[2:])
		if channel.Digits(*owner) == "" {
			fmt.Fprintln(os.Stderr, "falta --owner")
			os.Exit(2)
		}
		serve(ctx, openWhatsApp(ctx), channel.Digits(*owner))
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
}

func serve(ctx context.Context, w *channel.WhatsApp, owner string) {
	in := make(chan channel.Message)
	go func() {
		for m := range in {
			if !channel.SamePhone(m.From, owner) {
				log.Print("mensagem recebida de outra pessoa; ignorada nesta etapa")
				continue
			}
			log.Print("mensagem recebida do dono")
			if _, err := w.Send(ctx, m.Chat, channel.Message{Text: m.Text}); err != nil {
				log.Printf("eco falhou: %v", err)
				continue
			}
			log.Print("eco enviado")
		}
	}()
	if !w.Paired() {
		log.Fatal("WhatsApp não pareado: rode `comms pair whatsapp` antes")
	}
	log.Print("canal WhatsApp ligando")
	if err := w.Start(ctx, in); err != nil {
		log.Fatal(err)
	}
}

func showQR(out io.Writer, code string) {
	qrterminal.GenerateHalfBlock(code, qrterminal.L, out)
}
