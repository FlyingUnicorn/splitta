// Package invoicing makes the invoices that pass costs on in Fortnox: a customer invoice in the
// source company, a supplier invoice with the same figures in the receiving company, and the
// customer invoice's PDF attached to the supplier invoice. Everything is left unbooked.
//
// A call that makes something in Fortnox returns an error wrapping ErrRefused when Fortnox
// refused it, so nothing was made. Any other error may have made it all the same: the request
// went, and the answer was lost or did not read.
package invoicing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/flyingunicorn/fortnox"
	"github.com/flyingunicorn/fortnox/fortnoxapi"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

// ErrRefused is Fortnox refusing a request: nothing was made by it.
var ErrRefused = errors.New("refused by Fortnox")

// supplierInvoiceFolder is the archive folder a file has to be uploaded to before Fortnox
// connects it to a supplier invoice; from the archive's root it refuses (error 2000700). The
// upload goes through /3/archive, which the archive scope allows, and not /3/inbox, which needs
// a scope of its own. Fortnox moves the file out of the folder once it is connected.
const supplierInvoiceFolder = "inbox_s"

// Row is an amount on an account, in öre, with the text the invoices show for it.
type Row struct {
	Account     int32
	Description string
	Amount      int64
}

// CustomerInvoice is a customer invoice as Fortnox made it. Amounts in öre, dates as Fortnox
// writes them.
type CustomerInvoice struct {
	DocumentNumber string
	OCR            string
	InvoiceDate    string
	DueDate        string
	Net            int64
	VAT            int64
	RoundOff       int64
	Total          int64
	// State is one of the store's states: unbooked, booked, paid or cancelled.
	State string
	// Voucher is the voucher it was booked with, as "B 12"; empty if it is not booked.
	Voucher string
}

// SupplierInvoice is how a supplier invoice stands in Fortnox.
type SupplierInvoice struct {
	State   string
	Voucher string
}

// CreateCustomerInvoice makes an unbooked customer invoice to the customer, a row per account at
// vat percent. Fortnox dates it today and takes the payment terms from the customer. Each row is
// income on the account it names, so the source's cost accounts are credited when it is booked.
func CreateCustomerInvoice(ctx context.Context, c *fortnox.Client, customer, remarks, reference string, vat int, rows []Row) (CustomerInvoice, error) {
	type row struct {
		AccountNumber     int32   `json:"AccountNumber"`
		Description       string  `json:"Description"`
		DeliveredQuantity int     `json:"DeliveredQuantity"`
		Price             float64 `json:"Price"`
		VAT               int     `json:"VAT"`
	}

	type invoice struct {
		CustomerNumber            string `json:"CustomerNumber"`
		Remarks                   string `json:"Remarks,omitempty"`
		ExternalInvoiceReference1 string `json:"ExternalInvoiceReference1,omitempty"`
		InvoiceRows               []row  `json:"InvoiceRows"`
	}

	in := invoice{CustomerNumber: customer, Remarks: remarks, ExternalInvoiceReference1: reference}
	for _, r := range rows {
		in.InvoiceRows = append(in.InvoiceRows, row{
			AccountNumber: r.Account, Description: text(r.Description), DeliveredQuantity: 1, Price: kronor(r.Amount), VAT: vat,
		})
	}

	body, err := json.Marshal(map[string]invoice{"Invoice": in})
	if err != nil {
		return CustomerInvoice{}, err
	}

	// The generated name of POST /3/invoices.
	resp, err := c.API.ClientInterface.Create23WithBody(ctx, "application/json", bytes.NewReader(body))

	return customerInvoice(resp, err, "create the customer invoice")
}

// GetCustomerInvoice reads a customer invoice.
func GetCustomerInvoice(ctx context.Context, c *fortnox.Client, number string) (CustomerInvoice, error) {
	// The generated name of GET /3/invoices/{DocumentNumber}.
	resp, err := c.API.ClientInterface.Get27(ctx, number)

	return customerInvoice(resp, err, "read customer invoice "+number)
}

