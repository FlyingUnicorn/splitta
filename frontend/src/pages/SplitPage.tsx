import { Fragment, useEffect, useRef, useState, type FormEvent } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router'
import { api } from '../api/client'
import type { components } from '../api/schema'
import { useSignedOut } from '../App'
import { useConfirm } from '../Confirm'
import { useI18n } from '../i18n'
import { lastMonth, monthDates } from '../months'

type Plan = components['schemas']['Plan']
type CostCenter = components['schemas']['CostCenter']
type VoucherRow = components['schemas']['VoucherRow']

// SplitPage reads the voucher rows on the chosen cost centres and accounts between two dates, to
// tick the ones to divide by the shares into a draft per company. The drafts show the division.
// What it asked for is kept in the address, so a reload or a link shows the same.
export function SplitPage() {
  const { t, money } = useI18n()
  const signedOut = useSignedOut()
  const [params, setParams] = useSearchParams()

  const [from, setFrom] = useState(() => params.get('from') ?? monthDates(lastMonth())[0])
  const [to, setTo] = useState(() => params.get('to') ?? monthDates(lastMonth())[1])
  // None chosen is every row.
  const [chosen, setChosen] = useState(() => params.getAll('costCenter'))
  const [accountFrom, setAccountFrom] = useState(params.get('accountFrom') ?? '4000')
  const [accountTo, setAccountTo] = useState(params.get('accountTo') ?? '7999')

  const [costCenters, setCostCenters] = useState<CostCenter[]>([])
  const [plan, setPlan] = useState<Plan | null>(null)
  // The rows unticked, so every row is ticked until someone unticks it.
  const [exclude, setExclude] = useState<string[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    void api.GET('/api/v1/cost-centers').then(({ data, error, response }) => {
      if (response.status === 401) return signedOut()
      // 409: the source is not connected. Companies says so; here the list just stays empty.
      if (response.status === 409) return
      if (error) return setError(error.error)
      setCostCenters(data)
    })
  }, [signedOut])

  async function fetchPlan(e?: FormEvent) {
    e?.preventDefault()
    if (!from || !to) return

    setParams({ from, to, costCenter: chosen, accountFrom, accountTo }, { replace: true })
    setLoading(true)
    setError(null)

    const { data, error, response } = await api.GET('/api/v1/plan', {
      params: {
        query: {
          from,
          to,
          costCenter: chosen,
          accountFrom: Number(accountFrom),
          accountTo: Number(accountTo),
        },
      },
    })

    setLoading(false)
    if (response.status === 401) return signedOut()
    if (error) {
      setPlan(null)
      return setError(error.error)
    }
    setPlan(data)
  }

  function tick(ids: string[], ticked: boolean) {
    setExclude((ex) => (ticked ? ex.filter((id) => !ids.includes(id)) : [...new Set([...ex, ...ids])]))
  }

  function toggle(code: string) {
    setChosen((cs) => (cs.includes(code) ? cs.filter((c) => c !== code) : [...cs, code]))
  }

  return (
    <>
      <h1>{t('split.title')}</h1>
      <p className="muted">{t('split.intro')}</p>

      <form className="sheet toolbar" onSubmit={fetchPlan}>
        <label className="stack">
          <span>{t('split.from')}</span>
          <DateInput value={from} onChange={setFrom} />
        </label>
        <label className="stack">
          <span>{t('split.to')}</span>
          <DateInput value={to} onChange={setTo} />
        </label>
        <div className="stack">
          <span>{t('split.costCenters')}</span>
          <details className="picker">
            <summary>{chosen.length === 0 ? t('split.allCostCenters') : chosen.join(', ')}</summary>
            <div className="picker-list">
              {costCenters.map((cc) => (
                <label key={cc.code}>
                  <input type="checkbox" checked={chosen.includes(cc.code)} onChange={() => toggle(cc.code)} />
                  {cc.code} – {cc.description}
                </label>
              ))}
            </div>
          </details>
        </div>
        <label className="stack">
          <span>{t('split.accountFrom')}</span>
          <input
            className="account"
            inputMode="numeric"
            pattern="\d{4}"
            required
            value={accountFrom}
            onChange={(e) => setAccountFrom(e.target.value)}
          />
        </label>
        <label className="stack">
          <span>{t('split.accountTo')}</span>
          <input
            className="account"
            inputMode="numeric"
            pattern="\d{4}"
            required
            value={accountTo}
            onChange={(e) => setAccountTo(e.target.value)}
          />
        </label>
        <button type="submit" className="primary" disabled={loading}>
          {t('split.fetch')}
        </button>
      </form>

      {loading && <p className="muted">{t('split.fetching')}</p>}
      {error && (
        <p className="error" role="alert">
          {error}
        </p>
      )}

      {plan && !loading && (
        <RowsView
          plan={plan}
          exclude={exclude}
          onTick={tick}
          money={money}
          onHandled={(ids, handled) =>
            setPlan(
              (p) =>
                p && {
                  ...p,
                  rows: p.rows.map((r) =>
                    ids.includes(r.id) ? { ...r, handled, included: !handled && !r.invoiced } : r,
                  ),
                },
            )
          }
        />
      )}
    </>
  )
}

