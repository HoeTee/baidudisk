import { apiPost } from './client';
import type { RtTicket } from './types';

export const RT_TICKET = '/rt/ticket';
export const RT_WS = '/api/rt/ws';

/** POST /api/rt/ticket — one-use ticket redeemed at the WebSocket upgrade. */
export function requestTicket(signal?: AbortSignal) {
  return apiPost<RtTicket>(RT_TICKET, undefined, { signal });
}

export interface RealtimeConnection {
  socket: WebSocket;
  close: () => void;
}

/**
 * Open the message-bus socket: mint a ticket, then upgrade with the returned
 * subprotocol (`oxi.ticket.<ticket>`). `onMessage` receives parsed JSON-RPC
 * frames; parse failures are dropped.
 */
export async function connectRealtime(
  onMessage: (frame: unknown) => void,
  onOpen?: () => void,
  signal?: AbortSignal
): Promise<RealtimeConnection> {
  const { data } = await requestTicket(signal);
  const url = new URL(RT_WS, location.origin);
  url.protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
  const socket = new WebSocket(url, data.subprotocol);
  socket.onmessage = (event) => {
    try {
      onMessage(JSON.parse(String(event.data)));
    } catch {
      // Non-JSON frame: ignore.
    }
  };
  if (onOpen) socket.addEventListener('open', () => onOpen(), { once: true });
  signal?.addEventListener('abort', () => socket.close(), { once: true });
  return { socket, close: () => socket.close() };
}

/** Build a JSON-RPC 2.0 request frame for the bus (`rt.subscribe`, `rt.ping`, …). */
export function rpcFrame(id: number, method: string, params?: unknown) {
  return JSON.stringify({ jsonrpc: '2.0', id, method, params });
}
