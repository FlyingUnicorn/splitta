# splitta

Splits one Fortnox company's costs onto other companies.

    api/openapi.yaml   The contract. Source of truth for both sides.
    backend/           Go API server, SQLite.
    frontend/          Vite + React + TypeScript, with React Router. Swedish by default, and English.

The source company's voucher rows between two dates, on the chosen cost centres, are summed per
account and divided by the shares. What the other companies do not take stays with the source
company: its own share, and the öre of rounding. Each other company is then invoiced its part: a
customer invoice from the source company, with 25% VAT, and a supplier invoice in its own Fortnox
with the rows on the source rows' accounts, so its costs land where they did in the source
company. No cost centres are carried over.

Fortnox is reached through `github.com/flyingunicorn/fortnox`, as in nota. It is private:

    go env -w GOPRIVATE=github.com/flyingunicorn/*
    git config --global url."git@github.com:".insteadOf "https://github.com/"

## Running it

    cp .env.example .env      # the Fortnox client, the source company, who may sign in
    cd frontend && npm ci && cd ..
    make dev                  # backend on SPLITTA_ADDR, frontend on SPLITTA_APP_URL

`.env` is read by make, as in nota, and is not shell syntax. Settings given on make's command line
(`make dev SPLITTA_LOG_LEVEL=debug`) win over it; ones in the environment do not.

The frontend proxies `/api`, `/auth` and `/fnx` to the backend, so the app, the API and the
Fortnox callback share one origin. `SPLITTA_FORTNOX_REDIRECT_URL` must be registered on the Fortnox
integration exactly, and end in `/fnx/redirect`.

## Signing in, and the companies

Signing in is as the person, with only the `profile` and `companyinformation` scopes, to learn
who they are; their token is revoked at once. They must sign in to the source company
(`SPLITTA_SOURCE_ORG_NUMBER`), and the email of their Fortnox user must be in
`SPLITTA_ALLOWED_EMAILS`. Sessions are kept in memory: restarting the backend signs everyone out.
Taking an email off the list signs that person out on their next request after a restart.

splitta reads and writes Fortnox through each company's **service account**, never the person's
token. On the Companies page, *Connect company* sends a Fortnox administrator to Fortnox to
authorise splitta as the service account of the company they choose. The token is kept in the
SQLite file (`SPLITTA_DATABASE`, readable by its owner only, not encrypted), refreshed when it has
less than a minute left, and saved again at once, since Fortnox accepts a refresh token once.
Connecting a company again replaces its token and revokes the old one. *Disconnect* disconnects
it under the source signed in to, but keeps the company with its share and its customer and
supplier numbers until it is connected again; its token is revoked and forgotten once no source
has it connected. Nothing removes a company altogether yet. A token keeps the scopes it
was granted, refreshes included, so after `SPLITTA_FORTNOX_SCOPES` changes each company has to be
connected again. Fortnox can have more than
one company with the source organisation number, a test company and the real one: all can be
connected, and the source is the one the person signed in to. The others are companies like any
other, and can take shares.

Each source, the Fortnox database signed in to, has its own companies: those connected while
signed in to it. Their customer and supplier numbers, the shares, the drafts and invoicings and
the handled rows are each source's own, and nothing of one shows when signed in to another. A
company connected under two sources is one Fortnox authorisation, its token kept once. Splitta
databases from before this gave everything to the source the invoicings were made from, or else
the first company connected; the old `shares` table and the companies' own customer and supplier
numbers are kept unused.

On the Companies page, each company but the source is given the customer it is in the source
company's Fortnox, and the supplier the source company is in its own; its invoices go through
them. The lists are read from each company's Fortnox.

## Shares

On the Companies page too, each connected company but the source gets a share, up to two decimals;
together at most 100%. The shares hold until changed. (They were per month once; the latest
month's carried over, and the old table, `split_shares`, is kept unused.)

## The split

On the Split page: a from and a to date, by default last month, within one financial year; any
of the source company's cost centres, none meaning every row; and an account range, by default
4000–7999 so VAT and balance accounts are left out. Rows Fortnox has struck out are left
out. The result is the rows, grouped by voucher, each ticked to begin with; rows held by a draft or
invoicing already are shown but cannot be ticked. *Make drafts* divides the ticked rows into a
draft per company (see Invoicing); the division itself is shown on the drafts.

A row, or a whole voucher, can be marked done (handled) for a cost dealt with some other way: it
is not split, and cannot be put in a draft, until the mark is taken off again. *Hide handled*
hides the vouchers with nothing left to split, in drafts, invoiced or handled; the choice is kept in
the browser. The marks are kept in the `handled_rows` table.

Fortnox's voucher list has no rows, so every voucher between the dates is read on its own, at
most 25 requests per 5 seconds: a month of a few hundred vouchers takes a minute or more. The rows
are kept in memory for ten minutes, for every cost centre, so looking again after changing the
shares or the cost centres is quick. The server allows
five minutes per request.

## Invoicing

An invoicing begins as a draft in splitta: *Make drafts* on the Split page divides the ticked rows
by the shares into a draft for each company with a part above zero. A draft has a row per voucher
and account at the company's part, with the voucher's number and text: each voucher's sum on an
account is divided on its own. The drafts hold their voucher rows, so a row goes into one draft
only; deleting a draft frees its rows. Nothing is in Fortnox yet.

Every company's draft of a run has every row, under the same ids, with its part, 0 if it has
none. The Invoices page lists drafts and invoicings by run; a run with drafts opens as one table:
a row per voucher and account with the voucher's amount, each company's share of it in percent
side by side, and what the source keeps. A row is changed in every draft at once (text, account,
and each company's share, which may be 0; a share left as it was keeps its amount to the öre),
added with the amount its shares are of, or deleted; each draft's net is the sum of its parts, and the VAT shown is 25 % of it until Fortnox has
made the invoice. A row at 0 is left off that company's invoices. A draft, or the whole run, can be deleted. *Create invoices* asks once, then
uploads each draft of the run in turn; for each:

1. makes a customer invoice in the source company to the company's customer number: a row per
   draft row, its text cut to 50 characters, at 25% VAT. Each row is income on its account, so
   booking it credits the cost. Fortnox dates it today and takes the payment terms from the
   customer. The period and cost centres are in its remarks, and `splitta <id>` in
   `ExternalInvoiceReference1`;
2. makes a supplier invoice in the company from its supplier number, with the customer invoice's
   number, OCR, dates, total, VAT and rounding, debiting the same accounts. Fortnox adds the
   payable (2440) and the VAT (2641) rows itself;
3. attaches the customer invoice's PDF to it: the PDF is Fortnox's preview, which does not mark
   the invoice as sent; it is uploaded to the company's archive in the folder `inbox_s` and
   connected to the supplier invoice, which moves it out of the inbox. This needs the `archive`
   and `connectfile` scopes.

Nothing is booked or sent. Uploading claims the draft first, so it is uploaded once, and each step
is recorded in the `invoices` table as soon as it is done. Once uploaded, the draft can no longer
be changed in splitta: change the invoices in Fortnox. A step Fortnox refused (4xx) made
nothing: if the customer invoice was not made, it is a draft again, to change and upload again;
otherwise it is *failed*, and uploading again goes on from the step that failed. Any other
failure, such as a lost answer, may have made the invoice all the same: it is *uncertain*, and
someone has to look in Fortnox.

The invoices are made unbooked. The refresh button on the Invoices page (*Fetch from Fortnox*) reads each uploaded
invoicing's customer and supplier invoice, one invoicing at a time, and keeps their state
(unbooked, booked, paid in full, cancelled), voucher and OCR; an invoicing whose invoices are both
paid or cancelled is not read again. A supplier invoice's voucher is the one it was booked with,
not a payment's.

An invoicing keeps the vouchers it was made from (number, date, text, and the sum of the rows
split); each invoice row knows its voucher, so the Invoices page shows each voucher with the
company's part of it, as the rows now are. Each company's part of each voucher as first divided
is kept too. The Invoices page lists a row per run; clicking one shows its details: each
company's invoicing with its Fortnox invoices, and the split as invoiced, voucher by voucher, beside
what the source kept. A part changed in the drafts is marked, and names its original on hover. Invoicings made before this have no vouchers kept.

A row is known by its financial year, series, voucher number and place in the voucher. To
invoice rows again, cancel the invoices in Fortnox and forget the invoicing on the Invoices page,
one company's in its dialog or the whole run's in the run's; forgetting touches nothing in Fortnox. Drafts are made one at a time.

## Changing the API

Edit `api/openapi.yaml`, then `make generate`. That writes the Go server interface
(`backend/internal/api/api.gen.go`) and the TypeScript types (`frontend/src/api/schema.d.ts`).

    make test     # Go vet and tests, the frontend type check and lint
    make help     # everything else

## The API

| | |
|---|---|
| `GET /auth/fortnox/login` | browser navigation; signs in, as the person |
| `GET /auth/fortnox/connect` | browser navigation; connects a company's service account |
| `GET /fnx/redirect` | Fortnox's callback for both |
| `GET`, `DELETE /api/v1/session` | who is signed in; sign out |
| `GET /api/v1/companies` | the companies connected under the source signed in to, the source first |
| `GET /api/v1/cost-centers` | the source company's active cost centres |
| `DELETE /api/v1/companies/{id}/connection` | disconnect a company, keeping it |
| `PUT /api/v1/companies/{id}/parties` | a company's customer and supplier numbers |
| `GET /api/v1/companies/{id}/suppliers` | a company's active suppliers |
| `GET /api/v1/customers` | the source company's customers |
| `GET`, `PUT /api/v1/shares` | the shares; set them |
| `GET /api/v1/plan` | the rows between two dates on the cost centres, those not held divided by the shares |
| `GET`, `POST /api/v1/invoices` | the drafts and invoicings; make a draft per company of the chosen rows |
| `GET`, `DELETE /api/v1/invoices/{id}` | a draft or invoicing; delete a draft or forget an invoicing |
| `POST /api/v1/invoices/{id}/rows` | add a row to a draft |
| `PUT`, `DELETE /api/v1/invoices/{id}/rows/{rowId}` | change or delete a draft's row |
| `POST /api/v1/invoices/{id}/upload` | upload a draft to Fortnox, or go on with a failed upload |
| `POST /api/v1/invoices/fortnox` | fetch the uploaded invoices' states, vouchers and OCR from Fortnox |
| `POST`, `DELETE /api/v1/handled-rows` | mark voucher rows handled, not to be split; open them again |