func customerInvoice(resp *http.Response, err error, what string) (CustomerInvoice, error) {
	var answer struct {
		Invoice *struct {
			DocumentNumber string
			OCR            string
			InvoiceDate    string
			DueDate        string
			Net            fortnoxapi.FortnoxAmount
			TotalVAT       fortnoxapi.FortnoxAmount
			RoundOff       fortnoxapi.FortnoxAmount
			Total          fortnoxapi.FortnoxAmount
			Booked         flag
			Cancelled      flag
			Balance        fortnoxapi.FortnoxAmount
			VoucherSeries  string
			VoucherNumber  fortnoxapi.FortnoxAmount
		}
	}

	if _, err := read(resp, err, what, &answer); err != nil {
		return CustomerInvoice{}, err
	}

	inv := answer.Invoice
	if inv == nil || inv.DocumentNumber == "" {
		return CustomerInvoice{}, fmt.Errorf("%s: Fortnox answered without an invoice", what)
	}

	out := CustomerInvoice{
		DocumentNumber: inv.DocumentNumber, OCR: inv.OCR, InvoiceDate: inv.InvoiceDate, DueDate: inv.DueDate,
		Voucher: voucher(inv.VoucherSeries, inv.VoucherNumber),
	}

	var balance int64

	err = errors.Join(ore(&out.Net, inv.Net), ore(&out.VAT, inv.TotalVAT), ore(&out.RoundOff, inv.RoundOff), ore(&out.Total, inv.Total),
		ore(&balance, inv.Balance))
	if err != nil {
		return CustomerInvoice{}, fmt.Errorf("%s: %w", what, err)
	}

	out.State = state(bool(inv.Booked), bool(inv.Cancelled), balance)

	return out, nil
}

// Preview is the customer invoice's PDF. Unlike printing it, this does not mark it as sent.
func Preview(ctx context.Context, c *fortnox.Client, number string) ([]byte, error) {
	// The generated name of GET /3/invoices/{DocumentNumber}/preview.
	resp, err := c.API.ClientInterface.Preview(ctx, number)

	pdf, err := read(resp, err, "preview customer invoice "+number, nil)
	if err != nil {
		return nil, err
	}

	if !bytes.HasPrefix(pdf, []byte("%PDF")) {
		return nil, fmt.Errorf("preview customer invoice %s: Fortnox answered with something else than a PDF", number)
	}

	return pdf, nil
}

// CreateSupplierInvoice makes an unbooked supplier invoice from the supplier with the customer
// invoice's number, OCR, dates and totals, debiting the rows' accounts. Fortnox adds the rows for
// the payable and the VAT itself. It returns the supplier invoice's given number.
func CreateSupplierInvoice(ctx context.Context, c *fortnox.Client, supplier string, from CustomerInvoice, rows []Row) (string, error) {
	invoiceRows := make([]fortnoxapi.FortnoxSupplierInvoiceSupplierInvoiceRow, 0, len(rows))

	for _, r := range rows {
		row := fortnoxapi.FortnoxSupplierInvoiceSupplierInvoiceRow{
			Account: ptr(r.Account), TransactionInformation: ptr(text(r.Description)),
		}

		if r.Amount >= 0 {
			row.Debit = ptr(kronor(r.Amount))
		} else {
			row.Credit = ptr(kronor(-r.Amount))
		}

		invoiceRows = append(invoiceRows, row)
	}

	invoice := fortnoxapi.FortnoxSupplierInvoice{
		SupplierNumber: supplier,
		InvoiceNumber:  ptr(from.DocumentNumber),
		Total:          ptr(amount(from.Total)),
		VAT:            ptr(amount(from.VAT)),
		RoundOffValue:  ptr(amount(from.RoundOff)),
		Currency:       ptr("SEK"),

		SupplierInvoiceRows: &invoiceRows,
	}

	if from.OCR != "" {
		invoice.OCR = ptr(from.OCR)
	}

	if err := date(&invoice.InvoiceDate, from.InvoiceDate); err != nil {
		return "", err
	}

	if err := date(&invoice.DueDate, from.DueDate); err != nil {
		return "", err
	}

	body, err := json.Marshal(fortnoxapi.FortnoxSupplierInvoiceWrap{SupplierInvoice: &invoice})
	if err != nil {
		return "", err
	}

	// Not c.CreateSupplierInvoice: Fortnox answers with Credit as a string, which the package's type
	// does not read, so only what is needed here is read.
	// The generated name of POST /3/supplierinvoices.
	resp, err := c.API.ClientInterface.Create39WithBody(ctx, "application/json", bytes.NewReader(body))

	var answer struct {
		SupplierInvoice *struct {
			// FortnoxAmount reads a number or a string.
			GivenNumber fortnoxapi.FortnoxAmount
			Total       *fortnoxapi.FortnoxAmount
		}
	}

	if _, err := read(resp, err, "create the supplier invoice", &answer); err != nil {
		return "", err
	}

	if answer.SupplierInvoice == nil {
		return "", errors.New("create the supplier invoice: Fortnox answered without the invoice")
	}

	made := answer.SupplierInvoice

	given := string(made.GivenNumber)
	if given == "" {
		return "", errors.New("create the supplier invoice: Fortnox answered without its number")
	}

	var total int64
	if made.Total != nil {
		if err := ore(&total, *made.Total); err != nil {
			return given, fmt.Errorf("supplier invoice %s: %w", given, err)
		}
	}

	if total != from.Total {
		return given, fmt.Errorf("supplier invoice %s was made with the total %s, not the customer invoice's %s",
			given, amount(total), amount(from.Total))
	}

	return given, nil
}

