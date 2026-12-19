package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// The states of an invoicing.
const (
	// StatusDraft is in splitta only, its rows open to change, until it is uploaded.
	StatusDraft = "draft"
	// StatusPending is not finished, nor failed: being made, or stopped by a crash.
	StatusPending = "pending"
	StatusDone    = "done"
	// StatusFailed stopped at a step Fortnox refused, so nothing was made by it: it can be
	// retried.
	StatusFailed = "failed"
	// StatusUncertain stopped at a step that may have made something in Fortnox all the same:
	// someone has to look before it is retried or forgotten.
	StatusUncertain = "uncertain"
)

// Invoice is the invoicing of one company's part of a split.
type Invoice struct {
	ID int64
	// SourceID is the company that invoices, CompanyID the one invoiced.
	SourceID    int64
	CompanyID   int64
	CompanyName string // read only
	CreatedAt   time.Time
	CreatedBy   string

	// What was split, as on the split page.
	From, To               time.Time
	CostCenters            []string
	AccountFrom, AccountTo int32
	// Rows are the ids of the voucher rows split, of every company's invoicing in the split.
	Rows []string
	// Vouchers are the vouchers of those rows, in their order; none for an invoicing made before
	// they were kept.
	Vouchers []Voucher
	// Share is the company's share when the draft was made, in hundredths of a percent.
	Share int64

	// Lines are the company's part per voucher and account; Net is their sum.
	Lines []Line
	Net   int64

	// CustomerInvoice is the document number of the customer invoice in the source company,
	// with its Total and VAT as Fortnox made them. Empty until made.
	CustomerInvoice string
	Total, VAT      int64
	// SupplierInvoice is the given number of the supplier invoice in the company.
	SupplierInvoice string
	// Attached is whether the customer invoice's PDF is attached to the supplier invoice.
	Attached bool

	// What Fortnox says of the invoices, as last known.
	Fortnox

	Status string
	Error  string
}

// The states of an invoice in Fortnox.
const (
	StateUnbooked  = "unbooked"
	StateBooked    = "booked"
	StatePaid      = "paid"
	StateCancelled = "cancelled"
)

// Fortnox is what Fortnox says of an invoicing's invoices: the customer invoice's OCR, and each
// invoice's state and voucher ("B 12"). A state is empty until the invoice is made, a voucher until
// it is booked and fetched. CheckedAt is when they were last fetched; zero if never.
type Fortnox struct {
	OCR                            string
	CustomerState, CustomerVoucher string
	SupplierState, SupplierVoucher string
	CheckedAt                      time.Time
}

// Voucher is a voucher an invoicing was made from, with the sum of its rows that were split.
type Voucher struct {
	Key         string `json:"key"`
	Series      string `json:"series"`
	Number      int32  `json:"number"`
	Date        string `json:"date"`
	Description string `json:"description"`
	Amount      int64  `json:"amount"`
	// Original is the company's part of it when the draft was made; nil if not kept.
	Original *int64 `json:"original,omitempty"`
}

// Line is an amount on an account, in öre, with what it is for: a row on the invoices.
type Line struct {
	// ID is the line's number within its invoicing. Lines recorded before drafts have 0.
	ID      int64  `json:"id,omitempty"`
	Account int32  `json:"account"`
	Text    string `json:"text,omitempty"`
	Amount  int64  `json:"amount"`
	// Base is the voucher's sum on the account that Amount is the share of; 0 for a line added by
	// hand.
	Base int64 `json:"base,omitempty"`
	// Voucher is the key of the voucher the line is from; empty for a line added by hand.
	Voucher string `json:"voucher,omitempty"`
}

