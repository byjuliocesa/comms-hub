// Package deliver entrega a fila do hub aos sistemas por HTTP, com novas tentativas.
package deliver

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/byjuliocesa/comms-hub/internal/contract"
	"github.com/byjuliocesa/comms-hub/internal/store"
)

// Worker lê a fila e faz POST no endereço de cada sistema.
type Worker struct {
	Store       *store.Store
	Client      *http.Client
	Interval    time.Duration // entre leituras da fila
	MaxAttempts int           // depois disso, a entrega falha de vez
	Now         func() time.Time
}

// New devolve um Worker com os valores padrão.
func New(st *store.Store) *Worker {
	return &Worker{
		Store:       st,
		Client:      &http.Client{Timeout: 10 * time.Second},
		Interval:    2 * time.Second,
		MaxAttempts: 10,
		Now:         time.Now,
	}
}

// Run entrega até ctx ser cancelado.
func (w *Worker) Run(ctx context.Context) {
	t := time.NewTicker(w.Interval)
	defer t.Stop()
	for {
		if err := w.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Printf("fila: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick tenta uma vez cada entrega que já pode sair.
func (w *Worker) Tick(ctx context.Context) error {
	due, err := w.Store.Due(ctx, w.Now(), 20)
	if err != nil || len(due) == 0 {
		return err
	}
	systems, err := w.Store.Systems(ctx, "")
	if err != nil {
		return err
	}
	byName := make(map[string]store.System, len(systems))
	for _, s := range systems {
		byName[s.Name] = s
	}
	for _, d := range due {
		sys, ok := byName[d.System]
		if !ok {
			if err := w.Store.MarkFailed(ctx, d.ID, "sistema removido"); err != nil {
				return err
			}
			continue
		}
		perr := w.post(ctx, sys, d.Body)
		switch {
		case perr == nil:
			log.Printf("entregue a %s", sys.Name)
			err = w.Store.MarkDelivered(ctx, d.ID)
		case d.Attempts+1 >= w.MaxAttempts:
			log.Printf("entrega a %s falhou de vez após %d tentativas: %v", sys.Name, d.Attempts+1, perr)
			err = w.Store.MarkFailed(ctx, d.ID, perr.Error())
		default:
			next := w.Now().Add(Backoff(d.Attempts + 1))
			log.Printf("entrega a %s falhou (%v); nova tentativa às %s", sys.Name, perr, next.Format("15:04:05"))
			err = w.Store.MarkRetry(ctx, d.ID, next, perr.Error())
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Backoff dobra a espera a cada tentativa: 5 s, 10 s, 20 s... até 10 min.
func Backoff(attempt int) time.Duration {
	d := 5 * time.Second
	for i := 1; i < attempt && d < 10*time.Minute; i++ {
		d *= 2
	}
	return min(d, 10*time.Minute)
}

func (w *Worker) post(ctx context.Context, sys store.System, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sys.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+sys.Token)
	req.Header.Set("X-Comms-Version", strconv.Itoa(contract.Version))
	resp, err := w.Client.Do(req)
	if err != nil {
		return fmt.Errorf("sem resposta: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}
