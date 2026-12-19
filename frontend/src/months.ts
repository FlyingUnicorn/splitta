// Months are YYYY-MM throughout, as the API has them.

// lastMonth is the month before this one: costs are split once a month is over.
export function lastMonth(now = new Date()): string {
  const d = new Date(now.getFullYear(), now.getMonth() - 1, 1)
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}`
}

// monthDates are the first and last date of a month, YYYY-MM-DD.
export function monthDates(month: string): [string, string] {
  const [y, m] = month.split('-').map(Number)
  const last = new Date(y, m, 0).getDate()
  return [`${month}-01`, `${month}-${String(last).padStart(2, '0')}`]
}

// parseShare reads a percent as typed, "40", "33,33" or "12.5", as hundredths of a percent. Empty
// is 0, no share; anything else not a percent with at most two decimals is null.
export function parseShare(text: string): number | null {
  const s = text.trim().replace(',', '.')
  if (s === '') return 0
  if (!/^\d{1,3}(\.\d{1,2})?$/.test(s)) return null
  const share = Math.round(Number(s) * 100)
  return share > 10_000 ? null : share
}

// shareText writes hundredths of a percent the way parseShare reads them back.
export function shareText(share: number): string {
  return String(share / 100)
}
