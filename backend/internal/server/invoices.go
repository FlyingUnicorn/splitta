package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/flyingunicorn/fortnox"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"notvoid.se/splitta/backend/internal/api"
	"notvoid.se/splitta/backend/internal/invoicing"
	"notvoid.se/splitta/backend/internal/split"
	"notvoid.se/splitta/backend/internal/store"
)

// vatPercent is vatShare as Fortnox's invoice rows take it.
const vatPercent = vatShare / 100

var errInvoicing = &problem{status: http.StatusConflict, message: "another invoicing is running: wait for it to finish"}

func (s *Server) ListInvoices(ctx context.Context, _ api.ListInvoicesRequestObject) (api.ListInvoicesResponseObject, error) {
	all, err := s.config.Store.Invoices(ctx, s.sourceDatabase(ctx))
	if err != nil {
		return nil, err
	}

	out := make([]api.Invoice, 0, len(all))
	for _, inv := range all {
		out = append(out, invoiceOut(inv))
	}

	return api.ListInvoices200JSONResponse(out), nil
}

// RefreshInvoices fetches from Fortnox how the uploaded invoices stand, one invoicing at a time
// so as to stay within Fortnox's rate. An invoicing whose invoices are both paid or cancelled is
// not fetched again.
func (s *Server) RefreshInvoices(ctx context.Context, _ api.RefreshInvoicesRequestObject) (api.RefreshInvoicesResponseObject, error) {
	all, err := s.config.Store.Invoices(ctx, s.sourceDatabase(ctx))
	if err != nil {
		return nil, err
	}

	errs := []string{}

	for i, inv := range all {
		if inv.Status != store.StatusDone || (settled(inv.CustomerState) && settled(inv.SupplierState)) {
			continue
		}

		f, err := s.fetchFortnox(ctx, inv)
		if err != nil {
			slog.WarnContext(ctx, "fetching from Fortnox failed", "id", inv.ID, "company", inv.CompanyName, "err", err)
			errs = append(errs, fmt.Sprintf("%s, %s – %s: %v", inv.CompanyName,
				inv.From.Format(time.DateOnly), inv.To.Format(time.DateOnly), err))

			continue
		}

		if err := s.config.Store.SetFortnox(ctx, inv.ID, f); err != nil {
			return nil, err
		}

		all[i].Fortnox = f
	}

	out := make([]api.Invoice, 0, len(all))
	for _, inv := range all {
		out = append(out, invoiceOut(inv))
	}

	return api.RefreshInvoices200JSONResponse{Invoices: out, Errors: errs}, nil
}

// settled: an invoice whose state no longer changes on its own.
func settled(state string) bool { return state == store.StatePaid || state == store.StateCancelled }

// fetchFortnox reads the invoicing's customer invoice in the source company and its supplier
// invoice in the company.
func (s *Server) fetchFortnox(ctx context.Context, inv store.Invoice) (store.Fortnox, error) {
	source, err := s.companyClient(inv.SourceID)
	if err != nil {
		return store.Fortnox{}, err
	}

	customer, err := invoicing.GetCustomerInvoice(ctx, source, inv.CustomerInvoice)
	if err != nil {
		return store.Fortnox{}, err
	}

	client, err := s.companyClient(inv.CompanyID)
	if err != nil {
		return store.Fortnox{}, err
	}

	supplier, err := invoicing.GetSupplierInvoice(ctx, client, inv.SupplierInvoice)
	if err != nil {
		return store.Fortnox{}, err
	}

	return store.Fortnox{
		OCR:           customer.OCR,
		CustomerState: customer.State, CustomerVoucher: customer.Voucher,
		SupplierState: supplier.State, SupplierVoucher: supplier.Voucher,
		CheckedAt: time.Now(),
	}, nil
}

