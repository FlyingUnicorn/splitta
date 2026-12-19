package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"
	"golang.org/x/oauth2"

	"notvoid.se/splitta/backend/internal/api"
	"notvoid.se/splitta/backend/internal/ledger"
	"notvoid.se/splitta/backend/internal/store"
)

// fakeFortnox answers the calls invoicing makes, for two companies told apart by their tokens,
// and keeps what it was sent.
type fakeFortnox struct {
	mu       sync.Mutex
	requests []fakeRequest

	// failCustomer, failConnect: the status to answer the next such request with, once.
	failCustomer int
	failConnect  int
	// booked: whether the invoices are booked, the customer invoice paid, when read.
	booked bool
}

type fakeRequest struct {
	token, method, path string
	body                map[string]any
}

func (f *fakeFortnox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	req := fakeRequest{token: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), method: r.Method, path: r.URL.Path}

	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &req.body)
	}

	if r.URL.Path == "/3/archive" {
		req.path += "?folderid=" + r.URL.Query().Get("folderid")
	}

	f.requests = append(f.requests, req)

	answer := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}

	invoice := map[string]any{"Invoice": map[string]any{
		"DocumentNumber": "42", "OCR": "4242", "InvoiceDate": "2026-12-12", "DueDate": "2027-01-11",
		"Net": 750, "TotalVAT": 187.5, "RoundOff": 0, "Total": 937.5,
	}}

	switch req.method + " " + req.path {
	case "POST /3/invoices":
		if f.failCustomer != 0 {
			answer(f.failCustomer, map[string]any{"ErrorInformation": map[string]any{"message": "no", "code": 1}})
			f.failCustomer = 0

			return
		}

		answer(201, invoice)
	case "GET /3/invoices/42":
		if f.booked {
			inv := invoice["Invoice"].(map[string]any)
			inv["Booked"], inv["Balance"], inv["VoucherSeries"], inv["VoucherNumber"] = true, 0, "B", 12
		}

		answer(200, invoice)
	case "GET /3/supplierinvoices/7":
		// Booked as a string, the voucher only in Vouchers, after a payment's.
		answer(200, map[string]any{"SupplierInvoice": map[string]any{
			"GivenNumber": "7", "Credit": "false", "Booked": fmt.Sprint(f.booked), "Balance": "937.50",
			"Vouchers": []map[string]any{
				{"Series": "L", "Number": 3, "ReferenceType": "SUPPLIERPAYMENT"},
				{"Series": "K", "Number": 5, "ReferenceType": "SUPPLIERINVOICE"},
			},
		}})
	case "GET /3/invoices/42/preview":
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte("%PDF-1.7 test"))
	case "POST /3/supplierinvoices":
		// Fortnox writes Credit as a string, which the fortnox package's own type does not read.
		answer(201, map[string]any{"SupplierInvoice": map[string]any{
			"GivenNumber": "7", "SupplierNumber": "S1", "Credit": "false", "Total": req.body["SupplierInvoice"].(map[string]any)["Total"],
		}})
	case "POST /3/archive?folderid=inbox_s":
		answer(201, map[string]any{"File": map[string]any{"Id": "file-1", "ArchiveFileId": "a-1"}})
	case "POST /3/supplierinvoicefileconnections":
		if f.failConnect != 0 {
			answer(f.failConnect, map[string]any{"ErrorInformation": map[string]any{"Message": "not now", "Code": 2}})
			f.failConnect = 0

			return
		}

		answer(201, map[string]any{"SupplierInvoiceFileConnection": map[string]any{"FileId": "file-1", "SupplierInvoiceNumber": "7"}})
	case "DELETE /3/archive/file-1":
		w.WriteHeader(204)
	default:
		answer(404, map[string]any{"ErrorInformation": map[string]any{"message": "unknown " + req.method + " " + req.path}})
	}
}

// sent are the requests made, as "token METHOD path".
func (f *fakeFortnox) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []string
	for _, r := range f.requests {
		out = append(out, r.token+" "+r.method+" "+r.path)
	}

	return out
}

func (f *fakeFortnox) body(method, path string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, r := range f.requests {
		if r.method == method && r.path == path {
			return r.body
		}
	}

	return nil
}

