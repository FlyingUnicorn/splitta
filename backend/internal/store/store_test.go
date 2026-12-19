package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

// src is the source the tests work under, as the Fortnox database signed in to.
const src = 100

func open(t *testing.T) (*DB, string) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "splitta.db")

	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { db.Close() })

	return db, path
}

func TestOpenMakesTheFileTheOwnersOnly(t *testing.T) {
	_, path := open(t)

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("mode %o", mode)
	}
}

func TestConnectAgainReplacesTheTokenAndReturnsTheOld(t *testing.T) {
	db, _ := open(t)
	ctx := context.Background()

	c := Company{Name: "B AB", OrgNumber: "5566778899", DatabaseNumber: 7, ConnectedAt: time.Now(), ConnectedBy: "a@example.se"}

	id, old, err := db.Connect(ctx, src, c, &oauth2.Token{AccessToken: "first"})
	if err != nil || old != nil {
		t.Fatalf("first connect: %d, %v, %v", id, old, err)
	}

	c.Name = "B AB (new name)"

	again, old, err := db.Connect(ctx, src, c, &oauth2.Token{AccessToken: "second"})
	if err != nil || again != id || old == nil || old.AccessToken != "first" {
		t.Fatalf("second connect: %d, %v, %v", again, old, err)
	}

	tok, err := db.Token(ctx, id)
	if err != nil || tok.AccessToken != "second" {
		t.Fatalf("token %v, %v", tok, err)
	}

	all, err := db.Companies(ctx, src)
	if err != nil || len(all) != 1 || all[0].Name != "B AB (new name)" {
		t.Fatalf("companies %+v, %v", all, err)
	}
}

func TestShares(t *testing.T) {
	db, _ := open(t)
	ctx := context.Background()

	b, _, _ := db.Connect(ctx, src, Company{Name: "B", DatabaseNumber: 1, ConnectedAt: time.Now()}, &oauth2.Token{})
	c, _, _ := db.Connect(ctx, src, Company{Name: "C", DatabaseNumber: 2, ConnectedAt: time.Now()}, &oauth2.Token{})

	if err := db.SetShares(ctx, src, []Share{{b, 4000}, {c, 3000}}); err != nil {
		t.Fatal(err)
	}

	if err := db.SetShares(ctx, src, []Share{{c, 2500}}); err != nil {
		t.Fatal(err)
	}

	if all, err := db.Shares(ctx, src); err != nil || len(all) != 1 || all[0] != (Share{c, 2500}) {
		t.Errorf("got %+v, %v", all, err)
	}

	if err := db.SetShares(ctx, src, []Share{{999, 100}}); err == nil {
		t.Error("a company not connected was taken")
	}

	if err := db.SetShares(ctx, src, nil); err != nil {
		t.Fatal(err)
	}

	if all, err := db.Shares(ctx, src); err != nil || len(all) != 0 {
		t.Errorf("emptied: %v, %v", all, err)
	}
}

func TestTheLatestMonthsSharesCarryOver(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "splitta.db")

	// A database at the first version, with shares per month.
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}

	for _, q := range []string{
		migrations[0],
		`PRAGMA user_version = 1`,
		`INSERT INTO companies (id, name, org_number, database_number, token, connected_at, connected_by)
			VALUES (1, 'B', '', 1, '{}', '', ''), (2, 'C', '', 2, '{}', '', '')`,
		`INSERT INTO split_shares (month, company_id, share) VALUES
			('2026-10', 1, 5000), ('2026-11', 1, 4000), ('2026-11', 2, 3000)`,
	} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	raw.Close()

	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// With no invoicings, they are the first company's.
	if all, err := db.Shares(ctx, 1); err != nil || len(all) != 2 || all[0] != (Share{1, 4000}) || all[1] != (Share{2, 3000}) {
		t.Errorf("got %+v, %v", all, err)
	}
}

