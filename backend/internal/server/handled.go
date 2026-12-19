package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"notvoid.se/splitta/backend/internal/api"
)

func (s *Server) HandleRows(ctx context.Context, req api.HandleRowsRequestObject) (api.HandleRowsResponseObject, error) {
	if req.Body == nil || len(req.Body.Rows) == 0 {
		return nil, badRequest("no rows")
	}

	source, _, err := s.source(ctx)
	if err != nil {
		return nil, err
	}

	invoices, err := s.config.Store.Invoices(ctx, s.sourceDatabase(ctx))
	if err != nil {
		return nil, err
	}

	held := map[string]bool{}
	for _, inv := range invoices {
		if inv.SourceID == source.ID {
			for _, id := range inv.Rows {
				held[id] = true
			}
		}
	}

	for _, id := range req.Body.Rows {
		if held[id] {
			return nil, &problem{status: http.StatusConflict, message: fmt.Sprintf("row %s is held by a draft or invoicing: delete or forget that first", id)}
		}
	}

	email := s.sessions.GetString(ctx, keyEmail)
	if err := s.config.Store.HandleRows(ctx, source.ID, req.Body.Rows, time.Now(), email); err != nil {
		return nil, err
	}

	slog.InfoContext(ctx, "rows handled", "rows", req.Body.Rows, "by", email)

	return api.HandleRows204Response{}, nil
}

func (s *Server) ReopenRows(ctx context.Context, req api.ReopenRowsRequestObject) (api.ReopenRowsResponseObject, error) {
	if req.Body == nil || len(req.Body.Rows) == 0 {
		return nil, badRequest("no rows")
	}

	source, _, err := s.source(ctx)
	if err != nil {
		return nil, err
	}

	if err := s.config.Store.ReopenRows(ctx, source.ID, req.Body.Rows); err != nil {
		return nil, err
	}

	slog.InfoContext(ctx, "rows opened again", "rows", req.Body.Rows, "by", s.sessions.GetString(ctx, keyEmail))

	return api.ReopenRows204Response{}, nil
}
