import { useEffect, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router'
import { api } from '../api/client'
import { useSignedOut } from '../App'
import { useConfirm } from '../Confirm'
import { useI18n } from '../i18n'
import { FortnoxInvoice, InvoiceRows, period, runs, StatusChip, type Invoice, type Run } from '../invoicing'

// InvoicesPage lists the runs of Make drafts, the latest first, a row each. A run with drafts opens
// its drafts page, to change the split and create the invoices. Any other opens its details in a
// dialog, its address ?run=<id of an invoicing in it>: each company's invoicing, and the split. An
// invoicing opens in a dialog above it, ?invoice=<id>.
export function InvoicesPage() {
  const { t, money, dateTime } = useI18n()
  const signedOut = useSignedOut()
  const navigate = useNavigate()
  const [params, setParams] = useSearchParams()
  const [invoices, setInvoices] = useState<Invoice[] | null>(null)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [fetching, setFetching] = useState(false)
  const [fetchErrors, setFetchErrors] = useState<string[]>([])
  const [source, setSource] = useState('')

  useEffect(() => {
    void api.GET('/api/v1/invoices').then(({ data, error, response }) => {
      if (response.status === 401) return signedOut()
      if (error) return setLoadError(error.error)
      setInvoices(data)
    })
    // The source's name only labels its customer invoices; without it they go unlabelled.
    void api.GET('/api/v1/companies').then(({ data }) => setSource(data?.find((c) => c.source)?.name ?? ''))
  }, [signedOut])

  const all = invoices ?? []
  const runParam = params.get('run')
  const openRun = runs(all).find((r) => r.invoices.some((x) => x.id === Number(runParam)))
  const open = all.find((x) => x.id === Number(params.get('invoice')) && x.status !== 'draft')

  const showRun = (id: number | null) => setParams(id === null ? {} : { run: String(id) })
  // show opens an invoicing above its run, or closes it back to the run.
  const show = (id: number | null) => {
    const run: Record<string, string> = runParam ? { run: runParam } : {}
    setParams(id === null ? run : { ...run, invoice: String(id) })
  }
  const openRow = (inv: Invoice) => (inv.status === 'draft' ? void navigate(`/drafts/${inv.id}`) : show(inv.id))
  const changed = (inv: Invoice) => setInvoices((all) => all?.map((x) => (x.id === inv.id ? inv : x)) ?? null)
  const deleted = (id: number) => {
    setInvoices((all) => all?.filter((x) => x.id !== id) ?? null)
    show(null)
  }
  const forgotten = (ids: number[]) => {
    setInvoices((all) => all?.filter((x) => !ids.includes(x.id)) ?? null)
    if (openRun?.invoices.every((x) => ids.includes(x.id))) showRun(null)
  }

  // fetchFortnox asks Fortnox how the uploaded invoices stand: booked, paid, their vouchers.
  async function fetchFortnox() {
    setFetching(true)
    setFetchErrors([])
    const { data, error, response } = await api.POST('/api/v1/invoices/fortnox')
    setFetching(false)
    if (response.status === 401) return signedOut()
    if (error) return setFetchErrors([error.error])
    setInvoices(data.invoices)
    setFetchErrors(data.errors)
  }

  const checked = all
    .map((x) => x.checkedAt)
    .filter((x) => x !== undefined)
    .sort()
    .at(-1)

  return (
    <>
      <h1>{t('invoices.title')}</h1>
      <p className="muted">{t('invoices.intro')}</p>

      <div className="button-row">
        <button
          className={fetching ? 'icon spinning' : 'icon'}
          disabled={fetching || invoices === null}
          title={fetching ? t('invoices.fetching') : t('invoices.fetch')}
          aria-label={fetching ? t('invoices.fetching') : t('invoices.fetch')}
          onClick={() => void fetchFortnox()}
        >
          <RefreshIcon />
        </button>
        {checked && <span className="muted small-text">{t('invoices.checked', { at: dateTime(checked) })}</span>}
      </div>
      {fetchErrors.map((e) => (
        <p key={e} className="error" role="alert">
          {e}
        </p>
      ))}

      {loadError && (
        <p className="error" role="alert">
          {t('error.load', { message: loadError })}
        </p>
      )}

      <div className="sheet">
        {invoices && all.length === 0 ? (
          <p className="muted">{t('invoices.none')}</p>
        ) : (
          <div className="scroll">
            <table className="clickable runs">
              <thead>
                <tr>
                  <th>{t('invoices.run')}</th>
                  <th>{t('invoices.companies')}</th>
                  <th>{t('invoices.status')}</th>
                  <th className="num">{t('invoices.net')}</th>
                  <th className="num">{t('invoices.total')}</th>
                </tr>
              </thead>
              <tbody>
                {runs(all).map((run) => {
                  const first = run.invoices[0]
                  const draft = run.invoices.find((x) => x.status === 'draft')
                  return (
                    <tr
                      key={run.key}
                      onClick={() => (draft ? void navigate(`/drafts/${draft.id}`) : showRun(first.id))}
                    >
                      <td>
                        <strong>{period(first)}</strong>
                        <div className="muted small-text">
                          {first.vouchers.length > 0 &&
                            `${t('invoices.voucherCount', { n: first.vouchers.length })} · `}
                          {dateTime(first.createdAt)} · {first.createdBy}
                        </div>
                      </td>
                      <td>{run.invoices.map((x) => x.companyName).join(', ')}</td>
                      <td>
                        <RunStatus run={run} />
                      </td>
                      <td className="num">{money(run.invoices.reduce((n, x) => n + x.net, 0))}</td>
                      <td className="num">{money(run.invoices.reduce((n, x) => n + x.total, 0))}</td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {openRun && (
        <RunDialog
          key={openRun.key}
          run={openRun}
          source={source}
          onOpen={openRow}
          onChanged={changed}
          onForgotten={forgotten}
          onClose={() => showRun(null)}
        />
      )}
      {open && (
        <InvoiceDialog
          key={open.id}
          inv={open}
          source={source}
          onChanged={changed}
          onDeleted={deleted}
          onClose={() => show(null)}
        />
      )}
    </>
  )
}

// RunStatus is where a run's invoicings are: each status once, with how many if not all.
function RunStatus({ run }: { run: Run }) {
  const seen = new Map<string, Invoice[]>()
  for (const inv of run.invoices) {
    const key = inv.status + (inv.error ? '!' : '')
    seen.set(key, [...(seen.get(key) ?? []), inv])
  }
  return (
    <span className="chips">
      {[...seen.values()].map((invs) => (
        <span key={invs[0].status + invs[0].error}>
          <StatusChip inv={invs[0]} />
          {seen.size > 1 && <span className="muted small-text"> {invs.length}</span>}
        </span>
      ))}
    </span>
  )
}

// RunDialog is a run's details: each company's invoicing, with its Fortnox invoices and Upload
// again for one that stopped, and the original split.
function RunDialog({
  run,
  source,
  onOpen,
  onChanged,
  onForgotten,
  onClose,
}: {
  run: Run
  source: string
  onOpen: (inv: Invoice) => void
  onChanged: (inv: Invoice) => void
  onForgotten: (ids: number[]) => void
  onClose: () => void
}) {
  const { t, money, dateTime } = useI18n()
  const signedOut = useSignedOut()
  const confirm = useConfirm()
  const dialog = useRef<HTMLDialogElement>(null)
  const [uploading, setUploading] = useState<number | null>(null)
  const [uploadError, setUploadError] = useState<string | null>(null)
  const [forgetting, setForgetting] = useState(false)

  useEffect(() => {
    dialog.current?.showModal()
  }, [])

  const first = run.invoices[0]

  // uploadAgain goes on with an upload Fortnox refused part way, from the step that failed.
  async function uploadAgain(inv: Invoice) {
    setUploading(inv.id)
    setUploadError(null)
    const { data, error, response } = await api.POST('/api/v1/invoices/{id}/upload', {
      params: { path: { id: inv.id } },
    })
    setUploading(null)
    if (response.status === 401) return signedOut()
    if (error) return setUploadError(`${inv.companyName}: ${error.error}`)
    onChanged(data)
    if (data.error) setUploadError(`${inv.companyName}: ${data.error}`)
  }

  // forget deletes every invoicing of the run, one after the other, and stops at the first refused.
  async function forget() {
    const yes = await confirm({
      title: t('invoices.forgetRunConfirm', { period: period(first) }),
      message: t('invoices.forgetRunConfirmMessage', { names: run.invoices.map((x) => x.companyName).join(', ') }),
      confirmLabel: t('invoices.forget'),
      danger: true,
    })
    if (!yes) return

    setForgetting(true)
    setUploadError(null)
    const gone: number[] = []
    for (const inv of run.invoices) {
      const { error, response } = await api.DELETE('/api/v1/invoices/{id}', { params: { path: { id: inv.id } } })
      if (response.status === 401) return signedOut()
      if (error) {
        setUploadError(`${inv.companyName}: ${error.error}`)
        break
      }
      gone.push(inv.id)
    }
    setForgetting(false)
    if (gone.length > 0) onForgotten(gone)
  }

  return (
    <dialog ref={dialog} className="draft wide" aria-labelledby="run-title" onClose={onClose}>
      <div className="dialog-bar">
        <div>
          <h2 id="run-title">{period(first)}</h2>
          <div className="muted small-text">
            {dateTime(first.createdAt)} · {first.createdBy}
          </div>
        </div>
        <div className="button-row push">
          <button className="danger" disabled={forgetting || uploading !== null} onClick={() => void forget()}>
            {forgetting ? t('draft.working') : t('invoices.forget')}
          </button>
          <button onClick={() => dialog.current?.close()}>{t('draft.close')}</button>
        </div>
      </div>

      {uploadError && (
        <p className="error" role="alert">
          {uploadError}
        </p>
      )}

      <h3>{t('invoices.title')}</h3>
      <div className="scroll">
        <table className="clickable rows">
          <thead>
            <tr>
              <th rowSpan={2}>{t('invoices.company')}</th>
              <th rowSpan={2}>{t('invoices.status')}</th>
              <th rowSpan={2} className="num">
                {t('invoices.net')}
              </th>
              <th rowSpan={2} className="num">
                {t('invoices.total')}
              </th>
              <th colSpan={3} className="center group">
                {named(t('invoices.customerInvoice'), source)}
              </th>
              <th colSpan={3} className="center group">
                {t('invoices.supplierInvoice')}
              </th>
              <th rowSpan={2}>{t('invoices.ocr')}</th>
              <th rowSpan={2} />
            </tr>
            <tr>
              <th className="group-start">{t('invoices.number')}</th>
              <th>{t('invoices.fortnoxState')}</th>
              <th>{t('invoices.voucher')}</th>
              <th className="group-start">{t('invoices.number')}</th>
              <th>{t('invoices.fortnoxState')}</th>
              <th>{t('invoices.voucher')}</th>
            </tr>
          </thead>
          <tbody>
            {run.invoices.map((inv) => (
              <tr key={inv.id} onClick={() => onOpen(inv)}>
                <td>{inv.companyName}</td>
                <td>
                  <StatusChip inv={inv} />
                </td>
                <td className="num">{money(inv.net)}</td>
                <td className="num">{money(inv.total)}</td>
                <FortnoxCells number={inv.customerInvoice} voucher={inv.customerVoucher} state={inv.customerState} />
                <FortnoxCells number={inv.supplierInvoice} voucher={inv.supplierVoucher} state={inv.supplierState} />
                <td>{inv.ocr}</td>
                <td className="num">
                  {inv.status === 'failed' && (
                    <button
                      className="small primary"
                      disabled={uploading !== null}
                      onClick={(e) => {
                        e.stopPropagation()
                        void uploadAgain(inv)
                      }}
                    >
                      {uploading === inv.id ? t('draft.working') : t('draft.uploadAgain')}
                    </button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>

      <h3>{t('invoices.run')}</h3>
      <RunSplit run={run} />
    </dialog>
  )
}

// InvoiceDialog shows an uploaded invoicing: its rows and totals, its Fortnox numbers, and Forget.
function InvoiceDialog({
  inv,
  source,
  onChanged,
  onDeleted,
  onClose,
}: {
  inv: Invoice
  source: string
  onChanged: (inv: Invoice) => void
  onDeleted: (id: number) => void
  onClose: () => void
}) {
  const { t, percent, dateTime } = useI18n()
  const signedOut = useSignedOut()
  const confirm = useConfirm()
  const dialog = useRef<HTMLDialogElement>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    dialog.current?.showModal()
  }, [])

  async function forget() {
    const yes = await confirm({
      title: t('invoices.forgetConfirm', {
        name: inv.companyName,
        period: period(inv),
      }),
      message: t('invoices.forgetConfirmMessage'),
      confirmLabel: t('invoices.forget'),
      danger: true,
    })
    if (!yes) return

    setBusy(true)
    setError(null)
    const { error, response } = await api.DELETE('/api/v1/invoices/{id}', {
      params: { path: { id: inv.id } },
    })
    setBusy(false)
    if (response.status === 401) return signedOut()
    if (error) return setError(error.error)
    onDeleted(inv.id)
  }

  return (
    <dialog ref={dialog} className="draft" aria-labelledby="invoice-title" onClose={onClose}>
      <div className="dialog-bar">
        <div>
          <h2 id="invoice-title">{inv.companyName}</h2>
          <div className="muted small-text">
            {period(inv)} · {t('draft.share', { share: percent(inv.share) })}
          </div>
        </div>
        <StatusChip inv={inv} />
        <div className="button-row push">
          <button className="danger" disabled={busy} onClick={() => void forget()}>
            {t('invoices.forget')}
          </button>
          <button onClick={() => dialog.current?.close()}>{t('draft.close')}</button>
        </div>
      </div>

      <p className="muted small-text">{t(`draft.note.${inv.status}`)}</p>

      {inv.error && (
        <p className="error" role="alert">
          {inv.error}
        </p>
      )}
      {error && (
        <p className="error" role="alert">
          {error}
        </p>
      )}

      <h3>{t('invoices.basis')}</h3>
      <table className="facts">
        <tbody>
          <tr>
            <th>{t('invoices.period')}</th>
            <td>
              {inv.from} – {inv.to}
            </td>
          </tr>
          <tr>
            <th>{t('split.costCenters')}</th>
            <td>{inv.costCenters.length > 0 ? inv.costCenters.join(', ') : t('split.allCostCenters')}</td>
          </tr>
          <tr>
            <th>{t('invoices.share')}</th>
            <td>{percent(inv.share)} %</td>
          </tr>
          <tr>
            <th>{t('invoices.made')}</th>
            <td>
              {dateTime(inv.createdAt)} · {inv.createdBy}
            </td>
          </tr>
        </tbody>
      </table>

      <h3>{t('invoices.vouchers')}</h3>
      <VoucherSplit inv={inv} />

      <h3>{t('invoices.rows')}</h3>
      <InvoiceRows inv={inv} onChanged={onChanged} />

      {inv.customerInvoice && <h3>{t('invoices.inFortnox')}</h3>}

      {inv.customerInvoice && (
        <table className="facts">
          <tbody>
            <tr>
              <th>{named(t('invoices.customerInvoice'), source)}</th>
              <td>
                <FortnoxInvoice number={inv.customerInvoice} voucher={inv.customerVoucher} state={inv.customerState} />
              </td>
            </tr>
            <tr>
              <th>{named(t('invoices.supplierInvoice'), inv.companyName)}</th>
              <td>
                <FortnoxInvoice number={inv.supplierInvoice} voucher={inv.supplierVoucher} state={inv.supplierState} />
              </td>
            </tr>
            <tr>
              <th>{t('invoices.ocr')}</th>
              <td>{inv.ocr || '–'}</td>
            </tr>
            <tr>
              <th>{t('invoices.attached')}</th>
              <td>{inv.attached ? t('invoices.yes') : t('invoices.no')}</td>
            </tr>
          </tbody>
        </table>
      )}
    </dialog>
  )
}

// VoucherSplit is the vouchers the invoicing was made from, each with the company's part of it.
function VoucherSplit({ inv }: { inv: Invoice }) {
  const { t, money, ratio } = useI18n()

  if (inv.vouchers.length === 0) return <p className="muted small-text">{t('invoices.noVouchers')}</p>

  const amount = inv.vouchers.reduce((n, v) => n + v.amount, 0)
  const part = inv.vouchers.reduce((n, v) => n + v.part, 0)
  const share = (part: number, of: number) => (of !== 0 ? `${ratio(Math.round((part / of) * 10_000))} %` : '')

  return (
    <div className="scroll">
      <table className="rows">
        <thead>
          <tr>
            <th>{t('split.voucher')}</th>
            <th>{t('split.date')}</th>
            <th>{t('split.text')}</th>
            <th className="num">{t('split.amount')}</th>
            <th className="num">{t('invoices.share')}</th>
            <th className="num">{t('invoices.part')}</th>
          </tr>
        </thead>
        <tbody>
          {inv.vouchers.map((v) => (
            <tr key={`${v.series}${v.number}`}>
              <td>
                {v.series}
                {v.number}
              </td>
              <td>{v.date}</td>
              <td>{v.description}</td>
              <td className="num">{money(v.amount)}</td>
              <td className="num">{share(v.part, v.amount)}</td>
              <td className="num">{money(v.part)}</td>
            </tr>
          ))}
        </tbody>
        <tfoot>
          <tr>
            <td colSpan={3}>{t('invoices.vouchersTotal')}</td>
            <td className="num">{money(amount)}</td>
            <td className="num">{share(part, amount)}</td>
            <td className="num">{money(part)}</td>
          </tr>
        </tfoot>
      </table>
    </div>
  )
}

// RunSplit is a run's split as invoiced: each voucher, each company's part of it, and what the
// source kept. A part that differs from the one the drafts were made with is marked.
function RunSplit({ run }: { run: Run }) {
  const { t, money, ratio } = useI18n()

  // changed marks a part unlike its original, which it names on hover.
  const changed = (part: number, original: number | undefined) =>
    original !== undefined && original !== part
      ? { className: 'num part changed', title: t('invoices.changed', { amount: money(original) }) }
      : { className: 'num part' }

  const first = run.invoices[0]
  const companies = run.invoices
  const kept = (amount: number, parts: number[]) => amount - parts.reduce((n, p) => n + p, 0)
  const share = (part: number, of: number) => (of !== 0 ? `${ratio(Math.round((part / of) * 10_000))} %` : '')

  // Every company has its own copy of the run's vouchers, in the same order, with its part.
  const rows = first.vouchers.map((v, i) => ({
    voucher: v,
    parts: companies.map((c) => c.vouchers[i]?.part ?? 0),
    originals: companies.map((c) => c.vouchers[i]?.original),
  }))
  const known = first.vouchers.length > 0
  const amount = rows.reduce((n, r) => n + r.voucher.amount, 0)
  const totals = companies.map((_, i) => rows.reduce((n, r) => n + r.parts[i], 0))

  return (
    <>
      {!known ? (
        <p className="muted">{t('invoices.noVouchers')}</p>
      ) : (
        <>
          <p className="muted small-text">{t('invoices.splitIntro')}</p>
          <div className="scroll">
            <table className="rows split">
              <thead>
                <tr>
                  <th>{t('split.voucher')}</th>
                  <th>{t('split.date')}</th>
                  <th>{t('split.text')}</th>
                  <th className="num">{t('split.amount')}</th>
                  {companies.map((c) => (
                    <th key={c.id} className="num part">
                      {c.companyName}
                      <div className="muted small-text">{ratio(c.share)} %</div>
                    </th>
                  ))}
                  <th className="num">{t('drafts.kept')}</th>
                </tr>
              </thead>
              <tbody>
                {rows.map(({ voucher: v, parts, originals }) => (
                  <tr key={`${v.series}${v.number}`}>
                    <td>
                      {v.series}
                      {v.number}
                    </td>
                    <td>{v.date}</td>
                    <td>{v.description}</td>
                    <td className="num">{money(v.amount)}</td>
                    {parts.map((p, i) => (
                      <td key={companies[i].id} {...changed(p, originals[i])}>
                        {money(p)}
                        <div className="muted small-text">{share(p, v.amount)}</div>
                      </td>
                    ))}
                    <td
                      {...(originals.every((o) => o !== undefined)
                        ? changed(kept(v.amount, parts), kept(v.amount, originals))
                        : {})}
                    >
                      {money(kept(v.amount, parts))}
                      <div className="muted small-text">{share(kept(v.amount, parts), v.amount)}</div>
                    </td>
                  </tr>
                ))}
              </tbody>
              <tfoot>
                <tr>
                  <td colSpan={3}>{t('invoices.vouchersTotal')}</td>
                  <td className="num">{money(amount)}</td>
                  {totals.map((p, i) => (
                    <td key={companies[i].id} className="num part">
                      {money(p)}
                    </td>
                  ))}
                  <td className="num muted">{money(kept(amount, totals))}</td>
                </tr>
              </tfoot>
            </table>
          </div>
        </>
      )}
    </>
  )
}

// named is a label with the company it is in, in parentheses, if the name is known.
function named(label: string, company: string) {
  return company ? `${label} (${company})` : label
}

// Material Icons' Refresh (Apache 2.0).
function RefreshIcon() {
  return (
    <svg width="20" height="20" viewBox="0 0 24 24" fill="currentColor" aria-hidden>
      <path d="M17.65 6.35C16.2 4.9 14.21 4 12 4c-4.42 0-7.99 3.58-7.99 8s3.57 8 7.99 8c3.73 0 6.84-2.55 7.73-6h-2.08c-.82 2.33-3.04 4-5.65 4-3.31 0-6-2.69-6-6s2.69-6 6-6c1.66 0 3.14.69 4.22 1.78L13 11h7V4z" />
    </svg>
  )
}

// FortnoxCells is an invoice in Fortnox as three cells: its number, its state and its voucher.
function FortnoxCells({
  number,
  voucher,
  state,
}: {
  number: string
  voucher: string
  state?: Invoice['customerState']
}) {
  const { t } = useI18n()
  return (
    <>
      <td className="group-start">{number}</td>
      <td>{state && <span className={`chip state ${state}`}>{t(`invoices.state.${state}`)}</span>}</td>
      <td className="nowrap">{voucher}</td>
    </>
  )
}