// DateInput is typed as YYYY-MM-DD whatever the browser's language. A native date input shows the browser's own
// format, so here it only lends its calendar.
function DateInput({ value, onChange }: { value: string; onChange: (v: string) => void }) {
  const { t } = useI18n()
  const picker = useRef<HTMLInputElement>(null)

  return (
    <span className="date">
      <input
        value={value}
        required
        pattern="\d{4}-\d{2}-\d{2}"
        placeholder={t('date.placeholder')}
        onChange={(e) => onChange(e.target.value)}
      />
      <button type="button" aria-label={t('date.pick')} onClick={() => picker.current?.showPicker()}>
        📅
      </button>
      <input
        ref={picker}
        type="date"
        tabIndex={-1}
        aria-hidden="true"
        value={/^\d{4}-\d{2}-\d{2}$/.test(value) ? value : ''}
        onChange={(e) => e.target.value && onChange(e.target.value)}
      />
    </span>
  )
}

type RowsViewProps = {
  plan: Plan
  exclude: string[]
  onTick: (ids: string[], ticked: boolean) => void
  money: (n: number) => string
  // onHandled is told of rows marked handled, or opened again.
  onHandled: (ids: string[], handled: boolean) => void
}

// open: a row that can still be split, neither in a draft or invoicing nor handled.
const open = (r: VoucherRow) => !r.invoiced && !r.handled

// done: a voucher with nothing left to split.
const done = (v: VoucherRow[]) => !v.some(open)

const hideDoneKey = 'splitta.split.hideDone'

function storedHideDone() {
  try {
    return localStorage.getItem(hideDoneKey) === 'true'
  } catch {
    return false
  }
}

