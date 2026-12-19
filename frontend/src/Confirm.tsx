import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from 'react'
import { useI18n } from './i18n'

type Options = {
  // The question, e.g. "Delete the draft for Company1?".
  title: string
  // What follows from saying yes, if worth saying.
  message?: string
  // Anything more to show before answering, such as what will be made.
  content?: ReactNode
  // The button that says yes, naming the act: "Delete", not "OK".
  confirmLabel: string
  // A destructive act: the yes button is set in the danger colour.
  danger?: boolean
}

type Confirm = (options: Options) => Promise<boolean>

const ConfirmContext = createContext<Confirm | null>(null)

// ConfirmProvider holds the one confirmation dialog the app shows at a time, in place of the
// browser's confirm(): in the app's own look and language.
export function ConfirmProvider({ children }: { children: ReactNode }) {
  const [pending, setPending] = useState<{ options: Options; resolve: (yes: boolean) => void } | null>(null)

  const confirm = useCallback<Confirm>(
    (options) => new Promise<boolean>((resolve) => setPending({ options, resolve })),
    [],
  )

  return (
    <ConfirmContext.Provider value={confirm}>
      {children}
      {pending && (
        <ConfirmDialog
          options={pending.options}
          onAnswer={(yes) => {
            pending.resolve(yes)
            setPending(null)
          }}
        />
      )}
    </ConfirmContext.Provider>
  )
}

// useConfirm asks a question in a dialog and resolves to whether the user said yes. Closing the
// dialog in any other way (Escape, Cancel) is a no.
export function useConfirm(): Confirm {
  const confirm = useContext(ConfirmContext)
  if (!confirm) throw new Error('useConfirm outside ConfirmProvider')
  return confirm
}

function ConfirmDialog({ options, onAnswer }: { options: Options; onAnswer: (yes: boolean) => void }) {
  const { t } = useI18n()
  const dialog = useRef<HTMLDialogElement>(null)
  // Set by the yes button just before closing; any other close is a no.
  const answer = useRef(false)

  useEffect(() => {
    dialog.current?.showModal()
  }, [])

  function close(yes: boolean) {
    answer.current = yes
    dialog.current?.close()
  }

  return (
    <dialog
      ref={dialog}
      className="confirm"
      aria-labelledby="confirm-title"
      aria-describedby={options.message ? 'confirm-message' : undefined}
      onClose={() => onAnswer(answer.current)}
    >
      <h2 id="confirm-title">{options.title}</h2>
      {options.message && <p id="confirm-message">{options.message}</p>}
      {options.content}
      <div className="button-row">
        {/* Cancel takes the focus: Enter on a destructive question should not be a yes. */}
        <button className="push" autoFocus onClick={() => close(false)}>
          {t('confirm.cancel')}
        </button>
        <button className={options.danger ? 'primary danger' : 'primary'} onClick={() => close(true)}>
          {options.confirmLabel}
        </button>
      </div>
    </dialog>
  )
}
