// Package store guarda o estado do hub num arquivo SQLite: sistemas, mensagens,
// a fila de entrega e qual sistema enviou cada mensagem.
package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/byjuliocesa/comms-hub/internal/channel"
)

var ErrNotFound = errors.New("não encontrado")

// System é um sistema cadastrado no hub.
type System struct {
	Name  string
	Tag   string // sem colchetes; a mensagem começa com [Tag]
	URL   string // onde o hub entrega as mensagens
	Token string // vale nos dois sentidos: o hub envia e o sistema apresenta
}

// Delivery é uma entrega pendente para um sistema.
type Delivery struct {
	ID       int64
	System   string
	Body     []byte
	Attempts int
}

// QueueCounts resume a fila.
type QueueCounts struct {
	Pending, Failed int
}

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS systems (
	name       TEXT PRIMARY KEY,
	tag        TEXT NOT NULL UNIQUE COLLATE NOCASE,
	url        TEXT NOT NULL,
	token      TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS sent (
	message_id TEXT PRIMARY KEY,
	system     TEXT NOT NULL,
	at         INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS messages (
	id         TEXT NOT NULL,
	channel    TEXT NOT NULL,
	sender     TEXT NOT NULL,
	chat       TEXT NOT NULL,
	text       TEXT NOT NULL,
	kind       TEXT NOT NULL,
	system     TEXT NOT NULL,
	at         INTEGER NOT NULL,
	PRIMARY KEY (channel, id)
);
CREATE TABLE IF NOT EXISTS deliveries (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	system     TEXT NOT NULL,
	body       BLOB NOT NULL,
	status     TEXT NOT NULL DEFAULT 'pending',
	attempts   INTEGER NOT NULL DEFAULT 0,
	next_at    INTEGER NOT NULL,
	last_error TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sender_rules (
	sender TEXT PRIMARY KEY,
	system TEXT NOT NULL,
	label  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS deliveries_due ON deliveries (status, next_at);
`

// Open abre (ou cria) o banco em path, legível só pelo dono.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	// Uma conexão só: o volume é pequeno e evita "database is locked".
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("criar tabelas: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

var validTag = regexp.MustCompile(`^[\p{L}\p{N}_-]{1,32}$`)

// AddSystem cadastra um sistema. Nome e tag são únicos; a tag ignora maiúsculas.
func (s *Store) AddSystem(ctx context.Context, sys System) error {
	sys.Tag = strings.Trim(strings.TrimSpace(sys.Tag), "[]")
	if !validTag.MatchString(sys.Name) {
		return fmt.Errorf("nome inválido: use letras, números, - ou _ (até 32)")
	}
	if !validTag.MatchString(sys.Tag) {
		return fmt.Errorf("tag inválida: use letras, números, - ou _ (até 32)")
	}
	if !strings.HasPrefix(sys.URL, "http://") && !strings.HasPrefix(sys.URL, "https://") {
		return fmt.Errorf("endereço inválido: precisa começar com http:// ou https://")
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO systems (name, tag, url, token, created_at) VALUES (?, ?, ?, ?, ?)`,
		sys.Name, sys.Tag, sys.URL, sys.Token, time.Now().Unix())
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return fmt.Errorf("já existe um sistema com esse nome ou essa tag")
	}
	return err
}

// RemoveSystem apaga o sistema e as entregas pendentes dele.
func (s *Store) RemoveSystem(ctx context.Context, name string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM systems WHERE name = ?`, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM deliveries WHERE system = ? AND status = 'pending'`, name)
	return err
}

// Systems lista os sistemas em ordem de nome.
func (s *Store) Systems(ctx context.Context) ([]System, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, tag, url, token FROM systems ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []System
	for rows.Next() {
		var sys System
		if err := rows.Scan(&sys.Name, &sys.Tag, &sys.URL, &sys.Token); err != nil {
			return nil, err
		}
		out = append(out, sys)
	}
	return out, rows.Err()
}

// Setting devolve o valor de key, ou "" se não houver.
func (s *Store) Setting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetSetting grava key; valor vazio apaga.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	if value == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, key)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value)
	return err
}

// RememberSent registra que a mensagem messageID, enviada pelo hub, veio de system.
// É o que faz o reply voltar ao sistema certo.
func (s *Store) RememberSent(ctx context.Context, messageID, system string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO sent (message_id, system, at) VALUES (?, ?, ?)`,
		messageID, system, time.Now().Unix())
	return err
}

// SentBy diz qual sistema enviou messageID.
func (s *Store) SentBy(ctx context.Context, messageID string) (string, bool, error) {
	var sys string
	err := s.db.QueryRowContext(ctx, `SELECT system FROM sent WHERE message_id = ?`, messageID).Scan(&sys)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return sys, err == nil, err
}

// SaveMessage guarda uma mensagem recebida, com o tipo e o sistema escolhidos pelo roteamento.
// Devolve false se ela já tinha sido guardada (o canal entregou de novo).
func (s *Store) SaveMessage(ctx context.Context, m channel.Message, kind, system string) (bool, error) {
	at := m.At
	if at.IsZero() {
		at = time.Now()
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO messages (id, channel, sender, chat, text, kind, system, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.Channel, m.From, m.Chat, m.Text, kind, system, at.Unix())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// Enqueue põe uma entrega na fila, para já.
func (s *Store) Enqueue(ctx context.Context, system string, body []byte) error {
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO deliveries (system, body, next_at, created_at) VALUES (?, ?, ?, ?)`,
		system, body, now, now)
	return err
}

