import { useCallback, useEffect, useRef, useState } from 'react';
import { api } from '../lib/api';
import type { Overview, TrafficPoint } from '../types';

type Baseline = { generation: string; upload: number; download: number };
type History = {
  service: string;
  at: number;
  baselines: Record<string, Baseline>;
  points: TrafficPoint[];
};
const WINDOW = 5 * 60 * 1000;
const emptyHistory = (): History => ({ service: '', at: 0, baselines: {}, points: [] });
function loadHistory(username: string): History {
  try {
    const value = JSON.parse(localStorage.getItem('wwan-control.traffic.' + username) || 'null');
    if (
      value &&
      typeof value.service === 'string' &&
      Number.isFinite(value.at) &&
      value.baselines &&
      Array.isArray(value.points)
    ) {
      value.points = value.points
        .filter(
          (point: TrafficPoint) =>
            [point.at, point.upload, point.download].every(Number.isFinite) &&
            point.upload >= 0 &&
            point.download >= 0,
        )
        .slice(-300);
      for (const baseline of Object.values(value.baselines) as Baseline[])
        if (
          !baseline ||
          typeof baseline.generation !== 'string' ||
          !Number.isFinite(baseline.upload) ||
          !Number.isFinite(baseline.download)
        )
          return emptyHistory();
      return value;
    }
  } catch {
    /* Storage may be unavailable in a private browser. */
  }
  return emptyHistory();
}
function sample(history: History, overview: Overview): History {
  const at = Date.parse(overview.sampled_at);
  if (!Number.isFinite(at)) return history;
  if (history.service && history.service !== overview.service_instance_id) history = emptyHistory();
  if (history.service === overview.service_instance_id && at <= history.at) return history;
  history.service = overview.service_instance_id;
  history.points = history.points.filter((point) => point.at >= at - WINDOW && point.at <= at);
  const baselines: Record<string, Baseline> = {};
  let upload = 0,
    download = 0,
    matched = false;
  for (const instance of overview.instances) {
    const m = instance.metrics || {},
      h = instance.http_metrics || {};
    const current = {
      generation: instance.started_at || '',
      upload: (m.tcp_upload_bytes || 0) + (m.udp_upload_bytes || 0) + (h.upload_bytes || 0),
      download: (m.tcp_download_bytes || 0) + (m.udp_download_bytes || 0) + (h.download_bytes || 0),
    };
    baselines[instance.id] = current;
    const before = history.baselines[instance.id];
    if (
      before &&
      before.generation === current.generation &&
      current.upload >= before.upload &&
      current.download >= before.download
    ) {
      upload += current.upload - before.upload;
      download += current.download - before.download;
      matched = true;
    }
  }
  const elapsed = at - history.at;
  if (elapsed > 0 && elapsed < 750) return history;
  if (matched && elapsed >= 750 && elapsed <= WINDOW)
    history.points.push({
      at,
      upload: upload / (elapsed / 1000),
      download: download / (elapsed / 1000),
    });
  history.points = history.points.slice(-300);
  history.at = at;
  history.baselines = baselines;
  return history;
}

const firstFrameTimeout = 2500;
const streamIdleTimeout = 10000;
const pollInterval = 5000;
type Connection = 'connecting' | 'connected' | 'polling' | 'disconnected';
type Timer = ReturnType<typeof setTimeout>;