func (s *Server) CreateInvoices(ctx context.Context, req api.CreateInvoicesRequestObject) (api.CreateInvoicesResponseObject, error) {
	if req.Body == nil || len(req.Body.Rows) == 0 {
		return nil, badRequest("choose the rows to divide")
	}

	// One at a time, so two cannot both take the same rows.
	if !s.invoicing.TryLock() {
		return nil, errInvoicing
	}
	defer s.invoicing.Unlock()

	b := req.Body

	chosen := map[string]bool{}
	for _, id := range b.Rows {
		chosen[id] = true
	}

	split, err := s.split(ctx, b.From.Time, b.To.Time, b.CostCenters, &b.AccountFrom, &b.AccountTo, chosen)
	if err != nil {
		return nil, err
	}

	plan := split.plan

	var rows []string

	for _, r := range plan.Rows {
		if !chosen[r.Id] {
			continue
		}

		if !r.Included {
			return nil, &problem{status: http.StatusConflict, message: fmt.Sprintf(
				"row %s%d on %d is held by a draft or invoicing, or handled, already: read the rows again", r.Series, r.Number, r.Account)}
		}

		rows = append(rows, r.Id)
	}

	if len(rows) != len(chosen) {
		return nil, &problem{status: http.StatusConflict, message: "some chosen rows are no longer there: read the rows again"}
	}

	// The vouchers of the chosen rows, in their order, each with the sum of those rows.
	var vouchers []store.Voucher

	for _, r := range plan.Rows {
		if !chosen[r.Id] {
			continue
		}

		key := voucherKey(r.Id)
		if len(vouchers) == 0 || vouchers[len(vouchers)-1].Key != key {
			vouchers = append(vouchers, store.Voucher{
				Key: key, Series: r.Series, Number: r.Number, Date: r.Date.Format(time.DateOnly), Description: r.VoucherDescription,
			})
		}

		vouchers[len(vouchers)-1].Amount += r.Amount
	}

	email := s.sessions.GetString(ctx, keyEmail)
	now := time.Now()

	var drafts []store.Invoice

	for i, pc := range plan.Companies {
		if plan.Total.Parts[i] <= 0 {
			continue
		}

		inv := store.Invoice{
			SourceID: split.source.ID, CompanyID: pc.CompanyId, CreatedAt: now, CreatedBy: email,
			From: plan.From.Time, To: plan.To.Time, CostCenters: plan.CostCenters,
			AccountFrom: plan.AccountFrom, AccountTo: plan.AccountTo, Rows: rows, Share: pc.Share,
			Net: plan.Total.Parts[i], Status: store.StatusDraft,
		}

		// Every company's draft has every line, its own part 0 if so, under the same ids: a line
		// is one row of the run, its parts changed side by side.
		original := map[string]int64{}

		for n, l := range split.lines {
			inv.Lines = append(inv.Lines, store.Line{
				ID: int64(n + 1), Account: l.Account, Text: l.Text, Amount: l.Parts[i], Base: l.Total, Voucher: l.Voucher,
			})
			original[l.Voucher] += l.Parts[i]
		}

		// The company's own copy of the vouchers, with its part of each as divided.
		inv.Vouchers = make([]store.Voucher, len(vouchers))
		for n, v := range vouchers {
			o := original[v.Key]
			v.Original = &o
			inv.Vouchers[n] = v
		}

		drafts = append(drafts, inv)
	}

	if len(drafts) == 0 {
		return nil, badRequest("no company has a part above zero of these rows")
	}

	drafts, err = s.config.Store.AddInvoices(ctx, drafts)
	if err != nil {
		return nil, err
	}

	names := map[int64]string{}
	for _, c := range split.companies {
		names[c.ID] = c.Name
	}

	out := make([]api.Invoice, 0, len(drafts))

	for _, inv := range drafts {
		inv.CompanyName = names[inv.CompanyID]
		out = append(out, invoiceOut(inv))

		slog.InfoContext(ctx, "draft made", "id", inv.ID, "company", inv.CompanyName, "net", inv.Net, "by", email)
	}

	return api.CreateInvoices201JSONResponse(out), nil
}

func (s *Server) GetInvoice(ctx context.Context, req api.GetInvoiceRequestObject) (api.GetInvoiceResponseObject, error) {
	inv, err := s.invoice(ctx, req.Id)
	if err != nil {
		return nil, err
	}

	return api.GetInvoice200JSONResponse(invoiceOut(inv)), nil
}

func (s *Server) AddInvoiceRow(ctx context.Context, req api.AddInvoiceRowRequestObject) (api.AddInvoiceRowResponseObject, error) {
	out, err := s.editDraft(ctx, req.Id, func(lines []store.Line) ([]store.Line, error) {
		l, err := lineFrom(req.Body)
		if err != nil {
			return nil, err
		}

		for _, x := range lines {
			l.ID = max(l.ID, x.ID)
		}

		l.ID++

		return append(lines, l), nil
	})
	if err != nil {
		return nil, err
	}

	return api.AddInvoiceRow200JSONResponse(out), nil
}

