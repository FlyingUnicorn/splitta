import { createContext, useCallback, useContext, useEffect, useState } from 'react'
import { BrowserRouter, Navigate, NavLink, Outlet, Route, Routes } from 'react-router'
import { api } from './api/client'
import type { components } from './api/schema'
import { ConfirmProvider } from './Confirm'
import { useI18n } from './i18n'
import { CompaniesPage } from './pages/CompaniesPage'
import { DraftsPage } from './pages/DraftsPage'
import { InvoicesPage } from './pages/InvoicesPage'
import { SplitPage } from './pages/SplitPage'

type Session = components['schemas']['Session']

// signedOut is called by any page whose call answers 401, which shows the sign-in again.
const SignedOutContext = createContext<() => void>(() => {})

export const useSignedOut = () => useContext(SignedOutContext)

// The callback's ?error=<reason> codes splitta sets itself when signing in. Anything else is
// Fortnox's own code, shown as it is.
const signInErrors = [
  'sign_in_expired',
  'invalid_state',
  'access_denied',
  'exchange_failed',
  'company_unavailable',
  'person_unavailable',
  'person_not_allowed',
  'company_not_source',
  'session_failed',
  'no_code',
] as const

export function App() {
  const { t } = useI18n()
  const [session, setSession] = useState<Session | null | undefined>(undefined)
  const [error] = useState(() =>
    location.pathname === '/' ? new URLSearchParams(location.search).get('error') : null,
  )
  const signedOut = useCallback(() => setSession(null), [])

  useEffect(() => {
    // The error is in the URL once; drop it so a reload does not show it again.
    if (error) history.replaceState(null, '', '/')

    void api.GET('/api/v1/session').then(({ data }) => setSession(data ?? null))
  }, [error])

  if (session === undefined) return <p className="page">{t('session.loading')}</p>

  if (session === null) {
    const known = signInErrors.find((e) => e === error)
    return (
      <main className="sign-in">
        <div className="sign-in-card">
          <h1 className="brand">splitta</h1>
          <p className="muted">{t('session.intro')}</p>
          {error && (
            <p className="sign-in-error" role="alert">
              {known ? t(`signIn.${known}`) : t('signIn.failed', { reason: error })}
            </p>
          )}
          <a className="button primary" href="/auth/fortnox/login">
            {t('session.signIn')}
          </a>
          <footer>
            <LanguageSwitch />
          </footer>
        </div>
      </main>
    )
  }

  return (
    <SignedOutContext.Provider value={signedOut}>
      <ConfirmProvider>
        <BrowserRouter>
          <Routes>
            <Route element={<Layout session={session} onSignOut={signedOut} />}>
              <Route index element={<Navigate to="/split" replace />} />
              <Route path="split" element={<SplitPage />} />
              <Route path="shares" element={<Navigate to="/companies" replace />} />
              <Route path="drafts" element={<Navigate to="/invoices" replace />} />
              <Route path="drafts/:id" element={<DraftsPage />} />
              <Route path="invoices" element={<InvoicesPage />} />
              <Route path="settings" element={<Navigate to="/companies" replace />} />
              <Route path="companies" element={<CompaniesPage sourceOrgNumber={session.sourceOrgNumber} />} />
              <Route path="*" element={<Navigate to="/split" replace />} />
            </Route>
          </Routes>
        </BrowserRouter>
      </ConfirmProvider>
    </SignedOutContext.Provider>
  )
}

function LanguageSwitch() {
  const { lang, setLang, t } = useI18n()
  return (
    <button className="link" onClick={() => setLang(lang === 'sv' ? 'en' : 'sv')}>
      {t('lang.switch')}
    </button>
  )
}

function Layout({ session, onSignOut }: { session: Session; onSignOut: () => void }) {
  const { t } = useI18n()

  async function signOut() {
    await api.DELETE('/api/v1/session')
    onSignOut()
  }

  return (
    <>
      <header className="top">
        <div className="top-inner">
          <span className="brand">splitta</span>
          <nav aria-label={t('nav.menu')}>
            <NavLink to="/split">{t('nav.split')}</NavLink>
            <NavLink to="/invoices">{t('nav.invoices')}</NavLink>
            <NavLink to="/companies">{t('nav.companies')}</NavLink>
          </nav>
          <span className="who">{session.user || session.email}</span>
          <LanguageSwitch />
          <button onClick={signOut}>{t('session.signOut')}</button>
        </div>
      </header>
      <main className="page">
        <Outlet />
      </main>
    </>
  )
}
