// Workspace mode: the command bar ("Ask the office…"), editable ticket
// drafts, and the accept/reject decision on attempts awaiting the user
// (docs/ui.md, "Command bar"; limits from docs/workspace.md).
import { useEffect, useState } from 'preact/hooks';
import { ApiError, getJSON, postJSON, type DiffResponse } from '../net/api';
import type { Draft } from '../state/events';
import type { Attempt, Ticket } from '../state/model';
import { useCtx, useStoreTick } from './common';

const MAX_REQUEST = 4000, MAX_TITLE = 80, MAX_DESC = 3000, MAX_CRITERION = 300, MAX_CRITERIA = 20, MAX_REASON = 1000;

const errText = (e: unknown): string => (e instanceof ApiError ? e.message : String(e));

export function CommandBar({ inputRef }: { inputRef: { current: HTMLInputElement | null } }) {
  const { store } = useCtx();
  useStoreTick(store, 300);
  const [text, setText] = useState('');
  const [msg, setMsg] = useState('');
  const [dismissed, setDismissed] = useState<Record<string, boolean>>({});
  const send = async () => {
    const t = text.trim();
    if (!t) return;
    setMsg('');
    try {
      await postJSON('/api/requests', { text: t });
      setText('');
    } catch (e) {
      setMsg(errText(e));
    }
  };
  const s = store.state;
  const drafts = s.requestOrder.map((id) => s.requests[id]!).filter((r) => r.draft && !r.confirmed && !dismissed[r.id]);
  return (
    <div class="commandbar">
      {drafts.map((r) => (
        <DraftCard key={r.id} requestId={r.id} draft={r.draft!} onDone={() => setDismissed({ ...dismissed, [r.id]: true })} />
      ))}
      <form onSubmit={(e) => { e.preventDefault(); void send(); }}>
        <input ref={inputRef} value={text} maxLength={MAX_REQUEST} placeholder="Ask the office…" aria-label="Ask the office"
          onInput={(e) => setText((e.target as HTMLInputElement).value)} />
        <button type="submit" disabled={!text.trim()}>⏎</button>
      </form>
      {msg && <span class="error" role="alert">{msg}</span>}
    </div>
  );
}

function DraftCard({ requestId, draft, onDone }: { requestId: string; draft: Draft; onDone: () => void }) {
  const [d, setD] = useState<Draft>({ ...draft, acceptance_criteria: [...draft.acceptance_criteria] });
  const [msg, setMsg] = useState('');
  const set = (patch: Partial<Draft>) => setD({ ...d, ...patch });
  const valid = d.title.trim() && d.title.length <= MAX_TITLE && d.description.trim() && d.description.length <= MAX_DESC &&
    d.acceptance_criteria.length <= MAX_CRITERIA && d.acceptance_criteria.every((c) => c.trim() && c.length <= MAX_CRITERION) &&
    d.difficulty >= 1 && d.difficulty <= 5 && d.bounty >= 0;
  const open = async () => {
    try {
      await postJSON(`/api/requests/${encodeURIComponent(requestId)}/confirm`, { draft: d });
      onDone();
    } catch (e) {
      setMsg(errText(e));
    }
  };
  return (
    <div class="draft-card">
      <label>Title <input value={d.title} maxLength={MAX_TITLE} onInput={(e) => set({ title: (e.target as HTMLInputElement).value })} /></label>
      <label>Description <textarea value={d.description} maxLength={MAX_DESC}
        onInput={(e) => set({ description: (e.target as HTMLTextAreaElement).value })} /></label>
      <div class="criteria">
        Acceptance criteria
        {d.acceptance_criteria.map((c, i) => (
          <div key={i} class="row">
            <input value={c} maxLength={MAX_CRITERION} onInput={(e) => {
              const ac = [...d.acceptance_criteria];
              ac[i] = (e.target as HTMLInputElement).value;
              set({ acceptance_criteria: ac });
            }} />
            <button type="button" onClick={() => set({ acceptance_criteria: d.acceptance_criteria.filter((_, j) => j !== i) })} aria-label="remove">×</button>
          </div>
        ))}
        {d.acceptance_criteria.length < MAX_CRITERIA && (
          <button type="button" onClick={() => set({ acceptance_criteria: [...d.acceptance_criteria, ''] })}>+ criterion</button>
        )}
      </div>
      <label>Difficulty <input type="number" min={1} max={5} value={d.difficulty}
        onInput={(e) => set({ difficulty: Number((e.target as HTMLInputElement).value) })} /></label>
      <label>Bounty (credits) <input type="number" min={0} value={d.bounty} onInput={(e) => set({ bounty: Number((e.target as HTMLInputElement).value) })} /></label>
      <div class="actions">
        <button disabled={!valid} onClick={() => void open()}>Open ticket</button> <button onClick={onDone}>Discard</button>
      </div>
      {msg && <p class="error">{msg}</p>}
    </div>
  );
}

/** WorkspaceActions: the diff, test output and the decision for an attempt awaiting the user. */
export function WorkspaceActions({ attempt }: { attempt: Attempt; ticket: Ticket }) {
  const [diff, setDiff] = useState('');
  const [reason, setReason] = useState('');
  const [msg, setMsg] = useState('');
  useEffect(() => {
    getJSON<DiffResponse>(`/api/attempts/${encodeURIComponent(attempt.id)}/diff`).then((d) => setDiff(d.diff)).catch((e: unknown) => setMsg(errText(e)));
  }, [attempt.id]);
  const decide = async (decision: 'accept' | 'reject') => {
    try {
      await postJSON(`/api/attempts/${encodeURIComponent(attempt.id)}/decision`, { decision, reason });
      setMsg(decision === 'accept' ? 'Accepted.' : 'Rejected.');
    } catch (e) {
      setMsg(errText(e));
    }
  };
  const gate = attempt.gates[attempt.gates.length - 1];
  return (
    <div class="decision">
      <pre class="diff-body">{diff || 'loading diff…'}</pre>
      {gate && <p class="small">tests: visible {gate.visible.passed} passed, {gate.visible.failed} failed</p>}
      <textarea value={reason} maxLength={MAX_REASON} placeholder="Reason (required to reject)"
        onInput={(e) => setReason((e.target as HTMLTextAreaElement).value)} />
      <button onClick={() => void decide('accept')}>Accept</button>{' '}
      <button disabled={!reason.trim()} onClick={() => void decide('reject')}>Reject</button>
      {msg && <p class="small">{msg}</p>}
    </div>
  );
}