// GetSupplierInvoice reads how a supplier invoice stands. Its voucher is the one it was booked
// with, not a payment's.
func GetSupplierInvoice(ctx context.Context, c *fortnox.Client, given string) (SupplierInvoice, error) {
	what := "read supplier invoice " + given

	n, err := strconv.ParseInt(given, 10, 32)
	if err != nil {
		return SupplierInvoice{}, fmt.Errorf("%s: not a number", what)
	}

	// Not c.GetSupplierInvoice: as when making one, Credit may come as a string.
	// The generated name of GET /3/supplierinvoices/{GivenNumber}.
	resp, err := c.API.ClientInterface.Get48(ctx, int32(n))

	var answer struct {
		SupplierInvoice *struct {
			Booked        flag
			Cancelled     flag
			Balance       fortnoxapi.FortnoxAmount
			VoucherSeries string
			VoucherNumber fortnoxapi.FortnoxAmount
			Vouchers      []struct {
				Series        string
				Number        fortnoxapi.FortnoxAmount
				ReferenceType string
			}
		}
	}

	if _, err := read(resp, err, what, &answer); err != nil {
		return SupplierInvoice{}, err
	}

	inv := answer.SupplierInvoice
	if inv == nil {
		return SupplierInvoice{}, fmt.Errorf("%s: Fortnox answered without the invoice", what)
	}

	var balance int64
	if err := ore(&balance, inv.Balance); err != nil {
		return SupplierInvoice{}, fmt.Errorf("%s: %w", what, err)
	}

	out := SupplierInvoice{State: state(bool(inv.Booked), bool(inv.Cancelled), balance), Voucher: voucher(inv.VoucherSeries, inv.VoucherNumber)}
	if out.Voucher == "" {
		for _, v := range inv.Vouchers {
			if v.ReferenceType == "SUPPLIERINVOICE" {
				out.Voucher = voucher(v.Series, v.Number)
				break
			}
		}
	}

	return out, nil
}

// state is how an invoice stands, from what Fortnox says of it; balance is what is left to pay.
func state(booked, cancelled bool, balance int64) string {
	switch {
	case cancelled:
		return "cancelled"
	case !booked:
		return "unbooked"
	case balance == 0:
		return "paid"
	default:
		return "booked"
	}
}

// voucher writes a voucher as Fortnox shows it, "B 12"; empty if there is none.
func voucher(series string, number fortnoxapi.FortnoxAmount) string {
	if series == "" || number == "" || number == "0" {
		return ""
	}

	return series + " " + string(number)
}

// flag reads a boolean that Fortnox may write as a string, as it does Credit; null is false.
type flag bool

func (f *flag) UnmarshalJSON(data []byte) error {
	switch strings.Trim(string(data), `" `) {
	case "true":
		*f = true
	case "false", "null", "":
		*f = false
	default:
		return fmt.Errorf("not a boolean: %s", data)
	}

	return nil
}