func TestSetPartiesOutlivesConnectingAgain(t *testing.T) {
	db, _ := open(t)
	ctx := context.Background()

	c := Company{Name: "B", DatabaseNumber: 1, ConnectedAt: time.Now()}
	id, _, _ := db.Connect(ctx, src, c, &oauth2.Token{})

	if err := db.SetParties(ctx, src, id, "12", "34"); err != nil {
		t.Fatal(err)
	}

	if _, _, err := db.Connect(ctx, src, c, &oauth2.Token{}); err != nil {
		t.Fatal(err)
	}

	all, err := db.Companies(ctx, src)
	if err != nil || all[0].CustomerNumber != "12" || all[0].SupplierNumber != "34" {
		t.Errorf("got %+v, %v", all, err)
	}

	if err := db.SetParties(ctx, src, 999, "", ""); err != ErrNotFound {
		t.Errorf("not connected: %v", err)
	}
}

func TestDisconnectKeepsTheCompanyAndItsShare(t *testing.T) {
	db, _ := open(t)
	ctx := context.Background()

	c := Company{Name: "B", DatabaseNumber: 1, ConnectedAt: time.Now()}
	id, _, _ := db.Connect(ctx, src, c, &oauth2.Token{AccessToken: "a", RefreshToken: "r"})

	if err := db.SetShares(ctx, src, []Share{{CompanyID: id, Share: 2500}}); err != nil {
		t.Fatal(err)
	}

	old, err := db.Disconnect(ctx, src, id)
	if err != nil || old == nil || old.RefreshToken != "r" {
		t.Fatalf("got %+v, %v", old, err)
	}

	if _, err := db.Token(ctx, id); err != ErrNotFound {
		t.Errorf("token after disconnecting: %v", err)
	}

	if old, err := db.Disconnect(ctx, src, id); err != nil || old != nil {
		t.Errorf("again: got %+v, %v", old, err)
	}

	all, err := db.Companies(ctx, src)
	if err != nil || len(all) != 1 || all[0].Connected {
		t.Errorf("got %+v, %v", all, err)
	}

	if shares, err := db.Shares(ctx, src); err != nil || len(shares) != 1 {
		t.Errorf("shares: got %+v, %v", shares, err)
	}

	again, old, err := db.Connect(ctx, src, c, &oauth2.Token{AccessToken: "b"})
	if err != nil || again != id || old != nil {
		t.Fatalf("connecting again: got %d, %+v, %v", again, old, err)
	}

	if all, _ := db.Companies(ctx, src); !all[0].Connected {
		t.Errorf("not connected again: %+v", all)
	}

	if _, err := db.Disconnect(ctx, src, 999); err != ErrNotFound {
		t.Errorf("no such company: %v", err)
	}
}

func TestDraftsKeepTheInvoicingsBefore(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "splitta.db")

	// A database before drafts, with an invoicing done.
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}

	queries := append([]string{}, migrations[:5]...)
	queries = append(queries,
		`PRAGMA user_version = 5`,
		`INSERT INTO companies (id, name, org_number, database_number, token, connected_at, connected_by)
			VALUES (1, 'A', '', 1, '{}', '', ''), (2, 'B', '', 2, '{}', '', '')`,
		`INSERT INTO invoices (source_id, company_id, created_at, created_by, period_from, period_to, cost_centers,
			account_from, account_to, voucher_rows, lines, net, customer_invoice, total, vat, supplier_invoice, attached, status)
			VALUES (1, 2, '2026-12-12T10:00:00Z', 'a', '2026-08-01', '2026-11-30', '[]', 4000, 7999, '["7-A-1-0"]',
			'[{"account":4000,"amount":100}]', 100, '45', 125, 25, '4', 1, 'done')`,
	)

	for _, q := range queries {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	raw.Close()

	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	all, err := db.Invoices(ctx, 1)
	if err != nil || len(all) != 1 {
		t.Fatalf("got %+v, %v", all, err)
	}

	if inv := all[0]; inv.Status != StatusDone || inv.CustomerInvoice != "45" || inv.SupplierInvoice != "4" || !inv.Attached ||
		inv.Total != 125 || len(inv.Rows) != 1 || len(inv.Lines) != 1 || inv.Lines[0] != (Line{Account: 4000, Amount: 100}) {
		t.Errorf("got %+v", inv)
	}

	// Done, it is no draft to change or claim.
	if err := db.SetLines(ctx, all[0].ID, nil); err != ErrConflict {
		t.Errorf("changing it: %v", err)
	}

	if err := db.ClaimInvoice(ctx, all[0].ID); err != ErrConflict {
		t.Errorf("claiming it: %v", err)
	}
}

