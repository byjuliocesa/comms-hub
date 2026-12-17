// Package store guarda o estado do hub num arquivo SQLite: contas, sistemas, mensagens,
// a fila de entrega e qual sistema enviou cada mensagem.
//
// Isolamento: cada sistema, regra, mensagem e envio pertence a uma conta. Toda consulta que um
// sistema pode disparar filtra pela conta dele.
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

// Modos de conta.
const (
	ModeRoute   = "route"   // recebe do dono e de outros, roteia para sistemas e responde
	ModeArchive = "archive" // só guarda; nunca responde nem entrega a sistemas
)

// Account é um número de WhatsApp ligado ao hub.
type Account struct {
	Name string
	Mode string
}

// System é um sistema cadastrado no hub, preso a uma conta.
type System struct {
	Name    string
	Account string
	Tag     string // sem colchetes; a mensagem começa com [Tag]
	URL     string // onde o hub entrega as mensagens
	Token   string // vale nos dois sentidos: o hub envia e o sistema apresenta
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

// Rule manda as mensagens de um remetente, numa conta, para um sistema, com um rótulo.
// Elas continuam sendo notícia: só o dono manda comandos.
type Rule struct {
	Account string
	Sender  string // número, só dígitos
	System  string
	Label   string // vai como [Label] no começo do texto e no campo label do evento
}

// Contact é alguém, além do dono, a quem um sistema pode escrever primeiro. Só o dono autoriza.
type Contact struct {
	Account string
	Number  string // só dígitos, com DDI
	System  string
	Chat    string // endereço no WhatsApp; vazio até o primeiro envio
}

// Received é uma mensagem recebida, achada pelo id.
type Received struct {
	Chat, Text string
}

// Stored é uma mensagem guardada, como sai na exportação.
type Stored struct {
	ID     string    `json:"id"`
	Chat   string    `json:"chat"`
	From   string    `json:"from"`
	FromMe bool      `json:"from_me"`
	Group  bool      `json:"group"`
	Text   string    `json:"text"`
	At     time.Time `json:"at"`
}

type Store struct{ db *sql.DB }

// schemaV1 é o banco da primeira versão, sem contas. Fica aqui para a migração partir dele.
const schemaV1 = `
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
CREATE INDEX IF NOT EXISTS deliveries_due ON deliveries (status, next_at);
CREATE TABLE IF NOT EXISTS sender_rules (
	sender TEXT PRIMARY KEY,
	system TEXT NOT NULL,
	label  TEXT NOT NULL
);
`

// contactsTable é criada em qualquer versão do banco: ninguém depende dela para migrar.
const contactsTable = `
CREATE TABLE IF NOT EXISTS contacts (
	account TEXT NOT NULL,
	number  TEXT NOT NULL,
	system  TEXT NOT NULL,
	chat    TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (system, number)
);`

// LegacyAccount é a conta que recebe o que existia antes de haver contas.
const LegacyAccount = "agente"

// migrateV2 põe a conta em tudo. O que já existia fica na conta LegacyAccount.
var migrateV2 = []string{
	`CREATE TABLE accounts (
		name       TEXT PRIMARY KEY,
		mode       TEXT NOT NULL,
		created_at INTEGER NOT NULL
	)`,
	`ALTER TABLE systems ADD COLUMN account TEXT NOT NULL DEFAULT '` + LegacyAccount + `'`,
	`CREATE TABLE sent2 (
		account    TEXT NOT NULL,
		message_id TEXT NOT NULL,
		system     TEXT NOT NULL,
		at         INTEGER NOT NULL,
		PRIMARY KEY (account, message_id)
	)`,
	`INSERT INTO sent2 SELECT '` + LegacyAccount + `', message_id, system, at FROM sent`,
	`DROP TABLE sent`,
	`ALTER TABLE sent2 RENAME TO sent`,
	`CREATE TABLE messages2 (
		account TEXT NOT NULL,
		id      TEXT NOT NULL,
		channel TEXT NOT NULL,
		sender  TEXT NOT NULL,
		chat    TEXT NOT NULL,
		text    TEXT NOT NULL,
		kind    TEXT NOT NULL,
		system  TEXT NOT NULL,
		from_me INTEGER NOT NULL DEFAULT 0,
		grp     INTEGER NOT NULL DEFAULT 0,
		at      INTEGER NOT NULL,
		PRIMARY KEY (account, id)
	)`,
	`INSERT INTO messages2 (account, id, channel, sender, chat, text, kind, system, at)
	 SELECT '` + LegacyAccount + `', id, channel, sender, chat, text, kind, system, at FROM messages`,
	`DROP TABLE messages`,
	`ALTER TABLE messages2 RENAME TO messages`,
	`CREATE INDEX messages_account_at ON messages (account, at)`,
	`CREATE TABLE sender_rules2 (
		account TEXT NOT NULL,
		sender  TEXT NOT NULL,
		system  TEXT NOT NULL,
		label   TEXT NOT NULL,
		PRIMARY KEY (account, sender)
	)`,
	`INSERT INTO sender_rules2 SELECT '` + LegacyAccount + `', sender, system, label FROM sender_rules`,
	`DROP TABLE sender_rules`,
	`ALTER TABLE sender_rules2 RENAME TO sender_rules`,
	`UPDATE settings SET key = 'news:` + LegacyAccount + `' WHERE key = 'news'`,
	`PRAGMA user_version = 2`,
}

// Open abre (ou cria) o banco em path, legível só pelo dono, já na versão atual.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	// Uma conexão só: o volume é pequeno e evita "database is locked".
	db.SetMaxOpenConns(1)
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func migrate(db *sql.DB) error {
	if _, err := db.Exec(schemaV1); err != nil {
		return fmt.Errorf("criar tabelas: %w", err)
	}
	if _, err := db.Exec(contactsTable); err != nil {
		return fmt.Errorf("criar contatos: %w", err)
	}
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v >= 2 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range migrateV2 {
		if _, err := tx.Exec(q); err != nil {
			return fmt.Errorf("migrar para contas: %w", err)
		}
	}
	return tx.Commit()
}

func (s *Store) Close() error { return s.db.Close() }

var validName = regexp.MustCompile(`^[\p{L}\p{N}_-]{1,32}$`)

// ---- Contas ----

// AddAccount cria uma conta.
func (s *Store) AddAccount(ctx context.Context, a Account) error {
	if !validName.MatchString(a.Name) {
		return fmt.Errorf("nome inválido: use letras, números, - ou _ (até 32)")
	}
	if a.Mode != ModeRoute && a.Mode != ModeArchive {
		return fmt.Errorf("modo inválido: use %s ou %s", ModeRoute, ModeArchive)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO accounts (name, mode, created_at) VALUES (?, ?, ?)`,
		a.Name, a.Mode, time.Now().Unix())
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return fmt.Errorf("já existe uma conta com esse nome")
	}
	return err
}

// Accounts lista as contas em ordem de nome.
func (s *Store) Accounts(ctx context.Context) ([]Account, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, mode FROM accounts ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		var a Account
		if err := rows.Scan(&a.Name, &a.Mode); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetAccount acha uma conta pelo nome.
func (s *Store) GetAccount(ctx context.Context, name string) (Account, bool, error) {
	a := Account{Name: name}
	err := s.db.QueryRowContext(ctx, `SELECT mode FROM accounts WHERE name = ?`, name).Scan(&a.Mode)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, false, nil
	}
	return a, err == nil, err
}

// RemoveAccount apaga a conta e tudo o que é dela: mensagens, regras e envios guardados.
// Recusa se ainda houver sistema na conta.
func (s *Store) RemoveAccount(ctx context.Context, name string) error {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM systems WHERE account = ?`, name).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("a conta ainda tem %d sistema(s); remova-os antes com `comms system rm`", n)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM accounts WHERE name = ?`, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	for _, q := range []string{
		`DELETE FROM messages WHERE account = ?`,
		`DELETE FROM sender_rules WHERE account = ?`,
		`DELETE FROM contacts WHERE account = ?`,
		`DELETE FROM sent WHERE account = ?`,
		`DELETE FROM settings WHERE key IN ('news:' || ?1, 'owner_chat:' || ?1)`,
	} {
		if _, err := tx.ExecContext(ctx, q, name); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---- Sistemas ----

// AddSystem cadastra um sistema numa conta de roteamento. Nome e tag são únicos no hub;
// a tag ignora maiúsculas.
func (s *Store) AddSystem(ctx context.Context, sys System) error {
	sys.Tag = strings.Trim(strings.TrimSpace(sys.Tag), "[]")
	if !validName.MatchString(sys.Name) {
		return fmt.Errorf("nome inválido: use letras, números, - ou _ (até 32)")
	}
	if !validName.MatchString(sys.Tag) {
		return fmt.Errorf("tag inválida: use letras, números, - ou _ (até 32)")
	}
	if !strings.HasPrefix(sys.URL, "http://") && !strings.HasPrefix(sys.URL, "https://") {
		return fmt.Errorf("endereço inválido: precisa começar com http:// ou https://")
	}
	acc, ok, err := s.GetAccount(ctx, sys.Account)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("conta %q não existe", sys.Account)
	}
	if acc.Mode != ModeRoute {
		return fmt.Errorf("a conta %q é só de arquivo: não aceita sistemas", sys.Account)
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO systems (name, account, tag, url, token, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		sys.Name, sys.Account, sys.Tag, sys.URL, sys.Token, time.Now().Unix())
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return fmt.Errorf("já existe um sistema com esse nome ou essa tag")
	}
	return err
}

// RemoveSystem apaga o sistema, as regras e as entregas pendentes dele.
func (s *Store) RemoveSystem(ctx context.Context, name string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM systems WHERE name = ?`, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	for _, q := range []string{`DELETE FROM sender_rules WHERE system = ?`, `DELETE FROM contacts WHERE system = ?`} {
		if _, err := s.db.ExecContext(ctx, q, name); err != nil {
			return err
		}
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM deliveries WHERE system = ? AND status = 'pending'`, name)
	return err
}

// Systems lista os sistemas de uma conta; account vazio lista todos.
func (s *Store) Systems(ctx context.Context, account string) ([]System, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT name, account, tag, url, token FROM systems WHERE ?1 = '' OR account = ?1 ORDER BY name`,
		account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []System
	for rows.Next() {
		var sys System
		if err := rows.Scan(&sys.Name, &sys.Account, &sys.Tag, &sys.URL, &sys.Token); err != nil {
			return nil, err
		}
		out = append(out, sys)
	}
	return out, rows.Err()
}

// SystemByToken acha o sistema dono do token, comparando em tempo constante.
func (s *Store) SystemByToken(ctx context.Context, token string) (System, bool, error) {
	systems, err := s.Systems(ctx, "")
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

// ---- Configurações ----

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

// ---- Envios e mensagens ----

// RememberSent registra que a mensagem messageID, enviada pela conta, veio de system.
// É o que faz o reply voltar ao sistema certo.
func (s *Store) RememberSent(ctx context.Context, account, messageID, system string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO sent (account, message_id, system, at) VALUES (?, ?, ?, ?)`,
		account, messageID, system, time.Now().Unix())
	return err
}

// SentBy diz qual sistema enviou messageID pela conta.
func (s *Store) SentBy(ctx context.Context, account, messageID string) (string, bool, error) {
	var sys string
	err := s.db.QueryRowContext(ctx, `SELECT system FROM sent WHERE account = ? AND message_id = ?`,
		account, messageID).Scan(&sys)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return sys, err == nil, err
}

// SaveMessage guarda uma mensagem recebida pela conta m.Account, com o tipo e o sistema escolhidos
// pelo roteamento. Devolve false se ela já tinha sido guardada (o canal entregou de novo).
func (s *Store) SaveMessage(ctx context.Context, m channel.Message, kind, system string) (bool, error) {
	at := m.At
	if at.IsZero() {
		at = time.Now()
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO messages (account, id, channel, sender, chat, text, kind, system, from_me, grp, at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.Account, m.ID, m.Channel, m.From, m.Chat, m.Text, kind, system, m.FromMe, m.Group, at.Unix())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// MessageByID acha uma mensagem que a conta recebeu.
func (s *Store) MessageByID(ctx context.Context, account, id string) (Received, bool, error) {
	var r Received
	err := s.db.QueryRowContext(ctx, `SELECT chat, text FROM messages WHERE account = ? AND id = ?`,
		account, id).Scan(&r.Chat, &r.Text)
	if errors.Is(err, sql.ErrNoRows) {
		return Received{}, false, nil
	}
	return r, err == nil, err
}

// Messages percorre as mensagens guardadas de uma conta, das mais antigas para as novas.
// onlyMine fica só com as escritas pelo próprio número.
func (s *Store) Messages(ctx context.Context, account string, onlyMine bool, fn func(Stored) error) error {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, chat, sender, from_me, grp, text, at FROM messages
		 WHERE account = ? AND (? = 0 OR from_me = 1) ORDER BY at, id`, account, onlyMine)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var m Stored
		var at int64
		if err := rows.Scan(&m.ID, &m.Chat, &m.From, &m.FromMe, &m.Group, &m.Text, &at); err != nil {
			return err
		}
		m.At = time.Unix(at, 0).UTC()
		if err := fn(m); err != nil {
			return err
		}
	}
	return rows.Err()
}

// MessageCount conta as mensagens guardadas de uma conta: todas e as do próprio número.
func (s *Store) MessageCount(ctx context.Context, account string) (total, mine int, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(from_me), 0) FROM messages WHERE account = ?`, account).Scan(&total, &mine)
	return total, mine, err
}

// ---- Fila ----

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

// ---- Regras por remetente ----

// AddRule cria ou troca a regra de um remetente. A regra fica na conta do sistema.
func (s *Store) AddRule(ctx context.Context, r Rule) error {
	r.Sender = channel.Digits(r.Sender)
	r.Label = strings.Trim(strings.TrimSpace(r.Label), "[]")
	if r.Sender == "" {
		return fmt.Errorf("número inválido")
	}
	if !validName.MatchString(r.Label) {
		return fmt.Errorf("rótulo inválido: use letras, números, - ou _ (até 32)")
	}
	var account string
	err := s.db.QueryRowContext(ctx, `SELECT account FROM systems WHERE name = ?`, r.System).Scan(&account)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("sistema %q não cadastrado", r.System)
	}
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO sender_rules (account, sender, system, label) VALUES (?, ?, ?, ?)
		 ON CONFLICT(account, sender) DO UPDATE SET system = excluded.system, label = excluded.label`,
		account, r.Sender, r.System, r.Label)
	return err
}

