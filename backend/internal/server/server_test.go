package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"notvoid.se/splitta/backend/internal/api"
	"notvoid.se/splitta/backend/internal/ledger"
	"notvoid.se/splitta/backend/internal/store"
)

const sourceOrg = "556677-8899"

func newServer(t *testing.T) (*Server, *store.DB) {
	t.Helper()

	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "splitta.db"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { db.Close() })

	return New(Config{
		AppURL: "http://localhost:5010", SourceOrgNumber: sourceOrg, Allowed: map[string]bool{"a@example.se": true},
		SessionLifetime: time.Hour, SessionIdleTimeout: time.Hour, Store: db,
	}), db
}

// connect connects the company under the source signed in to in the tests, database 1.
func connect(t *testing.T, db *store.DB, name, org string, number int) int64 {
	t.Helper()

	return connectUnder(t, db, 1, name, org, number)
}

func connectUnder(t *testing.T, db *store.DB, source int, name, org string, number int) int64 {
	t.Helper()

	id, _, err := db.Connect(context.Background(), source, store.Company{
		Name: name, OrgNumber: org, DatabaseNumber: number, ConnectedAt: time.Now(),
	}, &oauth2.Token{AccessToken: "x"})
	if err != nil {
		t.Fatal(err)
	}

	return id
}

func TestPlanDividesPerAccountAndKeepsTheRest(t *testing.T) {
	companies := []store.Company{{ID: 2, Name: "C AB"}, {ID: 1, Name: "B AB"}}
	shares := []store.Share{{CompanyID: 2, Share: 3000}, {CompanyID: 1, Share: 4000}}
	rows := []ledger.Row{
		{Date: date("2026-11-03"), Account: 5010, Amount: 1_000_000},
		{Date: date("2026-11-10"), Account: 6110, Amount: 10_001},
		{Date: date("2026-11-30"), Account: 5010, Amount: -200_000},
	}

	nov := ledger.Filter{From: date("2026-11-01"), To: date("2026-11-30"), AccountFrom: 4000, AccountTo: 7999}
	p, _ := plan(nov, []string{"BT"}, shares, companies, rows, nil, nil, nil)

	if p.Companies[0].Name != "B AB" || p.Companies[1].Name != "C AB" {
		t.Fatalf("companies not by name: %+v", p.Companies)
	}

	if p.KeptShare != 3000 || p.Companies[0].Share != 4000 || len(p.Rows) != 3 || len(p.Lines) != 2 {
		t.Fatalf("got %+v", p)
	}

	rent := p.Lines[0]
	if rent.Account != 5010 || rent.Total != 800_000 || rent.Parts[0] != 320_000 || rent.Parts[1] != 240_000 || rent.Kept != 240_000 {
		t.Errorf("5010: %+v", rent)
	}

	// 100,01 kr: 40,00 and 30,00, so the source keeps 30,01.
	phone := p.Lines[1]
	if phone.Parts[0] != 4000 || phone.Parts[1] != 3000 || phone.Kept != 3001 {
		t.Errorf("6110: %+v", phone)
	}

	if p.Total.Total != 810_001 || p.Total.Parts[0] != 324_000 || p.Total.Kept != 243_001 {
		t.Errorf("total: %+v", p.Total)
	}

	if p.Vat[0] != 81_000 || p.Vat[1] != 60_750 {
		t.Errorf("vat: %v", p.Vat)
	}
}

