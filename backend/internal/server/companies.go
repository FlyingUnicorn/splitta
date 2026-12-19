package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"notvoid.se/splitta/backend/internal/api"
	"notvoid.se/splitta/backend/internal/ledger"
	"notvoid.se/splitta/backend/internal/store"
)

func (s *Server) ListCompanies(ctx context.Context, _ api.ListCompaniesRequestObject) (api.ListCompaniesResponseObject, error) {
	companies, err := s.config.Store.Companies(ctx, s.sourceDatabase(ctx))
	if err != nil {
		return nil, err
	}

	database := s.sessions.GetInt(ctx, keySourceDatabase)
	out := make([]api.Company, 0, len(companies))

	for _, c := range companies {
		out = append(out, companyOut(c, s.isSource(c, database)))
	}

	// The source first; the store gives the rest by name.
	sort.SliceStable(out, func(i, j int) bool { return out[i].Source && !out[j].Source })

	return api.ListCompanies200JSONResponse(out), nil
}

func (s *Server) ListCostCenters(ctx context.Context, _ api.ListCostCentersRequestObject) (api.ListCostCentersResponseObject, error) {
	company, client, err := s.source(ctx)
	if err != nil {
		return nil, err
	}

	ccs, err := ledger.CostCenters(ctx, client)
	if err != nil {
		return nil, fortnoxProblem(company, err)
	}

	out := make([]api.CostCenter, 0, len(ccs))
	for _, cc := range ccs {
		out = append(out, api.CostCenter{Code: cc.Code, Description: cc.Description})
	}

	return api.ListCostCenters200JSONResponse(out), nil
}

func companyOut(c store.Company, source bool) api.Company {
	return api.Company{
		Id: c.ID, Name: c.Name, OrgNumber: c.OrgNumber, DatabaseNumber: c.DatabaseNumber,
		Source: source, Connected: c.Connected, ConnectedAt: c.ConnectedAt, ConnectedBy: c.ConnectedBy,
		CustomerNumber: c.CustomerNumber, SupplierNumber: c.SupplierNumber,
	}
}

// company is the connected company with the id, or a problem with status 404.
func (s *Server) company(ctx context.Context, id int64) (store.Company, error) {
	companies, err := s.config.Store.Companies(ctx, s.sourceDatabase(ctx))
	if err != nil {
		return store.Company{}, err
	}

	for _, c := range companies {
		if c.ID == id {
			return c, nil
		}
	}

	return store.Company{}, &problem{status: http.StatusNotFound, message: "no such company is connected"}
}

func (s *Server) SetParties(ctx context.Context, req api.SetPartiesRequestObject) (api.SetPartiesResponseObject, error) {
	if req.Body == nil {
		return nil, badRequest("no customer or supplier number")
	}

	c, err := s.company(ctx, req.Id)
	if err != nil {
		return nil, err
	}

	if s.isSource(c, s.sessions.GetInt(ctx, keySourceDatabase)) {
		return nil, badRequest("%s is the source company: it invoices the others", c.Name)
	}

	c.CustomerNumber = strings.TrimSpace(req.Body.CustomerNumber)
	c.SupplierNumber = strings.TrimSpace(req.Body.SupplierNumber)

	if err := s.config.Store.SetParties(ctx, s.sourceDatabase(ctx), c.ID, c.CustomerNumber, c.SupplierNumber); errors.Is(err, store.ErrNotFound) {
		return nil, &problem{status: http.StatusNotFound, message: "no such company is connected"}
	} else if err != nil {
		return nil, err
	}

	return api.SetParties200JSONResponse(companyOut(c, false)), nil
}

// DisconnectCompany forgets the company's token and revokes it. It holds the company's lock, so
// a refresh under way cannot save a token after it.
func (s *Server) DisconnectCompany(ctx context.Context, req api.DisconnectCompanyRequestObject) (api.DisconnectCompanyResponseObject, error) {
	lock := s.companyLock(req.Id)
	lock.Lock()
	defer lock.Unlock()

	token, err := s.config.Store.Disconnect(ctx, s.sourceDatabase(ctx), req.Id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, &problem{status: http.StatusNotFound, message: "no such company"}
	}

	if err != nil {
		return nil, err
	}

	if token != nil {
		s.revoke(context.WithoutCancel(ctx), token)
	}

	slog.InfoContext(ctx, "company disconnected", "id", req.Id, "by", s.sessions.GetString(ctx, keyEmail))

	return api.DisconnectCompany204Response{}, nil
}

func (s *Server) ListCustomers(ctx context.Context, _ api.ListCustomersRequestObject) (api.ListCustomersResponseObject, error) {
	company, client, err := s.source(ctx)
	if err != nil {
		return nil, err
	}

	customers, err := ledger.Customers(ctx, client)
	if err != nil {
		return nil, fortnoxProblem(company, err)
	}

	return api.ListCustomers200JSONResponse(partiesOut(customers)), nil
}

func (s *Server) ListSuppliers(ctx context.Context, req api.ListSuppliersRequestObject) (api.ListSuppliersResponseObject, error) {
	company, err := s.company(ctx, req.Id)
	if err != nil {
		return nil, err
	}

	client, err := s.companyClient(company.ID)
	if err != nil {
		return nil, err
	}

	suppliers, err := ledger.Suppliers(ctx, client)
	if err != nil {
		return nil, fortnoxProblem(company, err)
	}

	return api.ListSuppliers200JSONResponse(partiesOut(suppliers)), nil
}

func partiesOut(parties []ledger.Party) []api.Party {
	out := make([]api.Party, 0, len(parties))
	for _, p := range parties {
		out = append(out, api.Party{Number: p.Number, Name: p.Name, OrgNumber: p.OrgNumber})
	}

	return out
}
