package main

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
	"time"
)

// The TV check page (web/probe.html) finds out what a TV's browser can do
// and reports it here. Reports are added to probes.log so they can be read
// on the laptop.

func registerProbe() {
	// /p is short and easy to type with a TV remote.
	http.Handle("GET /p", noCache(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, "web/probe.html")
	})))
	http.HandleFunc("POST /probe", handleProbeReport)
	http.HandleFunc("GET /probe/ws", handleProbeWS)
}

// probeNote adds a line from the server itself to probes.log (page "server"),
// next to the TV's own reports, e.g. which player asked for the live video and how.
var probeMu sync.Mutex

func probeNote(from, text string) {
	line, _ := json.Marshal(map[string]any{
		"time":   time.Now().Format(time.RFC3339),
		"from":   from,
		"report": map[string]any{"page": "server", "log": []string{time.Now().Format("15:04:05.000") + " " + text}},
	})
	probeMu.Lock()
	defer probeMu.Unlock()
	f, err := os.OpenFile("probes.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write(append(line, '\n'))
}

// handleProbeReport saves one report as a line of JSON in probes.log.
func handleProbeReport(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil || !json.Valid(body) {
		http.Error(w, "expected JSON", http.StatusBadRequest)
		return
	}
	line, _ := json.Marshal(map[string]any{
		"time":   time.Now().Format(time.RFC3339),
		"from":   r.RemoteAddr,
		"report": json.RawMessage(body),
	})
	f, err := os.OpenFile("probes.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		http.Error(w, "could not save report", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	f.Write(append(line, '\n'))
	log.Printf("TV check report received from %s", r.RemoteAddr)
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

// handleProbeWS checks that the TV can open a WebSocket: it echoes one message.
func handleProbeWS(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	msgType, msg, err := conn.ReadMessage()
	if err != nil {
		return
	}
	conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	conn.WriteMessage(msgType, msg)
}