// Attach uploads the PDF to the company's archive and connects it to the supplier invoice. A file
// that was uploaded but not connected is removed, so a retry does not leave a second one.
func Attach(ctx context.Context, c *fortnox.Client, supplierInvoice, name string, pdf []byte) error {
	var body bytes.Buffer

	form := multipart.NewWriter(&body)

	part, err := form.CreateFormFile("file", name)
	if err != nil {
		return err
	}

	if _, err := part.Write(pdf); err != nil {
		return err
	}

	if err := form.Close(); err != nil {
		return err
	}

	// The generated name of POST /3/archive.
	resp, err := c.API.ClientInterface.UploadFileWithBody(ctx, &fortnoxapi.UploadFileParams{Folderid: ptr(supplierInvoiceFolder)},
		form.FormDataContentType(), &body)

	var uploaded fortnoxapi.FortnoxFolderFileRowWrap
	if _, err := read(resp, err, "upload the PDF", &uploaded); err != nil {
		return err
	}

	if uploaded.File == nil || deref(uploaded.File.Id) == "" {
		return errors.New("upload the PDF: Fortnox answered without the file's id")
	}

	file := *uploaded.File.Id

	connection, err := json.Marshal(fortnoxapi.FortnoxSupplierInvoiceFileConnectionWrap{
		SupplierInvoiceFileConnection: &fortnoxapi.FortnoxSupplierInvoiceFileConnection{
			FileId: ptr(file), SupplierInvoiceNumber: ptr(supplierInvoice),
		},
	})
	if err != nil {
		return err
	}

	// The generated name of POST /3/supplierinvoicefileconnections. It knows the file by its Id,
	// not its ArchiveFileId.
	resp, err = c.API.ClientInterface.Create37WithBody(ctx, "application/json", bytes.NewReader(connection))
	if _, err := read(resp, err, "attach the PDF", nil); err != nil {
		// The generated name of DELETE /3/archive/{id}.
		resp, rerr := c.API.ClientInterface.RemoveById1(context.WithoutCancel(ctx), file)
		if _, rerr := read(resp, rerr, "remove the PDF not attached", nil); rerr != nil {
			return errors.Join(err, rerr)
		}

		return err
	}

	return nil
}

func read(resp *http.Response, err error, what string, v any) ([]byte, error) {
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}

	if resp.StatusCode/100 != 2 {
		// Fortnox writes both message and Message; json matches either.
		var e struct {
			ErrorInformation struct {
				Message string
				Code    int
			}
		}

		_ = json.Unmarshal(body, &e)

		message := fmt.Sprintf("%s: Fortnox answered %d", what, resp.StatusCode)
		if e.ErrorInformation.Message != "" {
			message += fmt.Sprintf(": %s (code %d)", e.ErrorInformation.Message, e.ErrorInformation.Code)
		}

		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return nil, fmt.Errorf("%w: %s", ErrRefused, message)
		}

		return nil, errors.New(message)
	}

	if v != nil {
		if err := json.Unmarshal(body, v); err != nil {
			return nil, fmt.Errorf("%s: Fortnox's answer did not read: %w", what, err)
		}
	}

	return body, nil
}

// text is a row's text cut to the 50 characters Fortnox allows an invoice row.
func text(s string) string {
	if r := []rune(s); len(r) > 50 {
		return string(r[:50])
	}

	return s
}

func kronor(ore int64) float64 { return float64(ore) / 100 }

// amount is öre as Fortnox writes an amount.
func amount(ore int64) fortnoxapi.FortnoxAmount {
	return fortnoxapi.FortnoxAmount(strconv.FormatFloat(kronor(ore), 'f', 2, 64))
}

func ore(out *int64, a fortnoxapi.FortnoxAmount) error {
	f, err := a.Float()
	if err != nil {
		return err
	}

	*out = int64(math.Round(f * 100))

	return nil
}

func date(out **openapi_types.Date, s string) error {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return fmt.Errorf("the customer invoice's date %q: %w", s, err)
	}

	*out = &openapi_types.Date{Time: d}

	return nil
}

func ptr[T any](v T) *T { return &v }

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}

	return *p
}