function RowsView({ plan, exclude, onTick, money, onHandled }: RowsViewProps) {
  const { t } = useI18n()
  const signedOut = useSignedOut()
  const confirm = useConfirm()
  const [hideDone, setHideDoneState] = useState(storedHideDone)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const tickable = plan.rows.filter(open)
  const ticked = tickable.filter((r) => !exclude.includes(r.id))
  const grouped = vouchers(plan.rows)
  const doneCount = grouped.filter(done).length

  function setHideDone(hide: boolean) {
    setHideDoneState(hide)
    try {
      localStorage.setItem(hideDoneKey, String(hide))
    } catch {
      // Not remembered; the choice still holds until the page is reloaded.
    }
  }

  // setHandled marks rows handled, not to be split, or after asking opens them again.
  async function setHandled(rows: VoucherRow[], handled: boolean) {
    if (
      !handled &&
      !(await confirm({
        title: t('split.openAgainConfirm'),
        message: t('split.openAgainConfirmMessage'),
        confirmLabel: t('split.openAgain'),
      }))
    )
      return

    const body = { rows: rows.map((r) => r.id) }
    setBusy(true)
    setError(null)
    const { error, response } = handled
      ? await api.POST('/api/v1/handled-rows', { body })
      : await api.DELETE('/api/v1/handled-rows', { body })
    setBusy(false)
    if (response.status === 401) return signedOut()
    if (error) return setError(error.error)
    onHandled(body.rows, handled)
  }

  // HandledButtons marks the open rows handled, or opens the handled ones again.
  const handledButtons = (rows: VoucherRow[]) => {
    const toMark = rows.filter(open)
    const toOpen = rows.filter((r) => r.handled)
    return (
      <>
        {toMark.length > 0 && (
          <button
            className="small icon mark-done"
            disabled={busy}
            aria-label={t('split.markHandled')}
            title={`${t('split.markHandled')}: ${t('split.markHandledTitle')}`}
            onClick={() => void setHandled(toMark, true)}
          >
            <DoneIcon />
          </button>
        )}
        {toOpen.length > 0 && (
          <button
            className="small icon unmark-done"
            disabled={busy}
            aria-label={t('split.openAgain')}
            title={t('split.openAgain')}
            onClick={() => void setHandled(toOpen, false)}
          >
            <UndoneIcon />
          </button>
        )}
      </>
    )
  }

  if (plan.rows.length === 0) {
    return <p className="notice">{t('split.noRows', { from: plan.from, to: plan.to })}</p>
  }

  return (
    <>
      {plan.companies.length === 0 && (
        <p className="notice">
          {t('split.noShares')} <Link to="/companies">{t('split.editShares')}</Link>
        </p>
      )}

      <section className="sheet">
        <div className="section-head">
          <h2>
            {t('split.rows')}{' '}
            <span className="muted">
              ({ticked.length}/{plan.rows.length})
            </span>
          </h2>
          <label className="inline-check">
            <input type="checkbox" checked={hideDone} onChange={(e) => setHideDone(e.target.checked)} />{' '}
            {t('split.hideDone')}
          </label>
          <DraftButton plan={plan} rows={ticked.map((r) => r.id)} />
        </div>
        {hideDone && doneCount > 0 && <p className="muted small-text">{t('split.hiddenDone', { n: doneCount })}</p>}
        {error && (
          <p className="error" role="alert">
            {error}
          </p>
        )}
        <div className="scroll">
          <table className="rows">
            <thead>
              <tr>
                <th>
                  <RowsCheckbox rows={plan.rows} exclude={exclude} label={t('split.includeAll')} onTick={onTick} />
                </th>
                <th>{t('split.date')}</th>
                <th>{t('split.voucher')}</th>
                <th>{t('split.account')}</th>
                <th>{t('split.costCenter')}</th>
                <th>{t('split.text')}</th>
                <th className="num">{t('split.amount')}</th>
                <th className="actions" />
              </tr>
            </thead>
            <tbody>
              {grouped.map((v) =>
                hideDone && done(v) ? null : (
                  <Fragment key={v[0].id}>
                    <tr className={'voucher' + (v.every((r) => !open(r) || exclude.includes(r.id)) ? ' muted' : '')}>
                      <td>
                        {done(v) ? (
                          <span title={v.every((r) => r.invoiced) ? t('split.invoicedRow') : t('split.handled')}>
                            ✓
                          </span>
                        ) : (
                          <RowsCheckbox rows={v} exclude={exclude} label={t('split.includeVoucher')} onTick={onTick} />
                        )}
                      </td>
                      <td>{v[0].date}</td>
                      <td>
                        {v[0].series}
                        {v[0].number}
                      </td>
                      <td />
                      <td />
                      <td>
                        {v[0].voucherDescription}{' '}
                        {v.every((r) => r.handled) && <span className="chip done">{t('split.handled')}</span>}
                      </td>
                      <td className="num">{money(v.reduce((sum, r) => sum + r.amount, 0))}</td>
                      <td className="actions">{handledButtons(v)}</td>
                    </tr>
                    {v.map((r) => (
                      <tr key={r.id} className={!open(r) || exclude.includes(r.id) ? 'muted' : undefined}>
                        <td>
                          {!open(r) ? (
                            <span title={r.invoiced ? t('split.invoicedRow') : t('split.handled')}>✓</span>
                          ) : (
                            <input
                              type="checkbox"
                              aria-label={t('split.include')}
                              checked={!exclude.includes(r.id)}
                              onChange={(e) => onTick([r.id], e.target.checked)}
                            />
                          )}
                        </td>
                        <td />
                        <td />
                        <td>{r.account}</td>
                        <td>{r.costCenter}</td>
                        <td>
                          {r.description}{' '}
                          {r.handled && !v.every((x) => x.handled) && (
                            <span className="chip done">{t('split.handled')}</span>
                          )}
                        </td>
                        <td className="num">{money(r.amount)}</td>
                        <td className="actions">{handledButtons([r])}</td>
                      </tr>
                    ))}
                  </Fragment>
                ),
              )}
            </tbody>
          </table>
        </div>
      </section>
    </>
  )
}

