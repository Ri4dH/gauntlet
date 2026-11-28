// The Tickets tab: a kanban board of the lifecycle states (collapsible
// columns) and the ticket detail with bids, attempts, gates, reviews and,
// in Workspace mode, the user's decisions.
import { useState } from 'preact/hooks';
import { ApiError, postJSON } from '../net/api';
import { TICKET_COLUMNS, type Attempt, type Ticket, type TicketState } from '../state/model';
import { credits, pct } from '../state/views';
import { AgentLink, Dots, KV, Section, TicketLink, useCtx, useStoreTick } from './common';
import { WorkspaceActions } from './workspace';

const COLUMN_LABEL: Record<TicketState, string> = {
  created: 'Created', open: 'Open', auctioning: 'Auctioning', assigned: 'Assigned', in_progress: 'In progress', submitted: 'Submitted',
  gating: 'Gating', in_review: 'In review', queued: 'Queued', awaiting_user: 'Awaiting you', merged: 'Merged', unassignable: 'Unassignable',
};

export function TicketsTab() {
  const { store, ticketId, selectTicket } = useCtx();
  useStoreTick(store, 250);
  const [collapsed, setCollapsed] = useState<Record<string, boolean>>({ created: true, unassignable: true });
  const s = store.state;
  const t = s.tickets[ticketId];
  if (t) return <TicketDetail t={t} onBack={() => selectTicket('')} />;
  const byState = new Map<TicketState, Ticket[]>();
  for (const id of s.ticketOrder) {
    const tk = s.tickets[id];
    if (tk) byState.set(tk.state, [...(byState.get(tk.state) ?? []), tk]);
  }
  return (
    <div class="kanban">
      {TICKET_COLUMNS.map((col) => {
        const list = byState.get(col) ?? [];
        const isCollapsed = collapsed[col] ?? list.length === 0;
        return (
          <div key={col} class={`column ${isCollapsed ? 'collapsed' : ''}`} data-state={col}>
            <button class="column-head" onClick={() => setCollapsed({ ...collapsed, [col]: !isCollapsed })} aria-expanded={!isCollapsed}>
              {isCollapsed ? '▸' : '▾'} {COLUMN_LABEL[col]} <span class="count">{list.length}</span>
            </button>
            {!isCollapsed && list.map((tk) => (
              <button key={tk.id} class={`card kind-${tk.kind}`} onClick={() => selectTicket(tk.id)}>
                <div class="card-top"><span class="mono">{tk.id}</span><Dots n={tk.difficulty} /></div>
                <div class="card-title">{tk.title}</div>
                <div class="card-bottom">
                  <span>{credits(tk.bounty)}c</span>
                  <span class="assignees">{tk.assignees.map((id) => <AgentLink key={id} id={id} />)}</span>
                </div>
              </button>
            ))}
          </div>
        );
      })}
    </div>
  );
}

