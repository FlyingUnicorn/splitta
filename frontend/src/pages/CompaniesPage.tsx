import { useCallback, useEffect, useState, type FormEvent, type ReactNode } from 'react'
import { api } from '../api/client'
import type { components } from '../api/schema'
import { useSignedOut } from '../App'
import { useConfirm } from '../Confirm'
import { useI18n } from '../i18n'
import { parseShare, shareText } from '../months'

type Company = components['schemas']['Company']
type Party = components['schemas']['Party']

// The ?error=<reason> codes splitta sets itself when connecting. Anything else is Fortnox's own
// code, shown as it is; the sign-in's reasons that also apply here are shown as they are there.
const connectErrors = ['store_failed'] as const
const signInErrors = ['sign_in_expired', 'invalid_state', 'access_denied', 'exchange_failed', 'company_unavailable', 'no_code'] as const

// What can be changed of a receiving company, as typed.
type Typed = { share: string; customer: string; supplier: string }

type Fetched =
  | { signedOut: true; error?: undefined }
  | { signedOut?: false; error: string }
  | {
      signedOut?: false
      error?: undefined
      companies: Company[]
      // The shares as saved, per company id.
      shares: Record<number, number>
      typed: Record<number, Typed>
    }

// fetchCompanies reads the companies and their shares, with what is typed for them to begin with.
async function fetchCompanies(): Promise<Fetched> {
  const [c, s] = await Promise.all([api.GET('/api/v1/companies'), api.GET('/api/v1/shares')])
  if (c.response.status === 401 || s.response.status === 401) return { signedOut: true }
  if (c.error || s.error) return { error: (c.error ?? s.error)!.error }

  const shares: Record<number, number> = {}
  for (const sh of s.data.shares) shares[sh.companyId] = sh.share

  const typed: Record<number, Typed> = {}
  for (const co of c.data) {
    typed[co.id] = {
      share: shares[co.id] ? shareText(shares[co.id]) : '',
      customer: co.customerNumber,
      supplier: co.supplierNumber,
    }
  }

  return { companies: c.data, shares, typed }
}