func TestClaimADraftOnce(t *testing.T) {
	ctx := context.Background()
	db, _ := open(t)

	id, _, err := db.Connect(ctx, src, Company{Name: "A", DatabaseNumber: 1, ConnectedAt: time.Now()}, &oauth2.Token{AccessToken: "x"})
	if err != nil {
		t.Fatal(err)
	}

	added, err := db.AddInvoices(ctx, []Invoice{{SourceID: id, CompanyID: id, CreatedAt: time.Now(), Status: StatusDraft,
		Lines: []Line{{ID: 1, Account: 4000, Amount: 100}}, Net: 100}})
	if err != nil {
		t.Fatal(err)
	}

	draft := added[0].ID

	if err := db.SetLines(ctx, draft, []Line{{ID: 1, Account: 4000, Amount: 100}, {ID: 2, Account: 5000, Amount: 50}}); err != nil {
		t.Fatal(err)
	}

	if inv, _ := db.Invoice(ctx, 1, draft); inv.Net != 150 || len(inv.Lines) != 2 {
		t.Errorf("changed %+v", inv)
	}

	if err := db.ClaimInvoice(ctx, draft); err != nil {
		t.Fatal(err)
	}

	if err := db.ClaimInvoice(ctx, draft); err != ErrConflict {
		t.Errorf("claiming again: %v", err)
	}

	if err := db.SetLines(ctx, draft, nil); err != ErrConflict {
		t.Errorf("changing a claimed one: %v", err)
	}

	if err := db.ClaimInvoice(ctx, 99); err != ErrNotFound {
		t.Errorf("claiming none: %v", err)
	}
}

func TestEachSourceHasItsOwnCompaniesAndShares(t *testing.T) {
	db, _ := open(t)
	ctx := context.Background()

	const other = 200

	c := Company{Name: "B", DatabaseNumber: 7, ConnectedAt: time.Now()}

	id, _, _ := db.Connect(ctx, src, c, &oauth2.Token{AccessToken: "a"})
	if err := db.SetParties(ctx, src, id, "12", "34"); err != nil {
		t.Fatal(err)
	}

	if err := db.SetShares(ctx, src, []Share{{id, 2500}}); err != nil {
		t.Fatal(err)
	}

	if all, err := db.Companies(ctx, other); err != nil || len(all) != 0 {
		t.Errorf("the other source sees %+v, %v", all, err)
	}

	if all, err := db.Shares(ctx, other); err != nil || len(all) != 0 {
		t.Errorf("the other source's shares %+v, %v", all, err)
	}

	if err := db.SetParties(ctx, other, id, "1", "2"); err != ErrNotFound {
		t.Errorf("parties under a source it is not connected under: %v", err)
	}

	// Connected under the other source too: the one token, replaced, and parties of its own.
	again, old, err := db.Connect(ctx, other, c, &oauth2.Token{AccessToken: "b"})
	if err != nil || again != id || old == nil || old.AccessToken != "a" {
		t.Fatalf("connecting under the other: %d, %+v, %v", again, old, err)
	}

	if all, _ := db.Companies(ctx, other); len(all) != 1 || all[0].CustomerNumber != "" || !all[0].Connected {
		t.Errorf("the other source sees %+v", all)
	}

	if all, _ := db.Companies(ctx, src); len(all) != 1 || all[0].CustomerNumber != "12" {
		t.Errorf("the source sees %+v", all)
	}

	// Disconnected under one, the token stays for the other.
	if old, err := db.Disconnect(ctx, src, id); err != nil || old != nil {
		t.Errorf("disconnecting under one: %+v, %v", old, err)
	}

	if all, _ := db.Companies(ctx, src); all[0].Connected {
		t.Errorf("still connected under the source: %+v", all)
	}

	if all, _ := db.Companies(ctx, other); !all[0].Connected {
		t.Errorf("not connected under the other: %+v", all)
	}

	if old, err := db.Disconnect(ctx, other, id); err != nil || old == nil || old.AccessToken != "b" {
		t.Errorf("disconnecting under the last: %+v, %v", old, err)
	}

	if _, err := db.Token(ctx, id); err != ErrNotFound {
		t.Errorf("token after the last: %v", err)
	}
}

