package main

import (
	"encoding/json"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// A room is where one TV and one laptop meet. Its name is the 4-digit code.
type room struct {
	tv     *peer
	laptop *peer
	stream *liveStream // movie mode: the laptop's video for the TV's own player
}

// A peer is one connected device. Messages to it wait in its own queue and a
// separate goroutine writes them out, so a slow TV never holds up anyone else.
type peer struct {
	conn *websocket.Conn
	out  chan outMsg
}

type outMsg struct {
	kind int // websocket.TextMessage or websocket.BinaryMessage
	data []byte
}

func newPeer(conn *websocket.Conn) *peer {
	p := &peer{conn: conn, out: make(chan outMsg, 256)}
	go p.writeLoop()
	return p
}

// writeLoop sends queued messages one by one. It gives up on a message after
// 5 seconds, so a frozen device gets disconnected instead of piling up data.
func (p *peer) writeLoop() {
	for m := range p.out {
		p.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := p.conn.WriteMessage(m.kind, m.data); err != nil {
			p.conn.Close()
			for range p.out { // throw away the rest until the queue is closed
			}
			return
		}
	}
}

// send queues a message without waiting. If the queue is full, the device is
// far behind: we skip video pictures (newer ones are coming anyway), and for
// anything else we hang up, because losing setup messages would break things.
// Call it only while holding mu, and only on a peer that's still in its seat.
func (p *peer) send(kind int, data []byte) {
	select {
	case p.out <- outMsg{kind, data}:
	default:
		if kind != websocket.BinaryMessage {
			p.conn.Close()
		}
	}
}

var (
	mu    sync.Mutex
	rooms = map[string]*room{}
)

// bye is what we tell one side when the other side disappears.
var bye = []byte(`{"type":"bye"}`)

// upgrader turns a normal HTTP request into a WebSocket (an open phone line).
var upgrader = websocket.Upgrader{}

func main() {
	http.HandleFunc("GET /code", handleCode)
	http.HandleFunc("GET /join/{code}", handleJoin)
	http.HandleFunc("GET /ws/{code}", handleWS)
	http.HandleFunc("GET /live/{name}", handleLive)
	http.Handle("GET /", noCache(http.FileServer(http.Dir("web"))))
	registerProbe()
	registerProfiles()

	startTURN()

	log.Println("Beam server running. Open http://localhost:8080/sender.html")
	log.Fatal(http.ListenAndServe(":8080", nil))
}

// handleCode is called by the TV. It gets a new, unused code.
func handleCode(w http.ResponseWriter, r *http.Request) {
	mu.Lock()
	code := fmt.Sprintf("%04d", rand.IntN(10000))
	for rooms[code] != nil {
		code = fmt.Sprintf("%04d", rand.IntN(10000))
	}
	rooms[code] = &room{stream: newLiveStream()}
	mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]string{"code": code})
}

// handleJoin is called by the laptop. It checks that a TV is waiting with this code.
func handleJoin(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")

	mu.Lock()
	rm := rooms[code]
	tvIsThere := rm != nil && rm.tv != nil
	mu.Unlock()

	if !tvIsThere {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no TV with that code"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "found"})
}

// handleWS opens a phone line for the TV or the laptop, then passes every
// message it hears on to the other side of the room.
// Address: /ws/4821?role=tv  or  /ws/4821?role=laptop
func handleWS(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	role := r.URL.Query().Get("role")
	if role != "tv" && role != "laptop" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "role must be tv or laptop"})
		return
	}

	mu.Lock()
	rm := rooms[code]
	mu.Unlock()
	if rm == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no TV with that code"})
		return
	}

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade already told the browser what went wrong
	}
	defer conn.Close()
	conn.SetReadLimit(8 << 20) // a single picture is well below 8 MB
	me := newPeer(conn)

	// Sit down in our seat. If someone else was sitting there, hang up on them.
	mu.Lock()
	var old *peer
	if role == "tv" {
		old, rm.tv = rm.tv, me
	} else {
		old, rm.laptop = rm.laptop, me
	}
	mu.Unlock()
	if old != nil {
		old.conn.Close()
	}
	log.Printf("room %s: %s connected", code, role)

	// Listen forever. Each message we hear goes to the other person.
	for {
		msgType, msg, err := conn.ReadMessage()
		if err != nil {
			break // they hung up
		}

		// Movie mode: video and sound from the laptop go into the live stream
		// (the TV's video player fetches it over HTTP), not over the TV's WebSocket.
		if role == "laptop" && msgType == websocket.BinaryMessage && rm.stream.receive(msg) {
			continue
		}

		mu.Lock()
		other := rm.laptop
		if role == "laptop" {
			other = rm.tv
		}
		if other != nil {
			other.send(msgType, msg)
		}
		mu.Unlock()
	}

	// Leave our seat, but only if it's still ours (someone may have
	// reconnected and taken it in the meantime). Tell the other side we left.
	mu.Lock()
	if role == "tv" && rm.tv == me {
		rm.tv = nil
		if rooms[code] == rm {
			delete(rooms, code) // the TV is gone, so its code stops working
		}
		if rm.laptop != nil {
			rm.laptop.send(websocket.TextMessage, bye)
		}
	}
	if role == "laptop" && rm.laptop == me {
		rm.laptop = nil
		rm.stream.reset()
		if rm.tv != nil {
			rm.tv.send(websocket.TextMessage, bye)
		}
	}
	mu.Unlock()
	// Nobody can reach us through the room any more, so it's safe to close our queue.
	close(me.out)
	log.Printf("room %s: %s left", code, role)
}

// noCache tells browsers (and the TV app) to always check for the newest
// version of our pages, so an old saved copy is never used by mistake.
func noCache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		h.ServeHTTP(w, r)
	})
}

// writeJSON sends data back as JSON with the given status number.
func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}
