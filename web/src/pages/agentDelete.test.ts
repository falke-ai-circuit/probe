// P30-03 clause C — honest failure reporting, on the real code path.
//
// These tests drive deleteAgentHonest/purgeInactive with a stub API, so what is
// asserted is the banner text and the list the screen would render, not a
// description of them. Each one names the run that would falsify it.
import { describe, expect, it } from 'vitest'
import {
  connectedRefusalMessage,
  deleteAgentHonest,
  errCode,
  looksDeletable,
  purgeInactive,
  type DeleteApi,
} from './agentDelete'
import type { AgentRecord } from '../api/types'

function rec(agent_id: string, status = 'stale'): AgentRecord {
  return {
    agent_id,
    name: agent_id,
    version: 'v',
    os: 'linux',
    arch: 'amd64',
    mode: 'outbound',
    connected_at: '',
    last_heartbeat: '',
    status,
    uptime_seconds: 0,
    error_count: 0,
    health_score: 1,
  }
}

// An API error shaped like the one ApiError produces (typed code + message).
function apiError(code: string, message: string) {
  const e = new Error(message) as Error & { code: string }
  e.code = code
  return e
}

// StubApi models the server as a mutable roster: a delete either refuses (with
// a code) or removes the row. listAgents can be made to fail, which is the case
// that must never be reported as "everything went".
class StubApi implements DeleteApi {
  roster: AgentRecord[]
  refuse: Record<string, string> = {}
  acceptButKeep: Record<string, boolean> = {}
  calls: string[] = []
  listFails = false

  constructor(roster: AgentRecord[]) {
    this.roster = roster
  }

  async deleteAgent(id: string) {
    this.calls.push(id)
    const code = this.refuse[id]
    if (code) throw apiError(code, `refused: ${code}`)
    if (!this.acceptButKeep[id]) {
      this.roster = this.roster.filter(a => a.agent_id !== id)
    }
    return { removed: id }
  }

  async listAgents() {
    if (this.listFails) throw new Error('network down')
    return this.roster.map(a => ({ ...a }))
  }
}

describe('delete control visibility is a hint, not the authority', () => {
  it('offers delete for anything not active', () => {
    expect(looksDeletable({ status: 'stale' })).toBe(true)
    expect(looksDeletable({ status: 'inactive' })).toBe(true)
    expect(looksDeletable({ status: 'error' })).toBe(true)
  })

  it('never offers delete for an active agent', () => {
    // Falsifying run: a control rendered on an active row. The server would
    // then refuse it with 409, which is correct but should not be reachable.
    expect(looksDeletable({ status: 'active' })).toBe(false)
  })
})

describe('single delete — clause A and B', () => {
  it('reports success only when the fresh GET no longer lists the agent', async () => {
    const api = new StubApi([rec('agent-dead'), rec('agent-kept')])
    const out = await deleteAgentHonest(api, 'agent-dead')
    expect(out.ok).toBe(true)
    expect(out.confirmedGone).toBe(true)
    expect(out.message).toBe('Deleted agent-dead.')
    expect(out.agents!.map(a => a.agent_id)).toEqual(['agent-kept'])
  })

  it('renders the connected refusal in words, and the row survives', async () => {
    const api = new StubApi([rec('agent-live', 'active')])
    api.refuse['agent-live'] = 'AGENT_CONNECTED'
    const out = await deleteAgentHonest(api, 'agent-live')
    expect(out.ok).toBe(false)
    // Exact string the UI renders — clause B asks for it quoted.
    expect(out.message).toBe('Agent agent-live is connected, disconnect it first — not deleted.')
    expect(out.message).toBe(connectedRefusalMessage('agent-live'))
    expect(out.agents!.map(a => a.agent_id)).toEqual(['agent-live'])
  })

  it('does not treat a generic failure as success', async () => {
    const api = new StubApi([rec('agent-dead')])
    api.refuse['agent-dead'] = 'POLICY_DROP_FAILED'
    const out = await deleteAgentHonest(api, 'agent-dead')
    expect(out.ok).toBe(false)
    expect(out.message).toContain('Delete failed for agent-dead')
    expect(out.agents!.map(a => a.agent_id)).toEqual(['agent-dead'])
  })

  it('refuses to claim success when the re-read fails', async () => {
    // Falsifying run: a 200 from DELETE rendered as "Deleted" while the list
    // read failed. The operator would be told a row is gone they cannot see gone.
    const api = new StubApi([rec('agent-dead')])
    api.listFails = true
    const out = await deleteAgentHonest(api, 'agent-dead')
    expect(out.ok).toBe(false)
    expect(out.confirmedGone).toBe(false)
    expect(out.agents).toBeNull()
    expect(out.message).toContain('could not be re-read')
  })

  it('reports an accepted delete that did not take effect', async () => {
    const api = new StubApi([rec('agent-dead')])
    api.acceptButKeep['agent-dead'] = true
    const out = await deleteAgentHonest(api, 'agent-dead')
    expect(out.ok).toBe(false)
    expect(out.confirmedGone).toBe(false)
    expect(out.message).toBe('Delete of agent-dead was accepted but the agent is still listed.')
  })
})