func TestInvoicingsAreTheSources(t *testing.T) {
	db, _ := open(t)
	ctx := context.Background()

	a, _, _ := db.Connect(ctx, 1, Company{Name: "A", DatabaseNumber: 1, ConnectedAt: time.Now()}, &oauth2.Token{})
	b, _, _ := db.Connect(ctx, 2, Company{Name: "B", DatabaseNumber: 2, ConnectedAt: time.Now()}, &oauth2.Token{})

	added, err := db.AddInvoices(ctx, []Invoice{{SourceID: a, CompanyID: b, CreatedAt: time.Now(), Status: StatusDraft}})
	if err != nil {
		t.Fatal(err)
	}

	if all, err := db.Invoices(ctx, 1); err != nil || len(all) != 1 {
		t.Errorf("the source's: %+v, %v", all, err)
	}

	if all, err := db.Invoices(ctx, 2); err != nil || len(all) != 0 {
		t.Errorf("another source's: %+v, %v", all, err)
	}

	if _, err := db.Invoice(ctx, 2, added[0].ID); err != ErrNotFound {
		t.Errorf("one from another source: %v", err)
	}
}

func TestWhatThereWasGoesToTheSourceInvoicedFrom(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "splitta.db")

	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}

	queries := append([]string{}, migrations[:9]...)
	queries = append(queries,
		`PRAGMA user_version = 9`,
		`INSERT INTO companies (id, name, org_number, database_number, token, connected_at, connected_by,
			customer_number, supplier_number)
			VALUES (1, 'A', '', 10, '{}', '2026-12-01T00:00:00Z', '', '', ''),
			(2, 'B', '', 20, '{}', '2026-12-01T00:00:00Z', '', '7', '8'),
			(3, 'C', '', 30, '', '2026-12-01T00:00:00Z', '', '', '')`,
		`INSERT INTO shares (company_id, share) VALUES (2, 6000)`,
		`INSERT INTO invoices (source_id, company_id, created_at, created_by, period_from, period_to, cost_centers,
			account_from, account_to, lines, net, status)
			VALUES (2, 1, '2026-12-12T10:00:00Z', 'a', '2026-08-01', '2026-11-30', '[]', 4000, 7999, '[]', 0, 'draft')`,
	)

	for _, q := range queries {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	raw.Close()

	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	all, err := db.Companies(ctx, 20)
	if err != nil || len(all) != 3 || all[1].CustomerNumber != "7" || all[1].SupplierNumber != "8" ||
		!all[0].Connected || all[2].Connected {
		t.Errorf("companies %+v, %v", all, err)
	}

	if shares, err := db.Shares(ctx, 20); err != nil || len(shares) != 1 || shares[0] != (Share{2, 6000}) {
		t.Errorf("shares %+v, %v", shares, err)
	}

	if all, err := db.Companies(ctx, 10); err != nil || len(all) != 0 {
		t.Errorf("another source's companies %+v, %v", all, err)
	}
}
