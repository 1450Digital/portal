package relay

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/1450digital/portal/internal/relayproto"

	_ "modernc.org/sqlite" // pure-Go driver: keeps CGO_ENABLED=0 builds
)

// Storage errors.
var (
	ErrExists   = errors.New("relay: already exists")
	ErrConflict = errors.New("relay: sequence already taken")
	ErrNotFound = errors.New("relay: not found")
)

// VaultInfo is a vault and the seq of its newest log entry.
type VaultInfo struct {
	VaultID string `json:"vault_id"`
	Head    uint64 `json:"head"`
	Owner   string `json:"owner,omitempty"` // set for a vault shared by another account
}

// Store persists opaque, already-verified records. Links, grants and entries
// are stored as the JSON the client sent; the relay never needs to query
// inside them. SQLite now; Postgres for the hosted relay later.
type Store interface {
	CreateAccount(ctx context.Context, account string, genesis []byte) error
	// PutInbox stores sealed messages from one account for devices of
	// another, or fails with ErrLimit if the recipient's inbox is full.
	PutInbox(ctx context.Context, from, to string, items []relayproto.InboxItem, now time.Time) error
	// Inbox lists the messages waiting for a device.
	Inbox(ctx context.Context, account, device string, now time.Time) ([]relayproto.InboxItem, error)
	DeleteInbox(ctx context.Context, account, device string, id int64) error
	// CreateTicket stores a one-time invite ticket (its hash) that account
	// issued. It fails with ErrLimit past MaxTickets live tickets.
	CreateTicket(ctx context.Context, account string, hash []byte, expires time.Time) error
	// CreateAccountWithTicket creates an account and uses up the ticket,
	// or fails with ErrNotFound if there is no live ticket with that hash.
	CreateAccountWithTicket(ctx context.Context, account string, genesis, ticket []byte, now time.Time) error
	ChainLinks(ctx context.Context, account string) ([][]byte, error)
	AppendLink(ctx context.Context, account string, seq uint64, link []byte) error

	CreateVault(ctx context.Context, account, vault string) error
	VaultExists(ctx context.Context, account, vault string) (bool, error)
	// VaultTaken reports whether another account has a vault with this ID.
	VaultTaken(ctx context.Context, account, vault string) (bool, error)
	Vaults(ctx context.Context, account string) ([]VaultInfo, error)

	// SetMembers replaces the other accounts that may use an owner's vault,
	// and which of them are admins.
	SetMembers(ctx context.Context, owner, vault string, accounts, admins []string) error
	Members(ctx context.Context, owner, vault string) ([]string, error)
	Admins(ctx context.Context, owner, vault string) ([]string, error)
	// Shared lists the vaults of other accounts that account is a member of.
	Shared(ctx context.Context, account string) ([]VaultInfo, error)
	// Peers lists the accounts that share a vault with account, either way.
	Peers(ctx context.Context, account string) ([]string, error)

	PutGrant(ctx context.Context, account, vault string, epoch uint64, recipient string, grant []byte) error
	Grants(ctx context.Context, account, vault, recipient string) ([][]byte, error)

	AppendEntry(ctx context.Context, account, vault string, seq uint64, entry []byte) error
	LastEntry(ctx context.Context, account, vault string) ([]byte, error)
	Entries(ctx context.Context, account, vault string, after uint64, limit int) ([][]byte, error)

	// PutReceipt stores a device's head receipt unless it already has one
	// with a higher seq (ErrConflict).
	PutReceipt(ctx context.Context, account, vault, device string, seq uint64, receipt []byte) error
	Receipts(ctx context.Context, account, vault string) ([][]byte, error)

	Close() error
}