describe('bulk purge — clause C', () => {
  it('removes three stale rows and the reported count equals what the GET confirms', async () => {
    const api = new StubApi([rec('a1'), rec('a2'), rec('a3'), rec('keep-1', 'active')])
    const out = await purgeInactive(api, ['a1', 'a2', 'a3'])
    expect(out.removed).toEqual(['a1', 'a2', 'a3'])
    expect(out.failed).toEqual([])
    expect(out.stillListed).toEqual([])
    expect(out.verified).toBe(true)
    expect(out.message).toBe('Removed 3 of 3.')
    expect(out.agents!.map(a => a.agent_id)).toEqual(['keep-1'])
  })

  it('names each failed id with its reason and does not claim the rest succeeded', async () => {
    const api = new StubApi([rec('a1'), rec('a2', 'active'), rec('a3')])
    api.refuse['a2'] = 'AGENT_CONNECTED'
    const out = await purgeInactive(api, ['a1', 'a2', 'a3'])
    expect(out.removed).toEqual(['a1', 'a3'])
    expect(out.failed).toHaveLength(1)
    expect(out.failed[0].agentID).toBe('a2')
    expect(out.message).toContain('Removed 2 of 3.')
    expect(out.message).toContain('1 failed: a2 (Agent a2 is connected, disconnect it first — not deleted.)')
    // The survivors are exactly what the fresh GET listed.
    expect(out.agents!.map(a => a.agent_id)).toEqual(['a2'])
  })

  it('reports an accepted-but-still-listed id instead of counting it as removed', async () => {
    const api = new StubApi([rec('a1'), rec('a2')])
    api.acceptButKeep['a2'] = true
    const out = await purgeInactive(api, ['a1', 'a2'])
    expect(out.removed).toEqual(['a1'])
    expect(out.stillListed).toEqual(['a2'])
    expect(out.message).toContain('1 were accepted but are still listed: a2')
  })

  it('will not report counts it could not verify', async () => {
    const api = new StubApi([rec('a1'), rec('a2')])
    api.listFails = true
    const out = await purgeInactive(api, ['a1', 'a2'])
    expect(out.verified).toBe(false)
    expect(out.removed).toEqual([])
    expect(out.agents).toBeNull()
    expect(out.message).toContain('could not be re-read')
  })

  it('never touches an id it was not given', async () => {
    const api = new StubApi([rec('a1'), rec('keep-1', 'active')])
    await purgeInactive(api, ['a1'])
    expect(api.calls).toEqual(['a1'])
  })
})

describe('error classification', () => {
  it('reads the typed code and treats absence as unknown', () => {
    expect(errCode(apiError('AGENT_CONNECTED', 'x'))).toBe('AGENT_CONNECTED')
    expect(errCode(new Error('boom'))).toBe('')
    expect(errCode(null)).toBe('')
  })
})
