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
	tv     *websocket.Conn
	laptop *websocket.Conn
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
	http.Handle("GET /", noCache(http.FileServer(http.Dir("web"))))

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
	rooms[code] = &room{}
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

	// Sit down in our seat. If someone else was sitting there, hang up on them.
	mu.Lock()
	var old *websocket.Conn
	if role == "tv" {
		old, rm.tv = rm.tv, conn
	} else {
		old, rm.laptop = rm.laptop, conn
	}
	mu.Unlock()
	if old != nil {
		old.Close()
	}
	log.Printf("room %s: %s connected", code, role)

	// Listen forever. Each message we hear goes to the other person.
	for {
		msgType, msg, err := conn.ReadMessage()
		if err != nil {
			break // they hung up
		}

		mu.Lock()
		other := rm.laptop
		if role == "laptop" {
			other = rm.tv
		}
		if other != nil {
			send(other, msgType, msg)
		}
		mu.Unlock()
	}

	// Leave our seat, but only if it's still ours (someone may have
	// reconnected and taken it in the meantime). Tell the other side we left.
	mu.Lock()
	if role == "tv" && rm.tv == conn {
		rm.tv = nil
		if rooms[code] == rm {
			delete(rooms, code) // the TV is gone, so its code stops working
		}
		if rm.laptop != nil {
			send(rm.laptop, websocket.TextMessage, bye)
		}
	}
	if role == "laptop" && rm.laptop == conn {
		rm.laptop = nil
		if rm.tv != nil {
			send(rm.tv, websocket.TextMessage, bye)
		}
	}
	mu.Unlock()
	log.Printf("room %s: %s left", code, role)
}

// send writes one message to a phone line. It gives up after 5 seconds, so a
// frozen device can't block everyone else. Call it only while holding mu, so
// two messages are never written to the same line at the same moment.
func send(conn *websocket.Conn, msgType int, msg []byte) {
	conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := conn.WriteMessage(msgType, msg); err != nil {
		conn.Close()
	}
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