// Rules lista as regras de uma conta; account vazio lista todas.
func (s *Store) Rules(ctx context.Context, account string) ([]Rule, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT account, sender, system, label FROM sender_rules WHERE ?1 = '' OR account = ?1 ORDER BY account, sender`,
		account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rule
	for rows.Next() {
		var r Rule
		if err := rows.Scan(&r.Account, &r.Sender, &r.System, &r.Label); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RemoveRule apaga a regra de um remetente em qualquer conta.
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

// ---- Contatos ----

// AddContact autoriza um sistema a escrever primeiro a um número, pela conta do sistema.
func (s *Store) AddContact(ctx context.Context, number, system string) error {
	number = channel.Digits(number)
	if len(number) < 10 {
		return fmt.Errorf("número inválido: use DDI e DDD, só dígitos")
	}
	var account string
	err := s.db.QueryRowContext(ctx, `SELECT account FROM systems WHERE name = ?`, system).Scan(&account)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("sistema %q não cadastrado", system)
	}
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO contacts (account, number, system) VALUES (?, ?, ?) ON CONFLICT(system, number) DO NOTHING`,
		account, number, system)
	return err
}

// Contacts lista os contatos de um sistema; system vazio lista todos.
func (s *Store) Contacts(ctx context.Context, system string) ([]Contact, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT account, number, system, chat FROM contacts WHERE ?1 = '' OR system = ?1 ORDER BY system, number`, system)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Contact
	for rows.Next() {
		var c Contact
		if err := rows.Scan(&c.Account, &c.Number, &c.System, &c.Chat); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetContactChat guarda o endereço que o WhatsApp deu ao contato.
func (s *Store) SetContactChat(ctx context.Context, c Contact, chat string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE contacts SET chat = ? WHERE system = ? AND number = ?`, chat, c.System, c.Number)
	return err
}

// RemoveContact tira a autorização de um número, em todos os sistemas.
func (s *Store) RemoveContact(ctx context.Context, number string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM contacts WHERE number = ?`, channel.Digits(number))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