// CompaniesPage lists the connected companies and, for each receiving company, the share of the
// costs it takes, which customer it is in the source company's Fortnox and which supplier the
// source company is in its own. The source company keeps what the others do not take.
export function CompaniesPage({ sourceOrgNumber }: { sourceOrgNumber: string }) {
  const { t, percent } = useI18n()
  const confirm = useConfirm()
  const signedOut = useSignedOut()
  const [companies, setCompanies] = useState<Company[] | null>(null)
  // The shares as saved, per company id.
  const [shares, setShares] = useState<Record<number, number>>({})
  const [typed, setTyped] = useState<Record<number, Typed>>({})
  const [customers, setCustomers] = useState<Party[] | null>(null)
  const [suppliers, setSuppliers] = useState<Record<number, Party[]>>({})
  // Errors that belong to one company, such as its suppliers not loading.
  const [rowErrors, setRowErrors] = useState<Record<number, string>>({})
  const [loadError, setLoadError] = useState<string | null>(null)
  const [customersError, setCustomersError] = useState<string | null>(null)
  const [error] = useState(() => new URLSearchParams(location.search).get('error'))
  const [disconnecting, setDisconnecting] = useState<number | null>(null)
  const [disconnectError, setDisconnectError] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const [saved, setSaved] = useState(false)
  const [saveError, setSaveError] = useState<string | null>(null)

  // apply shows what fetchCompanies read.
  const apply = useCallback(
    (r: Fetched) => {
      if (r.signedOut) return signedOut()
      if (r.error !== undefined) return setLoadError(r.error)
      setCompanies(r.companies)
      setShares(r.shares)
      setTyped(r.typed)
    },
    [signedOut],
  )

  useEffect(() => {
    // The error is in the URL once; drop it so a reload does not show it again.
    if (error) history.replaceState(null, '', '/companies')

    void fetchCompanies().then(apply)
    void api.GET('/api/v1/customers').then(({ data, error, response }) => {
      if (response.status === 401) return signedOut()
      if (error) return setCustomersError(error.error)
      setCustomers(data)
    })
  }, [error, apply, signedOut])

  // Each receiving company's suppliers are in its own Fortnox, so only a connected one has them.
  const connectedIds = companies?.filter((c) => !c.source && c.connected).map((c) => c.id).join(',') ?? ''
  useEffect(() => {
    for (const id of connectedIds.split(',').filter(Boolean).map(Number)) {
      void api.GET('/api/v1/companies/{id}/suppliers', { params: { path: { id } } }).then(({ data, error, response }) => {
        if (response.status === 401) return signedOut()
        if (error) return setRowErrors((e) => ({ ...e, [id]: error.error }))
        setSuppliers((s) => ({ ...s, [id]: data }))
      })
    }
  }, [connectedIds, signedOut])

  const disconnect = async (c: Company) => {
    const yes = await confirm({
      title: t('companies.disconnectConfirm', { name: c.name }),
      message: t('companies.disconnectConfirmMessage'),
      confirmLabel: t('companies.disconnect'),
      danger: true,
    })
    if (!yes) return

    setDisconnecting(c.id)
    setDisconnectError(null)

    const { error, response } = await api.DELETE('/api/v1/companies/{id}/connection', { params: { path: { id: c.id } } })
    setDisconnecting(null)
    if (response.status === 401) return signedOut()
    if (error) return setDisconnectError(error.error)

    setCompanies((all) => all?.map((x) => (x.id === c.id ? { ...x, connected: false } : x)) ?? null)
  }

  const source = companies?.find((c) => c.source)
  const others = companies?.filter((c) => !c.source) ?? []

  const parsed = others.map((c) => ({ company: c, share: parseShare(typed[c.id]?.share ?? '') }))
  const invalid = parsed.some((p) => p.share === null)
  const sum = parsed.reduce((n, p) => n + (p.share ?? 0), 0)
  const over = sum > 10_000

  const sharesChanged = parsed.some((p) => (p.share ?? 0) !== (shares[p.company.id] ?? 0))
  const partiesChanged = others.filter(
    (c) => typed[c.id] && (typed[c.id].customer !== c.customerNumber || typed[c.id].supplier !== c.supplierNumber),
  )
  const changed = sharesChanged || partiesChanged.length > 0

  function type(id: number, change: Partial<Typed>) {
    setSaved(false)
    setTyped((all) => ({ ...all, [id]: { ...all[id], ...change } }))
  }

  async function save(e: FormEvent) {
    e.preventDefault()
    if (invalid || over || !changed) return

    setSaving(true)
    setSaveError(null)

    let failed: string | null = null

    if (sharesChanged) {
      const { error, response } = await api.PUT('/api/v1/shares', {
        body: {
          shares: parsed.filter((p) => (p.share ?? 0) > 0).map((p) => ({ companyId: p.company.id, share: p.share! })),
        },
      })
      if (response.status === 401) return signedOut()
      if (error) failed = error.error
    }

    for (const c of partiesChanged) {
      if (failed) break
      const { error, response } = await api.PUT('/api/v1/companies/{id}/parties', {
        params: { path: { id: c.id } },
        body: { customerNumber: typed[c.id].customer, supplierNumber: typed[c.id].supplier },
      })
      if (response.status === 401) return signedOut()
      if (error) failed = `${c.name}: ${error.error}`
    }

    setSaving(false)
    // What was saved before a failure is shown as saved; what was not stays as typed.
    if (failed) {
      setSaveError(failed)
      const kept = typed
      apply(await fetchCompanies())
      setTyped(kept)
      return
    }

    apply(await fetchCompanies())
    setSaved(true)
  }

  const sourceMissing = companies !== null && !companies.some((c) => c.source && c.connected)
  const connectError = connectErrors.find((e) => e === error)
  const signInError = signInErrors.find((e) => e === error)

  return (
    <>
      <h1>{t('companies.title')}</h1>
      <p className="muted">{t('companies.intro')}</p>

      {error && (
        <p className="error" role="alert">
          {connectError
            ? t(`connect.${connectError}`)
            : signInError
              ? t(`signIn.${signInError}`)
              : t('connect.failed', { reason: error })}
        </p>
      )}
      {loadError && (
        <p className="error" role="alert">
          {t('error.load', { message: loadError })}
        </p>
      )}
      {/* Without the source the customers cannot load; the notice below says why. */}
      {customersError && !sourceMissing && (
        <p className="error" role="alert">
          {t('settings.customersFailed', { message: customersError })}
        </p>
      )}
      {disconnectError && (
        <p className="error" role="alert">
          {t('companies.disconnectFailed', { message: disconnectError })}
        </p>
      )}
      {sourceMissing && (
        <p className="notice">{t('companies.sourceMissing', { org: sourceOrgNumber })}</p>
      )}

      <form className="sheet" onSubmit={save}>
        {companies?.length === 0 ? (
          <p className="muted">{t('companies.none')}</p>
        ) : (
          <div className="scroll">
            <table>
              <thead>
                <tr>
                  <th>{t('companies.name')}</th>
                  <th>{t('companies.connected')}</th>
                  <th className="num">{t('shares.percent')}</th>
                  <th>{t('settings.customer', { source: source?.name ?? '' })}</th>
                  <th>{t('settings.supplier')}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {source && (
                  <CompanyRow company={source} disconnecting={disconnecting} onDisconnect={disconnect}>
                    <td className="num muted" title={t('shares.kept')}>
                      {over || invalid ? '–' : `${percent(10_000 - sum)} %`}
                    </td>
                    <td />
                    <td />
                  </CompanyRow>
                )}
                {others.map((c) => (
                  <CompanyRow
                    key={c.id}
                    company={c}
                    error={rowErrors[c.id]}
                    disconnecting={disconnecting}
                    onDisconnect={disconnect}
                  >
                    <td className="num">
                      <input
                        className="share"
                        inputMode="decimal"
                        aria-label={`${c.name} ${t('shares.percent')}`}
                        value={typed[c.id]?.share ?? ''}
                        onChange={(e) => type(c.id, { share: e.target.value })}
                      />
                    </td>
                    <td>
                      <PartySelect
                        parties={customers}
                        value={typed[c.id]?.customer ?? ''}
                        orgNumber={c.orgNumber}
                        label={t('settings.customerLabel', { company: c.name })}
                        onChange={(v) => type(c.id, { customer: v })}
                      />
                    </td>
                    <td>
                      {c.connected ? (
                        <PartySelect
                          parties={suppliers[c.id] ?? null}
                          value={typed[c.id]?.supplier ?? ''}
                          orgNumber={source?.orgNumber}
                          label={t('settings.supplierLabel', { company: c.name })}
                          onChange={(v) => type(c.id, { supplier: v })}
                        />
                      ) : (
                        <span className="muted">{c.supplierNumber || t('settings.notSet')}</span>
                      )}
                    </td>
                  </CompanyRow>
                ))}
              </tbody>
            </table>
          </div>
        )}

        {invalid && <p className="error">{t('shares.invalid')}</p>}
        {over && <p className="error">{t('shares.overHundred')}</p>}
        {saveError && (
          <p className="error" role="alert">
            {saveError}
          </p>
        )}
        {saved && !changed && <p className="ok-notice">{t('shares.saved')}</p>}

        <div className="toolbar end">
          <a className="button" href="/auth/fortnox/connect">
            {t('companies.connect')}
          </a>
          <button type="submit" className="primary" disabled={saving || invalid || over || !changed}>
            {saving ? t('shares.saving') : t('shares.save')}
          </button>
        </div>
      </form>
    </>
  )
}

