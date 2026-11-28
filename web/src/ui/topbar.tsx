// The top bar (season, mode, generation, round, spend vs cap, play/pause,
// speed) and the replay scrubber.
import { useState } from 'preact/hooks';
import { ApiError, postJSON, type StreamStatus } from '../net/api';
import { creditsToUSD } from '../state/events';
import { SPEEDS, type Speed } from '../state/store';
import { useCtx, useStoreTick } from './common';

export function TopBar({ stream }: { stream: StreamStatus }) {
  const { store, server } = useCtx();
  useStoreTick(store, 200);
  const [err, setErr] = useState('');
  const s = store.state.season;
  const spend = creditsToUSD(s.spendCredits);
  const cap = server?.cap_usd ?? 0;
  const status = server?.status ?? 'idle';
  const replayOnly = status === 'replay';
  const arena = !replayOnly && server?.mode !== 'workspace';
  const replaying = store.mode === 'replay';

  const control = async (action: string) => {
    setErr('');
    try {
      await postJSON(`/api/season/${action}`);
    } catch (e) {
      setErr(e instanceof ApiError ? e.message : String(e));
    }
  };
  const playPause = () => {
    if (replaying) store.setPlaying(!store.playing);
    else if (arena) void control(status === 'idle' || status === 'ended' ? 'start' : status === 'paused' ? 'resume' : 'pause');
  };
  const showPause = replaying ? store.playing : status === 'running';

  return (
    <header class="topbar">
      <strong class="brand">Gauntlet</strong>
      <span title={server?.run_id ?? ''}>{s.id || server?.run_id || 'no season loaded'}</span>
      <span class="sep">·</span>
      <span>{s.mode || server?.mode || 'arena'}</span>
      <span class="sep">·</span>
      <span>generation {s.generation}</span>
      <span class="sep">·</span>
      <span>round {s.round}</span>
      <span class="sep">·</span>
      <span class={cap > 0 && spend > cap * 0.9 ? 'warn' : ''}>spend ${spend.toFixed(2)}{cap > 0 ? ` / $${cap.toFixed(2)}` : ''}</span>
      <span class="grow" />
      <span class={`status ${status}`}>{status}</span>
      {(replaying || arena) && (
        <button class="icon" onClick={playPause} title="Play / pause (space)" aria-label={showPause ? 'pause' : 'play'}>
          {showPause ? '❚❚' : '▶'}
        </button>
      )}
      {arena && (status === 'running' || status === 'paused') && (
        <button onClick={() => void control('stop')} title="Stop the season">■</button>
      )}
      {replaying && (
        <select value={store.speed} onChange={(e) => store.setSpeed(Number((e.target as HTMLSelectElement).value) as Speed)} aria-label="speed">
          {SPEEDS.map((x) => <option key={x} value={x}>{x}×</option>)}
        </select>
      )}
      {!replayOnly && (
        <button class={replaying ? 'on' : ''} onClick={() => store.setMode(replaying ? 'live' : 'replay')} title="Replay the event log">
          {replaying ? 'Back to live' : 'Replay'}
        </button>
      )}
      <span class={`stream ${stream}`} title={`event stream: ${stream}`} />
      {err && <span class="error" role="alert">{err}</span>}
      {server?.banner && <span class="banner" role="alert" title={server.banner}>{server.banner}</span>}
    </header>
  );
}

export function Scrubber() {
  const { store } = useCtx();
  useStoreTick(store, 100);
  const max = store.log.length;
  const cur = store.cursor;
  const seq = cur > 0 ? store.log[cur - 1]!.seq : 0;
  return (
    <div class="scrubber">
      <button class="icon" onClick={() => store.setPlaying(!store.playing)} aria-label={store.playing ? 'pause' : 'play'}>
        {store.playing ? '❚❚' : '▶'}
      </button>
      <input type="range" min={0} max={max} value={cur} aria-label="replay position"
        onInput={(e) => store.seek(Number((e.target as HTMLInputElement).value))} />
      <span class="mono">seq {seq} / {max ? store.log[max - 1]!.seq : 0}</span>
      {SPEEDS.map((x) => (
        <button key={x} class={store.speed === x ? 'on' : ''} onClick={() => store.setSpeed(x)}>{x}×</button>
      ))}
    </div>
  );
}