func TestPlanDividesEachVoucherOnItsOwn(t *testing.T) {
	companies := []store.Company{{ID: 1, Name: "B AB"}}
	shares := []store.Share{{CompanyID: 1, Share: 4000}}
	rows := []ledger.Row{
		{Series: "A", Number: 1, Voucher: "Telefon oktober", Account: 6110, Amount: 10_001},
		{Series: "A", Number: 2, Voucher: "Telefon november", Account: 6110, Amount: 10_001},
		{Series: "B", Number: 3, Line: 0, Voucher: "Hyra", Account: 5010, Amount: 100_000},
		{Series: "B", Number: 3, Line: 1, Voucher: "Hyra", Account: 6110, Amount: 500},
		{Series: "B", Number: 3, Line: 2, Voucher: "Hyra", Account: 5010, Amount: 100_000},
	}

	nov := ledger.Filter{From: date("2026-11-01"), To: date("2026-11-30"), AccountFrom: 4000, AccountTo: 7999}
	p, lines := plan(nov, nil, shares, companies, rows, nil, nil, nil)

	type got struct {
		account int32
		text    string
		part    int64
	}

	var all []got
	for _, l := range lines {
		all = append(all, got{l.Account, l.Text, l.Parts[0]})
	}

	// 100,01 kr each: 40,00 of each, not 80,01 of both.
	want := []got{{6110, "A1 Telefon oktober", 4000}, {6110, "A2 Telefon november", 4000}, {5010, "B3 Hyra", 80_000}, {6110, "B3 Hyra", 200}}
	if !slices.Equal(all, want) {
		t.Errorf("lines\n%v\nwant\n%v", all, want)
	}

	// The accounts are the voucher lines summed, so the plan shows what the invoice adds up to.
	if p.Lines[0].Account != 5010 || p.Lines[0].Parts[0] != 80_000 || p.Lines[1].Account != 6110 || p.Lines[1].Parts[0] != 8200 ||
		p.Lines[1].Kept != 12_302 || p.Total.Parts[0] != 88_200 {
		t.Errorf("plan %+v", p)
	}
}

func TestPlanWithoutSharesKeepsEverything(t *testing.T) {
	nov := ledger.Filter{From: date("2026-11-01"), To: date("2026-11-30")}
	p, _ := plan(nov, nil, nil, nil, []ledger.Row{{Date: date("2026-11-05"), Account: 5010, Amount: 500}}, nil, nil, nil)

	if p.KeptShare != 10_000 || len(p.Companies) != 0 || p.Lines[0].Kept != 500 || len(p.Vat) != 0 {
		t.Errorf("got %+v", p)
	}
}

func date(s string) time.Time {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}

	return d
}

func TestSetSharesRefuses(t *testing.T) {
	s, db := newServer(t)

	src := connect(t, db, "Source AB", sourceOrg, 1)
	b := connect(t, db, "B AB", "559999-0001", 2)
	c := connect(t, db, "C AB", "559999-0002", 3)
	// Another Fortnox database with the source's organisation number takes shares like any other.
	twin := connect(t, db, "Source AB 2", sourceOrg, 4)

	ctx, err := s.sessions.Load(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}

	s.sessions.Put(ctx, keySourceDatabase, 1)

	bad := map[string][]api.Share{
		"source":        {{CompanyId: src, Share: 100}},
		"not connected": {{CompanyId: 99, Share: 100}},
		"twice":         {{CompanyId: b, Share: 100}, {CompanyId: b, Share: 100}},
		"zero":          {{CompanyId: b, Share: 0}},
		"over 100%":     {{CompanyId: b, Share: 6000}, {CompanyId: c, Share: 4001}},
	}

	for name, shares := range bad {
		_, err := s.SetShares(ctx, api.SetSharesRequestObject{Body: &api.SetSharesJSONRequestBody{Shares: shares}})

		var p *problem
		if !errors.As(err, &p) || p.status != http.StatusBadRequest {
			t.Errorf("%s: got %v", name, err)
		}
	}

	resp, err := s.SetShares(ctx, api.SetSharesRequestObject{Body: &api.SetSharesJSONRequestBody{
		Shares: []api.Share{{CompanyId: b, Share: 5000}, {CompanyId: c, Share: 4000}, {CompanyId: twin, Share: 1000}},
	}})
	if err != nil {
		t.Fatal(err)
	}

	if got := resp.(api.SetShares200JSONResponse); len(got.Shares) != 3 {
		t.Errorf("got %+v", got)
	}
}