export function useOverview(enabled: boolean, username: string, onExpired: () => void) {
  const [overview, setOverview] = useState<Overview | null>(null);
  const [history, setHistory] = useState<TrafficPoint[]>([]);
  const [connection, setConnection] = useState<Connection>('connecting');
  const refreshRef = useRef<() => Promise<void>>(() => Promise.resolve());

  useEffect(() => {
    setOverview(null);
    setConnection('connecting');
    if (!enabled) {
      setHistory([]);
      return;
    }
    let samples = loadHistory(username);
    setHistory(samples.points);
    let lastSave = 0;
    let latest: Overview | null = null;
    let stopped = false,
      fallback = false,
      attempts = 0;
    let socket: WebSocket | null = null,
      request: AbortController | null = null;
    let retry: Timer, silence: Timer, poll: Timer;
    let pending: { promise: Promise<void>; finish: (error?: Error) => void } | null = null;

    function save() {
      try {
        localStorage.setItem('wwan-control.traffic.' + username, JSON.stringify(samples));
      } catch {}
    }
    function accept(value: Overview) {
      if (
        !value ||
        !Array.isArray(value.servers) ||
        !Array.isArray(value.instances) ||
        !value.process ||
        !value.service_instance_id ||
        !Number.isFinite(Date.parse(value.sampled_at))
      )
        throw new Error('无法读取总览数据');
      if (
        latest?.service_instance_id === value.service_instance_id &&
        Date.parse(value.sampled_at) < Date.parse(latest.sampled_at)
      )
        return;
      latest = value;
      setOverview(value);
      samples = sample(samples, value);
      setHistory([...samples.points]);
      if (Date.now() - lastSave >= 3000) {
        save();
        lastSave = Date.now();
      }
    }
    async function fetchOverview() {
      if (stopped || request || !fallback) return;
      clearTimeout(poll);
      const current = new AbortController();
      request = current;
      const timeout = setTimeout(() => current.abort(), 6000);
      try {
        const value = await api<Overview>('/api/overview', { signal: current.signal });
        if (request !== current || stopped) return;
        accept(value);
        setConnection('polling');
        pending?.finish();
      } catch (error) {
        if (request !== current || stopped) return;
        setConnection('disconnected');
        pending?.finish(current.signal.aborted ? new Error('总览请求超时') : (error as Error));
      } finally {
        clearTimeout(timeout);
        if (request === current) {
          request = null;
          if (!stopped && fallback) poll = setTimeout(fetchOverview, pollInterval);
        }
      }
    }
    function startFallback() {
      if (stopped || fallback) return;
      fallback = true;
      setConnection('disconnected');
      void fetchOverview();
    }
    function cancelHTTP() {
      clearTimeout(poll);
      request?.abort();
      request = null;
    }
    function watchStream(timeout: number) {
      clearTimeout(silence);
      silence = setTimeout(() => {
        startFallback();
        // A socket can stay open indefinitely without delivering frames.
        retry = setTimeout(connect, 30000);
      }, timeout);
    }
    function disconnected() {
      clearTimeout(silence);
      startFallback();
      clearTimeout(retry);
      retry = setTimeout(connect, Math.min(1000 * 2 ** Math.min(attempts++, 5), 30000));
    }
    function connect() {
      if (stopped) return;
      clearTimeout(retry);
      clearTimeout(silence);
      if (socket) {
        socket.onclose = null;
        socket.close();
        socket = null;
      }
      if (!fallback) setConnection('connecting');
      try {
        socket = new WebSocket(
          (location.protocol === 'https:' ? 'wss://' : 'ws://') + location.host + '/api/ws',
        );
      } catch {
        disconnected();
        return;
      }
      const current = socket;
      watchStream(firstFrameTimeout);
      current.onmessage = (event) => {
        if (stopped || socket !== current) return;
        try {
          accept(JSON.parse(event.data));
        } catch {
          startFallback();
          return;
        }
        clearTimeout(retry);
        cancelHTTP();
        fallback = false;
        attempts = 0;
        setConnection('connected');
        watchStream(streamIdleTimeout);
        pending?.finish();
      };
      current.onclose = (event) => {
        if (stopped || socket !== current) return;
        socket = null;
        if (event.code === 1008) {
          stopped = true;
          clearTimeout(retry);
          clearTimeout(silence);
          cancelHTTP();
          pending?.finish(new Error('登录会话已失效'));
          onExpired();
          return;
        }
        disconnected();
      };
    }

    refreshRef.current = () => {
      if (stopped) return Promise.reject(new Error('实时连接已关闭'));
      if (pending) return pending.promise;
      let finish!: (error?: Error) => void;
      const promise = new Promise<void>((resolve, reject) => {
        const timer = setTimeout(startFallback, firstFrameTimeout);
        finish = (error) => {
          clearTimeout(timer);
          pending = null;
          if (error) reject(error);
          else resolve();
        };
      });
      pending = { promise, finish };
      if (!fallback && socket?.readyState === WebSocket.OPEN) {
        try {
          socket.send('refresh');
        } catch {
          startFallback();
        }
      } else if (fallback) {
        // A background read may predate the edit that requested this refresh.
        cancelHTTP();
        void fetchOverview();
      } else startFallback();
      return promise;
    };
    const visible = () => {
      if (document.visibilityState === 'visible' && !socket) connect();
    };
    window.addEventListener('online', connect);
    window.addEventListener('pagehide', save);
    document.addEventListener('visibilitychange', visible);
    connect();
    return () => {
      stopped = true;
      clearTimeout(retry);
      clearTimeout(silence);
      cancelHTTP();
      save();
      socket?.close();
      pending?.finish(new Error('实时连接已关闭'));
      refreshRef.current = () => Promise.resolve();
      window.removeEventListener('online', connect);
      window.removeEventListener('pagehide', save);
      document.removeEventListener('visibilitychange', visible);
    };
  }, [enabled, username, onExpired]);
  const refresh = useCallback(() => refreshRef.current(), []);
  return { overview, history, connection, refresh };
}