// vouchers groups the rows by voucher. Fortnox gives them in voucher order, so a voucher's rows
// are next to each other.
function vouchers(rows: VoucherRow[]): VoucherRow[][] {
  const out: VoucherRow[][] = []
  for (const r of rows) {
    const last = out.at(-1)
    if (last && last[0].series === r.series && last[0].number === r.number) last.push(r)
    else out.push([r])
  }
  return out
}

// Material Icons' CheckCircle and RemoveCircle (Apache 2.0), as in nota.
function DoneIcon() {
  return (
    <svg width="20" height="20" viewBox="0 0 24 24" fill="currentColor" aria-hidden>
      <path d="M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10 10-4.48 10-10S17.52 2 12 2m-2 15-5-5 1.41-1.41L10 14.17l7.59-7.59L19 8z" />
    </svg>
  )
}

function UndoneIcon() {
  return (
    <svg width="20" height="20" viewBox="0 0 24 24" fill="currentColor" aria-hidden>
      <path d="M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10 10-4.48 10-10S17.52 2 12 2m5 11H7v-2h10z" />
    </svg>
  )
}

// RowsCheckbox ticks or unticks every open row, and is half ticked when only some are.
function RowsCheckbox({
  rows,
  exclude,
  label,
  onTick,
}: {
  rows: VoucherRow[]
  exclude: string[]
  label: string
  onTick: (ids: string[], ticked: boolean) => void
}) {
  const tickable = rows.filter(open)
  const ticked = tickable.filter((r) => !exclude.includes(r.id))

  return (
    <input
      type="checkbox"
      aria-label={label}
      disabled={tickable.length === 0}
      checked={tickable.length > 0 && ticked.length === tickable.length}
      ref={(el) => {
        if (el) el.indeterminate = ticked.length > 0 && ticked.length < tickable.length
      }}
      onChange={(e) =>
        onTick(
          tickable.map((r) => r.id),
          e.target.checked,
        )
      }
    />
  )
}

// DraftButton makes a draft per company of the ticked rows, and opens them.
function DraftButton({ plan, rows }: { plan: Plan; rows: string[] }) {
  const { t } = useI18n()
  const signedOut = useSignedOut()
  const navigate = useNavigate()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  async function makeDrafts() {
    setBusy(true)
    setError(null)

    const { data, error, response } = await api.POST('/api/v1/invoices', {
      body: {
        from: plan.from,
        to: plan.to,
        costCenters: plan.costCenters,
        accountFrom: plan.accountFrom,
        accountTo: plan.accountTo,
        rows,
      },
    })

    setBusy(false)
    if (response.status === 401) return signedOut()
    if (error) return setError(error.error)
    void navigate(`/drafts/${data[0].id}`)
  }

  return (
    <>
      {error && (
        <p className="error" role="alert">
          {error}
        </p>
      )}
      <button
        className="primary push"
        disabled={busy || rows.length === 0 || plan.companies.length === 0}
        onClick={() => void makeDrafts()}
      >
        {busy ? t('split.drafting') : t('split.draft')}
      </button>
    </>
  )
}