func (s *Server) UpdateInvoiceRow(ctx context.Context, req api.UpdateInvoiceRowRequestObject) (api.UpdateInvoiceRowResponseObject, error) {
	out, err := s.editDraft(ctx, req.Id, func(lines []store.Line) ([]store.Line, error) {
		i := slices.IndexFunc(lines, func(l store.Line) bool { return l.ID == req.RowId })
		if i < 0 {
			return nil, errNoRow
		}

		l, err := lineFrom(req.Body)
		if err != nil {
			return nil, err
		}

		l.ID, l.Voucher = lines[i].ID, lines[i].Voucher
		if req.Body.Base == nil {
			l.Base = lines[i].Base
		}

		lines[i] = l

		return lines, nil
	})
	if err != nil {
		return nil, err
	}

	return api.UpdateInvoiceRow200JSONResponse(out), nil
}

func (s *Server) DeleteInvoiceRow(ctx context.Context, req api.DeleteInvoiceRowRequestObject) (api.DeleteInvoiceRowResponseObject, error) {
	out, err := s.editDraft(ctx, req.Id, func(lines []store.Line) ([]store.Line, error) {
		i := slices.IndexFunc(lines, func(l store.Line) bool { return l.ID == req.RowId })
		if i < 0 {
			return nil, errNoRow
		}

		return slices.Delete(lines, i, i+1), nil
	})
	if err != nil {
		return nil, err
	}

	return api.DeleteInvoiceRow200JSONResponse(out), nil
}

var (
	errNoRow    = &problem{status: http.StatusNotFound, message: "no such row"}
	errNotDraft = &problem{status: http.StatusConflict, message: "only a draft can be changed, and this one has been uploaded"}
)

// editDraft changes a draft's lines, and answers with the draft as it then is.
func (s *Server) editDraft(ctx context.Context, id int64, change func([]store.Line) ([]store.Line, error)) (api.Invoice, error) {
	inv, err := s.invoice(ctx, id)
	if err != nil {
		return api.Invoice{}, err
	}

	if inv.Status != store.StatusDraft {
		return api.Invoice{}, errNotDraft
	}

	lines, err := change(slices.Clone(inv.Lines))
	if err != nil {
		return api.Invoice{}, err
	}

	if err := s.config.Store.SetLines(ctx, id, lines); errors.Is(err, store.ErrConflict) {
		return api.Invoice{}, errNotDraft
	} else if err != nil {
		return api.Invoice{}, err
	}

	inv, err = s.invoice(ctx, id)
	if err != nil {
		return api.Invoice{}, err
	}

	return invoiceOut(inv), nil
}

// lineFrom is a draft line as changed by hand.
func lineFrom(c *api.InvoiceLineChange) (store.Line, error) {
	if c == nil {
		return store.Line{}, badRequest("no row")
	}

	text := strings.TrimSpace(c.Text)

	switch {
	case c.Account < 1000 || c.Account > 9999:
		return store.Line{}, badRequest("the account must be within 1000–9999")
	case utf8.RuneCountInString(text) > 50:
		return store.Line{}, badRequest("the text can be at most 50 characters, as on a Fortnox invoice row")
	}

	return store.Line{Account: c.Account, Text: text, Amount: c.Amount, Base: deref(c.Base)}, nil
}

func (s *Server) UploadInvoice(ctx context.Context, req api.UploadInvoiceRequestObject) (api.UploadInvoiceResponseObject, error) {
	inv, err := s.invoice(ctx, req.Id)
	if err != nil {
		return nil, err
	}

	if err := uploadable(inv); err != nil {
		return nil, err
	}

	if len(inv.Lines) == 0 || inv.Net <= 0 {
		return nil, badRequest("the draft's rows have to add up to more than zero")
	}

	companies, err := s.config.Store.Companies(ctx, s.sourceDatabase(ctx))
	if err != nil {
		return nil, err
	}

	var source, company store.Company

	for _, c := range companies {
		switch c.ID {
		case inv.SourceID:
			source = c
		case inv.CompanyID:
			company = c
		}
	}

	if company.CustomerNumber == "" || company.SupplierNumber == "" {
		return nil, badRequest("%s has no customer or supplier number: set them under Companies", company.Name)
	}

	if !company.Connected {
		return nil, &problem{status: http.StatusConflict, message: fmt.Sprintf("%s is not connected: connect it again", company.Name)}
	}

	client, err := s.companyClient(source.ID)
	if err != nil {
		return nil, err
	}

	if err := s.config.Store.ClaimInvoice(ctx, inv.ID); errors.Is(err, store.ErrConflict) {
		// Claimed meanwhile: say what it is now.
		if inv, err = s.invoice(ctx, inv.ID); err == nil {
			err = uploadable(inv)
		}

		return nil, cmp.Or(err, error(errUploading))
	} else if err != nil {
		return nil, err
	}

	// Read again once claimed: the lines can no longer change.
	if inv, err = s.invoice(ctx, inv.ID); err != nil {
		return nil, err
	}

	inv = s.carryOn(context.WithoutCancel(ctx), inv, client, company)

	return api.UploadInvoice200JSONResponse(invoiceOut(inv)), nil
}

