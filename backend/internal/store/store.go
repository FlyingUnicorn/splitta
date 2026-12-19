// Package store is what splitta keeps, in a SQLite file: the connected Fortnox companies with
// their service-account tokens, and for each source company the companies it splits with, their
// shares, and the invoices made.
//
// The tokens are kept as they are, not encrypted: the file is made readable by its owner only,
// and is as secret as the tokens in it.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/oauth2"
	_ "modernc.org/sqlite"
)

// ErrNotFound is a company or an invoice that is not there.
var ErrNotFound = errors.New("store: not found")

// ErrConflict is a change refused because of the state something is in, such as a draft that is no
// longer a draft.
var ErrConflict = errors.New("store: conflict")

// migrations are applied in order, once each; PRAGMA user_version counts how many have been.
// Append, never edit.
var migrations = []string{
	`CREATE TABLE companies (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		org_number TEXT NOT NULL,
		-- Fortnox's own number for the company, unique where the organisation number need not
		-- be: a test company can have the real one's.
		database_number INTEGER NOT NULL UNIQUE,
		token TEXT NOT NULL,
		connected_at TEXT NOT NULL,
		connected_by TEXT NOT NULL
	);
	CREATE TABLE split_shares (
		month TEXT NOT NULL CHECK (month GLOB '[0-9][0-9][0-9][0-9]-[01][0-9]'),
		company_id INTEGER NOT NULL REFERENCES companies (id),
		share INTEGER NOT NULL CHECK (share > 0 AND share <= 10000),
		PRIMARY KEY (month, company_id)
	);`,
	// One set of shares, in force until changed, instead of one per month. The latest month's
	// carries over; split_shares is left as it was, unused.
	`CREATE TABLE shares (
		company_id INTEGER PRIMARY KEY REFERENCES companies (id),
		share INTEGER NOT NULL CHECK (share > 0 AND share <= 10000)
	);
	INSERT INTO shares (company_id, share)
		SELECT company_id, share FROM split_shares WHERE month = (SELECT MAX(month) FROM split_shares);`,
	// What a receiving company is in the registers its invoices go through: a customer in the
	// source company's Fortnox, and the source a supplier in its own. Empty is not set.
	`ALTER TABLE companies ADD COLUMN customer_number TEXT NOT NULL DEFAULT '';
	ALTER TABLE companies ADD COLUMN supplier_number TEXT NOT NULL DEFAULT '';`,
	// The invoicing of one company's part of a split: a customer invoice in the source company,
	// a supplier invoice in the company, and the customer invoice's PDF attached to the latter.
	// Each step is recorded as soon as it is done, so a failed one can be retried from where it
	// stopped without making anything twice.
	`CREATE TABLE invoices (
		id INTEGER PRIMARY KEY,
		source_id INTEGER NOT NULL REFERENCES companies (id), -- the company that invoices
		company_id INTEGER NOT NULL REFERENCES companies (id), -- the company invoiced
		created_at TEXT NOT NULL,
		created_by TEXT NOT NULL,
		period_from TEXT NOT NULL,
		period_to TEXT NOT NULL,
		cost_centers TEXT NOT NULL, -- JSON array; empty is every row
		account_from INTEGER NOT NULL,
		account_to INTEGER NOT NULL,
		lines TEXT NOT NULL, -- JSON array of {account, amount}, in öre
		net INTEGER NOT NULL,
		customer_invoice TEXT NOT NULL DEFAULT '',
		total INTEGER NOT NULL DEFAULT 0,
		vat INTEGER NOT NULL DEFAULT 0,
		supplier_invoice TEXT NOT NULL DEFAULT '',
		attached INTEGER NOT NULL DEFAULT 0,
		status TEXT NOT NULL CHECK (status IN ('pending', 'done', 'failed', 'uncertain')),
		error TEXT NOT NULL DEFAULT ''
	);`,
	// The voucher rows an invoicing split, so a row is invoiced once and the rest later. Ids as
	// the server makes them; one recorded before this has none.
	`ALTER TABLE invoices ADD COLUMN voucher_rows TEXT NOT NULL DEFAULT '[]'; -- JSON array of row ids`,
	// An invoicing begins as a draft in splitta, its rows open to change, until it is uploaded to
	// Fortnox. SQLite cannot change a CHECK, so the table is made again.
	`CREATE TABLE invoices_new (
		id INTEGER PRIMARY KEY,
		source_id INTEGER NOT NULL REFERENCES companies (id), -- the company that invoices
		company_id INTEGER NOT NULL REFERENCES companies (id), -- the company invoiced
		created_at TEXT NOT NULL,
		created_by TEXT NOT NULL,
		period_from TEXT NOT NULL,
		period_to TEXT NOT NULL,
		cost_centers TEXT NOT NULL, -- JSON array; empty is every row
		account_from INTEGER NOT NULL,
		account_to INTEGER NOT NULL,
		voucher_rows TEXT NOT NULL DEFAULT '[]', -- JSON array of row ids
		share INTEGER NOT NULL DEFAULT 0, -- the company's share when the draft was made, in hundredths of a percent
		lines TEXT NOT NULL, -- JSON array of {id, account, text, amount, base}, in öre
		net INTEGER NOT NULL,
		customer_invoice TEXT NOT NULL DEFAULT '',
		total INTEGER NOT NULL DEFAULT 0,
		vat INTEGER NOT NULL DEFAULT 0,
		supplier_invoice TEXT NOT NULL DEFAULT '',
		attached INTEGER NOT NULL DEFAULT 0,
		status TEXT NOT NULL CHECK (status IN ('draft', 'pending', 'done', 'failed', 'uncertain')),
		error TEXT NOT NULL DEFAULT ''
	);
	INSERT INTO invoices_new (id, source_id, company_id, created_at, created_by, period_from, period_to,
		cost_centers, account_from, account_to, voucher_rows, lines, net, customer_invoice, total, vat,
		supplier_invoice, attached, status, error)
	SELECT id, source_id, company_id, created_at, created_by, period_from, period_to,
		cost_centers, account_from, account_to, voucher_rows, lines, net, customer_invoice, total, vat,
		supplier_invoice, attached, status, error FROM invoices;
	DROP TABLE invoices;
	ALTER TABLE invoices_new RENAME TO invoices;`,

	// 7: what Fortnox says of the invoices made: the OCR, each invoice's state and voucher, and
	// when they were last fetched.
	`ALTER TABLE invoices ADD COLUMN ocr TEXT NOT NULL DEFAULT '';
	ALTER TABLE invoices ADD COLUMN customer_state TEXT NOT NULL DEFAULT '';
	ALTER TABLE invoices ADD COLUMN customer_voucher TEXT NOT NULL DEFAULT '';
	ALTER TABLE invoices ADD COLUMN supplier_state TEXT NOT NULL DEFAULT '';
	ALTER TABLE invoices ADD COLUMN supplier_voucher TEXT NOT NULL DEFAULT '';
	ALTER TABLE invoices ADD COLUMN checked_at TEXT NOT NULL DEFAULT '';`,

	// 8: voucher rows marked handled, not to be split: dealt with some other way.
	`CREATE TABLE handled_rows (
		source_id  INTEGER NOT NULL REFERENCES companies(id),
		row_id     TEXT NOT NULL,
		handled_at TEXT NOT NULL,
		handled_by TEXT NOT NULL,
		PRIMARY KEY (source_id, row_id)
	);`,

	// 9: the vouchers an invoicing was made from.
	`ALTER TABLE invoices ADD COLUMN vouchers TEXT NOT NULL DEFAULT '[]'; -- JSON array of Voucher`,

	// 10: each source company, by the Fortnox database signed in to, has its own companies, with
	// their parties, and its own shares. A company's token stays one, in companies, whichever
	// sources it is connected under. What there was goes to the source the invoicings were made
	// from, or else the first company connected; companies' customer_number and supplier_number,
	// and the shares table, are left as they were, unused.
	`CREATE TABLE source_companies (
		source_database INTEGER NOT NULL, -- the source's Fortnox database
		company_id INTEGER NOT NULL REFERENCES companies (id),
		connected INTEGER NOT NULL DEFAULT 1, -- whether connected under this source
		customer_number TEXT NOT NULL DEFAULT '',
		supplier_number TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (source_database, company_id)
	);
	CREATE TABLE source_shares (
		source_database INTEGER NOT NULL,
		company_id INTEGER NOT NULL REFERENCES companies (id),
		share INTEGER NOT NULL CHECK (share > 0 AND share <= 10000),
		PRIMARY KEY (source_database, company_id)
	);
	CREATE TEMP TABLE owner AS SELECT COALESCE(
		(SELECT c.database_number FROM invoices i JOIN companies c ON c.id = i.source_id ORDER BY i.id LIMIT 1),
		(SELECT database_number FROM companies ORDER BY id LIMIT 1)) AS source_database;
	INSERT INTO source_companies (source_database, company_id, connected, customer_number, supplier_number)
		SELECT o.source_database, c.id, c.token != '', c.customer_number, c.supplier_number
		FROM companies c, owner o WHERE o.source_database IS NOT NULL;
	INSERT INTO source_shares (source_database, company_id, share)
		SELECT o.source_database, s.company_id, s.share FROM shares s, owner o WHERE o.source_database IS NOT NULL;
	DROP TABLE owner;`,
}

