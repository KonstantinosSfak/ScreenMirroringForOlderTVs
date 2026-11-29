package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"
)

// TV model profiles: what the TV pages learn about one TV MODEL (which video
// player works, and a safe live-delay in seconds) is kept here, so another TV
// of the same model can start with the right settings straight away.
// Everything is stored in tv-profiles.json in the server's working directory.

const profilesFile = "tv-profiles.json"

// PlayerProfile is what we know about one player ("oipf" or "video") on one model.
type PlayerProfile struct {
	Works *bool `json:"works,omitempty"` // the latest report; absent = unknown
	// How many reports said it worked / failed. One bad moment on one TV must not
	// mark a player as broken for the whole model: TV pages only skip a player
	// when it failed at least twice and never worked on any TV of the model.
	Worked  int     `json:"worked,omitempty"`
	Failed  int     `json:"failed,omitempty"`
	Target  float64 `json:"target,omitempty"` // seconds of live delay that is safe
	Floor   float64 `json:"floor,omitempty"`  // smallest delay that ever worked, in seconds
	Updated string  `json:"updated,omitempty"`
	Reports int     `json:"reports"`
}

// TVInfo is the text the TV tells us about itself.
type TVInfo struct {
	Vendor   string `json:"vendor"`
	Model    string `json:"model"`
	Software string `json:"software"`
	Hardware string `json:"hardware"`
	UA       string `json:"ua"`
}

// TVProfile is everything we know about one TV model.
type TVProfile struct {
	Model   string                    `json:"model"`
	Info    TVInfo                    `json:"info"`
	Players map[string]*PlayerProfile `json:"players"`
}

var (
	profilesMu     sync.Mutex
	profilesLoaded bool
	profiles       = map[string]*TVProfile{}
)

func registerProfiles() {
	http.HandleFunc("GET /tv-profile", handleProfileGet)
	http.HandleFunc("POST /tv-profile", handleProfilePost)
}

// loadProfilesLocked reads the file the first time it is needed.
// The caller must hold profilesMu.
func loadProfilesLocked() {
	if profilesLoaded {
		return
	}
	profilesLoaded = true
	profiles = map[string]*TVProfile{}
	data, err := os.ReadFile(profilesFile)
	if err != nil {
		log.Println("tv profiles: no saved profiles, starting empty")
		return
	}
	if err := json.Unmarshal(data, &profiles); err != nil || profiles == nil {
		// Keep the unreadable file (it may hold hand edits), then start empty.
		os.Rename(profilesFile, profilesFile+".bad")
		log.Println("tv profiles: could not read", profilesFile, "- kept it as", profilesFile+".bad", "and starting empty:", err)
		profiles = map[string]*TVProfile{}
		return
	}
	// Repair what a hand-edited file may contain: empty entries and missing parts.
	for key, p := range profiles {
		if p == nil {
			delete(profiles, key)
			continue
		}
		if p.Players == nil {
			p.Players = map[string]*PlayerProfile{}
		}
		for name, pl := range p.Players {
			if pl == nil {
				delete(p.Players, name)
			}
		}
	}
}

// saveProfilesLocked writes to a temporary file first and then renames it,
// so a crash never leaves a half-written file. The caller must hold profilesMu.
func saveProfilesLocked() error {
	data, err := json.MarshalIndent(profiles, "", "  ")
	if err != nil {
		return err
	}
	tmp := profilesFile + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, profilesFile)
}

// resetProfilesForTest forgets everything in memory, as if the server restarted.
func resetProfilesForTest() {
	profilesMu.Lock()
	defer profilesMu.Unlock()
	profilesLoaded = false
	profiles = map[string]*TVProfile{}
}

// handleProfileGet returns the profile of one model, or {} if it is unknown.
func handleProfileGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-cache")
	profilesMu.Lock()
	defer profilesMu.Unlock()
	loadProfilesLocked()
	if p, ok := profiles[r.URL.Query().Get("model")]; ok {
		writeJSON(w, http.StatusOK, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

type profileReport struct {
	Model  string            `json:"model"`
	Info   map[string]string `json:"info"`
	Player string            `json:"player"`
	Works  *bool             `json:"works"`
	Target *float64          `json:"target"`
	Floor  *float64          `json:"floor"`
}

// handleProfilePost merges one report from a TV page into the model's profile.
func handleProfilePost(w http.ResponseWriter, r *http.Request) {
	var rep profileReport
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
		http.Error(w, "expected JSON (max 16 KB)", http.StatusBadRequest)
		return
	}
	if n := len(rep.Model); n < 1 || n > 200 {
		http.Error(w, "model must be 1 to 200 characters", http.StatusBadRequest)
		return
	}
	if rep.Player != "oipf" && rep.Player != "video" {
		http.Error(w, `player must be "oipf" or "video"`, http.StatusBadRequest)
		return
	}
	for _, v := range rep.Info {
		if len(v) > 200 {
			http.Error(w, "info values can be at most 200 characters", http.StatusBadRequest)
			return
		}
	}

	profilesMu.Lock()
	locked := true
	defer func() { // never leave the store locked, even if something panics
		if locked {
			profilesMu.Unlock()
		}
	}()
	loadProfilesLocked()
	p := profiles[rep.Model]
	if p == nil {
		p = &TVProfile{Model: rep.Model, Players: map[string]*PlayerProfile{}}
		profiles[rep.Model] = p
	}
	// Non-empty info values overwrite the old ones.
	set := func(dst *string, key string) {
		if v := rep.Info[key]; v != "" {
			*dst = v
		}
	}
	set(&p.Info.Vendor, "vendor")
	set(&p.Info.Model, "model")
	set(&p.Info.Software, "software")
	set(&p.Info.Hardware, "hardware")
	set(&p.Info.UA, "ua")

	pl := p.Players[rep.Player]
	if pl == nil {
		pl = &PlayerProfile{}
		p.Players[rep.Player] = pl
	}
	if rep.Works != nil {
		w := *rep.Works
		pl.Works = &w
		if w {
			pl.Worked++
		} else {
			pl.Failed++
		}
	}
	// Numbers outside 0.1..10 seconds are ignored (not an error).
	if rep.Target != nil && *rep.Target >= 0.1 && *rep.Target <= 10 {
		pl.Target = *rep.Target
	}
	if rep.Floor != nil && *rep.Floor >= 0.1 && *rep.Floor <= 10 {
		pl.Floor = *rep.Floor
	}
	pl.Reports++
	pl.Updated = time.Now().Format(time.RFC3339)

	summary := "tv profile saved: " + rep.Model + " " + rep.Player
	if pl.Works != nil {
		summary += fmt.Sprintf(" works=%v (worked %d, failed %d)", *pl.Works, pl.Worked, pl.Failed)
	}
	if pl.Target > 0 {
		summary += fmt.Sprintf(" target=%.2f", pl.Target)
	}
	if pl.Floor > 0 {
		summary += fmt.Sprintf(" floor=%.2f", pl.Floor)
	}
	err := saveProfilesLocked()
	// Copy the profile while still locked, so encoding it is race-free.
	out, _ := json.Marshal(p)
	locked = false
	profilesMu.Unlock()
	if err != nil {
		log.Println("tv profiles: could not save:", err)
		http.Error(w, "could not save profile", http.StatusInternalServerError)
		return
	}

	probeNote(r.RemoteAddr, summary)

	w.Header().Set("Content-Type", "application/json")
	w.Write(out)
}