type invoicingTest struct {
	s       *Server
	db      *store.DB
	fortnox *fakeFortnox
	ctx     context.Context
	source  int64
	b       int64
	request api.CreateInvoicesJSONRequestBody
}

// newInvoicingTest has a source company with November's rows on 5010 and 6110 read already, and
// B taking half of them.
func newInvoicingTest(t *testing.T) *invoicingTest {
	t.Helper()

	s, db := newServer(t)

	fake := &fakeFortnox{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)

	s.config.FortnoxAPIURL = srv.URL

	ctx := context.Background()

	connectWith := func(name string, number int, token string) int64 {
		id, _, err := db.Connect(ctx, 1, store.Company{Name: name, OrgNumber: sourceOrg, DatabaseNumber: number, ConnectedAt: time.Now()},
			&oauth2.Token{AccessToken: token, Expiry: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}

		return id
	}

	source := connectWith("Source AB", 1, "source")
	b := connectWith("B AB", 2, "b")

	if err := db.SetParties(ctx, 1, b, "C3", "S1"); err != nil {
		t.Fatal(err)
	}

	if err := db.SetShares(ctx, 1, []store.Share{{CompanyID: b, Share: 5000}}); err != nil {
		t.Fatal(err)
	}

	ctx, err := s.sessions.Load(ctx, "")
	if err != nil {
		t.Fatal(err)
	}

	s.sessions.Put(ctx, keySourceDatabase, 1)
	s.sessions.Put(ctx, keyEmail, "a@example.se")

	from, to := date("2026-11-01"), date("2026-11-30")

	filter := ledger.Filter{From: from, To: to, AccountFrom: defaultAccountFrom, AccountTo: defaultAccountTo}

	_, err = s.rows.get(ctx, source, filter, func(context.Context) ([]ledger.Row, error) {
		return []ledger.Row{
			{Year: 7, Series: "A", Number: 1, Voucher: "Hyra november", Date: date("2026-11-03"), Account: 5010, CostCenter: "BT", Amount: 100000},
			{Year: 7, Series: "A", Number: 2, Line: 1, Date: date("2026-11-04"), Account: 6110, CostCenter: "AD", Amount: 50000},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return &invoicingTest{
		s: s, db: db, fortnox: fake, ctx: ctx, source: source, b: b,
		request: api.CreateInvoicesJSONRequestBody{
			From: openapi_types.Date{Time: from}, To: openapi_types.Date{Time: to}, CostCenters: []string{},
			AccountFrom: defaultAccountFrom, AccountTo: defaultAccountTo,
			Rows: []string{"7-A-1-0", "7-A-2-1"},
		},
	}
}

func (it *invoicingTest) create(t *testing.T) ([]api.Invoice, error) {
	t.Helper()

	body := it.request

	resp, err := it.s.CreateInvoices(it.ctx, api.CreateInvoicesRequestObject{Body: &body})
	if err != nil {
		return nil, err
	}

	return resp.(api.CreateInvoices201JSONResponse), nil
}

func (it *invoicingTest) upload(id int64) (api.Invoice, error) {
	resp, err := it.s.UploadInvoice(it.ctx, api.UploadInvoiceRequestObject{Id: id})
	if err != nil {
		return api.Invoice{}, err
	}

	return api.Invoice(resp.(api.UploadInvoice200JSONResponse)), nil
}

// draft is the one draft made of the request.
func (it *invoicingTest) draft(t *testing.T) api.Invoice {
	t.Helper()

	got, err := it.create(t)
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 1 {
		t.Fatalf("got %+v", got)
	}

	return got[0]
}

func (it *invoicingTest) plan(t *testing.T) api.Plan {
	t.Helper()

	r := it.request

	resp, err := it.s.GetPlan(it.ctx, api.GetPlanRequestObject{Params: api.GetPlanParams{
		From: r.From, To: r.To, AccountFrom: &r.AccountFrom, AccountTo: &r.AccountTo,
	}})
	if err != nil {
		t.Fatal(err)
	}

	return api.Plan(resp.(api.GetPlan200JSONResponse))
}

func status(err error) int {
	var p *problem
	if errors.As(err, &p) {
		return p.status
	}

	return 0
}

func TestDraftThenUploadMakesBothAndAttaches(t *testing.T) {
	it := newInvoicingTest(t)

	draft := it.draft(t)

	lines, _ := json.Marshal(draft.Lines)
	if draft.Status != api.Draft || draft.Net != 75000 || draft.Vat != 18750 || draft.Total != 93750 || draft.Share != 5000 ||
		draft.CompanyName != "B AB" || draft.CustomerInvoice != "" ||
		string(lines) != `[{"account":5010,"amount":50000,"base":100000,"id":1,"text":"A1 Hyra november"},`+
			`{"account":6110,"amount":25000,"base":50000,"id":2,"text":"A2"}]` {
		t.Errorf("draft %+v\nlines %s", draft, lines)
	}

	if sent := it.fortnox.sent(); len(sent) != 0 {
		t.Errorf("a draft sent %v", sent)
	}

	vouchers, _ := json.Marshal(draft.Vouchers)
	if string(vouchers) != `[{"amount":100000,"date":"2026-11-03","description":"Hyra november","number":1,"original":50000,"part":50000,"series":"A"},`+
		`{"amount":50000,"date":"2026-11-04","description":"","number":2,"original":25000,"part":25000,"series":"A"}]` {
		t.Errorf("vouchers %s", vouchers)
	}

	// The draft holds its rows.
	p := it.plan(t)
	if p.Total.Total != 0 || !p.Rows[0].Invoiced || p.Rows[0].Included || !p.Rows[1].Invoiced || p.Rows[1].Included {
		t.Errorf("plan with a draft: %+v", p)
	}

	inv, err := it.upload(draft.Id)
	if err != nil {
		t.Fatal(err)
	}

	if inv.Status != api.Done || inv.CustomerInvoice != "42" || inv.SupplierInvoice != "7" || !inv.Attached ||
		inv.Net != 75000 || inv.Total != 93750 || inv.Vat != 18750 {
		t.Errorf("uploaded %+v", inv)
	}

	want := []string{
		"source POST /3/invoices",
		"b POST /3/supplierinvoices",
		"source GET /3/invoices/42/preview",
		"b POST /3/archive?folderid=inbox_s",
		"b POST /3/supplierinvoicefileconnections",
	}
	if got := it.fortnox.sent(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("sent\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	customer, _ := json.Marshal(it.fortnox.body("POST", "/3/invoices"))
	if want := `{"Invoice":{"CustomerNumber":"C3","ExternalInvoiceReference1":"splitta 1","InvoiceRows":[` +
		`{"AccountNumber":5010,"DeliveredQuantity":1,"Description":"A1 Hyra november","Price":500,"VAT":25},` +
		`{"AccountNumber":6110,"DeliveredQuantity":1,"Description":"A2","Price":250,"VAT":25}],` +
		`"Remarks":"2026-11-01 – 2026-11-30"}}`; string(customer) != want {
		t.Errorf("customer invoice\n%s\nwant\n%s", customer, want)
	}

	supplier := it.fortnox.body("POST", "/3/supplierinvoices")["SupplierInvoice"].(map[string]any)
	for k, v := range map[string]any{
		"SupplierNumber": "S1", "InvoiceNumber": "42", "OCR": "4242", "InvoiceDate": "2026-12-12", "DueDate": "2027-01-11",
		"Total": "937.50", "VAT": "187.50", "RoundOffValue": "0.00", "Currency": "SEK",
	} {
		if supplier[k] != v {
			t.Errorf("supplier invoice %s: got %v, want %v", k, supplier[k], v)
		}
	}

	rows, _ := json.Marshal(supplier["SupplierInvoiceRows"])
	if want := `[{"Account":5010,"Debit":500,"TransactionInformation":"A1 Hyra november"},{"Account":6110,"Debit":250,"TransactionInformation":"A2"}]`; string(rows) != want {
		t.Errorf("supplier invoice rows\n%s\nwant\n%s", rows, want)
	}

	connection, _ := json.Marshal(it.fortnox.body("POST", "/3/supplierinvoicefileconnections"))
	if want := `{"SupplierInvoiceFileConnection":{"FileId":"file-1","SupplierInvoiceNumber":"7"}}`; string(connection) != want {
		t.Errorf("connection %s", connection)
	}

	all, _ := it.db.Invoices(it.ctx, 1)
	if len(all) != 1 || all[0].Status != store.StatusDone || all[0].SourceID != it.source || all[0].CreatedBy != "a@example.se" ||
		strings.Join(all[0].Rows, " ") != "7-A-1-0 7-A-2-1" {
		t.Errorf("kept %+v", all)
	}

	if _, err := it.upload(draft.Id); status(err) != http.StatusConflict {
		t.Errorf("uploading again: %v", err)
	}

	if _, err := it.create(t); status(err) != http.StatusConflict {
		t.Errorf("the same rows again: %v", err)
	}

	if _, err := it.s.DeleteInvoice(it.ctx, api.DeleteInvoiceRequestObject{Id: inv.Id}); err != nil {
		t.Fatal(err)
	}

	if _, err := it.create(t); err != nil {
		t.Errorf("after deleting: %v", err)
	}
}

func TestCreateInvoicesRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*invoicingTest)
		status int
	}{
		"no rows":         {func(it *invoicingTest) { it.request.Rows = nil }, http.StatusBadRequest},
		"an unknown row":  {func(it *invoicingTest) { it.request.Rows = append(it.request.Rows, "7-A-9-0") }, http.StatusConflict},
		"no shares":       {func(it *invoicingTest) { _ = it.db.SetShares(it.ctx, 1, nil) }, http.StatusBadRequest},
		"another running": {func(it *invoicingTest) { it.s.invoicing.Lock() }, http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			it := newInvoicingTest(t)
			tc.change(it)

			if _, err := it.create(t); status(err) != tc.status {
				t.Errorf("got %v, want status %d", err, tc.status)
			}

			if all, _ := it.db.Invoices(it.ctx, 1); len(all) != 0 {
				t.Errorf("kept %+v", all)
			}
		})
	}
}

func TestCreateInvoicesTakesOnlyTheChosenRows(t *testing.T) {
	it := newInvoicingTest(t)

	it.request.Rows = []string{"7-A-1-0"}

	if d := it.draft(t); d.Net != 50000 || len(d.Lines) != 1 || d.Lines[0].Account != 5010 {
		t.Errorf("got %+v", d)
	}

	if _, err := it.create(t); status(err) != http.StatusConflict {
		t.Errorf("a held row again: %v", err)
	}

	// Later, 6110 is what is left.
	it.request.Rows = []string{"7-A-2-1"}

	if d := it.draft(t); d.Net != 25000 || len(d.Lines) != 1 || d.Lines[0].Account != 6110 {
		t.Errorf("then %+v", d)
	}

	all, _ := it.db.Invoices(it.ctx, 1)
	if len(all) != 2 || strings.Join(all[0].Rows, " ") != "7-A-2-1" || strings.Join(all[1].Rows, " ") != "7-A-1-0" {
		t.Errorf("kept %+v", all)
	}
}

func TestEditDraft(t *testing.T) {
	it := newInvoicingTest(t)
	draft := it.draft(t)

	edit := func(name string, f func() (any, error)) api.Invoice {
		t.Helper()

		resp, err := f()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		switch r := resp.(type) {
		case api.AddInvoiceRow200JSONResponse:
			return api.Invoice(r)
		case api.UpdateInvoiceRow200JSONResponse:
			return api.Invoice(r)
		case api.DeleteInvoiceRow200JSONResponse:
			return api.Invoice(r)
		}

		t.Fatalf("%s: %T", name, resp)

		return api.Invoice{}
	}

	add := func(c api.InvoiceLineChange) (any, error) {
		return it.s.AddInvoiceRow(it.ctx, api.AddInvoiceRowRequestObject{Id: draft.Id, Body: &c})
	}

	update := func(row int64, c api.InvoiceLineChange) (any, error) {
		return it.s.UpdateInvoiceRow(it.ctx, api.UpdateInvoiceRowRequestObject{Id: draft.Id, RowId: row, Body: &c})
	}

	remove := func(row int64) (any, error) {
		return it.s.DeleteInvoiceRow(it.ctx, api.DeleteInvoiceRowRequestObject{Id: draft.Id, RowId: row})
	}

	d := edit("add", func() (any, error) { return add(api.InvoiceLineChange{Account: 6540, Text: " Licens ", Amount: 10000}) })
	if l := d.Lines[2]; len(d.Lines) != 3 || l.Id != 3 || l.Text != "Licens" || l.Base != 0 || d.Net != 85000 || d.Vat != 21250 {
		t.Errorf("added %+v", d)
	}

	d = edit("update", func() (any, error) {
		return update(1, api.InvoiceLineChange{Account: 5010, Text: "Hyra", Amount: 40000})
	})
	if l := d.Lines[0]; l.Id != 1 || l.Amount != 40000 || l.Text != "Hyra" || l.Base != 100000 || d.Net != 75000 {
		t.Errorf("updated %+v", d)
	}

	d = edit("delete", func() (any, error) { return remove(2) })
	if len(d.Lines) != 2 || d.Lines[1].Id != 3 || d.Net != 50000 {
		t.Errorf("deleted %+v", d)
	}

	for name, tc := range map[string]struct {
		f      func() (any, error)
		status int
	}{
		"a low account": {func() (any, error) { return add(api.InvoiceLineChange{Account: 999, Amount: 1}) }, http.StatusBadRequest},
		"a long text": {func() (any, error) {
			return add(api.InvoiceLineChange{Account: 5010, Text: strings.Repeat("å", 51), Amount: 1})
		}, http.StatusBadRequest},
		"an unknown row":    {func() (any, error) { return update(9, api.InvoiceLineChange{Account: 5010, Amount: 1}) }, http.StatusNotFound},
		"deleting it twice": {func() (any, error) { return remove(2) }, http.StatusNotFound},
	} {
		if _, err := tc.f(); status(err) != tc.status {
			t.Errorf("%s: got %v, want status %d", name, err, tc.status)
		}
	}

	// A row at 0 is kept in the draft, and left off the invoices. Added with the sum it is a share
	// of, it keeps it.
	base := int64(20000)
	d = edit("zero", func() (any, error) {
		return add(api.InvoiceLineChange{Account: 6110, Text: "Inget", Amount: 0, Base: &base})
	})
	if len(d.Lines) != 3 || d.Lines[2].Amount != 0 || d.Lines[2].Base != 20000 || d.Net != 50000 {
		t.Errorf("a row at 0: %+v", d)
	}

	if _, err := it.upload(draft.Id); err != nil {
		t.Fatal(err)
	}

	customer, _ := json.Marshal(it.fortnox.body("POST", "/3/invoices")["Invoice"].(map[string]any)["InvoiceRows"])
	if want := `[{"AccountNumber":5010,"DeliveredQuantity":1,"Description":"Hyra","Price":400,"VAT":25},` +
		`{"AccountNumber":6540,"DeliveredQuantity":1,"Description":"Licens","Price":100,"VAT":25}]`; string(customer) != want {
		t.Errorf("customer invoice rows\n%s\nwant\n%s", customer, want)
	}

	if _, err := remove(1); status(err) != http.StatusConflict {
		t.Errorf("changing an uploaded one: %v", err)
	}
}

func TestUploadRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*invoicingTest, int64)
		status int
	}{
		"no customer number": {func(it *invoicingTest, _ int64) { _ = it.db.SetParties(it.ctx, 1, it.b, "", "S1") }, http.StatusBadRequest},
		"not connected":      {func(it *invoicingTest, _ int64) { _, _ = it.db.Disconnect(it.ctx, 1, it.b) }, http.StatusConflict},
		"nothing to invoice": {func(it *invoicingTest, id int64) { _ = it.db.SetLines(it.ctx, id, nil) }, http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			it := newInvoicingTest(t)
			draft := it.draft(t)
			tc.change(it, draft.Id)

			if _, err := it.upload(draft.Id); status(err) != tc.status {
				t.Errorf("got %v, want status %d", err, tc.status)
			}

			if inv, _ := it.db.Invoice(it.ctx, 1, draft.Id); inv.Status != store.StatusDraft {
				t.Errorf("left %+v", inv)
			}

			if sent := it.fortnox.sent(); len(sent) != 0 {
				t.Errorf("sent %v", sent)
			}
		})
	}
}

