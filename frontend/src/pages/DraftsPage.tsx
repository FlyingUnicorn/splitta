import { useEffect, useState, type KeyboardEvent } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { api } from '../api/client'
import { useSignedOut } from '../App'
import { useConfirm } from '../Confirm'
import { useI18n } from '../i18n'
import { kronorText, parseKronor, period, runs, type Invoice, type Run } from '../invoicing'
import { parseShare } from '../months'

// DraftsPage shows a run's drafts at /drafts/<id of a draft in it>: the split, to change, and
// Create invoices, which uploads them all to Fortnox. The runs are listed on the Invoices page.
export function DraftsPage() {
  const { t } = useI18n()
  const signedOut = useSignedOut()
  const { id } = useParams()
  const [invoices, setInvoices] = useState<Invoice[] | null>(null)
  const [loadError, setLoadError] = useState<string | null>(null)

  useEffect(() => {
    void api.GET('/api/v1/invoices').then(({ data, error, response }) => {
      if (response.status === 401) return signedOut()
      if (error) return setLoadError(error.error)
      setInvoices(data)
    })
  }, [signedOut])

  const run = runs(invoices ?? []).find((r) => r.invoices.some((x) => x.id === Number(id)))

  return (
    <>
      <p>
        <Link to="/invoices">{t('drafts.back')}</Link>
      </p>
      {loadError && (
        <p className="error" role="alert">
          {t('error.load', { message: loadError })}
        </p>
      )}
      {invoices && !run && <p className="notice">{t('drafts.gone')}</p>}
      {run && (
        <RunView
          run={run}
          onChanged={(inv) => setInvoices((xs) => xs?.map((x) => (x.id === inv.id ? inv : x)) ?? null)}
          onDeleted={(ids) => setInvoices((xs) => xs?.filter((x) => !ids.includes(x.id)) ?? null)}
        />
      )}
    </>
  )
}

