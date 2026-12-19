import { useState, type KeyboardEvent } from 'react'
import { api } from './api/client'
import type { components } from './api/schema'
import { useSignedOut } from './App'
import { useI18n } from './i18n'

export type Invoice = components['schemas']['Invoice']
type InvoiceLine = components['schemas']['InvoiceLine']
type LineChange = components['schemas']['InvoiceLineChange']

export type Run = { key: string; invoices: Invoice[] }

export const period = (inv: Invoice) =>
  `${inv.from} – ${inv.to}` + (inv.costCenters.length > 0 ? `, ${inv.costCenters.join(', ')}` : '')

// runs groups the invoicings by the run of Make drafts that made them, in the list's order: the
// same moment, period, accounts and cost centres. Within a run, the companies by name.
export function runs(invoices: Invoice[]): Run[] {
  const out: Run[] = []
  for (const inv of invoices) {
    const key = [inv.createdAt, inv.from, inv.to, inv.accountFrom, inv.accountTo, ...inv.costCenters].join('|')
    const run = out.find((r) => r.key === key)
    if (run) run.invoices.push(inv)
    else out.push({ key, invoices: [inv] })
  }
  for (const run of out) run.invoices.sort((a, b) => a.companyName.localeCompare(b.companyName))
  return out
}

export function StatusChip({ inv }: { inv: Invoice }) {
  const { t } = useI18n()
  const warn = inv.status === 'pending' || inv.status === 'uncertain' || inv.status === 'failed' || inv.error !== ''
  return <span className={warn ? 'chip warn' : 'chip'}>{t(`invoices.status.${inv.status}`)}</span>
}

// FortnoxInvoice is an invoice made in Fortnox: its number, and below it its voucher and state as
// last fetched.
export function FortnoxInvoice({
  number,
  voucher,
  state,
}: {
  number: string
  voucher: string
  state?: Invoice['customerState']
}) {
  const { t } = useI18n()
  if (!number) return null
  return (
    <>
      {number}
      {(voucher || state) && (
        <div className="muted small-text nowrap">
          {state && <span className={`chip state ${state}`}>{t(`invoices.state.${state}`)}</span>}
          {voucher && ` ${t('invoices.voucher')} ${voucher}`}
        </div>
      )}
    </>
  )
}