func TestUploadRefusedBeforeAnythingIsADraftAgain(t *testing.T) {
	it := newInvoicingTest(t)
	draft := it.draft(t)
	it.fortnox.failCustomer = http.StatusBadRequest

	inv, err := it.upload(draft.Id)
	if err != nil {
		t.Fatal(err)
	}

	if inv.Status != api.Draft || inv.CustomerInvoice != "" || !strings.Contains(inv.Error, "no") {
		t.Fatalf("got %+v", inv)
	}

	// Changing it clears the error.
	resp, err := it.s.DeleteInvoiceRow(it.ctx, api.DeleteInvoiceRowRequestObject{Id: draft.Id, RowId: 2})
	if err != nil {
		t.Fatal(err)
	}

	if d := resp.(api.DeleteInvoiceRow200JSONResponse); d.Error != "" || d.Net != 50000 {
		t.Errorf("changed %+v", d)
	}

	if inv, err := it.upload(draft.Id); err != nil || inv.Status != api.Done {
		t.Errorf("uploaded again: %+v, %v", inv, err)
	}
}

func TestUploadRetriesFromTheStepThatFailed(t *testing.T) {
	it := newInvoicingTest(t)
	draft := it.draft(t)
	it.fortnox.failConnect = http.StatusBadRequest

	inv, err := it.upload(draft.Id)
	if err != nil {
		t.Fatal(err)
	}

	if inv.Status != api.Failed || inv.CustomerInvoice != "42" || inv.SupplierInvoice != "7" || inv.Attached ||
		!strings.Contains(inv.Error, "not now") {
		t.Fatalf("got %+v", inv)
	}

	// The file that was not connected is removed.
	if sent := it.fortnox.sent(); sent[len(sent)-1] != "b DELETE /3/archive/file-1" {
		t.Errorf("sent %v", sent)
	}

	// Made in Fortnox in part, so no longer a draft to change.
	if _, err := it.s.DeleteInvoiceRow(it.ctx, api.DeleteInvoiceRowRequestObject{Id: draft.Id, RowId: 1}); status(err) != http.StatusConflict {
		t.Errorf("changing a failed one: %v", err)
	}

	before := len(it.fortnox.sent())

	if inv, err := it.upload(draft.Id); err != nil || inv.Status != api.Done || !inv.Attached || inv.Error != "" {
		t.Errorf("uploaded again: %+v, %v", inv, err)
	}

	// Neither invoice is made again.
	want := []string{
		"source GET /3/invoices/42/preview",
		"b POST /3/archive?folderid=inbox_s",
		"b POST /3/supplierinvoicefileconnections",
	}
	if got := it.fortnox.sent()[before:]; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("sent\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestUploadThatMayHaveMadeSomethingIsUncertain(t *testing.T) {
	it := newInvoicingTest(t)
	draft := it.draft(t)
	it.fortnox.failCustomer = http.StatusInternalServerError

	inv, err := it.upload(draft.Id)
	if err != nil {
		t.Fatal(err)
	}

	if inv.Status != api.Uncertain || inv.CustomerInvoice != "" {
		t.Fatalf("got %+v", inv)
	}

	if _, err := it.upload(draft.Id); status(err) != http.StatusConflict {
		t.Errorf("uploading an uncertain one: %v", err)
	}
}

func TestRefreshReadsHowTheInvoicesStand(t *testing.T) {
	it := newInvoicingTest(t)

	inv, err := it.upload(it.draft(t).Id)
	if err != nil {
		t.Fatal(err)
	}

	if inv.Ocr != "4242" || deref(inv.CustomerState) != api.Unbooked || deref(inv.SupplierState) != api.Unbooked ||
		inv.CustomerVoucher != "" || inv.CheckedAt != nil {
		t.Errorf("uploaded %+v", inv)
	}

	refresh := func() api.InvoicesFromFortnox {
		t.Helper()

		resp, err := it.s.RefreshInvoices(it.ctx, api.RefreshInvoicesRequestObject{})
		if err != nil {
			t.Fatal(err)
		}

		return api.InvoicesFromFortnox(resp.(api.RefreshInvoices200JSONResponse))
	}

	it.fortnox.booked = true

	got := refresh()
	if len(got.Errors) != 0 || len(got.Invoices) != 1 {
		t.Fatalf("refresh %+v", got)
	}

	inv = got.Invoices[0]
	if deref(inv.CustomerState) != api.Paid || inv.CustomerVoucher != "B 12" ||
		deref(inv.SupplierState) != api.Booked || inv.SupplierVoucher != "K 5" || inv.CheckedAt == nil {
		t.Errorf("refreshed %+v", inv)
	}

	// Kept.
	all, err := it.s.ListInvoices(it.ctx, api.ListInvoicesRequestObject{})
	if err != nil {
		t.Fatal(err)
	}

	if kept := all.(api.ListInvoices200JSONResponse)[0]; kept.SupplierVoucher != "K 5" || kept.CheckedAt == nil {
		t.Errorf("kept %+v", kept)
	}
}

func TestHandledRowsAreNotSplit(t *testing.T) {
	it := newInvoicingTest(t)

	if _, err := it.s.HandleRows(it.ctx, api.HandleRowsRequestObject{Body: &api.RowIds{Rows: []string{"7-A-1-0"}}}); err != nil {
		t.Fatal(err)
	}

	p := it.plan(t)
	if !p.Rows[0].Handled || p.Rows[0].Included || p.Rows[1].Handled || !p.Rows[1].Included || p.Total.Total != 50000 {
		t.Errorf("plan with a handled row: %+v", p)
	}

	if _, err := it.create(t); status(err) != http.StatusConflict {
		t.Errorf("a draft of a handled row: got %v, want status 409", err)
	}

	if _, err := it.s.ReopenRows(it.ctx, api.ReopenRowsRequestObject{Body: &api.RowIds{Rows: []string{"7-A-1-0"}}}); err != nil {
		t.Fatal(err)
	}

	if p := it.plan(t); p.Rows[0].Handled || !p.Rows[0].Included {
		t.Errorf("plan after opening it again: %+v", p.Rows[0])
	}

	// A row in a draft is not marked.
	it.draft(t)

	if _, err := it.s.HandleRows(it.ctx, api.HandleRowsRequestObject{Body: &api.RowIds{Rows: []string{"7-A-2-1"}}}); status(err) != http.StatusConflict {
		t.Errorf("handling a row in a draft: got %v, want status 409", err)
	}
}

func TestAnotherSourceSeesNoneOfTheInvoicings(t *testing.T) {
	it := newInvoicingTest(t)
	draft := it.draft(t)

	// Signed in to another Fortnox database with the source's organisation number.
	it.s.sessions.Put(it.ctx, keySourceDatabase, 2)

	resp, err := it.s.ListInvoices(it.ctx, api.ListInvoicesRequestObject{})
	if err != nil || len(resp.(api.ListInvoices200JSONResponse)) != 0 {
		t.Errorf("listed %+v, %v", resp, err)
	}

	var p *problem
	if _, err := it.s.GetInvoice(it.ctx, api.GetInvoiceRequestObject{Id: draft.Id}); !errors.As(err, &p) || p.status != http.StatusNotFound {
		t.Errorf("reading it: %v", err)
	}

	if _, err := it.s.DeleteInvoice(it.ctx, api.DeleteInvoiceRequestObject{Id: draft.Id}); !errors.As(err, &p) || p.status != http.StatusNotFound {
		t.Errorf("forgetting it: %v", err)
	}

	shares, err := it.s.GetShares(it.ctx, api.GetSharesRequestObject{})
	if err != nil || len(shares.(api.GetShares200JSONResponse).Shares) != 0 {
		t.Errorf("shares %+v, %v", shares, err)
	}

	companies, err := it.s.ListCompanies(it.ctx, api.ListCompaniesRequestObject{})
	if err != nil || len(companies.(api.ListCompanies200JSONResponse)) != 0 {
		t.Errorf("companies %+v, %v", companies, err)
	}
}