// DB is the store.
type DB struct {
	db *sql.DB
}

// Company is a Fortnox company connected under a source, without its token. The source is the
// Fortnox database signed in to; the company's parties and whether it is connected are the
// source's own.
type Company struct {
	ID             int64
	Name           string
	OrgNumber      string
	DatabaseNumber int
	ConnectedAt    time.Time
	ConnectedBy    string
	// Connected is whether it is connected under the source and splitta holds a token for it. A
	// disconnected company keeps its shares and parties until it is connected again.
	Connected bool
	// CustomerNumber is the company as a customer in the source company's Fortnox.
	CustomerNumber string
	// SupplierNumber is the source company as a supplier in this company's Fortnox.
	SupplierNumber string
}

// Share is a company's share of the costs, in hundredths of a percent.
type Share struct {
	CompanyID int64
	Share     int64
}

// Open opens the file at path, making it if need be, and brings its schema up to date.
func Open(ctx context.Context, path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}

	// Made here first, so it is the owner's only; SQLite gives its journal the same mode.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // the configured database path
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	f.Close()

	dsn := "file:" + path + "?" + url.Values{"_pragma": {
		"busy_timeout(5000)", "journal_mode(WAL)", "foreign_keys(1)",
	}}.Encode()

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}

	// One writer is all SQLite has; one connection keeps writers from failing on each other.
	db.SetMaxOpenConns(1)

	if err := migrate(ctx, db); err != nil {
		db.Close()

		return nil, err
	}

	return &DB{db: db}, nil
}