// RunView is a run's drafts: how the rows are split between the companies, each company's rows
// to change, and Create invoices.
function RunView({
  run,
  onChanged,
  onDeleted,
}: {
  run: Run
  onChanged: (inv: Invoice) => void
  onDeleted: (ids: number[]) => void
}) {
  const { t, money, dateTime } = useI18n()
  const signedOut = useSignedOut()
  const confirm = useConfirm()
  const navigate = useNavigate()
  const [busy, setBusy] = useState<number | 'all' | null>(null)
  const [errors, setErrors] = useState<string[]>([])

  const drafts = run.invoices.filter((x) => x.status === 'draft')
  const uploaded = run.invoices.length - drafts.length
  const first = run.invoices[0]

  if (drafts.length === 0) {
    return (
      <p className="notice">
        {t('drafts.gone')} <Link to="/invoices">{t('nav.invoices')}</Link>
      </p>
    )
  }

  async function create() {
    const yes = await confirm({
      title: t('drafts.createConfirm'),
      message: t('drafts.createConfirmMessage'),
      confirmLabel: t('drafts.create'),
      content: (
        <table>
          <thead>
            <tr>
              <th>{t('invoices.company')}</th>
              <th className="num">{t('split.net')}</th>
              <th className="num">{t('draft.vatEstimated')}</th>
              <th className="num">{t('split.gross')}</th>
            </tr>
          </thead>
          <tbody>
            {drafts.map((d) => (
              <tr key={d.id}>
                <td>{d.companyName}</td>
                <td className="num">{money(d.net)}</td>
                <td className="num">{money(d.vat)}</td>
                <td className="num">{money(d.total)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ),
    })
    if (!yes) return

    setBusy('all')
    setErrors([])
    const stopped: string[] = []

    // One at a time; one that stops does not stop the others.
    for (const d of drafts) {
      const { data, error, response } = await api.POST('/api/v1/invoices/{id}/upload', { params: { path: { id: d.id } } })
      if (response.status === 401) {
        setBusy(null)
        return signedOut()
      }
      if (error) stopped.push(`${d.companyName}: ${error.error}`)
      if (data) {
        onChanged(data)
        if (data.error) stopped.push(`${d.companyName}: ${data.error}`)
      }
    }

    setBusy(null)
    if (stopped.length === 0) return void navigate('/invoices')
    setErrors(stopped)
  }

  async function remove(list: Invoice[]) {
    const yes = await confirm({
      title:
        list.length === 1
          ? t('draft.deleteConfirm', { name: list[0].companyName })
          : t('drafts.deleteAllConfirm', { period: period(first) }),
      message: t('draft.deleteConfirmMessage'),
      confirmLabel: list.length === 1 ? t('draft.delete') : t('drafts.deleteAll'),
      danger: true,
    })
    if (!yes) return

    setBusy(list.length === 1 ? list[0].id : 'all')
    setErrors([])
    const gone: number[] = []
    const failed: string[] = []

    for (const d of list) {
      const { error, response } = await api.DELETE('/api/v1/invoices/{id}', { params: { path: { id: d.id } } })
      if (response.status === 401) {
        setBusy(null)
        return signedOut()
      }
      if (error) failed.push(`${d.companyName}: ${error.error}`)
      else gone.push(d.id)
    }

    setBusy(null)
    setErrors(failed)
    onDeleted(gone)
  }

  return (
    <>
      <div className="section-head">
        <h1>
          {t('drafts.title')} {period(first)}
        </h1>
        <span className="muted">
          {dateTime(first.createdAt)} · {first.createdBy}
        </span>
      </div>
      <p className="muted">{t('drafts.runIntro')}</p>
      {uploaded > 0 && (
        <p className="notice">
          {t('drafts.uploadedAlready', { count: uploaded })} <Link to="/invoices">{t('nav.invoices')}</Link>
        </p>
      )}

      {errors.map((e) => (
        <p key={e} className="error" role="alert">
          {e}
        </p>
      ))}

      {drafts
        .filter((d) => d.error)
        .map((d) => (
          <p key={d.id} className="error" role="alert">
            {d.companyName}: {d.error}
          </p>
        ))}

      <section className="sheet">
        <SplitTable drafts={drafts} busy={busy !== null} onChanged={onChanged} onDelete={(d) => void remove([d])} />
      </section>

      <div className="toolbar end">
        <button className="danger" disabled={busy !== null} onClick={() => void remove(drafts)}>
          {t('drafts.deleteAll')}
        </button>
        <button
          className="primary"
          disabled={busy !== null || drafts.some((d) => d.lines.length === 0)}
          onClick={() => void create()}
        >
          {busy === 'all' ? t('drafts.creating') : t('drafts.create')}
        </button>
      </div>
    </>
  )
}

// A row of the run: the same line in every company's draft, under the same id.
type RunRow = {
  id: number
  text: string
  account: number
  // The voucher's sum on the account; 0 for a row added by hand.
  base: number
  // Each company's part, in the drafts' order; null if its draft has no such line.
  parts: (number | null)[]
}

function runRows(drafts: Invoice[]): RunRow[] {
  const out: RunRow[] = []
  drafts.forEach((d, i) => {
    for (const l of d.lines) {
      let row = out.find((r) => r.id === l.id)
      if (!row) {
        row = { id: l.id, text: l.text, account: l.account, base: l.base, parts: drafts.map(() => null) }
        out.push(row)
      }
      row.parts[i] = l.amount
    }
  })
  return out
}

// SplitTable is the run's rows with each company's part side by side, and what the source keeps.
// A row is changed in every company's draft at once: its text and account, and each part.
function SplitTable({
  drafts,
  busy,
  onChanged,
  onDelete,
}: {
  drafts: Invoice[]
  busy: boolean
  onChanged: (inv: Invoice) => void
  onDelete: (d: Invoice) => void
}) {
  const { t, money, ratio: ratioText } = useI18n()
  const signedOut = useSignedOut()
  const [saving, setSaving] = useState(false)
  const [errors, setErrors] = useState<string[]>([])
  // The row being changed, or 'new' for one being added.
  const [editing, setEditing] = useState<number | 'new' | null>(null)

  const rows = runRows(drafts)
  const kept = (r: RunRow) => r.base - r.parts.reduce<number>((n, p) => n + (p ?? 0), 0)

  // save sends the row to each company's draft: changed where it has the line, added where not.
  // base is the sum the parts are shares of, for a row added by hand.
  async function save(row: RunRow | null, text: string, account: number, parts: number[], base?: number) {
    setSaving(true)
    setErrors([])
    const failed: string[] = []

    for (const [i, d] of drafts.entries()) {
      const body = { text, account, amount: parts[i], base }
      const { data, error, response } =
        row && row.parts[i] !== null
          ? await api.PUT('/api/v1/invoices/{id}/rows/{rowId}', { params: { path: { id: d.id, rowId: row.id } }, body })
          : await api.POST('/api/v1/invoices/{id}/rows', { params: { path: { id: d.id } }, body })
      if (response.status === 401) {
        setSaving(false)
        return signedOut()
      }
      if (error) failed.push(`${d.companyName}: ${error.error}`)
      if (data) onChanged(data)
    }

    setSaving(false)
    setErrors(failed)
    if (failed.length === 0) setEditing(null)
  }

  async function deleteRow(row: RunRow) {
    setSaving(true)
    setErrors([])
    const failed: string[] = []

    for (const [i, d] of drafts.entries()) {
      if (row.parts[i] === null) continue
      const { data, error, response } = await api.DELETE('/api/v1/invoices/{id}/rows/{rowId}', {
        params: { path: { id: d.id, rowId: row.id } },
      })
      if (response.status === 401) {
        setSaving(false)
        return signedOut()
      }
      if (error) failed.push(`${d.companyName}: ${error.error}`)
      if (data) onChanged(data)
    }

    setSaving(false)
    setErrors(failed)
    if (failed.length === 0) setEditing(null)
  }

  const sum = (f: (d: Invoice) => number) => drafts.reduce((n, d) => n + f(d), 0)
  const columns = 4 + drafts.length

  return (
    <>
      {errors.map((e) => (
        <p key={e} className="error" role="alert">
          {e}
        </p>
      ))}

      <div className="scroll">
        <table className="rows split">
          <thead>
            <tr>
              <th>{t('split.text')}</th>
              <th>{t('split.account')}</th>
              <th className="num">{t('draft.base')}</th>
              {drafts.map((d) => (
                <th key={d.id} className="num part">
                  {d.companyName} {ratioText(d.share)} %
                  <div>
                    <button className="link danger small-text" disabled={busy || saving} onClick={() => onDelete(d)}>
                      {t('draft.delete')}
                    </button>
                  </div>
                </th>
              ))}
              <th className="num">{t('drafts.kept')}</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((r) =>
              editing === r.id ? (
                <SplitRowEditor
                  key={r.id}
                  row={r}
                  drafts={drafts}
                  columns={columns}
                  busy={saving}
                  onSave={(text, account, parts, base) => void save(r, text, account, parts, base)}
                  onDelete={() => void deleteRow(r)}
                  onCancel={() => setEditing(null)}
                />
              ) : (
                <tr key={r.id} className="editable" onClick={editing === null && !busy ? () => setEditing(r.id) : undefined}>
                  <td>{r.text || r.account}</td>
                  <td>{r.account}</td>
                  <td className="num">{r.base !== 0 && money(r.base)}</td>
                  {r.parts.map((p, i) => (
                    <td key={drafts[i].id} className={p ? 'num part' : 'num part muted'} title={money(p ?? 0)}>
                      {r.base !== 0 ? `${ratioText(ratio(p ?? 0, r.base))} %` : money(p ?? 0)}
                    </td>
                  ))}
                  <td className="num muted" title={r.base !== 0 ? money(kept(r)) : undefined}>
                    {r.base !== 0 && `${ratioText(ratio(kept(r), r.base))} %`}
                  </td>
                </tr>
              ),
            )}
            {editing === 'new' && (
              <SplitRowEditor
                drafts={drafts}
                columns={columns}
                busy={saving}
                onSave={(text, account, parts, base) => void save(null, text, account, parts, base)}
                onCancel={() => setEditing(null)}
              />
            )}
          </tbody>
          <tfoot>
            <tr>
              <td colSpan={3}>{t('split.net')}</td>
              {drafts.map((d) => (
                <td key={d.id} className="num part">
                  {money(d.net)}
                </td>
              ))}
              <td className="num muted">{money(rows.reduce((n, r) => n + (r.base !== 0 ? kept(r) : 0), 0))}</td>
            </tr>
            <tr>
              <td colSpan={3}>{t('draft.vatEstimated')}</td>
              {drafts.map((d) => (
                <td key={d.id} className="num part">
                  {money(d.vat)}
                </td>
              ))}
              <td />
            </tr>
            <tr className="gross">
              <td colSpan={3}>{t('split.gross')}</td>
              {drafts.map((d) => (
                <td key={d.id} className="num part">
                  {money(d.total)}
                </td>
              ))}
              <td className="num">{money(sum((d) => d.total))}</td>
            </tr>
          </tfoot>
        </table>
      </div>

      {editing === null && (
        <div className="button-row">
          <button className="small" disabled={busy || saving} onClick={() => setEditing('new')}>
            {t('draft.addRow')}
          </button>
          <span className="muted small-text">{t('drafts.editHint')}</span>
        </div>
      )}
    </>
  )
}

// ratio is a part of a sum in hundredths of a percent.
const ratio = (part: number, base: number) => Math.round((part / base) * 10_000)

// SplitRowEditor changes a row of the run, or adds one: its text, account and each company's
// share of the voucher's amount in percent, with what the source then keeps. A row added by hand
// takes the amount the shares are of. A share left as it was keeps its amount to the öre.
function SplitRowEditor({
  row,
  drafts,
  columns,
  busy,
  onSave,
  onDelete,
  onCancel,
}: {
  row?: RunRow
  drafts: Invoice[]
  columns: number
  busy: boolean
  onSave: (text: string, account: number, parts: number[], base?: number) => void
  onDelete?: () => void
  onCancel: () => void
}) {
  const { t, money, ratio: ratioText } = useI18n()
  const [text, setText] = useState(row?.text ?? '')
  const [account, setAccount] = useState(row ? String(row.account) : '')
  // A row without a sum, added by hand, is given one to take shares of.
  const fixedBase = row && row.base !== 0 ? row.base : null
  const [baseText, setBaseText] = useState(row && !fixedBase ? kronorText(row.parts.reduce<number>((n, p) => n + (p ?? 0), 0)) : '')
  const startShares = drafts.map((_, i) => (fixedBase ? ratioText(ratio(row?.parts[i] ?? 0, fixedBase)) : ''))
  const [shares, setShares] = useState(startShares)

  const base = fixedBase ?? parseKronor(baseText)
  const parsed = shares.map(parseShare)
  const sum = parsed.reduce<number>((n, p) => n + (p ?? 0), 0)
  const amounts = parsed.map((p, i) =>
    shares[i] === startShares[i] && row ? (row.parts[i] ?? 0) : Math.round(((base ?? 0) * (p ?? 0)) / 10_000),
  )
  const valid =
    /^\d{4}$/.test(account) &&
    Number(account) >= 1000 &&
    base !== null &&
    base !== 0 &&
    parsed.every((p) => p !== null) &&
    sum <= 10_000 &&
    amounts.some((a) => a !== 0)

  const save = () => {
    if (valid && !busy) onSave(text, Number(account), amounts, fixedBase ? undefined : (base ?? undefined))
  }
  // Enter saves and Escape cancels, from any of the fields.
  const keys = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Enter') save()
    if (e.key === 'Escape') onCancel()
  }

  return (
    <>
      <tr className="editing">
        <td>
          <input aria-label={t('split.text')} value={text} maxLength={50} autoFocus onKeyDown={keys} onChange={(e) => setText(e.target.value)} />
        </td>
        <td>
          <input
            className="account"
            aria-label={t('split.account')}
            inputMode="numeric"
            value={account}
            onKeyDown={keys}
            onChange={(e) => setAccount(e.target.value)}
          />
        </td>
        <td className="num muted">
          {fixedBase ? (
            money(fixedBase)
          ) : (
            <input
              className="amount"
              aria-label={t('draft.base')}
              inputMode="decimal"
              value={baseText}
              onKeyDown={keys}
              onChange={(e) => setBaseText(e.target.value)}
            />
          )}
        </td>
        {drafts.map((d, i) => (
          <td key={d.id} className="num part" title={base ? money(amounts[i]) : undefined}>
            <input
              className="ratio"
              aria-label={`${d.companyName} %`}
              inputMode="decimal"
              value={shares[i]}
              onKeyDown={keys}
              onChange={(e) => setShares((ss) => ss.map((x, j) => (j === i ? e.target.value : x)))}
            />
          </td>
        ))}
        <td className={sum > 10_000 ? 'num error' : 'num muted'}>
          {parsed.every((p) => p !== null) && `${ratioText(10_000 - sum)} %`}
        </td>
      </tr>
      <tr className="editing actions">
        <td colSpan={columns}>
          <div className="button-row tight">
            {onDelete && (
              <button className="small danger" disabled={busy} onClick={onDelete}>
                {t('draft.deleteRow')}
              </button>
            )}
            <button className="small" disabled={busy} onClick={onCancel}>
              {t('confirm.cancel')}
            </button>
            <button className="small primary" disabled={busy || !valid} onClick={save}>
              {t('draft.save')}
            </button>
          </div>
        </td>
      </tr>
    </>
  )
}