const schema = `
CREATE TABLE IF NOT EXISTS accounts (
	id         TEXT PRIMARY KEY,
	created_at INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE TABLE IF NOT EXISTS inbox (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	account_id TEXT    NOT NULL REFERENCES accounts(id),
	device_id  TEXT    NOT NULL,
	from_id    TEXT    NOT NULL,
	data       BLOB    NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS inbox_device ON inbox (account_id, device_id);
CREATE TABLE IF NOT EXISTS invite_tickets (
	hash       BLOB PRIMARY KEY,
	account_id TEXT NOT NULL REFERENCES accounts(id),
	expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS chain_links (
	account_id TEXT    NOT NULL REFERENCES accounts(id),
	seq        INTEGER NOT NULL,
	data       BLOB    NOT NULL,
	PRIMARY KEY (account_id, seq)
);
CREATE TABLE IF NOT EXISTS vaults (
	account_id TEXT NOT NULL REFERENCES accounts(id),
	vault_id   TEXT NOT NULL,
	created_at INTEGER NOT NULL DEFAULT (unixepoch()),
	PRIMARY KEY (account_id, vault_id)
);
CREATE TABLE IF NOT EXISTS grants (
	account_id   TEXT    NOT NULL,
	vault_id     TEXT    NOT NULL,
	epoch        INTEGER NOT NULL,
	recipient_id TEXT    NOT NULL,
	data         BLOB    NOT NULL,
	PRIMARY KEY (account_id, vault_id, epoch, recipient_id),
	FOREIGN KEY (account_id, vault_id) REFERENCES vaults(account_id, vault_id)
);
CREATE TABLE IF NOT EXISTS head_receipts (
	account_id TEXT    NOT NULL,
	vault_id   TEXT    NOT NULL,
	device_id  TEXT    NOT NULL,
	seq        INTEGER NOT NULL,
	data       BLOB    NOT NULL,
	PRIMARY KEY (account_id, vault_id, device_id),
	FOREIGN KEY (account_id, vault_id) REFERENCES vaults(account_id, vault_id)
);
CREATE TABLE IF NOT EXISTS vault_members (
	account_id TEXT NOT NULL,
	vault_id   TEXT NOT NULL,
	member_id  TEXT NOT NULL REFERENCES accounts(id),
	PRIMARY KEY (account_id, vault_id, member_id),
	FOREIGN KEY (account_id, vault_id) REFERENCES vaults(account_id, vault_id)
);
CREATE INDEX IF NOT EXISTS vault_members_member ON vault_members (member_id);
CREATE TABLE IF NOT EXISTS vault_admins (
	account_id TEXT NOT NULL,
	vault_id   TEXT NOT NULL,
	admin_id   TEXT NOT NULL,
	PRIMARY KEY (account_id, vault_id, admin_id),
	FOREIGN KEY (account_id, vault_id, admin_id) REFERENCES vault_members(account_id, vault_id, member_id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS log_entries (
	account_id TEXT    NOT NULL,
	vault_id   TEXT    NOT NULL,
	seq        INTEGER NOT NULL,
	data       BLOB    NOT NULL,
	PRIMARY KEY (account_id, vault_id, seq),
	FOREIGN KEY (account_id, vault_id) REFERENCES vaults(account_id, vault_id)
);
`

// SQLite is the self-host and dev-mode store.
type SQLite struct{ db *sql.DB }

// OpenSQLite opens (creating if needed) the database at path. The file is
// created 0600 in a 0700 directory: it holds only ciphertext, but also
// device names and access patterns.
func OpenSQLite(path string) (*SQLite, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("relay: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("relay: %w", err)
	}
	f.Close()

	q := url.Values{}
	for _, p := range []string{"busy_timeout(5000)", "journal_mode(WAL)", "foreign_keys(1)", "synchronous(NORMAL)"} {
		q.Add("_pragma", p)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("relay: %w", err)
	}
	// One connection serialises writes; plenty for dev and small self-hosts.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("relay: migrating schema: %w", err)
	}
	return &SQLite{db: db}, nil
}

func (s *SQLite) Close() error { return s.db.Close() }

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func (s *SQLite) CreateAccount(ctx context.Context, account string, genesis []byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO accounts (id) VALUES (?)`, account); err != nil {
		if isUnique(err) {
			return ErrExists
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO chain_links (account_id, seq, data) VALUES (?, 0, ?)`, account, genesis); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLite) PutInbox(ctx context.Context, from, to string, items []relayproto.InboxItem, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM inbox WHERE expires_at <= ?`, now.Unix()); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM inbox WHERE account_id = ?`, to).Scan(&n); err != nil {
		return err
	}
	if n+len(items) > relayproto.MaxInbox {
		return ErrLimit
	}
	for _, it := range items {
		if _, err := tx.ExecContext(ctx, `INSERT INTO inbox (account_id, device_id, from_id, data, expires_at) VALUES (?, ?, ?, ?, ?)`,
			to, it.Device, from, it.Data, now.Add(relayproto.InboxTTL).Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *SQLite) Inbox(ctx context.Context, account, device string, now time.Time) ([]relayproto.InboxItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, from_id, data FROM inbox WHERE account_id = ? AND device_id = ? AND expires_at > ? ORDER BY id`, account, device, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []relayproto.InboxItem
	for rows.Next() {
		var it relayproto.InboxItem
		if err := rows.Scan(&it.ID, &it.From, &it.Data); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *SQLite) DeleteInbox(ctx context.Context, account, device string, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM inbox WHERE account_id = ? AND device_id = ? AND id = ?`, account, device, id)
	return err
}

