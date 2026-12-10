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
}

// Store persists opaque, already-verified records. Links, grants and entries
// are stored as the JSON the client sent; the relay never needs to query
// inside them. SQLite now; Postgres for the hosted relay later.
type Store interface {
	CreateAccount(ctx context.Context, account string, genesis []byte) error
	ChainLinks(ctx context.Context, account string) ([][]byte, error)
	AppendLink(ctx context.Context, account string, seq uint64, link []byte) error

	CreateVault(ctx context.Context, account, vault string) error
	VaultExists(ctx context.Context, account, vault string) (bool, error)
	Vaults(ctx context.Context, account string) ([]VaultInfo, error)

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