// AddInvoices keeps new invoicings, all or none, and returns them with their ids.
func (d *DB) AddInvoices(ctx context.Context, invoices []Invoice) ([]Invoice, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	defer tx.Rollback()

	out := make([]Invoice, 0, len(invoices))

	for _, inv := range invoices {
		ccs, err := json.Marshal(nonNil(inv.CostCenters))
		if err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}

		lines, err := json.Marshal(nonNil(inv.Lines))
		if err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}

		vouchers, err := json.Marshal(nonNil(inv.Vouchers))
		if err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}

		voucherRows, err := json.Marshal(nonNil(inv.Rows))
		if err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}

		err = tx.QueryRowContext(ctx, `INSERT INTO invoices (source_id, company_id, created_at, created_by, period_from, period_to,
			cost_centers, account_from, account_to, voucher_rows, share, lines, net, status, error, vouchers)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			inv.SourceID, inv.CompanyID, inv.CreatedAt.UTC().Format(time.RFC3339), inv.CreatedBy,
			inv.From.Format(time.DateOnly), inv.To.Format(time.DateOnly), string(ccs),
			inv.AccountFrom, inv.AccountTo, string(voucherRows), inv.Share, string(lines), inv.Net, inv.Status, inv.Error,
			string(vouchers),
		).Scan(&inv.ID)
		if err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}

		out = append(out, inv)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}

	return out, nil
}

// SaveInvoice records how far the invoicing got: its Fortnox numbers, totals, status and error.
func (d *DB) SaveInvoice(ctx context.Context, inv Invoice) error {
	res, err := d.db.ExecContext(ctx, `UPDATE invoices SET customer_invoice = ?, total = ?, vat = ?,
		supplier_invoice = ?, attached = ?, status = ?, error = ?, ocr = ?, customer_state = ?, supplier_state = ?
		WHERE id = ?`,
		inv.CustomerInvoice, inv.Total, inv.VAT, inv.SupplierInvoice, inv.Attached, inv.Status, inv.Error,
		inv.OCR, inv.CustomerState, inv.SupplierState, inv.ID)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}

	return nil
}

// SetFortnox records what was fetched from Fortnox of an invoicing's invoices.
func (d *DB) SetFortnox(ctx context.Context, id int64, f Fortnox) error {
	res, err := d.db.ExecContext(ctx, `UPDATE invoices SET ocr = ?, customer_state = ?, customer_voucher = ?,
		supplier_state = ?, supplier_voucher = ?, checked_at = ? WHERE id = ?`,
		f.OCR, f.CustomerState, f.CustomerVoucher, f.SupplierState, f.SupplierVoucher,
		f.CheckedAt.UTC().Format(time.RFC3339), id)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}

	return nil
}

// SetLines changes a draft's lines, and its net to their sum, and clears an error from a refused
// upload. ErrConflict if it is no longer a draft.
func (d *DB) SetLines(ctx context.Context, id int64, lines []Line) error {
	b, err := json.Marshal(nonNil(lines))
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}

	var net int64
	for _, l := range lines {
		net += l.Amount
	}

	res, err := d.db.ExecContext(ctx, `UPDATE invoices SET lines = ?, net = ?, error = '' WHERE id = ? AND status = ?`,
		string(b), net, id, StatusDraft)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}

	return d.changed(ctx, res, id)
}

// ClaimInvoice marks a draft, or an invoicing whose upload Fortnox refused, as being uploaded,
// so it is uploaded once. ErrConflict if it is neither.
func (d *DB) ClaimInvoice(ctx context.Context, id int64) error {
	res, err := d.db.ExecContext(ctx, `UPDATE invoices SET status = ?, error = '' WHERE id = ? AND status IN (?, ?)`,
		StatusPending, id, StatusDraft, StatusFailed)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}

	return d.changed(ctx, res, id)
}

// changed is nil if the update changed the invoicing, ErrNotFound if there is none, and
// ErrConflict if it was not in a state to change.
func (d *DB) changed(ctx context.Context, res sql.Result, id int64) error {
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}

	var n int
	if err := d.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM invoices WHERE id = ?`, id).Scan(&n); err != nil {
		return fmt.Errorf("store: %w", err)
	}

	if n == 0 {
		return ErrNotFound
	}

	return ErrConflict
}

// DeleteInvoice forgets an invoicing. Nothing in Fortnox is touched.
func (d *DB) DeleteInvoice(ctx context.Context, id int64) error {
	res, err := d.db.ExecContext(ctx, `DELETE FROM invoices WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}

	return nil
}

// bySource picks the invoicings of the source, the Fortnox database signed in to.
const bySource = `i.source_id IN (SELECT id FROM companies WHERE database_number = ?)`

// Invoices are the source's invoicings, the latest first.
func (d *DB) Invoices(ctx context.Context, source int) ([]Invoice, error) {
	return d.invoices(ctx, `WHERE `+bySource, source)
}

// Invoice is the source's invoicing with the id.
func (d *DB) Invoice(ctx context.Context, source int, id int64) (Invoice, error) {
	all, err := d.invoices(ctx, `WHERE i.id = ? AND `+bySource, id, source)
	if err != nil {
		return Invoice{}, err
	}

	if len(all) == 0 {
		return Invoice{}, ErrNotFound
	}

	return all[0], nil
}

func (d *DB) invoices(ctx context.Context, where string, args ...any) ([]Invoice, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT i.id, i.source_id, i.company_id, c.name, i.created_at, i.created_by,
		i.period_from, i.period_to, i.cost_centers, i.account_from, i.account_to, i.voucher_rows, i.share, i.lines, i.net,
		i.customer_invoice, i.total, i.vat, i.supplier_invoice, i.attached, i.status, i.error,
		i.ocr, i.customer_state, i.customer_voucher, i.supplier_state, i.supplier_voucher, i.checked_at, i.vouchers
		FROM invoices i JOIN companies c ON c.id = i.company_id `+where+` ORDER BY i.id DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	defer rows.Close()

	var out []Invoice

	for rows.Next() {
		var (
			inv                             Invoice
			at, from, to, checked           string
			costCenters, voucherRows, lines string
			vouchers                        string
		)

		if err := rows.Scan(&inv.ID, &inv.SourceID, &inv.CompanyID, &inv.CompanyName, &at, &inv.CreatedBy, &from, &to,
			&costCenters, &inv.AccountFrom, &inv.AccountTo, &voucherRows, &inv.Share, &lines, &inv.Net, &inv.CustomerInvoice,
			&inv.Total, &inv.VAT, &inv.SupplierInvoice, &inv.Attached, &inv.Status, &inv.Error,
			&inv.OCR, &inv.CustomerState, &inv.CustomerVoucher, &inv.SupplierState, &inv.SupplierVoucher, &checked, &vouchers); err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}

		err := errors.Join(
			parse(&inv.CreatedAt, time.RFC3339, at),
			parse(&inv.From, time.DateOnly, from),
			parse(&inv.To, time.DateOnly, to),
			json.Unmarshal([]byte(costCenters), &inv.CostCenters),
			json.Unmarshal([]byte(voucherRows), &inv.Rows),
			json.Unmarshal([]byte(lines), &inv.Lines),
			json.Unmarshal([]byte(vouchers), &inv.Vouchers),
		)
		if checked != "" {
			err = errors.Join(err, parse(&inv.CheckedAt, time.RFC3339, checked))
		}

		if err != nil {
			return nil, fmt.Errorf("store: invoice %d: %w", inv.ID, err)
		}

		out = append(out, inv)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}

	return out, nil
}

func parse(t *time.Time, layout, s string) error {
	var err error
	*t, err = time.Parse(layout, s)

	return err
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}

	return s
}