// MaxTickets is how many unused invite tickets an account may hold.
const MaxTickets = 20

// ErrLimit: too many of something.
var ErrLimit = errors.New("relay: limit reached")

func (s *SQLite) CreateTicket(ctx context.Context, account string, hash []byte, expires time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx, `DELETE FROM invite_tickets WHERE expires_at <= ?`, now); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM invite_tickets WHERE account_id = ?`, account).Scan(&n); err != nil {
		return err
	}
	if n >= MaxTickets {
		return ErrLimit
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO invite_tickets (hash, account_id, expires_at) VALUES (?, ?, ?)`, hash, account, expires.Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLite) CreateAccountWithTicket(ctx context.Context, account string, genesis, ticket []byte, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM invite_tickets WHERE hash = ? AND expires_at > ?`, ticket, now.Unix())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO accounts (id) VALUES (?)`, account); err != nil {
		if isUnique(err) {
			return ErrExists
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO chain_links (account_id, seq, data) VALUES (?, 0, ?)`, account, genesis); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLite) ChainLinks(ctx context.Context, account string) ([][]byte, error) {
	out, err := s.blobs(ctx, `SELECT data FROM chain_links WHERE account_id = ? ORDER BY seq`, account)
	if err == nil && len(out) == 0 {
		return nil, ErrNotFound
	}
	return out, err
}

func (s *SQLite) AppendLink(ctx context.Context, account string, seq uint64, link []byte) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chain_links (account_id, seq, data) VALUES (?, ?, ?)`, account, int64(seq), link)
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

func (s *SQLite) CreateVault(ctx context.Context, account, vault string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO vaults (account_id, vault_id) VALUES (?, ?)`, account, vault)
	if isUnique(err) {
		return ErrExists
	}
	return err
}

func (s *SQLite) VaultExists(ctx context.Context, account, vault string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM vaults WHERE account_id = ? AND vault_id = ?`, account, vault).Scan(&n)
	return n > 0, err
}

func (s *SQLite) VaultTaken(ctx context.Context, account, vault string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM vaults WHERE vault_id = ? AND account_id != ?`, vault, account).Scan(&n)
	return n > 0, err
}

func (s *SQLite) Vaults(ctx context.Context, account string) ([]VaultInfo, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT v.vault_id, COALESCE(MAX(e.seq), 0)
		FROM vaults v LEFT JOIN log_entries e
		  ON e.account_id = v.account_id AND e.vault_id = v.vault_id
		WHERE v.account_id = ?
		GROUP BY v.vault_id ORDER BY v.created_at, v.vault_id`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VaultInfo{}
	for rows.Next() {
		var v VaultInfo
		var head int64
		if err := rows.Scan(&v.VaultID, &head); err != nil {
			return nil, err
		}
		v.Head = uint64(head)
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *SQLite) SetMembers(ctx context.Context, owner, vault string, accounts, admins []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM vault_admins WHERE account_id = ? AND vault_id = ?`, owner, vault); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM vault_members WHERE account_id = ? AND vault_id = ?`, owner, vault); err != nil {
		return err
	}
	for _, a := range accounts {
		if _, err := tx.ExecContext(ctx, `INSERT INTO vault_members (account_id, vault_id, member_id) VALUES (?, ?, ?)`, owner, vault, a); err != nil {
			if strings.Contains(err.Error(), "FOREIGN KEY") {
				return ErrNotFound
			}
			return err
		}
	}
	for _, a := range admins {
		if _, err := tx.ExecContext(ctx, `INSERT INTO vault_admins (account_id, vault_id, admin_id) VALUES (?, ?, ?)`, owner, vault, a); err != nil {
			if strings.Contains(err.Error(), "FOREIGN KEY") {
				return ErrNotFound
			}
			return err
		}
	}
	return tx.Commit()
}

