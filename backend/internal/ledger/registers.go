package ledger

import (
	"context"
	"fmt"

	"github.com/flyingunicorn/fortnox"
	"github.com/flyingunicorn/fortnox/fortnoxapi"
)

// Party is a customer or a supplier in a company's register.
type Party struct {
	Number    string
	Name      string
	OrgNumber string
}

// Customers are the company's customers, as Fortnox lists them.
func Customers(ctx context.Context, c *fortnox.Client) ([]Party, error) {
	all, err := fortnox.All(ctx, func(ctx context.Context, page int) ([]fortnoxapi.FortnoxCustomerListItem, []byte, error) {
		// The generated name of GET /3/customers.
		resp, err := c.API.List15WithResponse(ctx, &fortnoxapi.List15Params{}, fortnox.Page(page))
		if err != nil {
			return nil, nil, fmt.Errorf("list customers: %w", err)
		}

		if resp.JSON200 == nil {
			return nil, nil, apiError("list customers", resp.HTTPResponse, resp.Body)
		}

		return deref(resp.JSON200.Customers), resp.Body, nil
	})
	if err != nil {
		return nil, err
	}

	out := make([]Party, 0, len(all))
	for _, p := range all {
		out = append(out, Party{Number: deref(p.CustomerNumber), Name: p.Name, OrgNumber: deref(p.OrganisationNumber)})
	}

	return out, nil
}

// Suppliers are the company's active suppliers, as Fortnox lists them.
func Suppliers(ctx context.Context, c *fortnox.Client) ([]Party, error) {
	all, err := fortnox.All(ctx, func(ctx context.Context, page int) ([]fortnoxapi.FortnoxSupplierListItem, []byte, error) {
		// The generated name of GET /3/suppliers.
		resp, err := c.API.List40WithResponse(ctx, fortnox.Page(page))
		if err != nil {
			return nil, nil, fmt.Errorf("list suppliers: %w", err)
		}

		if resp.JSON200 == nil {
			return nil, nil, apiError("list suppliers", resp.HTTPResponse, resp.Body)
		}

		return deref(resp.JSON200.Suppliers), resp.Body, nil
	})
	if err != nil {
		return nil, err
	}

	out := make([]Party, 0, len(all))

	for _, p := range all {
		// A supplier Fortnox does not say is inactive is taken as active.
		if p.Active != nil && !*p.Active {
			continue
		}

		out = append(out, Party{Number: deref(p.SupplierNumber), Name: p.Name, OrgNumber: deref(p.OrganisationNumber)})
	}

	return out, nil
}
