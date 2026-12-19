// Package ledger reads voucher rows from Fortnox.
//
// Fortnox's voucher list has no rows, so every voucher in the window is fetched on its own.
// Fortnox allows 25 requests per 5 seconds, which makes a month of a few hundred vouchers take
// a minute or so; the fortnox Transport waits out the limit.
package ledger

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/flyingunicorn/fortnox"
	"github.com/flyingunicorn/fortnox/fortnoxapi"
)

// Row is one voucher row.
type Row struct {
	Series string
	Number int32
	Year   int32
	// Line is the row's place among all the voucher's rows, struck out ones included, from 0.
	// Fortnox has no id for a row, and a booked voucher's rows are only ever added to.
	Line        int
	Date        time.Time
	Voucher     string // the voucher's description
	Account     int32
	CostCenter  string
	Description string // the row's transaction information, if any
	// Amount in öre, debit positive, credit negative.
	Amount int64
}

// Filter picks rows. From and To are dates, both included, within one financial year.
type Filter struct {
	From, To   time.Time
	CostCenter string // empty: any
	// AccountFrom and AccountTo, both included.
	AccountFrom, AccountTo int32
}

// Rows are the rows in the filter, in voucher order. Rows Fortnox has struck out (Removed)
// are left out. progress, if not nil, is told how many vouchers have been read of how many.
func Rows(ctx context.Context, c *fortnox.Client, f Filter, progress func(done, of int)) ([]Row, error) {
	year, err := financialYear(ctx, c, f.From, f.To)
	if err != nil {
		return nil, err
	}

	list, err := fortnox.All(ctx, func(ctx context.Context, page int) ([]fortnoxapi.FortnoxVoucherListItem, []byte, error) {
		// The whole year, filtered by date below: Fortnox refuses parameters its spec lacks, as
		// it did the financial years' Date.
		resp, err := c.API.List46WithResponse(ctx, &fortnoxapi.List46Params{Financialyear: &year},
			fortnox.Page(page), query("limit", "500"))
		if err != nil {
			return nil, nil, fmt.Errorf("list vouchers: %w", err)
		}

		if resp.JSON200 == nil {
			return nil, nil, apiError("list vouchers", resp.HTTPResponse, resp.Body)
		}

		return deref(resp.JSON200.Vouchers), resp.Body, nil
	})
	if err != nil {
		return nil, err
	}

	var inWindow []fortnoxapi.FortnoxVoucherListItem

	for _, v := range list {
		if v.TransactionDate == nil || v.VoucherSeries == nil || v.VoucherNumber == nil {
			continue
		}

		if d := v.TransactionDate.Time; !d.Before(f.From) && !d.After(f.To) {
			inWindow = append(inWindow, v)
		}
	}

	var rows []Row

	for i, item := range inWindow {
		if progress != nil {
			progress(i, len(inWindow))
		}

		resp, err := c.API.Get57WithResponse(ctx, *item.VoucherSeries, *item.VoucherNumber, &fortnoxapi.Get57Params{Financialyear: &year})
		if err != nil {
			return nil, fmt.Errorf("voucher %s%d: %w", *item.VoucherSeries, *item.VoucherNumber, err)
		}

		if resp.JSON200 == nil || resp.JSON200.Voucher == nil {
			return nil, apiError(fmt.Sprintf("voucher %s%d", *item.VoucherSeries, *item.VoucherNumber), resp.HTTPResponse, resp.Body)
		}

		v := resp.JSON200.Voucher

		for line, r := range deref(v.VoucherRows) {
			if deref(r.Removed) || r.Account < f.AccountFrom || r.Account > f.AccountTo {
				continue
			}

			if f.CostCenter != "" && deref(r.CostCenter) != f.CostCenter {
				continue
			}

			rows = append(rows, Row{
				Series:      v.VoucherSeries,
				Number:      deref(v.VoucherNumber),
				Year:        year,
				Line:        line,
				Date:        v.TransactionDate.Time,
				Voucher:     v.Description,
				Account:     r.Account,
				CostCenter:  deref(r.CostCenter),
				Description: deref(r.TransactionInformation),
				Amount:      Ore(deref(r.Debit)) - Ore(deref(r.Credit)),
			})
		}
	}

	if progress != nil {
		progress(len(inWindow), len(inWindow))
	}

	return rows, nil
}

// Ore is an amount in kronor as öre.
func Ore(kronor float64) int64 {
	return int64(math.Round(kronor * 100))
}

// financialYear is the Fortnox id of the financial year that holds both dates.
func financialYear(ctx context.Context, c *fortnox.Client, from, to time.Time) (int32, error) {
	// Every year, picked from below: Fortnox refuses the spec's Date filter as an invalid
	// parameter (error 2000588).
	resp, err := c.API.GetByDateWithResponse(ctx, &fortnoxapi.GetByDateParams{})
	if err != nil {
		return 0, fmt.Errorf("financial year: %w", err)
	}

	if resp.JSON200 == nil {
		return 0, apiError("financial year", resp.HTTPResponse, resp.Body)
	}

	for _, y := range deref(resp.JSON200.FinancialYears) {
		if y.Id == nil || from.Before(y.FromDate.Time) || from.After(y.ToDate.Time) {
			continue
		}

		if to.After(y.ToDate.Time) {
			return 0, fmt.Errorf("%s to %s crosses the end of the financial year on %s; split it in two",
				from.Format(time.DateOnly), to.Format(time.DateOnly), y.ToDate.Format(time.DateOnly))
		}

		return *y.Id, nil
	}

	return 0, fmt.Errorf("no financial year in Fortnox holds %s", from.Format(time.DateOnly))
}

func query(name, value string) fortnoxapi.RequestEditorFn {
	return func(_ context.Context, req *http.Request) error {
		q := req.URL.Query()
		q.Set(name, value)
		req.URL.RawQuery = q.Encode()

		return nil
	}
}

// apiError is a Fortnox answer that is not the one wanted, with as much of the body as is
// useful to read.
func apiError(what string, resp *http.Response, body []byte) error {
	if len(body) > 500 {
		body = body[:500]
	}

	status := "no response"
	if resp != nil {
		status = strconv.Itoa(resp.StatusCode)
	}

	return fmt.Errorf("%s: Fortnox answered %s: %s", what, status, body)
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}

	return *p
}

// CostCenter is a cost centre in Fortnox.
type CostCenter struct {
	Code        string
	Description string
}

// CostCenters are the active cost centres, by code as Fortnox lists them.
func CostCenters(ctx context.Context, c *fortnox.Client) ([]CostCenter, error) {
	all, err := fortnox.All(ctx, func(ctx context.Context, page int) ([]fortnoxapi.FortnoxCostCenter, []byte, error) {
		// The generated name of GET /3/costcenters.
		resp, err := c.API.List12WithResponse(ctx, fortnox.Page(page))
		if err != nil {
			return nil, nil, fmt.Errorf("list cost centres: %w", err)
		}

		if resp.JSON200 == nil {
			return nil, nil, apiError("list cost centres", resp.HTTPResponse, resp.Body)
		}

		return deref(resp.JSON200.CostCenters), resp.Body, nil
	})
	if err != nil {
		return nil, err
	}

	var out []CostCenter

	for _, cc := range all {
		// A cost centre Fortnox does not say is inactive is taken as active.
		if cc.Active != nil && !*cc.Active {
			continue
		}

		out = append(out, CostCenter{Code: cc.Code, Description: cc.Description})
	}

	return out, nil
}