var errUploading = &problem{status: http.StatusConflict, message: "it is being uploaded, or an upload of it stopped part way: check in Fortnox whether the invoices were made"}

// uploadable is nil if the invoicing can be uploaded: a draft, or one Fortnox refused part way.
func uploadable(inv store.Invoice) error {
	switch inv.Status {
	case store.StatusDraft, store.StatusFailed:
		return nil
	case store.StatusDone:
		return &problem{status: http.StatusConflict, message: "it is uploaded already"}
	case store.StatusUncertain:
		return &problem{status: http.StatusConflict, message: "an upload of it stopped where Fortnox may have made the invoice all the same: check in Fortnox"}
	default:
		return errUploading
	}
}

func (s *Server) DeleteInvoice(ctx context.Context, req api.DeleteInvoiceRequestObject) (api.DeleteInvoiceResponseObject, error) {
	if !s.invoicing.TryLock() {
		return nil, errInvoicing
	}
	defer s.invoicing.Unlock()

	inv, err := s.invoice(ctx, req.Id)
	if err != nil {
		return nil, err
	}

	if err := s.config.Store.DeleteInvoice(ctx, req.Id); errors.Is(err, store.ErrNotFound) {
		return nil, errNoInvoice
	} else if err != nil {
		return nil, err
	}

	slog.InfoContext(ctx, "invoicing deleted", "id", req.Id, "status", inv.Status, "by", s.sessions.GetString(ctx, keyEmail))

	return api.DeleteInvoice204Response{}, nil
}

var errNoInvoice = &problem{status: http.StatusNotFound, message: "no such invoicing"}

// invoice is the invoicing with the id, or a 404.
func (s *Server) invoice(ctx context.Context, id int64) (store.Invoice, error) {
	inv, err := s.config.Store.Invoice(ctx, s.sourceDatabase(ctx), id)
	if errors.Is(err, store.ErrNotFound) {
		return store.Invoice{}, errNoInvoice
	}

	return inv, err
}

// carryOn takes the invoicing as far as it goes from where it stopped, recording each step as it
// is done: the customer invoice in the source company, the supplier invoice in the company, and
// the PDF attached to the latter.
func (s *Server) carryOn(ctx context.Context, inv store.Invoice, sourceClient *fortnox.Client, company store.Company) store.Invoice {
	rows := make([]invoicing.Row, 0, len(inv.Lines))
	for _, l := range inv.Lines {
		// A line this company has no part of is not on its invoices.
		if l.Amount == 0 {
			continue
		}

		// Recorded before lines had texts.
		text := l.Text
		if text == "" {
			text = strconv.Itoa(int(l.Account))
		}

		rows = append(rows, invoicing.Row{Account: l.Account, Description: text, Amount: l.Amount})
	}

	save := func() {
		if err := s.config.Store.SaveInvoice(ctx, inv); err != nil {
			slog.ErrorContext(ctx, "recording the invoicing failed", "id", inv.ID, "invoice", inv, "err", err)
		}
	}

	stop := func(err error) store.Invoice {
		inv.Status, inv.Error = store.StatusUncertain, err.Error()
		// Without a token the request was never sent.
		if errors.Is(err, invoicing.ErrRefused) || errors.Is(err, errReconnect) {
			inv.Status = store.StatusFailed
			// Nothing was made in Fortnox: it is a draft again, to change and upload again.
			if inv.CustomerInvoice == "" {
				inv.Status = store.StatusDraft
			}
		}

		slog.WarnContext(ctx, "invoicing stopped", "id", inv.ID, "company", company.Name, "status", inv.Status, "err", err)
		save()

		return inv
	}

	// A step that only reads stops as failed: nothing was made, so retrying is safe.
	refused := func(err error) error { return fmt.Errorf("%w: %w", invoicing.ErrRefused, err) }

	inv.Status, inv.Error = store.StatusPending, ""

	var customer invoicing.CustomerInvoice

	if inv.CustomerInvoice == "" {
		var err error

		customer, err = invoicing.CreateCustomerInvoice(ctx, sourceClient, company.CustomerNumber,
			remarks(inv), fmt.Sprintf("splitta %d", inv.ID), vatPercent, rows)
		if err != nil {
			return stop(err)
		}

		inv.CustomerInvoice, inv.Total, inv.VAT = customer.DocumentNumber, customer.Total, customer.VAT
		inv.OCR, inv.CustomerState = customer.OCR, customer.State
		save()
	}

	client, err := s.companyClient(company.ID)
	if err != nil {
		return stop(refused(err))
	}

	if inv.SupplierInvoice == "" {
		if customer.DocumentNumber == "" {
			if customer, err = invoicing.GetCustomerInvoice(ctx, sourceClient, inv.CustomerInvoice); err != nil {
				return stop(refused(err))
			}
		}

		given, err := invoicing.CreateSupplierInvoice(ctx, client, company.SupplierNumber, customer, rows)
		inv.SupplierInvoice = given
		if given != "" {
			// Made unbooked.
			inv.SupplierState = store.StateUnbooked
		}

		if err != nil {
			return stop(err)
		}

		save()
	}

	if !inv.Attached {
		pdf, err := invoicing.Preview(ctx, sourceClient, inv.CustomerInvoice)
		if err != nil {
			return stop(refused(err))
		}

		if err := invoicing.Attach(ctx, client, inv.SupplierInvoice, "invoice-"+inv.CustomerInvoice+".pdf", pdf); err != nil {
			return stop(err)
		}

		inv.Attached = true
	}

	inv.Status = store.StatusDone
	save()

	slog.InfoContext(ctx, "invoiced", "id", inv.ID, "company", company.Name,
		"customer_invoice", inv.CustomerInvoice, "supplier_invoice", inv.SupplierInvoice)

	return inv
}

