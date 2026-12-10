package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"text/tabwriter"
	"time"

	"github.com/mdp/qrterminal/v3"

	"github.com/byjuliocesa/comms-hub/internal/channel"
	"github.com/byjuliocesa/comms-hub/internal/store"
)

// historyIdle é quanto o pareamento de uma conta de arquivo espera sem chegar histórico novo
// antes de encerrar. O que chegar depois, o serviço guarda.
const historyIdle = 3 * time.Minute

func accountCmd(ctx context.Context, args []string) {
	if len(args) == 0 {
		fail(usage)
	}
	st := openStore(ctx)
	defer st.Close()
	switch args[0] {
	case "add":
		if len(args) < 2 {
			fail("uso: comms account add <conta> [--mode route|archive]")
		}
		fs := flag.NewFlagSet("account add", flag.ExitOnError)
		mode := fs.String("mode", store.ModeRoute, "route (roteia para sistemas) ou archive (só guarda)")
		_ = fs.Parse(args[2:])
		a := store.Account{Name: args[1], Mode: *mode}
		if err := st.AddAccount(ctx, a); err != nil {
			fail(err.Error())
		}
		if err := pairAccount(ctx, st, a); err != nil {
			// Conta sem número não serve: desfaz para o nome poder ser usado de novo.
			_ = st.RemoveAccount(ctx, a.Name)
			removeAccountFiles(a.Name)
			fail(err.Error())
		}
		restartService()
	case "pair":
		if len(args) != 2 {
			fail("uso: comms account pair <conta>")
		}
		a, ok, err := st.GetAccount(ctx, args[1])
		if err != nil {
			log.Fatal(err)
		}
		if !ok {
			fail("conta não encontrada")
		}
		if err := pairAccount(ctx, st, a); err != nil {
			fail(err.Error())
		}
		restartService()
	case "list":
		accs, err := st.Accounts(ctx)
		if err != nil {
			log.Fatal(err)
		}
		if len(accs) == 0 {
			fmt.Println("Nenhuma conta. Crie com `comms account add <conta>`.")
			return
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "CONTA\tMODO\tNÚMERO\tSISTEMAS\tMENSAGENS\tMINHAS")
		for _, a := range accs {
			w := openAccount(ctx, a)
			phone := w.Phone()
			if phone == "" {
				phone = "não pareada"
			}
			systems, _ := st.Systems(ctx, a.Name)
			total, mine, _ := st.MessageCount(ctx, a.Name)
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%d\n", a.Name, a.Mode, phone, len(systems), total, mine)
		}
		tw.Flush()
	case "rm":
		fs := flag.NewFlagSet("account rm", flag.ExitOnError)
		confirm := fs.Bool("confirmar", false, "confirma que o número sai do hub e as mensagens guardadas somem")
		if len(args) < 2 {
			fail("uso: comms account rm <conta> --confirmar")
		}
		_ = fs.Parse(args[2:])
		a, ok, err := st.GetAccount(ctx, args[1])
		if err != nil {
			log.Fatal(err)
		}
		if !ok {
			fail("conta não encontrada")
		}
		if !*confirm {
			total, _, _ := st.MessageCount(ctx, a.Name)
			fail(fmt.Sprintf("Isso desliga o número da conta %s no celular e apaga as %d mensagens guardadas. "+
				"Para seguir: comms account rm %s --confirmar", a.Name, total, a.Name))
		}
		if systems, _ := st.Systems(ctx, a.Name); len(systems) > 0 {
			fail(fmt.Sprintf("a conta ainda tem %d sistema(s); remova-os antes com `comms system rm`", len(systems)))
		}
		w := openAccount(ctx, a)
		if err := w.Logout(ctx); err != nil {
			fmt.Println("Não consegui desligar o aparelho pelo hub:", err)
			fmt.Println("Remova-o no celular em WhatsApp > Aparelhos conectados.")
		}
		w.Disconnect()
		if err := st.RemoveAccount(ctx, a.Name); err != nil {
			fail(err.Error())
		}
		removeAccountFiles(a.Name)
		fmt.Println("Conta removida.")
		restartService()
	default:
		fail(usage)
	}
}

func removeAccountFiles(name string) {
	for _, suf := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(accountPath(name) + suf); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("não apagou %s: %v", accountPath(name)+suf, err)
		}
	}
}

// pairAccount mostra o QR e espera o celular. Em conta de arquivo, fica ouvindo o histórico que o
// celular manda logo depois e guarda tudo, até passar historyIdle sem nada novo ou Ctrl+C.
func pairAccount(ctx context.Context, st *store.Store, a store.Account) error {
	w := openAccount(ctx, a)
	if w.Paired() {
		return fmt.Errorf("a conta %s já está pareada (número %s)", a.Name, w.Phone())
	}
	if a.Mode != store.ModeArchive {
		err := w.Pair(ctx, os.Stdout, showQR)
		w.Disconnect()
		return err
	}

	in := make(chan channel.Message, 256)
	lctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w.Listen(lctx, in)
	if err := w.Pair(ctx, os.Stdout, showQR); err != nil {
		w.Disconnect()
		return err
	}
	fmt.Println("Recebendo o histórico que o celular enviar. Pode levar alguns minutos; Ctrl+C encerra.")
	saved, last := 0, time.Now()
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case m := <-in:
			if isNew, err := st.SaveMessage(ctx, m, "archive", ""); err != nil {
				log.Printf("mensagem não guardada: %v", err)
			} else if isNew {
				saved++
			}
			last = time.Now()
		case <-tick.C:
			fmt.Printf("  %d mensagens guardadas\n", saved)
			if time.Since(last) > historyIdle {
				w.Disconnect()
				fmt.Printf("Fim: %d mensagens guardadas. O serviço segue guardando o que chegar depois.\n", saved)
				return nil
			}
		case <-ctx.Done():
			w.Disconnect()
			fmt.Printf("Interrompido: %d mensagens guardadas. O serviço segue guardando o que chegar.\n", saved)
			return nil
		}
	}
}

func showQR(out io.Writer, code string) {
	qrterminal.GenerateHalfBlock(code, qrterminal.L, out)
}