// InvoiceRows is an invoicing's rows, each the company's share of a voucher's sum on an account,
// and its totals. A draft's rows can be changed, added and deleted; onChanged gets the draft as it
// then is.
export function InvoiceRows({ inv, onChanged }: { inv: Invoice; onChanged: (inv: Invoice) => void }) {
  const { t, money } = useI18n()
  const signedOut = useSignedOut()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  // The row being changed, or 'new' for one being added.
  const [editing, setEditing] = useState<number | 'new' | null>(null)

  const draft = inv.status === 'draft'

  async function call(request: () => Promise<{ data?: Invoice; error?: { error: string }; response: Response }>) {
    setBusy(true)
    setError(null)
    const { data, error, response } = await request()
    setBusy(false)
    if (response.status === 401) return signedOut()
    if (error) return setError(error.error)
    if (data) onChanged(data)
    setEditing(null)
  }

  const save = (row: number | 'new', change: LineChange) =>
    void call(() =>
      row === 'new'
        ? api.POST('/api/v1/invoices/{id}/rows', { params: { path: { id: inv.id } }, body: change })
        : api.PUT('/api/v1/invoices/{id}/rows/{rowId}', { params: { path: { id: inv.id, rowId: row } }, body: change }),
    )

  const deleteRow = (row: number) =>
    void call(() => api.DELETE('/api/v1/invoices/{id}/rows/{rowId}', { params: { path: { id: inv.id, rowId: row } } }))

  return (
    <>
      {error && (
        <p className="error" role="alert">
          {error}
        </p>
      )}

      <div className="scroll">
        <table className="rows">
          <thead>
            <tr>
              <th>{t('split.text')}</th>
              <th>{t('split.account')}</th>
              <th className="num">{t('draft.base')}</th>
              <th className="num">{t('split.amount')}</th>
            </tr>
          </thead>
          <tbody>
            {inv.lines.filter((l) => draft || l.amount !== 0).map((l) =>
              editing === l.id ? (
                <RowEditor
                  key={l.id}
                  line={l}
                  busy={busy}
                  onSave={(c) => save(l.id, c)}
                  onDelete={() => deleteRow(l.id)}
                  onCancel={() => setEditing(null)}
                />
              ) : (
                <tr
                  key={l.id}
                  className={draft ? 'editable' : undefined}
                  onClick={draft && editing === null ? () => setEditing(l.id) : undefined}
                >
                  <td>{l.text || l.account}</td>
                  <td>{l.account}</td>
                  <td className="num">{l.base !== 0 && money(l.base)}</td>
                  <td className="num">{money(l.amount)}</td>
                </tr>
              ),
            )}
            {editing === 'new' && <RowEditor busy={busy} onSave={(c) => save('new', c)} onCancel={() => setEditing(null)} />}
          </tbody>
          <tfoot>
            <tr>
              <td colSpan={3}>{t('split.net')}</td>
              <td className="num">{money(inv.net)}</td>
            </tr>
            <tr>
              <td colSpan={3}>{inv.customerInvoice ? t('split.vat') : t('draft.vatEstimated')}</td>
              <td className="num">{money(inv.vat)}</td>
            </tr>
            <tr className="gross">
              <td colSpan={3}>{t('split.gross')}</td>
              <td className="num">{money(inv.total)}</td>
            </tr>
          </tfoot>
        </table>
      </div>

      {draft && editing === null && (
        <div className="button-row">
          <button className="small" disabled={busy} onClick={() => setEditing('new')}>
            {t('draft.addRow')}
          </button>
          <span className="muted small-text">{t('draft.editHint')}</span>
        </div>
      )}
    </>
  )
}

// RowEditor changes a row in place, or adds one. The amount is typed in kronor.
function RowEditor({
  line,
  busy,
  onSave,
  onDelete,
  onCancel,
}: {
  line?: InvoiceLine
  busy: boolean
  onSave: (c: LineChange) => void
  onDelete?: () => void
  onCancel: () => void
}) {
  const { t, money } = useI18n()
  const [text, setText] = useState(line?.text ?? '')
  const [account, setAccount] = useState(line ? String(line.account) : '')
  const [amount, setAmount] = useState(line ? kronorText(line.amount) : '')

  const ore = parseKronor(amount)
  const valid = /^\d{4}$/.test(account) && Number(account) >= 1000 && ore !== null && ore !== 0

  const save = () => valid && !busy && onSave({ text, account: Number(account), amount: ore })
  // Enter saves and Escape cancels, from any of the fields.
  const keys = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Enter') save()
    if (e.key === 'Escape') onCancel()
  }

  return (
    <>
      <tr className="editing">
        <td>
          <input
            aria-label={t('split.text')}
            value={text}
            maxLength={50}
            autoFocus
            onKeyDown={keys}
            onChange={(e) => setText(e.target.value)}
          />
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
        <td className="num muted">{line && line.base !== 0 && money(line.base)}</td>
        <td className="num">
          <input
            className="amount"
            aria-label={t('split.amount')}
            inputMode="decimal"
            value={amount}
            onKeyDown={keys}
            onChange={(e) => setAmount(e.target.value)}
          />
        </td>
      </tr>
      <tr className="editing actions">
        <td colSpan={4}>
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

// kronorText is öre as typed in kronor: "1234,50".
export const kronorText = (ore: number) => (ore / 100).toFixed(2).replace('.', ',')

// parseKronor reads "1 234,50" or "-12.5" as öre, or null.
export function parseKronor(s: string): number | null {
  const v = s.replace(/\s/g, '').replace(',', '.')
  if (!/^-?\d+(\.\d{1,2})?$/.test(v)) return null
  return Math.round(Number(v) * 100)
}