func migrate(ctx context.Context, db *sql.DB) error {
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("store: %w", err)
	}

	if version > len(migrations) {
		return fmt.Errorf("store: the database is at version %d, newer than this splitta (%d)", version, len(migrations))
	}

	for i := version; i < len(migrations); i++ {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("store: %w", err)
		}

		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			tx.Rollback()

			return fmt.Errorf("store: migration %d: %w", i+1, err)
		}

		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()

			return fmt.Errorf("store: %w", err)
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: %w", err)
		}
	}

	return nil
}

func (d *DB) Close() error { return d.db.Close() }

// Companies are the companies connected under the source, by name.
func (d *DB) Companies(ctx context.Context, source int) ([]Company, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT c.id, c.name, c.org_number, c.database_number, c.connected_at, c.connected_by,
		m.customer_number, m.supplier_number, m.connected AND c.token != ''
		FROM companies c JOIN source_companies m ON m.company_id = c.id
		WHERE m.source_database = ? ORDER BY c.name, c.id`, source)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	defer rows.Close()

	var out []Company

	for rows.Next() {
		var c Company
		var at string

		if err := rows.Scan(&c.ID, &c.Name, &c.OrgNumber, &c.DatabaseNumber, &at, &c.ConnectedBy,
			&c.CustomerNumber, &c.SupplierNumber, &c.Connected); err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}

		if c.ConnectedAt, err = time.Parse(time.RFC3339, at); err != nil {
			return nil, fmt.Errorf("store: company %d: %w", c.ID, err)
		}

		out = append(out, c)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}

	return out, nil
}

// Connect keeps the company and its token, by its database number, and connects it under the
// source: a company connected before, under any source, gets the new token, name and
// organisation number. It returns the company's id, and the token it had, if any, for the caller
// to revoke.
func (d *DB) Connect(ctx context.Context, source int, c Company, token *oauth2.Token) (int64, *oauth2.Token, error) {
	b, err := json.Marshal(token)
	if err != nil {
		return 0, nil, fmt.Errorf("store: %w", err)
	}

	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("store: %w", err)
	}
	defer tx.Rollback()

	var old *oauth2.Token

	var oldJSON string

	switch err := tx.QueryRowContext(ctx, `SELECT token FROM companies WHERE database_number = ?`, c.DatabaseNumber).Scan(&oldJSON); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return 0, nil, fmt.Errorf("store: %w", err)
	default:
		old = new(oauth2.Token)
		if err := json.Unmarshal([]byte(oldJSON), old); err != nil {
			old = nil // unreadable, so nothing to revoke; replaced below all the same
		}
	}

	var id int64

	err = tx.QueryRowContext(ctx, `INSERT INTO companies (name, org_number, database_number, token, connected_at, connected_by)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (database_number) DO UPDATE SET name = excluded.name, org_number = excluded.org_number,
			token = excluded.token, connected_at = excluded.connected_at, connected_by = excluded.connected_by
		RETURNING id`,
		c.Name, c.OrgNumber, c.DatabaseNumber, string(b), c.ConnectedAt.UTC().Format(time.RFC3339), c.ConnectedBy,
	).Scan(&id)
	if err != nil {
		return 0, nil, fmt.Errorf("store: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO source_companies (source_database, company_id) VALUES (?, ?)
		ON CONFLICT DO UPDATE SET connected = 1`, source, id); err != nil {
		return 0, nil, fmt.Errorf("store: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, nil, fmt.Errorf("store: %w", err)
	}

	return id, old, nil
}

