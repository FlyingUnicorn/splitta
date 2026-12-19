package server

import (
	"context"

	"notvoid.se/splitta/backend/internal/api"
	"notvoid.se/splitta/backend/internal/split"
	"notvoid.se/splitta/backend/internal/store"
)

func (s *Server) GetShares(ctx context.Context, _ api.GetSharesRequestObject) (api.GetSharesResponseObject, error) {
	shares, err := s.config.Store.Shares(ctx, s.sourceDatabase(ctx))
	if err != nil {
		return nil, err
	}

	return api.GetShares200JSONResponse(sharesOut(shares)), nil
}

func (s *Server) SetShares(ctx context.Context, req api.SetSharesRequestObject) (api.SetSharesResponseObject, error) {
	if req.Body == nil {
		return nil, badRequest("no shares")
	}

	companies, err := s.config.Store.Companies(ctx, s.sourceDatabase(ctx))
	if err != nil {
		return nil, err
	}

	names := map[int64]store.Company{}
	for _, c := range companies {
		names[c.ID] = c
	}

	seen := map[int64]bool{}
	shares := make([]store.Share, 0, len(req.Body.Shares))

	for _, sh := range req.Body.Shares {
		c, ok := names[sh.CompanyId]

		switch {
		case !ok:
			return nil, badRequest("company %d is not connected", sh.CompanyId)
		case s.isSource(c, s.sessions.GetInt(ctx, keySourceDatabase)):
			return nil, badRequest("%s is the source company: its share is what the others do not take", c.Name)
		case seen[sh.CompanyId]:
			return nil, badRequest("%s has two shares", c.Name)
		case sh.Share < 1 || sh.Share > split.Whole:
			return nil, badRequest("%s's share must be more than 0 and at most 100%%", c.Name)
		}

		seen[sh.CompanyId] = true
		shares = append(shares, store.Share{CompanyID: sh.CompanyId, Share: sh.Share})
	}

	sum := int64(0)
	for _, sh := range shares {
		sum += sh.Share
	}

	if sum > split.Whole {
		return nil, badRequest("the shares add up to more than 100%%")
	}

	if err := s.config.Store.SetShares(ctx, s.sourceDatabase(ctx), shares); err != nil {
		return nil, err
	}

	kept, err := s.config.Store.Shares(ctx, s.sourceDatabase(ctx))
	if err != nil {
		return nil, err
	}

	return api.SetShares200JSONResponse(sharesOut(kept)), nil
}

func sharesOut(shares []store.Share) api.Shares {
	out := api.Shares{Shares: make([]api.Share, 0, len(shares))}
	for _, sh := range shares {
		out.Shares = append(out.Shares, api.Share{CompanyId: sh.CompanyID, Share: sh.Share})
	}

	return out
}
