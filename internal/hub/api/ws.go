package api

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

type wsClient struct {
	conn    net.Conn
	writeMu sync.Mutex
	done    chan struct{}
}

func (c *wsClient) writeFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))

	var hdr [10]byte
	hdr[0] = 0x80 | opcode // FIN=1
	n := len(payload)
	var hlen int
	switch {
	case n < 126:
		hdr[1] = byte(n)
		hlen = 2
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hlen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hlen = 10
	}
	if _, err := c.conn.Write(hdr[:hlen]); err != nil {
		return err
	}
	if n > 0 {
		_, err := c.conn.Write(payload)
		return err
	}
	return nil
}

type wsHub struct {
	mu      sync.RWMutex
	clients map[*wsClient]struct{}
}

// NewEventBroadcaster creates a pure-Go RFC 6455 WebSocket EventBroadcaster.
func NewEventBroadcaster() EventBroadcaster {
	return &wsHub{clients: make(map[*wsClient]struct{})}
}

func (h *wsHub) Publish(evt EventMessage) {
	if evt.Timestamp == "" {
		evt.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	raw, err := json.Marshal(evt)
	if err != nil {
		return
	}
	h.mu.RLock()
	clients := make([]*wsClient, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.RUnlock()

	for _, c := range clients {
		if err := c.writeFrame(0x1, raw); err != nil {
			h.remove(c)
		}
	}
}

func (h *wsHub) ServeWS(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "expected websocket upgrade", http.StatusUpgradeRequired)
		return
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		http.Error(w, "missing Sec-WebSocket-Key", http.StatusBadRequest)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "websocket hijack unsupported", http.StatusInternalServerError)
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return
	}

	sum := sha1.Sum([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := brw.WriteString(resp); err != nil {
		_ = conn.Close()
		return
	}
	if err := brw.Flush(); err != nil {
		_ = conn.Close()
		return
	}

	client := &wsClient{conn: conn, done: make(chan struct{})}
	h.mu.Lock()
	h.clients[client] = struct{}{}
	h.mu.Unlock()

	go h.pingLoop(client)
	h.readLoop(client, brw.Reader)
}

func (h *wsHub) readLoop(c *wsClient, br *bufio.Reader) {
	defer h.remove(c)
	var hdr [2]byte
	for {
		if _, err := br.Read(hdr[:1]); err != nil {
			return
		}
		if _, err := br.Read(hdr[1:2]); err != nil {
			return
		}
		opcode := hdr[0] & 0x0F
		masked := hdr[1]&0x80 != 0
		plen := int64(hdr[1] & 0x7F)
		switch plen {
		case 126:
			var ext [2]byte
			if _, err := br.Read(ext[:]); err != nil {
				return
			}
			plen = int64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := br.Read(ext[:]); err != nil {
				return
			}
			plen = int64(binary.BigEndian.Uint64(ext[:]))
		}
		if plen > 1<<20 {
			return
		}
		var mask [4]byte
		if masked {
			if _, err := readExact(br, mask[:]); err != nil {
				return
			}
		}
		payload := make([]byte, plen)
		if plen > 0 {
			if _, err := readExact(br, payload); err != nil {
				return
			}
			if masked {
				for i := range payload {
					payload[i] ^= mask[i%4]
				}
			}
		}
		switch opcode {
		case 0x8: // Close
			_ = c.writeFrame(0x8, nil)
			return
		case 0x9: // Ping
			_ = c.writeFrame(0xA, payload)
		}
	}
}

func (h *wsHub) pingLoop(c *wsClient) {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
			if err := c.writeFrame(0x9, nil); err != nil {
				h.remove(c)
				return
			}
		}
	}
}

func (h *wsHub) remove(c *wsClient) {
	h.mu.Lock()
	if _, ok := h.clients[c]; ok {
		delete(h.clients, c)
		close(c.done)
		_ = c.conn.Close()
	}
	h.mu.Unlock()
}

func readExact(br *bufio.Reader, dst []byte) (int, error) {
	total := 0
	for total < len(dst) {
		n, err := br.Read(dst[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}