// CompanyRow is a company's name and connection, with the cells given in between.
function CompanyRow({
  company: c,
  error,
  disconnecting,
  onDisconnect,
  children,
}: {
  company: Company
  error?: string
  disconnecting: number | null
  onDisconnect: (c: Company) => void
  children: ReactNode
}) {
  const { t, dateTime } = useI18n()

  return (
    <tr>
      <td>
        {c.name}
        {c.source && <span className="tag">{t('companies.source')}</span>}
        <div className="muted small-text">
          {c.orgNumber} · {t('companies.database')} {c.databaseNumber}
        </div>
        {error && (
          <div className="error small-text" role="alert">
            {error}
          </div>
        )}
      </td>
      <td>
        {c.connected ? (
          <>
            {dateTime(c.connectedAt)}
            <div className="muted small-text">{c.connectedBy}</div>
          </>
        ) : (
          <span className="muted">{t('companies.disconnected')}</span>
        )}
      </td>
      {children}
      <td className="num">
        {c.connected ? (
          <button
            type="button"
            className="link danger"
            disabled={disconnecting !== null}
            onClick={() => onDisconnect(c)}
          >
            {t('companies.disconnect')}
          </button>
        ) : (
          <a href="/auth/fortnox/connect" title={t('companies.reconnectHint', { name: c.name })}>
            {t('companies.reconnect')}
          </a>
        )}
      </td>
    </tr>
  )
}

// PartySelect picks a customer or supplier: only those with the organisation number, if given. A
// number kept is still shown if it has another or the register no longer has it, so it is not
// lost unseen.
function PartySelect({
  parties,
  value,
  orgNumber,
  label,
  onChange,
}: {
  parties: Party[] | null
  value: string
  orgNumber?: string
  label: string
  onChange: (v: string) => void
}) {
  const { t } = useI18n()

  if (parties === null) return <span className="muted">{t('settings.loading')}</span>

  const digits = (s: string) => s.replace(/\D/g, '')
  const matching = parties.filter(
    (p) => orgNumber === undefined || digits(p.orgNumber) === digits(orgNumber) || p.number === value,
  )
  const missing = value !== '' && !parties.some((p) => p.number === value)

  return (
    <select aria-label={label} value={value} onChange={(e) => onChange(e.target.value)}>
      <option value="">{t('settings.notSet')}</option>
      {missing && <option value={value}>{t('settings.missing', { number: value })}</option>}
      {matching.map((p) => (
        <option key={p.number} value={p.number}>
          {p.number} – {p.name}
          {p.orgNumber && ` (${p.orgNumber})`}
        </option>
      ))}
    </select>
  )
}