// SetParties sets what the company is in the registers the source's invoices to it go through.
func (d *DB) SetParties(ctx context.Context, source int, company int64, customerNumber, supplierNumber string) error {
	res, err := d.db.ExecContext(ctx, `UPDATE source_companies SET customer_number = ?, supplier_number = ?
		WHERE source_database = ? AND company_id = ?`, customerNumber, supplierNumber, source, company)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}

	return nil
}

// Token is the company's token.
func (d *DB) Token(ctx context.Context, company int64) (*oauth2.Token, error) {
	var b string

	err := d.db.QueryRowContext(ctx, `SELECT token FROM companies WHERE id = ?`, company).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && b == "") {
		return nil, ErrNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}

	var t oauth2.Token
	if err := json.Unmarshal([]byte(b), &t); err != nil {
		return nil, fmt.Errorf("store: company %d's token: %w", company, err)
	}

	return &t, nil
}

// Disconnect disconnects the company under the source, keeping it with its parties and share.
// Its token is forgotten once no source has it connected; it returns the token then, for the
// caller to revoke, and nil otherwise or if it had none.
func (d *DB) Disconnect(ctx context.Context, source int, company int64) (*oauth2.Token, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `UPDATE source_companies SET connected = 0 WHERE source_database = ? AND company_id = ?`,
		source, company)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}

	var b string

	// Another source still working through the token keeps it.
	err = tx.QueryRowContext(ctx, `SELECT token FROM companies WHERE id = ? AND NOT EXISTS (
		SELECT 1 FROM source_companies WHERE company_id = ? AND connected)`, company, company).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, tx.Commit()
	}

	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `UPDATE companies SET token = '' WHERE id = ?`, company); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}

	if b == "" {
		return nil, nil
	}

	var t oauth2.Token
	if err := json.Unmarshal([]byte(b), &t); err != nil {
		return nil, nil // unreadable, so nothing to revoke; forgotten all the same
	}

	return &t, nil
}

// SetToken replaces the company's token, after a refresh.
func (d *DB) SetToken(ctx context.Context, company int64, token *oauth2.Token) error {
	b, err := json.Marshal(token)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}

	res, err := d.db.ExecContext(ctx, `UPDATE companies SET token = ? WHERE id = ?`, string(b), company)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}

	return nil
}

// Shares are the source's shares, by company id.
func (d *DB) Shares(ctx context.Context, source int) ([]Share, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT company_id, share FROM source_shares WHERE source_database = ?
		ORDER BY company_id`, source)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	defer rows.Close()

	var out []Share

	for rows.Next() {
		var s Share
		if err := rows.Scan(&s.CompanyID, &s.Share); err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}

		out = append(out, s)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}

	return out, nil
}

// SetShares replaces the source's shares. The caller checks them; the database refuses a share
// out of range or a company not connected.
func (d *DB) SetShares(ctx context.Context, source int, shares []Share) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM source_shares WHERE source_database = ?`, source); err != nil {
		return fmt.Errorf("store: %w", err)
	}

	for _, s := range shares {
		if _, err := tx.ExecContext(ctx, `INSERT INTO source_shares (source_database, company_id, share) VALUES (?, ?, ?)`,
			source, s.CompanyID, s.Share); err != nil {
			return fmt.Errorf("store: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: %w", err)
	}

	return nil
}

// HandledRows are the source's voucher rows marked handled, by row id.
func (d *DB) HandledRows(ctx context.Context, source int64) (map[string]bool, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT row_id FROM handled_rows WHERE source_id = ?`, source)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	defer rows.Close()

	out := map[string]bool{}

	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}

		out[id] = true
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}

	return out, nil
}

// HandleRows marks the source's rows handled; a row marked already stays as it was.
func (d *DB) HandleRows(ctx context.Context, source int64, ids []string, at time.Time, by string) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer tx.Rollback()

	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `INSERT INTO handled_rows (source_id, row_id, handled_at, handled_by)
			VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`, source, id, at.UTC().Format(time.RFC3339), by); err != nil {
			return fmt.Errorf("store: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: %w", err)
	}

	return nil
}

// ReopenRows takes the handled mark off the source's rows.
func (d *DB) ReopenRows(ctx context.Context, source int64, ids []string) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer tx.Rollback()

	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `DELETE FROM handled_rows WHERE source_id = ? AND row_id = ?`, source, id); err != nil {
			return fmt.Errorf("store: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: %w", err)
	}

	return nil
}
