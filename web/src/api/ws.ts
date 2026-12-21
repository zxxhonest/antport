import type { ServerEvent } from './types'

export type EventHandler = (event: ServerEvent) => void
export type StatusHandler = (connected: boolean) => void

export class AntPortEventClient {
  private ws: WebSocket | null = null
  private reconnectTimer: number | null = null
  private readonly handlers = new Set<EventHandler>()
  private readonly statusHandlers = new Set<StatusHandler>()

  connect(): void {
    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
    const url = `${proto}//${window.location.host}/ws/v1/events`
    this.ws = new WebSocket(url)
    this.ws.onopen = () => {
      this.statusHandlers.forEach((fn) => fn(true))
    }
    this.ws.onmessage = (msg) => {
      try {
        const evt = JSON.parse(msg.data) as ServerEvent
        this.handlers.forEach((fn) => fn(evt))
      } catch {
        // Ignore malformed messages
      }
    }
    this.ws.onerror = () => {
      this.statusHandlers.forEach((fn) => fn(false))
    }
    this.ws.onclose = () => {
      this.statusHandlers.forEach((fn) => fn(false))
      this.reconnectTimer = window.setTimeout(() => this.connect(), 2000)
    }
  }

  subscribe(handler: EventHandler): () => void {
    this.handlers.add(handler)
    return () => this.handlers.delete(handler)
  }

  onStatus(handler: StatusHandler): () => void {
    this.statusHandlers.add(handler)
    return () => this.statusHandlers.delete(handler)
  }

  disconnect(): void {
    if (this.reconnectTimer !== null) {
      window.clearTimeout(this.reconnectTimer)
    }
    this.ws?.close()
    this.ws = null
  }
}