// Due devolve até limit entregas pendentes cujo horário chegou, das mais antigas para as novas.
func (s *Store) Due(ctx context.Context, now time.Time, limit int) ([]Delivery, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, system, body, attempts FROM deliveries WHERE status = 'pending' AND next_at <= ? ORDER BY id LIMIT ?`,
		now.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Delivery
	for rows.Next() {
		var d Delivery
		if err := rows.Scan(&d.ID, &d.System, &d.Body, &d.Attempts); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) MarkDelivered(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE deliveries SET status = 'delivered', attempts = attempts + 1, last_error = '' WHERE id = ?`, id)
	return err
}

// MarkRetry conta a tentativa e agenda a próxima.
func (s *Store) MarkRetry(ctx context.Context, id int64, next time.Time, reason string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE deliveries SET attempts = attempts + 1, next_at = ?, last_error = ? WHERE id = ?`,
		next.Unix(), reason, id)
	return err
}

// MarkFailed desiste da entrega.
func (s *Store) MarkFailed(ctx context.Context, id int64, reason string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE deliveries SET status = 'failed', attempts = attempts + 1, last_error = ? WHERE id = ?`,
		reason, id)
	return err
}

// Counts resume a fila: pendentes e que falharam de vez.
func (s *Store) Counts(ctx context.Context) (QueueCounts, error) {
	var c QueueCounts
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(status = 'pending'), 0), COALESCE(SUM(status = 'failed'), 0) FROM deliveries`).
		Scan(&c.Pending, &c.Failed)
	return c, err
}

// SystemByToken acha o sistema dono do token, comparando em tempo constante.
func (s *Store) SystemByToken(ctx context.Context, token string) (System, bool, error) {
	systems, err := s.Systems(ctx)
	if err != nil || token == "" {
		return System{}, false, err
	}
	for _, sys := range systems {
		if subtle.ConstantTimeCompare([]byte(sys.Token), []byte(token)) == 1 {
			return sys, true, nil
		}
	}
	return System{}, false, nil
}

// Received é uma mensagem recebida, achada pelo id.
type Received struct {
	Chat, Text string
}

// MessageByID acha uma mensagem recebida pelo id do canal.
func (s *Store) MessageByID(ctx context.Context, channelName, id string) (Received, bool, error) {
	var r Received
	err := s.db.QueryRowContext(ctx, `SELECT chat, text FROM messages WHERE channel = ? AND id = ?`, channelName, id).Scan(&r.Chat, &r.Text)
	if errors.Is(err, sql.ErrNoRows) {
		return Received{}, false, nil
	}
	return r, err == nil, err
}

// Rule manda as mensagens de um remetente para um sistema, com um rótulo.
// Elas continuam sendo notícia: só o dono manda comandos.
type Rule struct {
	Sender string // número, só dígitos
	System string
	Label  string // vai como [Label] no começo do texto e no campo label do evento
}

// AddRule cria ou troca a regra de um remetente.
func (s *Store) AddRule(ctx context.Context, r Rule) error {
	r.Sender = channel.Digits(r.Sender)
	r.Label = strings.Trim(strings.TrimSpace(r.Label), "[]")
	if r.Sender == "" {
		return fmt.Errorf("número inválido")
	}
	if !validTag.MatchString(r.Label) {
		return fmt.Errorf("rótulo inválido: use letras, números, - ou _ (até 32)")
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM systems WHERE name = ?`, r.System).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("sistema %q não cadastrado", r.System)
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sender_rules (sender, system, label) VALUES (?, ?, ?)
		 ON CONFLICT(sender) DO UPDATE SET system = excluded.system, label = excluded.label`,
		r.Sender, r.System, r.Label)
	return err
}

// Rules lista as regras por remetente.
func (s *Store) Rules(ctx context.Context) ([]Rule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sender, system, label FROM sender_rules ORDER BY sender`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rule
	for rows.Next() {
		var r Rule
		if err := rows.Scan(&r.Sender, &r.System, &r.Label); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RemoveRule apaga a regra de um remetente.
func (s *Store) RemoveRule(ctx context.Context, sender string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sender_rules WHERE sender = ?`, channel.Digits(sender))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
