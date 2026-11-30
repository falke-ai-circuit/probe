import type { AgentRecord } from '../api/types'

// P30-03 — the delete path's reporting rules, kept out of the component so
// they can be tested without a renderer.
//
// The unit exists because a delete that reports wrongly is worse than no
// delete: an operator who is told "removed 3" when 1 was refused will stop
// looking. Every function here is written so the SERVER decides what happened
// and the UI only repeats it:
//   - nothing is removed optimistically (no local row deletion);
//   - after a delete or a purge the caller re-reads the agent list, and the
//     list it renders is that re-read, not a guess;
//   - a 409 AGENT_CONNECTED is reported as the connected case, never as a
//     generic failure and never as success;
//   - a partial purge names the ids that failed and the reason, and only
//     claims the remainder if the fresh GET agrees.

// An agent "looks deletable" when it is not active. This is a HINT for the
// row control only — the API stays the final authority, because an agent can
// hold a live route while reading idle here (the server refuses that case
// with 409, and the refusal is what the operator is shown).
export function looksDeletable(a: Pick<AgentRecord, 'status'>): boolean {
  return a.status !== 'active'
}

// The exact connected-refusal sentence. One string, one meaning: stated as a
// refusal with the remedy, naming the agent so a multi-row screen is unambiguous.
export function connectedRefusalMessage(agentID: string): string {
  return `Agent ${agentID} is connected, disconnect it first — not deleted.`
}

// ErrCode reads the typed code the API client attaches to a refusal. Absent
// (a network failure, a JSON parse failure) means "unknown", never "success".
export function errCode(e: unknown): string {
  const code = (e as { code?: unknown } | null)?.code
  return typeof code === 'string' ? code : ''
}

export function errMessage(e: unknown): string {
  const m = (e as { message?: unknown } | null)?.message
  return typeof m === 'string' && m ? m : String(e)
}

// The narrow slice of the API client this module needs, so tests drive the
// real logic with a stub instead of a live server.
export interface DeleteApi {
  deleteAgent: (id: string) => Promise<unknown>
  listAgents: () => Promise<AgentRecord[]>
}

export interface DeleteOutcome {
  ok: boolean
  // Rendered verbatim. For a refusal it is connectedRefusalMessage / the
  // server's own message; for success it names the id.
  message: string
  // The fresh list read back from the server after the attempt. null means
  // the re-read FAILED — the caller must not render a list from this.
  agents: AgentRecord[] | null
  // True only when the re-read confirms the id is no longer listed.
  confirmedGone: boolean
}

// deleteAgentHonest deletes one agent and reports what the server says.
//
// The confirmation is a fresh GET, not the 200 from the DELETE: "removed: id"
// proves the handler ran, but only the list proves the row is gone from what
// the operator is looking at.
export async function deleteAgentHonest(api: DeleteApi, agentID: string): Promise<DeleteOutcome> {
  try {
    await api.deleteAgent(agentID)
  } catch (e) {
    const code = errCode(e)
    if (code === 'AGENT_CONNECTED') {
      return { ok: false, message: connectedRefusalMessage(agentID), agents: await readAgents(api), confirmedGone: false }
    }
    if (code === 'NOT_FOUND') {
      return { ok: false, message: `Agent ${agentID} was already gone — the roster is being refreshed.`, agents: await readAgents(api), confirmedGone: true }
    }
    return { ok: false, message: `Delete failed for ${agentID}: ${errMessage(e)}`, agents: await readAgents(api), confirmedGone: false }
  }
  const agents = await readAgents(api)
  if (agents === null) {
    return {
      ok: false,
      message: `Delete of ${agentID} was accepted but the roster could not be re-read — refresh before trusting this screen.`,
      agents: null,
      confirmedGone: false,
    }
  }
  const stillListed = agents.some(a => a.agent_id === agentID)
  if (stillListed) {
    return { ok: false, message: `Delete of ${agentID} was accepted but the agent is still listed.`, agents, confirmedGone: false }
  }
  return { ok: true, message: `Deleted ${agentID}.`, agents, confirmedGone: true }
}

export interface PurgeFailure {
  agentID: string
  message: string
}

export interface PurgeOutcome {
  // Ids the server accepted and a fresh GET no longer lists.
  removed: string[]
  // Ids the server refused, with the reason, in attempt order.
  failed: PurgeFailure[]
  // Ids the server accepted but the fresh GET still lists. Should be empty;
  // if not, the field is exactly what the screen reports.
  stillListed: string[]
  // True when the post-purge re-read succeeded. False means none of the above
  // removed/stillListed lists can be trusted and the message says so.
  verified: boolean
  agents: AgentRecord[] | null
  // One sentence for the banner. Counts here are the VERIFIED counts.
  message: string
}

// purgeInactive deletes a set of ids one at a time and reports exactly what
// happened to each. Sequential on purpose: a parallel burst gives a partial
// result whose failures interleave in no order an operator can follow, and the
// per-agent cost is two round-trips against a local server.
//
// The caller must have confirmed the exact id list first; this function does
// not decide who is stale, it only executes a named list.
export async function purgeInactive(api: DeleteApi, ids: string[]): Promise<PurgeOutcome> {
  const accepted: string[] = []
  const failed: PurgeFailure[] = []
  for (const id of ids) {
    try {
      await api.deleteAgent(id)
      accepted.push(id)
    } catch (e) {
      const code = errCode(e)
      if (code === 'AGENT_CONNECTED') {
        failed.push({ agentID: id, message: connectedRefusalMessage(id) })
      } else if (code === 'NOT_FOUND') {
        failed.push({ agentID: id, message: `Agent ${id} was already gone.` })
      } else {
        failed.push({ agentID: id, message: `Delete failed for ${id}: ${errMessage(e)}` })
      }
    }
  }

  const agents = await readAgents(api)
  if (agents === null) {
    return {
      removed: [],
      failed,
      stillListed: [],
      verified: false,
      agents: null,
      message:
        `Removed ${accepted.length} of ${ids.length} as accepted by the server, but the roster could not be re-read — ` +
        `refreshing is the only way to know what actually went.`,
    }
  }

  const listed = new Set(agents.map(a => a.agent_id))
  const removed = accepted.filter(id => !listed.has(id))
  const stillListed = accepted.filter(id => listed.has(id))

  const parts: string[] = [`Removed ${removed.length} of ${ids.length}.`]
  if (failed.length > 0) {
    parts.push(`${failed.length} failed: ${failed.map(f => `${f.agentID} (${f.message})`).join('; ')}`)
  }
  if (stillListed.length > 0) {
    parts.push(`${stillListed.length} were accepted but are still listed: ${stillListed.join(', ')}`)
  }
  return { removed, failed, stillListed, verified: true, agents, message: parts.join(' ') }
}

// readAgents re-reads the roster. A failure is reported as null rather than an
// empty array: an empty array means "the server says there are none", which is
// a very different claim from "the read failed".
async function readAgents(api: DeleteApi): Promise<AgentRecord[] | null> {
  try {
    const list = await api.listAgents()
    return list || []
  } catch {
    return null
  }
}