func (s *SQLite) Admins(ctx context.Context, owner, vault string) ([]string, error) {
	return s.strings(ctx, `SELECT admin_id FROM vault_admins WHERE account_id = ? AND vault_id = ? ORDER BY admin_id`, owner, vault)
}

func (s *SQLite) Members(ctx context.Context, owner, vault string) ([]string, error) {
	return s.strings(ctx, `SELECT member_id FROM vault_members WHERE account_id = ? AND vault_id = ? ORDER BY member_id`, owner, vault)
}

func (s *SQLite) Peers(ctx context.Context, account string) ([]string, error) {
	return s.strings(ctx, `
		SELECT member_id FROM vault_members WHERE account_id = ?
		UNION SELECT account_id FROM vault_members WHERE member_id = ?
		UNION SELECT o.member_id FROM vault_members m JOIN vault_members o
		  ON o.account_id = m.account_id AND o.vault_id = m.vault_id
		  WHERE m.member_id = ? AND o.member_id != ?`, account, account, account, account)
}

func (s *SQLite) Shared(ctx context.Context, account string) ([]VaultInfo, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.account_id, m.vault_id, COALESCE(MAX(e.seq), 0)
		FROM vault_members m LEFT JOIN log_entries e
		  ON e.account_id = m.account_id AND e.vault_id = m.vault_id
		WHERE m.member_id = ?
		GROUP BY m.account_id, m.vault_id ORDER BY m.account_id, m.vault_id`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VaultInfo{}
	for rows.Next() {
		var v VaultInfo
		var head int64
		if err := rows.Scan(&v.Owner, &v.VaultID, &head); err != nil {
			return nil, err
		}
		v.Head = uint64(head)
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *SQLite) strings(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *SQLite) PutGrant(ctx context.Context, account, vault string, epoch uint64, recipient string, grant []byte) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO grants (account_id, vault_id, epoch, recipient_id, data) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (account_id, vault_id, epoch, recipient_id) DO UPDATE SET data = excluded.data`,
		account, vault, int64(epoch), recipient, grant)
	return err
}

func (s *SQLite) Grants(ctx context.Context, account, vault, recipient string) ([][]byte, error) {
	return s.blobs(ctx, `SELECT data FROM grants WHERE account_id = ? AND vault_id = ? AND recipient_id = ? ORDER BY epoch`,
		account, vault, recipient)
}

func (s *SQLite) AppendEntry(ctx context.Context, account, vault string, seq uint64, entry []byte) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO log_entries (account_id, vault_id, seq, data) VALUES (?, ?, ?, ?)`,
		account, vault, int64(seq), entry)
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

func (s *SQLite) LastEntry(ctx context.Context, account, vault string) ([]byte, error) {
	var b []byte
	err := s.db.QueryRowContext(ctx, `SELECT data FROM log_entries WHERE account_id = ? AND vault_id = ? ORDER BY seq DESC LIMIT 1`,
		account, vault).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return b, err
}

func (s *SQLite) Entries(ctx context.Context, account, vault string, after uint64, limit int) ([][]byte, error) {
	return s.blobs(ctx, `SELECT data FROM log_entries WHERE account_id = ? AND vault_id = ? AND seq > ? ORDER BY seq LIMIT ?`,
		account, vault, int64(after), limit)
}

func (s *SQLite) PutReceipt(ctx context.Context, account, vault, device string, seq uint64, receipt []byte) error {
	res, err := s.db.ExecContext(ctx, `INSERT INTO head_receipts (account_id, vault_id, device_id, seq, data) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (account_id, vault_id, device_id) DO UPDATE SET seq = excluded.seq, data = excluded.data
		WHERE excluded.seq >= head_receipts.seq`, account, vault, device, int64(seq), receipt)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConflict
	}
	return nil
}

func (s *SQLite) Receipts(ctx context.Context, account, vault string) ([][]byte, error) {
	return s.blobs(ctx, `SELECT data FROM head_receipts WHERE account_id = ? AND vault_id = ? ORDER BY device_id`, account, vault)
}

func (s *SQLite) blobs(ctx context.Context, query string, args ...any) ([][]byte, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}
