import { createContext, useContext, useEffect, useState, type ReactNode } from 'react'
import { api } from '../api/client'

// P43-03 — ONE activity poller for the whole app. Mounted in App.tsx inside
// the router; the Sidebar reads the state and the Transfers page reuses the
// same context (no second timer). API: GET /api/v1/transfers/activity.

export type TransfersActivityState = 'idle' | 'active' | 'error'

export interface TransfersActivity {
  state: TransfersActivityState
  active: number
  interrupted: number
  failed: number
}

const IDLE: TransfersActivity = { state: 'idle', active: 0, interrupted: 0, failed: 0 }

const TransfersActivityContext = createContext<TransfersActivity>(IDLE)

export function useTransfersActivity(): TransfersActivity {
  return useContext(TransfersActivityContext)
}

const ACTIVE_POLL_MS = 2000
const HIDDEN_POLL_MS = 10000

export function TransfersActivityProvider({ children }: { children: ReactNode }) {
  const [activity, setActivity] = useState<TransfersActivity>(IDLE)

  useEffect(() => {
    let alive = true
    let timer: ReturnType<typeof setTimeout> | undefined

    const nextDelay = () => (document.hidden ? HIDDEN_POLL_MS : ACTIVE_POLL_MS)

    const poll = async () => {
      try {
        const data = await api.getTransfersActivity()
        if (!alive) return
        const active = Number(data.active) || 0
        const failed = Number(data.failed) || 0
        const state: TransfersActivityState = active > 0 ? 'active' : failed > 0 ? 'error' : 'idle'
        setActivity({
          state,
          active,
          interrupted: Number(data.interrupted) || 0,
          failed,
        })
      } catch {
        // Keep the last known indicator state; transient errors must not flash
        // the dot off. The next scheduled poll retries.
      } finally {
        if (alive) timer = setTimeout(poll, nextDelay())
      }
    }

    const onVisibility = () => {
      if (!alive) return
      if (timer) clearTimeout(timer)
      if (document.hidden) {
        timer = setTimeout(poll, HIDDEN_POLL_MS)
      } else {
        void poll()
      }
    }

    document.addEventListener('visibilitychange', onVisibility)
    void poll()
    return () => {
      alive = false
      if (timer) clearTimeout(timer)
      document.removeEventListener('visibilitychange', onVisibility)
    }
  }, [])

  return <TransfersActivityContext.Provider value={activity}>{children}</TransfersActivityContext.Provider>
}
