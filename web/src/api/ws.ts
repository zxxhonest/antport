import type { ServerEvent } from './types'

export type EventHandler = (event: ServerEvent) => void

export class AntPortEventClient {
  private ws: WebSocket | null = null
  private reconnectTimer: number | null = null
  private readonly handlers = new Set<EventHandler>()

  connect(): void {
    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
    const url = `${proto}//${window.location.host}/ws/v1/events`
    this.ws = new WebSocket(url)
    this.ws.onmessage = (msg) => {
      try {
        const evt = JSON.parse(msg.data) as ServerEvent
        this.handlers.forEach((fn) => fn(evt))
      } catch {
        // Ignore malformed messages
      }
    }
    this.ws.onclose = () => {
      this.reconnectTimer = window.setTimeout(() => this.connect(), 2000)
    }
  }

  subscribe(handler: EventHandler): () => void {
    this.handlers.add(handler)
    return () => this.handlers.delete(handler)
  }

  disconnect(): void {
    if (this.reconnectTimer !== null) {
      window.clearTimeout(this.reconnectTimer)
    }
    this.ws?.close()
    this.ws = null
  }
}