// remarks is what the customer invoice says it is for.
func remarks(inv store.Invoice) string {
	r := inv.From.Format(time.DateOnly) + " – " + inv.To.Format(time.DateOnly)
	if len(inv.CostCenters) > 0 {
		r += ", " + strings.Join(inv.CostCenters, ", ")
	}

	return r
}

func invoiceOut(inv store.Invoice) api.Invoice {
	lines := make([]api.InvoiceLine, 0, len(inv.Lines))
	for _, l := range inv.Lines {
		lines = append(lines, api.InvoiceLine{Id: l.ID, Account: l.Account, Text: l.Text, Amount: l.Amount, Base: l.Base})
	}

	// Until Fortnox has made the customer invoice, what it is expected to come to.
	total, vat := inv.Total, inv.VAT
	if inv.CustomerInvoice == "" {
		vat = split.Percentage(inv.Net, vatShare)
		total = inv.Net + vat
	}

	ccs := inv.CostCenters
	if ccs == nil {
		ccs = []string{}
	}

	// Each voucher with the company's part of it: its lines' sum, as they now are.
	vouchers := make([]api.InvoiceVoucher, 0, len(inv.Vouchers))
	for _, v := range inv.Vouchers {
		var part int64

		for _, l := range inv.Lines {
			if l.Voucher == v.Key {
				part += l.Amount
			}
		}

		vouchers = append(vouchers, api.InvoiceVoucher{
			Series: v.Series, Number: v.Number, Date: v.Date, Description: v.Description, Amount: v.Amount, Part: part,
			Original: v.Original,
		})
	}

	return api.Invoice{
		Id: inv.ID, CompanyId: inv.CompanyID, CompanyName: inv.CompanyName,
		CreatedAt: inv.CreatedAt, CreatedBy: inv.CreatedBy,
		From: openapi_types.Date{Time: inv.From}, To: openapi_types.Date{Time: inv.To},
		CostCenters: ccs, AccountFrom: inv.AccountFrom, AccountTo: inv.AccountTo,
		Share: inv.Share, Lines: lines, Net: inv.Net, Vouchers: vouchers,
		CustomerInvoice: inv.CustomerInvoice, Total: total, Vat: vat,
		SupplierInvoice: inv.SupplierInvoice, Attached: inv.Attached,
		Status: api.InvoiceStatus(inv.Status), Error: inv.Error,
		Ocr: inv.OCR, CustomerVoucher: inv.CustomerVoucher, SupplierVoucher: inv.SupplierVoucher,
		CustomerState: fortnoxState(inv.CustomerState), SupplierState: fortnoxState(inv.SupplierState),
		CheckedAt: timeOrNil(inv.CheckedAt),
	}
}

func fortnoxState(s string) *api.FortnoxState {
	if s == "" {
		return nil
	}

	st := api.FortnoxState(s)

	return &st
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}

	return &t
}
