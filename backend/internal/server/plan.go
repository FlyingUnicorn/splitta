package server

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/flyingunicorn/fortnox"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"notvoid.se/splitta/backend/internal/api"
	"notvoid.se/splitta/backend/internal/ledger"
	"notvoid.se/splitta/backend/internal/split"
	"notvoid.se/splitta/backend/internal/store"
)

// vatShare is the VAT charged on what is passed on, in hundredths of a percent.
const vatShare = 2500

// The default accounts: costs, without VAT and balance accounts.
const (
	defaultAccountFrom = 4000
	defaultAccountTo   = 7999
)

func (s *Server) GetPlan(ctx context.Context, req api.GetPlanRequestObject) (api.GetPlanResponseObject, error) {
	p := req.Params

	out, err := s.split(ctx, p.From.Time, p.To.Time, deref(p.CostCenter), p.AccountFrom, p.AccountTo, nil)
	if err != nil {
		return nil, err
	}

	return api.GetPlan200JSONResponse(out.plan), nil
}

// splitResult is a plan with what it was made from.
type splitResult struct {
	plan api.Plan
	// lines are what the invoices are made of: each voucher's rows per account, divided.
	lines     []voucherLine
	source    store.Company
	client    *fortnox.Client
	companies []store.Company
}

// split reads the source company's rows and divides them by the shares: the chosen ones, or every
// one if chosen is nil, but none held by a draft or invoicing. Account bounds that are nil take
// the defaults.
func (s *Server) split(ctx context.Context, from, to time.Time, rawCostCenters []string, accountFromP, accountToP *int32, chosen map[string]bool) (splitResult, error) {
	if from.After(to) {
		return splitResult{}, badRequest("from %s is after to %s", from.Format(time.DateOnly), to.Format(time.DateOnly))
	}

	costCenters := []string{}
	for _, cc := range rawCostCenters {
		if cc = strings.TrimSpace(cc); cc != "" && !slices.Contains(costCenters, cc) {
			costCenters = append(costCenters, cc)
		}
	}

	accountFrom, accountTo := int32(defaultAccountFrom), int32(defaultAccountTo)
	if accountFromP != nil {
		accountFrom = *accountFromP
	}

	if accountToP != nil {
		accountTo = *accountToP
	}

	if accountFrom < 1000 || accountTo > 9999 || accountFrom > accountTo {
		return splitResult{}, badRequest("accounts must be a range within 1000–9999")
	}

	shares, err := s.config.Store.Shares(ctx, s.sourceDatabase(ctx))
	if err != nil {
		return splitResult{}, err
	}

	companies, err := s.config.Store.Companies(ctx, s.sourceDatabase(ctx))
	if err != nil {
		return splitResult{}, err
	}

	source, client, err := s.source(ctx)
	if err != nil {
		return splitResult{}, err
	}

	// Every cost centre is read and the ones asked for picked below, so the cache serves any choice.
	filter := ledger.Filter{From: from, To: to, AccountFrom: accountFrom, AccountTo: accountTo}

	rows, err := s.rows.get(ctx, source.ID, filter, func(ctx context.Context) ([]ledger.Row, error) {
		return ledger.Rows(ctx, client, filter, func(done, of int) {
			if done%50 == 0 || done == of {
				slog.DebugContext(ctx, "reading vouchers", "done", done, "of", of)
			}
		})
	})
	if err != nil {
		return splitResult{}, fortnoxProblem(source, err)
	}

	if len(costCenters) > 0 {
		rows = slices.DeleteFunc(slices.Clone(rows), func(r ledger.Row) bool {
			return !slices.Contains(costCenters, r.CostCenter)
		})
	}

	invoices, err := s.config.Store.Invoices(ctx, s.sourceDatabase(ctx))
	if err != nil {
		return splitResult{}, err
	}

	// Row ids are the source's own, so only its invoicings count.
	invoiced := map[string]bool{}
	for _, inv := range invoices {
		if inv.SourceID == source.ID {
			for _, id := range inv.Rows {
				invoiced[id] = true
			}
		}
	}

	handled, err := s.config.Store.HandledRows(ctx, source.ID)
	if err != nil {
		return splitResult{}, err
	}

	p, lines := plan(filter, costCenters, shares, companies, rows, invoiced, handled, chosen)

	return splitResult{
		plan: p, lines: lines,
		source: source, client: client, companies: companies,
	}, nil
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}

	return *p
}

// rowID is a voucher row's id in splitta: unique within the source company.
func rowID(r ledger.Row) string {
	return fmt.Sprintf("%d-%s-%d-%d", r.Year, r.Series, r.Number, r.Line)
}

// voucherLine is one voucher's rows on one account, divided by the shares: a row on each invoice.
type voucherLine struct {
	Account int32
	// Text is the voucher's series, number and description.
	Text string
	// Voucher is the voucher's key, as voucherKey makes it.
	Voucher string
	split.Line
}

// voucherKey is a voucher's key: a row id without the row's place, "{year}-{series}-{number}".
func voucherKey(rowID string) string {
	if i := strings.LastIndex(rowID, "-"); i >= 0 {
		return rowID[:i]
	}

	return rowID
}