function TicketDetail({ t, onBack }: { t: Ticket; onBack: () => void }) {
  const { store } = useCtx();
  const s = store.state;
  const bug = t.sourceBugId ? s.bugs[t.sourceBugId] : undefined;
  return (
    <div class="ticket-detail">
      <button class="back" onClick={onBack}>← all tickets</button>
      <h2><span class="mono">{t.id}</span> {t.title}</h2>
      <KV rows={[
        ['kind', t.kind], ['state', COLUMN_LABEL[t.state]], ['difficulty', <Dots n={t.difficulty} />],
        ['bounty', `${credits(t.bounty)}c${t.escalations ? ` (escalated ×${t.escalations})` : ''}`],
        ['dependencies', t.deps.length ? t.deps.map((d) => <TicketLink key={d} id={d} />) : 'none'],
        ['reopened', String(t.reopened)],
        ...(t.mergeCommit ? [['merge commit', <span class="mono">{t.mergeCommit.slice(0, 12)}</span>] as [string, preact.ComponentChildren]] : []),
      ]} />
      {(t.sourceBugId || t.parentAttemptId) && (
        <Section title="Fix ticket">
          <KV rows={[
            ['source bug', <span class="mono">{t.sourceBugId || '—'}</span>],
            ['failing tests', bug?.tests.join(', ') || '—'],
            ['blamed agent', bug?.agentId ? <AgentLink id={bug.agentId} /> : '—'],
            ['original attempt', <span class="mono">{t.parentAttemptId || bug?.attemptId || '—'}</span>],
          ]} />
        </Section>
      )}
      <Section title="Description">
        {t.description ? <p class="pre">{t.description}</p> : <p class="muted">No description in the event log.</p>}
        {t.acceptanceCriteria.length > 0 && <ul>{t.acceptanceCriteria.map((c, i) => <li key={i}>{c}</li>)}</ul>}
      </Section>
      <Section title={`Bids (${t.bids.length})`}>
        <table class="grid">
          <thead><tr><th>round</th><th>agent</th><th>price</th><th>confidence</th><th>effective</th><th>result</th></tr></thead>
          <tbody>
            {t.bids.map((b, i) => (
              <tr key={i} class={b.won ? 'won' : ''}>
                <td>{b.round}</td><td><AgentLink id={b.agentId} /></td>
                <td>{b.declined ? '—' : `${credits(b.price)}c`}</td>
                <td>{b.declined ? '—' : pct(b.confidence)}</td>
                <td>{b.effective ? `${credits(b.effective)}c` : '—'}</td>
                <td>{b.declined ? `declined: ${b.declined}` : b.won ? 'won' : 'lost'}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </Section>
      <Section title={`Attempts (${t.attempts.length})`}>
        {t.attempts.map((id) => s.attempts[id]).filter(Boolean).map((a) => <AttemptCard key={a!.id} a={a!} t={t} />)}
      </Section>
      {t.state === 'merged' && store.state.season.mode === 'workspace' && <ReportBug ticketId={t.id} />}
    </div>
  );
}

function AttemptCard({ a, t }: { a: Attempt; t: Ticket }) {
  const { store } = useCtx();
  const subs = a.subcontracts.map((id) => store.state.subs[id]).filter(Boolean);
  return (
    <div class={`attempt ${a.state}`}>
      <div class="attempt-head">
        <span class="mono">{a.id}</span> <AgentLink id={a.agentId} /> <span class={`state ${a.state}`}>{a.state}</span>
        {a.failReason && <span class="error"> {a.failReason}</span>}
        {a.cancelReason && <span class="muted"> {a.cancelReason}</span>}
      </div>
      {a.summary && <p class="pre small">{a.summary}</p>}
      <div class="small muted">{a.filesChanged} files, +{a.linesAdded} −{a.linesRemoved} · {credits(a.tokens)} tokens · {credits(a.cost)}c</div>
      {a.violations.length > 0 && (
        <ul class="violations">{a.violations.map((v, i) => <li key={i}>{v.rule}: {v.path} {v.detail}</li>)}</ul>
      )}
      {a.gates.map((g, i) => (
        <div key={i} class={`gate ${g.passed ? 'pass' : 'fail'}`}>
          gate{g.retry ? ` (retry ${g.retry})` : ''}: {g.passed ? 'passed' : 'failed'} · visible {g.visible.passed}✓ {g.visible.failed}✗ ·
          hidden {g.hidden.passed}✓ {g.hidden.failed}✗
        </div>
      ))}
      {a.review && (
        <div class="review">
          review by {a.review.reviewerId ? <AgentLink id={a.review.reviewerId} /> : 'nobody (skipped)'}: <strong>{a.review.verdict || 'pending'}</strong>,
          {' '}{a.review.commentsCount} comments, {a.review.claimsCount} claims
          {a.review.claims.map((c) => (
            <div key={c.id} class={`claim ${c.status}`}>
              claim {c.id}: {c.status}{c.reason ? ` — ${c.reason}` : ''}
              {c.status === 'submitted' && a.state === 'awaiting_user' && <ClaimButtons claimId={c.id} />}
            </div>
          ))}
        </div>
      )}
      {subs.map((sub) => (
        <div key={sub!.id} class="small">subcontract {sub!.subTicketId}: {sub!.agentId ? <AgentLink id={sub!.agentId} /> : 'unawarded'}
          {sub!.settled ? (sub!.accepted ? ' · accepted' : ` · rejected (${sub!.reason})`) : ''}</div>
      ))}
      {a.conflicts.length > 0 && <div class="small error">merge conflict: {a.conflicts.join(', ')}</div>}
      {a.mergeCommit && <div class="small">merged as <span class="mono">{a.mergeCommit.slice(0, 12)}</span></div>}
      {a.state === 'awaiting_user' && <WorkspaceActions attempt={a} ticket={t} />}
    </div>
  );
}

function ReportBug({ ticketId }: { ticketId: string }) {
  const [open, setOpen] = useState(false);
  const [text, setText] = useState('');
  const [msg, setMsg] = useState('');
  const send = async () => {
    try {
      await postJSON(`/api/tickets/${encodeURIComponent(ticketId)}/bug`, { text });
      setMsg('Reported.');
      setOpen(false);
      setText('');
    } catch (e) {
      setMsg(e instanceof ApiError ? e.message : String(e));
    }
  };
  return (
    <div class="report-bug">
      {!open ? <button onClick={() => setOpen(true)}>Report bug</button> : (
        <div>
          <textarea value={text} maxLength={4000} onInput={(e) => setText((e.target as HTMLTextAreaElement).value)} placeholder="What is wrong?" />
          <button disabled={!text.trim()} onClick={() => void send()}>Send</button> <button onClick={() => setOpen(false)}>Cancel</button>
        </div>
      )}
      {msg && <p class="small">{msg}</p>}
    </div>
  );
}

/** ClaimButtons decide a claim the author disputed (Workspace). */
function ClaimButtons({ claimId }: { claimId: string }) {
  const [msg, setMsg] = useState('');
  const decide = async (decision: 'valid' | 'invalid') => {
    try {
      await postJSON(`/api/claims/${encodeURIComponent(claimId)}/decision`, { decision });
      setMsg(decision === 'valid' ? 'Marked as a bug.' : 'Marked as not a bug.');
    } catch (e) {
      setMsg(e instanceof ApiError ? e.message : String(e));
    }
  };
  return (
    <span class="claim-actions">
      {' '}the author disputes this claim:{' '}
      <button onClick={() => void decide('valid')}>Valid bug</button>{' '}
      <button onClick={() => void decide('invalid')}>Not a bug</button>
      {msg && <span class="small"> {msg}</span>}
    </span>
  );
}