func TestAPIWantsASession(t *testing.T) {
	s, _ := newServer(t)

	h, err := s.Handler()
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"/api/v1/companies", "/api/v1/shares", "/api/v1/plan?from=2026-11-01&to=2026-11-30&costCenter=BT&costCenter=AD", "/api/v1/session"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestConnectWithoutSessionGoesBackToSignIn(t *testing.T) {
	s, _ := newServer(t)

	h, err := s.Handler()
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/fortnox/connect", nil))

	if loc := rec.Header().Get("Location"); rec.Code != http.StatusFound || !strings.HasSuffix(loc, "/?error=sign_in_expired") {
		t.Errorf("%d to %q", rec.Code, loc)
	}
}

func TestCallbackWithoutSignInInProgress(t *testing.T) {
	s, _ := newServer(t)

	h, err := s.Handler()
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/fnx/redirect?state=x&code=y", nil))

	if loc := rec.Header().Get("Location"); rec.Code != http.StatusFound || loc != "http://localhost:5010/?error=sign_in_expired" {
		t.Errorf("%d to %q", rec.Code, loc)
	}
}

func TestSourceIsTheDatabaseSignedInTo(t *testing.T) {
	s, db := newServer(t)

	connectUnder(t, db, 7, "Source AB", sourceOrg, 1)
	test := connectUnder(t, db, 7, "Source AB (test)", sourceOrg, 7)
	connectUnder(t, db, 7, "B AB", "559999-0001", 2)

	ctx, err := s.sessions.Load(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}

	s.sessions.Put(ctx, keySourceDatabase, 7)

	c, _, err := s.source(ctx)
	if err != nil || c.ID != test {
		t.Fatalf("source %+v, %v", c, err)
	}

	resp, err := s.ListCompanies(ctx, api.ListCompaniesRequestObject{})
	if err != nil {
		t.Fatal(err)
	}

	var sources []int64
	for _, c := range resp.(api.ListCompanies200JSONResponse) {
		if c.Source {
			sources = append(sources, c.Id)
		}
	}

	if !slices.Equal(sources, []int64{test}) {
		t.Errorf("sources %v, want only %d", sources, test)
	}

	s.sessions.Put(ctx, keySourceDatabase, 9)

	var p *problem
	if _, _, err := s.source(ctx); !errors.As(err, &p) || p.status != http.StatusConflict {
		t.Errorf("database not connected: got %v", err)
	}
}

func TestSetParties(t *testing.T) {
	s, db := newServer(t)

	src := connect(t, db, "Source AB", sourceOrg, 1)
	b := connect(t, db, "B AB", "559999-0001", 2)

	ctx, err := s.sessions.Load(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}

	s.sessions.Put(ctx, keySourceDatabase, 1)

	for name, tc := range map[string]struct {
		id     int64
		status int
	}{
		"source":        {src, http.StatusBadRequest},
		"not connected": {99, http.StatusNotFound},
	} {
		_, err := s.SetParties(ctx, api.SetPartiesRequestObject{Id: tc.id, Body: &api.SetPartiesJSONRequestBody{CustomerNumber: "1"}})

		var p *problem
		if !errors.As(err, &p) || p.status != tc.status {
			t.Errorf("%s: got %v", name, err)
		}
	}

	resp, err := s.SetParties(ctx, api.SetPartiesRequestObject{Id: b, Body: &api.SetPartiesJSONRequestBody{
		CustomerNumber: " 12 ", SupplierNumber: "34",
	}})
	if err != nil {
		t.Fatal(err)
	}

	if got := resp.(api.SetParties200JSONResponse); got.CustomerNumber != "12" || got.SupplierNumber != "34" {
		t.Errorf("got %+v", got)
	}
}

func TestDisconnectCompany(t *testing.T) {
	s, db := newServer(t)

	b := connect(t, db, "B AB", "559999-0001", 2)

	ctx, err := s.sessions.Load(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}

	s.sessions.Put(ctx, keySourceDatabase, 1)

	if _, err = s.DisconnectCompany(ctx, api.DisconnectCompanyRequestObject{Id: b}); err != nil {
		t.Fatal(err)
	}

	resp, err := s.ListCompanies(ctx, api.ListCompaniesRequestObject{})
	if err != nil {
		t.Fatal(err)
	}

	if got := resp.(api.ListCompanies200JSONResponse); len(got) != 1 || got[0].Connected {
		t.Errorf("got %+v", got)
	}

	_, err = s.DisconnectCompany(ctx, api.DisconnectCompanyRequestObject{Id: 99})

	var p *problem
	if !errors.As(err, &p) || p.status != http.StatusNotFound {
		t.Errorf("no such company: got %v", err)
	}
}