// plan sums the rows per voucher and account, the chosen ones (every one if chosen is nil) but none
// invoiced, and divides each sum by the shares; the plan's lines are those summed per account, so
// each company's part is what its invoice's rows add up to.
func plan(f ledger.Filter, costCenters []string, shares []store.Share, companies []store.Company, rows []ledger.Row,
	invoiced, handled, chosen map[string]bool,
) (api.Plan, []voucherLine) {
	byID := map[int64]store.Company{}
	for _, c := range companies {
		byID[c.ID] = c
	}

	// The companies by name, so the columns read the same every time.
	shares = slices.Clone(shares)
	slices.SortStableFunc(shares, func(a, b store.Share) int {
		return strings.Compare(byID[a.CompanyID].Name, byID[b.CompanyID].Name)
	})

	out := api.Plan{
		From: openapi_types.Date{Time: f.From}, To: openapi_types.Date{Time: f.To},
		CostCenters: costCenters, AccountFrom: f.AccountFrom, AccountTo: f.AccountTo,
		Companies: []api.PlanCompany{}, Rows: []api.VoucherRow{}, Lines: []api.PlanLine{},
	}

	values := make([]int64, 0, len(shares))

	for _, sh := range shares {
		out.Companies = append(out.Companies, api.PlanCompany{CompanyId: sh.CompanyID, Name: byID[sh.CompanyID].Name, Share: sh.Share})
		values = append(values, sh.Share)
	}

	out.KeptShare = split.Whole - split.Sum(values)

	type key struct {
		voucher string
		account int32
	}

	// The vouchers' sums in the rows' order.
	var keys []key

	sums := map[key]int64{}
	texts := map[key]string{}

	for _, r := range rows {
		id := rowID(r)
		included := !invoiced[id] && !handled[id] && (chosen == nil || chosen[id])

		if included {
			k := key{voucherKey(id), r.Account}
			if _, ok := sums[k]; !ok {
				keys = append(keys, k)
				texts[k] = strings.TrimSpace(fmt.Sprintf("%s%d %s", r.Series, r.Number, r.Voucher))
			}

			sums[k] += r.Amount
		}

		out.Rows = append(out.Rows, api.VoucherRow{
			Id: id, Series: r.Series, Number: r.Number, Date: openapi_types.Date{Time: r.Date},
			VoucherDescription: r.Voucher, Account: r.Account, CostCenter: r.CostCenter,
			Description: r.Description, Amount: r.Amount, Included: included, Invoiced: invoiced[id],
			Handled: handled[id],
		})
	}

	lines := make([]voucherLine, 0, len(keys))
	byAccount := map[int32]*api.PlanLine{}

	out.Total = api.PlanLine{Parts: make([]int64, len(shares))}

	for _, k := range keys {
		line := split.Divide(sums[k], values)
		lines = append(lines, voucherLine{Account: k.account, Text: texts[k], Voucher: k.voucher, Line: line})

		a, ok := byAccount[k.account]
		if !ok {
			a = &api.PlanLine{Account: k.account, Parts: make([]int64, len(shares))}
			byAccount[k.account] = a
		}

		for _, sum := range []*api.PlanLine{a, &out.Total} {
			sum.Total += line.Total
			sum.Kept += line.Kept

			for i, part := range line.Parts {
				sum.Parts[i] += part
			}
		}
	}

	accounts := slices.Sorted(maps.Keys(byAccount))
	for _, a := range accounts {
		out.Lines = append(out.Lines, *byAccount[a])
	}

	// On each company's invoice as a whole.
	out.Vat = make([]int64, 0, len(shares))
	for _, part := range out.Total.Parts {
		out.Vat = append(out.Vat, split.Percentage(part, vatShare))
	}

	return out, lines
}

// rowCacheLifetime is how long a month's rows are kept: long enough to change the shares and look
// again, short enough that a voucher booked meanwhile shows up soon.
const rowCacheLifetime = 10 * time.Minute

// rowCache keeps voucher rows read from Fortnox for a while, since reading them takes a request
// per voucher.
type rowCache struct {
	lifetime time.Duration

	mu      sync.Mutex
	entries map[rowKey]rowEntry
}

type rowKey struct {
	company int64
	filter  ledger.Filter
}

type rowEntry struct {
	rows    []ledger.Row
	expires time.Time
}

func newRowCache(lifetime time.Duration) *rowCache {
	return &rowCache{lifetime: lifetime, entries: map[rowKey]rowEntry{}}
}

// get is the rows, from the cache or from read. Two asking at once for rows not kept both read.
func (c *rowCache) get(ctx context.Context, company int64, f ledger.Filter, read func(context.Context) ([]ledger.Row, error)) ([]ledger.Row, error) {
	key := rowKey{company: company, filter: f}
	now := time.Now()

	c.mu.Lock()
	for k, e := range c.entries {
		if now.After(e.expires) {
			delete(c.entries, k)
		}
	}

	e, ok := c.entries[key]
	c.mu.Unlock()

	if ok {
		return e.rows, nil
	}

	rows, err := read(ctx)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	c.entries[key] = rowEntry{rows: rows, expires: time.Now().Add(c.lifetime)}
	c.mu.Unlock()

	return rows, nil
}
